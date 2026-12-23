package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"freeman/internal/transcript"
)

// HTTP とストリームの上限。
const (
	// modelsEndpoint は models_url 省略時に base_url に付けるパス。
	modelsEndpoint = "/models"
	// streamEventBuffer はイベントチャネルのバッファ。
	streamEventBuffer = 32
	// readChunkBytes はストリームの読み取り単位。
	readChunkBytes = 16 << 10
	// debugBodyLimit は debug_log に出す本文の上限（R-TRC-4）。
	// ツール定義と履歴を含むリクエストは数十〜数百 KB になり、4 KiB では messages が見えない。
	debugBodyLimit = 1 << 20
)

// readResult は読み取りゴルーチンから渡すチャンク。
type readResult struct {
	chunk string
	err   error
}

// Stream は Chat Completions を SSE で実行し、イベントを順に返す。
//
// 送信前の検証（モデル・メッセージ・session_header）は戻り値のエラーで返す。
// 送信後の失敗は EventError、正常終端は EventDone としてチャネルへ流し、必ず close する。
func (c *Client) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	if strings.TrimSpace(req.Model) == "" {
		return nil, newError("モデルが指定されていません", nil)
	}
	if len(req.Messages) == 0 {
		return nil, newError("送信するメッセージがありません", nil)
	}
	// R-PRV-9: session_header を設定したプロファイルでは、欠落したまま送信しない。
	if c.profile.SessionHeader != "" && c.sessionID == "" {
		return nil, newError(fmt.Sprintf(
			"セッション ID が無いため送信できません（%s が必要です）", c.profile.SessionHeader), nil)
	}
	protocol, err := c.resolveProtocol(req.Model)
	if err != nil {
		return nil, err
	}

	events := make(chan Event, streamEventBuffer)
	go func() {
		defer close(events)
		c.run(ctx, req, protocol, events)
	}()
	return events, nil
}

// attemptState は 1 回の Stream 呼び出し内で配信済みの本文があるかを保持する。
type attemptState struct {
	delivered bool
}

// run はリトライを含むストリーム実行のループ。
func (c *Client) run(ctx context.Context, req Request, protocol string, events chan<- Event) {
	requestRetries, streamRetries := 0, 0
	stripStreamOptions := false
	state := &attemptState{}
	for {
		err := c.attempt(ctx, req, protocol, stripStreamOptions, state, events)
		if err == nil {
			return
		}

		failure, ok := errors.AsType[*attemptError](err)
		if !ok {
			sendTerminalEvent(events, Event{Kind: EventError, Err: err})
			return
		}

		// R-PRV-5: 未知フィールドによる 400 は該当フィールドを外して 1 回だけ再送する。
		if failure.stripStreamOptions {
			c.logger.Warn("stream_options を外して再送します",
				"provider", c.name, "status", failure.status)
			stripStreamOptions = true
			continue
		}

		if ctx.Err() != nil {
			sendTerminalEvent(events, Event{Kind: EventError, Err: contextError(ctx)})
			return
		}
		if !failure.retryable {
			sendTerminalEvent(events, Event{Kind: EventError, Err: failure.err})
			return
		}

		retries := 0
		if failure.stage == stageStream {
			if streamRetries >= c.retry.StreamMaxRetries {
				sendTerminalEvent(events, Event{Kind: EventError, Err: failure.err})
				return
			}
			streamRetries++
			retries = streamRetries
		} else {
			if requestRetries >= c.retry.RequestMaxRetries {
				sendTerminalEvent(events, Event{Kind: EventError, Err: failure.err})
				return
			}
			requestRetries++
			retries = requestRetries
		}

		wait := backoff(c.retry, retries, failure.retryAfter)
		c.logger.Warn("プロバイダ呼び出しを再試行します",
			"provider", c.name, "retry", retries, "wait", wait.String())
		if err := sleepContext(ctx, wait); err != nil {
			sendTerminalEvent(events, Event{Kind: EventError, Err: contextError(ctx)})
			return
		}

		// R-PRV-3: ストリームを先頭から再試行する。配信済みの delta を破棄させ、
		// 新しい snapshot で表示を再基準化する。配信前の失敗では何も送らない。
		if state.delivered {
			if !sendEvent(ctx, events, Event{Kind: EventSnapshot}) {
				return
			}
			state.delivered = false
		}
	}
}

