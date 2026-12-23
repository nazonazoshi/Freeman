// Package trace は sessions/<id>/trace.jsonl への追記を担う（R-TRC-1）。
//
// 行の種類はモデル呼び出し・ツール実行・復旧の 3 つで、1 行 1 JSON を追記するだけの
// 低レベルな書き込みに留める。秘密情報を載せないことは呼び出し側の責任とし、
// 画像 data URL は agent が書き込み前に除去する（R-TRC-2）。
package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ファイル名と権限。
const (
	// FileName はセッションディレクトリ内のトレースファイル名。
	FileName = "trace.jsonl"
	// fileMode は trace.jsonl の権限。
	fileMode os.FileMode = 0o600
	// dirMode はセッションディレクトリを作るときの権限。
	dirMode os.FileMode = 0o700
)

// トレース行の種類。
const (
	// TypeModel はモデル呼び出しの行。
	TypeModel = "model"
	// TypeTool はツール実行の行。
	TypeTool = "tool"
	// TypeRecovery は起動時・同期時の復旧を記録する行。
	TypeRecovery = "recovery"
)

// appendMu は同一ファイルへの追記を直列化する。O_APPEND の 1 行は小さいが、
// 行の混在を避けるためプロセス内で排他する。
var appendMu sync.Mutex

// Append は 1 行を JSON で追記する。ファイルは 0600、ディレクトリは 0700 で作る。
func Append(path string, line any) error {
	data, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("トレースの JSON 変換に失敗しました: %w", err)
	}
	data = append(data, '\n')

	appendMu.Lock()
	defer appendMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("トレースのディレクトリを作成できませんでした: %w", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return fmt.Errorf("トレースを開けませんでした: %s: %w", path, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("トレースを書き込めませんでした: %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("トレースのクローズに失敗しました: %s: %w", path, err)
	}
	return nil
}
