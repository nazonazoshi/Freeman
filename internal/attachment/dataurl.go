package attachment

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
)

// ParseDataURL は画像の data URL を復号し、MIME タイプと実データを返す。
//
// base64 形式の画像（jpeg / png / webp / gif）だけを受け付ける。拒否は *RejectedError。
func ParseDataURL(raw string) (mimeType string, content []byte, err error) {
	rest, ok := strings.CutPrefix(raw, "data:")
	if !ok {
		return "", nil, reject("data URL ではありません。")
	}
	header, encoded, ok := strings.Cut(rest, ",")
	if !ok {
		return "", nil, reject("data URL の形式が正しくありません。")
	}
	media, ok := strings.CutSuffix(header, ";base64")
	if !ok {
		return "", nil, reject("data URL が base64 ではありません。")
	}
	mimeType = strings.ToLower(strings.TrimSpace(media))
	if !slices.Contains(dataURLMimeTypes, mimeType) {
		return "", nil, reject("画像の形式を確認できませんでした。")
	}
	content, decodeErr := base64.StdEncoding.DecodeString(encoded)
	if decodeErr != nil {
		return "", nil, reject("画像をデコードできませんでした。")
	}
	if len(content) == 0 {
		return "", nil, reject("画像の内容が空です。")
	}
	return mimeType, content, nil
}

// ExtensionForMIME は画像の MIME タイプに対応する拡張子を返す。
func ExtensionForMIME(mimeType string) (string, bool) {
	switch strings.ToLower(mimeType) {
	case "image/jpeg":
		return "jpg", true
	case "image/png":
		return "png", true
	case "image/webp":
		return "webp", true
	case "image/gif":
		return "gif", true
	default:
		return "", false
	}
}

// DataURLFilename は取り込んだ画像の表示名を返す。中身の SHA-256 先頭 8 文字を使う。
func DataURLFilename(mimeType string, content []byte) (string, bool) {
	extension, ok := ExtensionForMIME(mimeType)
	if !ok {
		return "", false
	}
	digest := sha256.Sum256(content)
	return "image-" + hex.EncodeToString(digest[:])[:8] + "." + extension, true
}