// attempt は 1 回のリクエストとストリーム受信を行う。
// protocol は Stream 開始時に解決した値で、リトライ中も変わらない。
func (c *Client) attempt(ctx context.Context, req Request, protocol string, stripStreamOptions bool, state *attemptState, events chan<- Event) error {
	payload, err := c.buildPayload(req, protocol, stripStreamOptions)
	if err != nil {
		return &attemptError{err: err}
	}
	body, err := encodeJSON(payload)
	if err != nil {
		return &attemptError{err: newError("リクエスト本文を JSON へ変換できませんでした", err)}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURLFor(c.baseURL, protocol, req.Model), strings.NewReader(string(body)))
	if err != nil {
		return &attemptError{err: newError("HTTP リクエストを作成できませんでした", err)}
	}
	c.applyHeadersFor(httpReq, protocol, "text/event-stream")
	label := debugLabelFor(protocol)
	c.debugRequest(label, httpReq, body)

	resp, err := c.send(httpReq, label)
	if err != nil {
		if failure, ok := errors.AsType[*attemptError](err); ok {
			// R-PRV-5: 未知フィールドによる 400 は該当フィールドを外して 1 回だけ再送する。
			// コンテキスト上限超過は再送しても回復しないため除外する。
			if failure.status == http.StatusBadRequest && !stripStreamOptions && !errors.Is(failure.err, ErrContextOverflow) {
				if _, ok := payload["stream_options"]; ok {
					failure.stripStreamOptions = true
				}
			}
			// 画像を含むリクエストへの 400 は、ビジョン非対応モデルが原因の可能性がある。
			// モデル一覧に vision 情報が無いプロバイダ（例: CommandCode）では事前ゲート
			// が働かないため、エラーメッセージに診断のヒントを足す（R-PRV-13）。
			if failure.status == http.StatusBadRequest && MessagesHaveImage(req.Messages) {
				failure.err = annotateVisionHint(failure.err)
			}
		}
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			c.logger.Debug("応答本文のクローズに失敗しました", "provider", c.name, "error", closeErr)
		}
	}()

	if contentType := resp.Header.Get("Content-Type"); !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return &attemptError{
			err: newError("プロバイダが SSE 以外の応答を返しました（Content-Type: "+
				c.sanitize(contentType)+"）", nil),
		}
	}
	return c.consumeStream(ctx, resp.Body, protocol, state, events)
}

// payload は Chat Completions のリクエスト本文を組み立てる。
//
// tool_choice=auto / parallel_tool_calls=false / stream_options.include_usage を既定送信する
// （R-PRV-8 / R-PRV-11）。request_extra は浅くマージし、プロファイル値を優先する（§4.5.1）。
func (c *Client) payload(req Request, includeStreamOptions bool) (map[string]any, error) {
	payload := map[string]any{
		"model": req.Model,
		"messages": buildMessages(req.System, req.Messages, c.useCacheControl(req.Model),
			replayTarget{Provider: c.name, Model: req.Model}),
		"stream":              true,
		"tool_choice":         "auto",
		"parallel_tool_calls": false,
	}
	if includeStreamOptions {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	c.applyReasoningEffort(payload, req.ReasoningEffort)
	maps.Copy(payload, c.profile.RequestExtra)
	if !includeStreamOptions {
		delete(payload, "stream_options")
	}
	// R-PRV-6: Chat Completions では prompt_cache_key を送らない。
	delete(payload, "prompt_cache_key")
	return payload, nil
}

// buildPayload は解決済みプロトコルに応じてリクエスト本文を組み立てる。
func (c *Client) buildPayload(req Request, protocol string, stripStreamOptions bool) (map[string]any, error) {
	switch normalizeProtocol(protocol) {
	case protocolOpenAIResponses:
		return c.responsesPayload(req)
	case protocolGemini:
		return c.geminiPayload(req)
	default:
		return c.payload(req, !stripStreamOptions)
	}
}

// endpointURL は解決済みプロトコルに対する固定エンドポイント URL を返す。
func (c *Client) endpointURL(protocol string) string {
	return c.baseURL + endpointPath(protocol)
}

// applyReasoningEffort は Thinking Level をプロバイダ形式のパラメータへ変換する。
//
// OpenRouter は reasoning.effort、その他の OpenAI 互換プロファイルは
// reasoning_effort を使う。auto / off はパラメータを送らずモデルの既定へ任せ、
// 明示的に推論を無効化したい場合は none を使う。
func (c *Client) applyReasoningEffort(payload map[string]any, effort string) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "", "auto", "off":
		return
	case "none":
		if c.isOpenRouter() {
			payload["reasoning"] = map[string]any{"effort": "none"}
		}
		return
	case "minimal", "low", "medium", "high", "xhigh", "max":
		if c.isOpenRouter() {
			payload["reasoning"] = map[string]any{"effort": effort}
			return
		}
		payload["reasoning_effort"] = effort
	}
}

