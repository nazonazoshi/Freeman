package secret_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/secret"
	"freeman/internal/testutil"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	home := t.TempDir()
	cipher, err := secret.LoadOrCreate(home)
	if err != nil {
		t.Fatalf("LoadOrCreate に失敗しました: %v", err)
	}

	cipherText, err := cipher.Encrypt("sk-secret-value")
	if err != nil {
		t.Fatalf("Encrypt に失敗しました: %v", err)
	}
	if !secret.IsEncrypted(cipherText) {
		t.Fatalf("Encrypt の出力が暗号化形式ではありません: %q", cipherText)
	}
	if strings.Contains(cipherText, "sk-secret-value") {
		t.Error("暗号文に平文が含まれています")
	}

	plain, err := cipher.Decrypt(cipherText)
	if err != nil {
		t.Fatalf("Decrypt に失敗しました: %v", err)
	}
	if plain != "sk-secret-value" {
		t.Errorf("Decrypt = %q, want sk-secret-value", plain)
	}

	// 暗号化されていない値はそのまま返す。
	if plain, err := cipher.Decrypt("plain-value"); err != nil || plain != "plain-value" {
		t.Errorf("平文の Decrypt = %q, %v", plain, err)
	}

	testutil.AssertFileMode(t, filepath.Join(home, secret.KeyFileName), 0o600)
}

func TestLoadOrCreateReusesKey(t *testing.T) {
	home := t.TempDir()
	first, err := secret.LoadOrCreate(home)
	if err != nil {
		t.Fatalf("1 回目の LoadOrCreate に失敗しました: %v", err)
	}
	cipherText, err := first.Encrypt("value")
	if err != nil {
		t.Fatalf("Encrypt に失敗しました: %v", err)
	}

	second, err := secret.LoadOrCreate(home)
	if err != nil {
		t.Fatalf("2 回目の LoadOrCreate に失敗しました: %v", err)
	}
	if plain, err := second.Decrypt(cipherText); err != nil || plain != "value" {
		t.Errorf("同じ鍵で復号できません: %q, %v", plain, err)
	}
}

func TestDecryptWithDifferentKeyFails(t *testing.T) {
	first, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate に失敗しました: %v", err)
	}
	cipherText, err := first.Encrypt("value")
	if err != nil {
		t.Fatalf("Encrypt に失敗しました: %v", err)
	}

	second, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate に失敗しました: %v", err)
	}
	if _, err := second.Decrypt(cipherText); err == nil {
		t.Fatal("別の鍵で復号できています")
	}
}

// TestAADAPITokenRoundTrip は新 AAD の暗号文が同じ AAD で往復できることを確認する。
func TestAADAPITokenRoundTrip(t *testing.T) {
	cipher, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate に失敗しました: %v", err)
	}
	cipherText, err := cipher.EncryptWithAAD("token-value-12345678901234567890", secret.AADAPIToken)
	if err != nil {
		t.Fatalf("EncryptWithAAD に失敗しました: %v", err)
	}
	if !secret.IsEncrypted(cipherText) {
		t.Fatalf("暗号化形式ではありません: %q", cipherText)
	}
	plain, err := cipher.DecryptWithAAD(cipherText, secret.AADAPIToken)
	if err != nil {
		t.Fatalf("DecryptWithAAD に失敗しました: %v", err)
	}
	if plain != "token-value-12345678901234567890" {
		t.Errorf("DecryptWithAAD = %q", plain)
	}
}

// TestCipherCrossAADFails は用途違いの AAD 暗号文を復号できないことを確認する。
func TestCipherCrossAADFails(t *testing.T) {
	cipher, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate に失敗しました: %v", err)
	}
	// 既存 AAD（api_key）の暗号文は新 AAD では復号できない。
	keyCipherText, err := cipher.Encrypt("sk-secret-value")
	if err != nil {
		t.Fatalf("Encrypt に失敗しました: %v", err)
	}
	if _, err := cipher.DecryptWithAAD(keyCipherText, secret.AADAPIToken); err == nil {
		t.Error("既存 AAD の暗号文を新 AAD で復号できています")
	}
	// 新 AAD の暗号文は既存 AAD では復号できない。
	tokenCipherText, err := cipher.EncryptWithAAD("token-value", secret.AADAPIToken)
	if err != nil {
		t.Fatalf("EncryptWithAAD に失敗しました: %v", err)
	}
	if _, err := cipher.Decrypt(tokenCipherText); err == nil {
		t.Error("新 AAD の暗号文を既存 AAD で復号できています")
	}
	if _, err := cipher.DecryptWithAAD(tokenCipherText, secret.AADAPIToken); err != nil {
		t.Errorf("新 AAD の暗号文が新 AAD で復号できません: %v", err)
	}
}

// TestDecryptLegacyCipherText は既存 AAD で作られた固定暗号文が復号できることを確認する。
// 鍵は bytes 1..32、平文は "sk-legacy-fixed-value"。
func TestDecryptLegacyCipherText(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, secret.KeyFileName),
		[]byte("AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA"), 0o600); err != nil {
		t.Fatal(err)
	}
	cipher, err := secret.Load(home)
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	plain, err := cipher.Decrypt("enc:v1:AQIDBAUGBwgJCgsM3UWB8VUMQo4WkJ5Mm59ZCH8/nlIzsYyc/T3iGaIePKSEC9mrtA")
	if err != nil {
		t.Fatalf("旧暗号文の復号に失敗しました: %v", err)
	}
	if plain != "sk-legacy-fixed-value" {
		t.Errorf("Decrypt = %q, want sk-legacy-fixed-value", plain)
	}
}

func TestLoadMissingKey(t *testing.T) {
	if _, err := secret.Load(t.TempDir()); err == nil {
		t.Fatal("鍵が無いのに Load が成功しました")
	}
}
