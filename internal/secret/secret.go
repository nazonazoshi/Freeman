// Package secret は設定ファイルへ保存する API キーの暗号化と復号を担う。
//
// 鍵は $FREEMAN_HOME/secret.key（32 バイトの乱数、0600）に保存する。
// 暗号化には AES-256-GCM を使い、"enc:v1:" 接頭辞 + base64(nonce || 暗号文) の形式で
// config.json に書き込む。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// KeyFileName は暗号化鍵ファイル名。
	KeyFileName = "secret.key"
	// keyBytes は AES-256 の鍵長。
	keyBytes = 32
	// keyFileMode は鍵ファイルの権限。
	keyFileMode fs.FileMode = 0o600
	// prefix は暗号化済みの値を識別する接頭辞。
	prefix = "enc:v1:"
	// aad は既存の api_key 用途の追加認証データ（AADAPIKey と同一）。
	aad = AADAPIKey
)

// AADAPIKey はプロバイダ API キー用の追加認証データ。既存暗号文との互換のため固定する。
const AADAPIKey = "freeman:config:api_key:v1"

// AADAPIToken は非同期 HTTP API トークン用の追加認証データ。
const AADAPIToken = "freeman:config:api_token:v1"

// Cipher は API キーの暗号化・復号を行う。
type Cipher struct {
	aead cipher.AEAD
}

// IsEncrypted は値が暗号化済みかを返す。
func IsEncrypted(value string) bool { return strings.HasPrefix(value, prefix) }

// Load は home 配下の鍵ファイルを読み込む。鍵が無ければエラーを返す。
func Load(home string) (*Cipher, error) {
	path := filepath.Join(home, KeyFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("暗号化鍵がありません: %s", path)
	}
	if err != nil {
		return nil, fmt.Errorf("暗号化鍵の読み込みに失敗しました: %s: %w", path, err)
	}
	return newCipher(data, path)
}

// LoadOrCreate は home 配下の鍵ファイルを読み込む。無ければ 0600 で新規作成する。
func LoadOrCreate(home string) (*Cipher, error) {
	path := filepath.Join(home, KeyFileName)
	data, err := os.ReadFile(path)
	if err == nil {
		return newCipher(data, path)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("暗号化鍵の読み込みに失敗しました: %s: %w", path, err)
	}

	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("暗号化鍵の生成に失敗しました: %w", err)
	}
	encoded := []byte(base64.RawStdEncoding.EncodeToString(key))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, keyFileMode)
	if errors.Is(err, fs.ErrExist) {
		// 別プロセスが先に作成した場合は、その鍵を使う。
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, fmt.Errorf("暗号化鍵の読み込みに失敗しました: %s: %w", path, readErr)
		}
		return newCipher(data, path)
	}
	if err != nil {
		return nil, fmt.Errorf("暗号化鍵の作成に失敗しました: %s: %w", path, err)
	}
	if _, err := file.Write(encoded); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("暗号化鍵の書き込みに失敗しました: %s: %w", path, err)
	}
	// 電源断で不完全な鍵が残らないよう、rename 前にディスクへ書き出す。
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("暗号化鍵の同期に失敗しました: %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("暗号化鍵のクローズに失敗しました: %s: %w", path, err)
	}
	return newCipher(encoded, path)
}

// newCipher は base64 の鍵から Cipher を作る。
func newCipher(encoded []byte, path string) (*Cipher, error) {
	key, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		return nil, fmt.Errorf("暗号化鍵の形式が不正です: %s: %w", path, err)
	}
	if len(key) != keyBytes {
		return nil, fmt.Errorf("暗号化鍵の長さが不正です: %s: %d", path, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("暗号化ブロックの生成に失敗しました: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("AES-GCM の生成に失敗しました: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt は平文を "enc:v1:" 付きの文字列へ暗号化する。空文字は空文字のまま返す。
// 追加認証データは既存の api_key 用途で固定する（互換維持）。
func (c *Cipher) Encrypt(plain string) (string, error) {
	return c.EncryptWithAAD(plain, aad)
}

// Decrypt は Encrypt の出力を復号する。暗号化済みでない値はそのまま返す。
func (c *Cipher) Decrypt(value string) (string, error) {
	return c.DecryptWithAAD(value, aad)
}

// EncryptWithAAD は指定した追加認証データで暗号化する。空文字は空文字のまま返す。
func (c *Cipher) EncryptWithAAD(plain, aad string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("nonce の生成に失敗しました: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plain), []byte(aad))
	return prefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// DecryptWithAAD は指定した追加認証データで復号する。暗号化済みでない値はそのまま返す。
func (c *Cipher) DecryptWithAAD(value, aad string) (string, error) {
	if !IsEncrypted(value) {
		return value, nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return "", fmt.Errorf("暗号文の base64 復号に失敗しました: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("暗号文の長さが不正です")
	}
	plain, err := c.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], []byte(aad))
	if err != nil {
		return "", fmt.Errorf("暗号文の復号に失敗しました（鍵が一致しません）: %w", err)
	}
	return string(plain), nil
}
