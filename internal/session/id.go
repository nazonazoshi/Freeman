package session

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"uuid"
)

const (
	// sessionIDPrefix はセッション ID の接頭辞（サブエージェント run ID の sub_ と同じ流儀）。
	sessionIDPrefix = "ses_"
	// sessionIDTimeLayout はセッション ID の日時部分。
	sessionIDTimeLayout = "20060102-150405"
	// sessionIDRandomBytes は ID 末尾の uuid8（8 hex 文字）のバイト数。
	sessionIDRandomBytes = 4
	// turnIDRandomBytes はターン ID のバイト数。
	turnIDRandomBytes = 16
)

// newSessionID は ses_YYYYMMDD-HHMMSS-<uuid8> 形式のセッション ID を採番する。
func newSessionID(now time.Time) (string, error) {
	suffix, err := randomHex(sessionIDRandomBytes)
	if err != nil {
		return "", err
	}
	return sessionIDPrefix + now.Format(sessionIDTimeLayout) + "-" + suffix, nil
}

// newTurnID はターン ID を採番する。
func newTurnID() (string, error) {
	return randomHex(turnIDRandomBytes)
}

// newAttachmentID は推測困難な UUID（v4）の添付 ID を採番する。
func newAttachmentID() string {
	return uuid.New().String()
}

// randomHex は暗号論的乱数の hex 文字列を返す。
func randomHex(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("乱数の生成に失敗しました: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
