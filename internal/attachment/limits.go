// Package attachment は添付ファイルの受け付け・保存・送信時の展開を担う
// （docs/機能仕様書.md §4.14 / R-ATT-1〜3 / R-WEB-12〜14）。
//
// 原本は sessions/<id>/attachments/ に 0700 のディレクトリで置き、transcript には
// attachment://<id> だけを保存する。data URL への展開はプロバイダへ送る直前に限り、
// transcript・DB・トレースには base64 を残さない。
//
// このパッケージは SQLite に依存しない。添付メタは Resolver 経由で受け取り、
// DB の読み書きは呼び出し側（internal/web/chat）が担う。
package attachment

import (
	"errors"
	"fmt"
	"strings"
)

// 添付の上限。
const (
	// MaxFileBytes は 1 ファイルあたりの最大サイズ（2 MiB）。
	MaxFileBytes = 2 * 1024 * 1024
	// MaxRequestBytes は添付アップロードの本文上限（4 MiB）。
	MaxRequestBytes = 4 * 1024 * 1024
	// MaxTextCharacters はテキストの展開後最大文字数。
	MaxTextCharacters = 100_000
	// MaxImageDimension は画像の幅・高さそれぞれの上限（ピクセル）。
	MaxImageDimension = 8192
	// MaxImagePixels は画像 1 枚の総画素数の上限。
	MaxImagePixels = 16_000_000
	// MaxRequestImagePixels は 1 リクエストで受け付ける画像の総画素数の上限（64M 画素）。
	// 1 枚のデコード結果は RGBA で画素あたり 4 バイトを占めるため、
	// リクエスト合計を制限してピークメモリを抑える。
	MaxRequestImagePixels = 64_000_000
	// DirectoryName はセッションディレクトリ内の原本の保存先名。
	DirectoryName = "attachments"
)

// 添付の種類。
const (
	// KindImage は画像添付。
	KindImage = "image"
	// KindText はテキスト添付。
	KindText = "text"
)

// 画像添付のトークン見積り。
const (
	// minimumImageTokens は画像 1 件あたりの最低推定トークン数。
	minimumImageTokens = 1600
	// pixelsPerToken は推定トークン 1 件あたりの画素数。
	pixelsPerToken = 1024
)

// 内部の上限と権限。
const (
	// storageKeyLength は保存キーの長さ（16 バイトの 16 進数）。
	storageKeyLength = 32
	// maxFilenameRunes は表示用ファイル名の最大文字数。
	maxFilenameRunes = 120
	// dirPerm は保存先ディレクトリの作成時のパーミッション。
	dirPerm = 0o700
	// filePerm は原本ファイルのパーミッション。
	filePerm = 0o600
	// utf8BOM は UTF-8 の BOM。
	utf8BOM = "\xEF\xBB\xBF"
)

// RejectedError は添付を受け付けられないことを表す。
// 文言は画面に表示できる日本語に限定し、原本の内容・一時パス・利用者入力を含めない。
type RejectedError struct {
	message string
}

// Error は利用者向けの文言を返す。
func (e *RejectedError) Error() string { return e.message }

// reject は RejectedError を生成する。
func reject(format string, args ...any) error {
	return &RejectedError{message: fmt.Sprintf(format, args...)}
}

// Message は添付エラーから利用者向け文言を取り出す。
func Message(err error) (string, bool) {
	if rejected, ok := errors.AsType[*RejectedError](err); ok {
		return rejected.message, true
	}
	return "", false
}

// humanBytes はバイト数を「2 MiB」「512 KiB」の形式で返す（エラー文言用）。
func humanBytes(bytes int64) string {
	if bytes >= 1024*1024 {
		return fmt.Sprintf("%d MiB", bytes/(1024*1024))
	}
	return fmt.Sprintf("%d KiB", bytes/1024)
}

// trimDirectory は保存先パスの末尾の区切りを除く。
func trimDirectory(directory string) string {
	return strings.TrimRight(directory, `/\`)
}
