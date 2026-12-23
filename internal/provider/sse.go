package provider

import "strings"

// sseDecoder は SSE のフレーミング（行分割・data 行の結合・上限）だけを担う。
//
// チャンク境界に依存せず、コメント行と data: 以外の行は無視する。
// 1 イベントは空行で区切られ、data 行は改行で結合して onEvent へ渡す。
// 呼び出し側は onEvent の戻り値をそのまま引き継ぐ。
type sseDecoder struct {
	buffer     string
	dataLines  []string
	eventBytes int
	onEvent    func(data string) error
	stopped    bool
}

// newSSEDecoder は onEvent を持つ sseDecoder を作る。
func newSSEDecoder(onEvent func(string) error) *sseDecoder {
	return &sseDecoder{onEvent: onEvent}
}

// Stop は以後の Push / Finish を無効化する。
func (d *sseDecoder) Stop() { d.stopped = true }

// Push はチャンクを取り込み、データ行を 1 つ以上処理したかを返す。
// SSE のコメント行はデータに数えない。
func (d *sseDecoder) Push(chunk string) (bool, error) {
	if d.stopped || chunk == "" {
		return false, nil
	}
	d.buffer += chunk
	if len(d.buffer) > maxSSEEventBytes {
		return false, newError("プロバイダの応答が大きすぎます", nil)
	}
	return d.consumeLines(false)
}

// Finish は終端に残った行と未確定イベントを確定する。
func (d *sseDecoder) Finish() error {
	if d.stopped {
		return nil
	}
	if _, err := d.consumeLines(true); err != nil {
		return err
	}
	if len(d.dataLines) > 0 {
		if _, err := d.dispatch(); err != nil {
			return err
		}
	}
	return nil
}

// consumeLines は解析できる行を順に処理する。
func (d *sseDecoder) consumeLines(final bool) (bool, error) {
	dataReceived := false
	for {
		index, width := nextLineBreak(d.buffer)
		if index < 0 {
			break
		}
		// 未確定の CRLF を分断しないよう、末尾の単独 CR は次チャンクを待つ。
		if !final && width == 1 && index+1 == len(d.buffer) && d.buffer[index] == '\r' {
			break
		}
		line := d.buffer[:index]
		d.buffer = d.buffer[index+width:]
		dispatched, err := d.consumeLine(line)
		if err != nil {
			return dataReceived, err
		}
		dataReceived = dataReceived || dispatched
		if d.stopped {
			d.buffer = ""
			return dataReceived, nil
		}
	}
	if final && d.buffer != "" {
		line := d.buffer
		d.buffer = ""
		dispatched, err := d.consumeLine(line)
		if err != nil {
			return dataReceived, err
		}
		dataReceived = dataReceived || dispatched
	}
	return dataReceived, nil
}

// consumeLine は SSE の 1 行を処理し、データ行を処理したかを返す。
func (d *sseDecoder) consumeLine(line string) (bool, error) {
	if line == "" {
		return d.dispatch()
	}
	if strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
		return false, nil
	}
	value := strings.TrimPrefix(line, "data:")
	value = strings.TrimPrefix(value, " ")
	d.eventBytes += len(value)
	if d.eventBytes > maxSSEEventBytes {
		return false, newError("プロバイダの応答が大きすぎます", nil)
	}
	d.dataLines = append(d.dataLines, value)
	return true, nil
}

// nextLineBreak は最初の改行位置と区切りの長さを返す。見つからなければ -1。
func nextLineBreak(buffer string) (int, int) {
	for i := range len(buffer) {
		switch buffer[i] {
		case '\n':
			return i, 1
		case '\r':
			if i+1 < len(buffer) && buffer[i+1] == '\n' {
				return i, 2
			}
			return i, 1
		}
	}
	return -1, 0
}

// dispatch は蓄積した data 行を 1 イベントとして onEvent へ渡す。
func (d *sseDecoder) dispatch() (bool, error) {
	if len(d.dataLines) == 0 {
		return false, nil
	}
	data := strings.Join(d.dataLines, "\n")
	d.dataLines = nil
	d.eventBytes = 0
	if d.onEvent != nil {
		if err := d.onEvent(data); err != nil {
			return false, err
		}
	}
	return true, nil
}