// MessagesHaveImage はメッセージ列に image_url part が含まれるかを返す。
//
// ビジョンゲート（agent）が画像 part の有無でリクエストを判定するために使う。
func MessagesHaveImage(messages []transcript.Message) bool {
	for _, message := range messages {
		parts := message.Content.Parts()
		if parts == nil {
			continue
		}
		for _, part := range parts {
			if part.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

// annotateVisionHint は 400 エラーへビジョン非対応の診断ヒントを足す。
//
// モデル一覧に vision 情報が無いプロバイダ（例: CommandCode）では事前ゲートが
// 働かないため、画像を含むリクエストへの 400 に原因の見込みを追記する。
// 元の Error は変えず、メッセージを足した新しい Error を返す。
func annotateVisionHint(err error) error {
	providerErr, ok := err.(*Error)
	if !ok {
		return err
	}
	hint := "画像を含むリクエストへの拒否です。モデルが画像入力（vision）に対応していない可能性があります"
	message := providerErr.Message
	if message == "" {
		message = hint
	} else {
		message += "。" + hint
	}
	return newError(message, providerErr.Err)
}

// useCacheControl は cache_control を付けるかを返す。
//
// 対象は OpenRouter の Anthropic 系モデルだけ（R-CCH-3）。他プロバイダの同名モデルへは付けない。
func (c *Client) useCacheControl(model string) bool {
	if !c.isOpenRouter() {
		return false
	}
	normalized := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(normalized, "anthropic/") || strings.HasPrefix(normalized, "claude-")
}

// isOpenRouter はプロファイルが OpenRouter かを返す。
func (c *Client) isOpenRouter() bool {
	if c.name == "openrouter" {
		return true
	}
	parsed, err := url.Parse(c.baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai")
}

// applyHeaders はプロファイル既定プロトコル向けのヘッダを付ける。
func (c *Client) applyHeaders(httpReq *http.Request, accept string) {
	c.applyHeadersFor(httpReq, c.protocol, accept)
}

// applyHeadersFor は認証・User-Agent・セッションヘッダ・プロファイル固有ヘッダを付ける。
// Gemini ネイティブ API は x-goog-api-key、OpenAI 互換は Authorization: Bearer を使う。
func (c *Client) applyHeadersFor(httpReq *http.Request, protocol, accept string) {
	for key, value := range c.profile.Headers {
		httpReq.Header.Set(key, value)
	}
	if c.apiKey != "" {
		if normalizeProtocol(protocol) == protocolGemini {
			httpReq.Header.Set("x-goog-api-key", c.apiKey)
		} else {
			httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
	}
	httpReq.Header.Set("User-Agent", c.userAgent)
	httpReq.Header.Set("Accept", accept)
	if httpReq.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if c.profile.SessionHeader != "" && c.sessionID != "" {
		httpReq.Header.Set(c.profile.SessionHeader, c.sessionID)
	}
}

// send は HTTP リクエストを送り、2xx 以外を attemptError にする。
func (c *Client) send(httpReq *http.Request, label string) (*http.Response, error) {
	resp, err := c.http.Do(httpReq)
	if err != nil {
		if httpReq.Context().Err() != nil {
			return nil, &attemptError{err: contextError(httpReq.Context())}
		}
		return nil, &attemptError{
			stage:     stageRequest,
			retryable: true,
			err: newError(fmt.Sprintf("%s への接続に失敗しました: %s",
				label, c.sanitize(err.Error())), err),
		}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if closeErr := resp.Body.Close(); closeErr != nil {
		c.logger.Debug("エラー応答のクローズに失敗しました", "provider", c.name, "error", closeErr)
	}
	if readErr != nil {
		raw = nil
	}
	c.debugResponse(label, resp.StatusCode, resp.Header.Get("Content-Type"), raw)
	return nil, &attemptError{
		stage:      stageRequest,
		status:     resp.StatusCode,
		retryable:  retryableStatus(resp.StatusCode),
		retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		err:        c.httpError(resp.StatusCode, raw),
	}
}

// consumeStream は SSE を読み取り、イベントへ変換する。
//
// 無データが IdleTimeout を超えたらストリーム中断としてリトライ対象にする（R-PRV-4）。
func (c *Client) consumeStream(ctx context.Context, body io.Reader, protocol string, state *attemptState, events chan<- Event) error {
	emit := func(event Event) error {
		if event.Kind == EventDelta && event.Text != "" {
			state.delivered = true
		}
		if sendEvent(ctx, events, event) {
			return nil
		}
		return contextError(ctx)
	}
	parser := c.newStreamParser(protocol, emit)

	results := make(chan readResult, 1)
	done := make(chan struct{})
	defer close(done)
	go readStream(body, results, done)

	idle := time.NewTimer(c.retry.IdleTimeout)
	defer idle.Stop()

	for {
		select {
		case <-ctx.Done():
			return &attemptError{err: contextError(ctx)}
		case <-idle.C:
			return &attemptError{
				stage:     stageStream,
				retryable: true,
				err: newError(fmt.Sprintf(
					"ストリームが %s 以上データを受信できませんでした", c.retry.IdleTimeout), nil),
			}
		case result := <-results:
			if result.chunk != "" {
				dataReceived, err := parser.Push(result.chunk)
				if err != nil {
					return streamParserAttemptError(err)
				}
				if dataReceived {
					resetTimer(idle, c.retry.IdleTimeout)
				}
				if parser.IsFinished() {
					return finishStream(parser, emit)
				}
			}
			if result.err != nil {
				if errors.Is(result.err, io.EOF) {
					return finishStream(parser, emit)
				}
				if ctx.Err() != nil {
					return &attemptError{err: contextError(ctx)}
				}
				return &attemptError{
					stage:     stageStream,
					retryable: true,
					err:       newError("ストリームの読み取りに失敗しました", result.err),
				}
			}
		}
	}
}

// newStreamParser は解決済みプロトコルに対応する SSE パーサーを生成する。
func (c *Client) newStreamParser(protocol string, emit func(Event) error) streamParser {
	onDelta := func(delta string) error {
		return emit(Event{Kind: EventDelta, Text: delta})
	}
	onUsage := func(usage Usage) error {
		return emit(Event{Kind: EventUsage, Usage: &usage})
	}
	onReasoningOverflow := func() {
		c.logger.Warn("推論内容が上限を超えたため再送しません",
			"provider", c.name, "limit_bytes", maxReasoningBytes)
	}
	switch normalizeProtocol(protocol) {
	case protocolOpenAIResponses:
		parser := newResponsesParserWithPatterns(onDelta, onUsage, c.streamRetryable, c.streamNonRetryable)
		parser.sanitize = c.sanitize
		return parser
	case protocolGemini:
		parser := newGeminiStreamParser(onDelta, onUsage, c.streamRetryable, c.streamNonRetryable)
		parser.sanitize = c.sanitize
		return parser
	default:
		parser := newSSEParserWithPatterns(onDelta, onUsage, c.streamRetryable, c.streamNonRetryable)
		parser.sanitize = c.sanitize
		parser.onReasoningOverflow = onReasoningOverflow
		return parser
	}
}

// finishStream はストリーム終端の検証と EventDone の送信を行う。
func finishStream(parser streamParser, emit func(Event) error) error {
	if err := parser.Finish(); err != nil {
		return streamParserAttemptError(err)
	}
	if !parser.IsFinished() {
		return &attemptError{
			stage:     stageStream,
			retryable: true,
			err:       newError("ストリームが [DONE] を受信せずに終了しました", nil),
		}
	}
	calls := parser.ToolCalls()
	// 引数なしのツール呼び出しを空文字で返すプロバイダがあるため、"{}" に正規化する。
	for index := range calls {
		if calls[index].Function.Arguments == "" {
			calls[index].Function.Arguments = "{}"
		}
	}
	reason := parser.FinishReason()
	if err := validateFinishedToolCalls(calls, reason); err != nil {
		return err
	}
	reasoning, reasoningField := parser.Reasoning()
	err := emit(Event{
		Kind:           EventDone,
		Text:           parser.Text(),
		Usage:          parser.Usage(),
		ToolCalls:      calls,
		Reasoning:      reasoning,
		ReasoningField: reasoningField,
		FinishReason:   parser.FinishReason(),
	})
	if err != nil {
		return err
	}
	return nil
}

// validateFinishedToolCalls は終端で得たツール呼び出しを検証し、失敗時の再試行可否を決める。
//
// 通常の終端で引数などが壊れている場合はモデル由来の一時的な破損として再試行する。
// 長さ上限や安全上の終端で引数が途中までしか無い場合は、再送しても回復しにくいため
// 再試行しない。
func validateFinishedToolCalls(calls []transcript.ToolCall, reason string) error {
	if len(calls) == 0 {
		if reason == "tool_calls" || reason == "malformed_function_call" {
			return &attemptError{
				stage:     stageStream,
				retryable: true,
				err:       newError("モデルが解釈できないツール呼び出しを返しました", nil),
			}
		}
		return nil
	}
	validationErr := transcript.ValidateToolCalls(calls)
	if validationErr == nil {
		return nil
	}
	switch {
	case reason == "length":
		return &attemptError{err: newError(
			"モデル出力が長さ上限で途切れたため、ツール呼び出しを解釈できませんでした", validationErr)}
	case isPolicyStopReason(reason):
		return &attemptError{err: newError(
			"モデルの応答が安全上の理由で終了したため、ツール呼び出しを解釈できませんでした", validationErr)}
	default:
		return &attemptError{
			stage:     stageStream,
			retryable: true,
			err: newError(
				fmt.Sprintf("モデルが解釈できないツール呼び出しを返しました（%v）", validationErr),
				validationErr),
		}
	}
}

// isPolicyStopReason はモデル都合・安全上の終端理由かを返す。
func isPolicyStopReason(reason string) bool {
	switch reason {
	case "content_filter", "safety", "recitation", "blocklist",
		"prohibited_content", "spii", "image_safety":
		return true
	default:
		return false
	}
}

// streamParserAttemptError はパーサーが返したエラーを attemptError に包む。
// 一時的なストリーム内エラー（ErrStreamRetryable）なら stageStream / retryable を立てる。
func streamParserAttemptError(err error) *attemptError {
	failure := &attemptError{err: err}
	if errors.Is(err, ErrStreamRetryable) {
		failure.stage = stageStream
		failure.retryable = true
	}
	return failure
}

// readStream は応答本文を読み取り、チャンクを結果チャネルへ渡す。
func readStream(body io.Reader, results chan<- readResult, done <-chan struct{}) {
	buffer := make([]byte, readChunkBytes)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			chunk := string(buffer[:n])
			select {
			case results <- readResult{chunk: chunk}:
			case <-done:
				return
			}
		}
		if err != nil {
			select {
			case results <- readResult{err: err}:
			case <-done:
			}
			return
		}
	}
}

// sendEvent は context が生きている間だけイベントを送る。送れなければ false。
func sendEvent(ctx context.Context, events chan<- Event, event Event) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}

// sendTerminalEvent は終端イベントを best-effort で送る。
// context が終了していても、購読側が読む余地があれば原因を伝える。
func sendTerminalEvent(events chan<- Event, event Event) {
	select {
	case events <- event:
	default:
	}
}

// resetTimer は待ち時間を計り直す。
func resetTimer(timer *time.Timer, wait time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(wait)
}

// debugRequest は debug_log 有効時にリクエスト本文の先頭を出す。
func (c *Client) debugRequest(label string, httpReq *http.Request, body []byte) {
	if !c.debugLog {
		return
	}
	c.debugf("%s リクエスト: %s %s", label, httpReq.Method, httpReq.URL.Redacted())
	if len(body) > 0 {
		c.debugf("%s リクエスト本文（%s）: %s", label, debugSizeLabel(len(body)), c.debugBody(body))
	}
}

// debugResponse は debug_log 有効時に応答の概要と本文の先頭を出す。
func (c *Client) debugResponse(label string, status int, contentType string, body []byte) {
	if !c.debugLog {
		return
	}
	c.debugf("%s レスポンス: HTTP %d %s", label, status, c.sanitize(contentType))
	if len(body) > 0 {
		c.debugf("%s レスポンス本文（%s）: %s", label, debugSizeLabel(len(body)), c.debugBody(body))
	}
}

// debugSizeLabel は出力した本文の全体サイズを返す。
// 上限を超えた場合は、切れたことが分かるよう「全 N バイト中 先頭 M バイト」と表記する。
func debugSizeLabel(size int) string {
	if size <= debugBodyLimit {
		return fmt.Sprintf("全 %d バイト", size)
	}
	return fmt.Sprintf("全 %d バイト中 先頭 %d バイト", size, debugBodyLimit)
}

// debugBody は本文の先頭を伏せ字にして返す。
// マスクだけを sanitize と分けた maskSecrets を通し、長さは debugBodyLimit で制限する。
func (c *Client) debugBody(body []byte) string {
	if len(body) > debugBodyLimit {
		body = body[:debugBodyLimit]
	}
	return c.maskSecrets(strings.ToValidUTF8(string(body), ""))
}

// debugf は debug 出力先へ 1 行書く。
func (c *Client) debugf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.debug, "[provider] "+format+"\n", args...)
}
