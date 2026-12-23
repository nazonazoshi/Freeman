package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"freeman/internal/apperr"
)

// DefaultTokenTTL はターン予約トークンの有効期限（R-WEB-11）。
const DefaultTokenTTL = 15 * time.Minute

// DefaultPurgeInterval は期限切れトークンの定期削除の間隔。
const DefaultPurgeInterval = time.Minute

// tokenBytes はトークンの乱数バイト数。
const tokenBytes = 32

// msgTokenInvalid は予約トークンの検証失敗時の文言（R-WEB-11）。
const msgTokenInvalid = "予約トークンが無効か期限切れです。ページを再読み込みしてください。"

// ErrTokenInvalid は予約トークンの消費失敗（403）。
var ErrTokenInvalid = apperr.New(apperr.KindForbidden, msgTokenInvalid, nil)

// Tokens はターン予約トークンとターン ID の対応を保持する。
//
// トークンは 1 回だけ消費でき、消費済み・期限切れは 403 にする（R-WEB-11）。
type Tokens struct {
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	entries map[string]tokenEntry
}

// tokenEntry は 1 トークン分の対応。
type tokenEntry struct {
	turnID    string
	expiresAt time.Time
}

// NewTokens は ttl のトークンストアを返す。ttl が 0 以下なら DefaultTokenTTL。
func NewTokens(ttl time.Duration) *Tokens {
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	return &Tokens{ttl: ttl, now: time.Now, entries: map[string]tokenEntry{}}
}

// Issue はターン ID に紐づくトークンを発行する。
func (t *Tokens) Issue(turnID string) (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("予約トークンの生成に失敗しました: %w", err)
	}
	token := hex.EncodeToString(buf)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries[token] = tokenEntry{turnID: turnID, expiresAt: t.now().Add(t.ttl)}
	return token, nil
}

// Consume はトークンを消費し、紐づくターン ID を返す。
//
// 期限切れ・未発行・消費済みはどれも ErrTokenInvalid（403）になる。
func (t *Tokens) Consume(token string) (string, error) {
	t.mu.Lock()
	entry, ok := t.entries[token]
	delete(t.entries, token)
	t.mu.Unlock()
	if !ok || token == "" {
		return "", ErrTokenInvalid
	}
	if !t.now().Before(entry.expiresAt) {
		return "", ErrTokenInvalid
	}
	return entry.turnID, nil
}

// Len は未消費のトークン数を返す（テスト・診断用）。
func (t *Tokens) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// Purge は期限切れのトークンを破棄し、破棄した数を返す。
func (t *Tokens) Purge() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	removed := 0
	for token, entry := range t.entries {
		if !now.Before(entry.expiresAt) {
			delete(t.entries, token)
			removed++
		}
	}
	return removed
}

// StartPurge は期限切れトークンの定期削除を開始する。
//
// 開始時に一度 Purge し、以後 interval ごとに繰り返す（interval が 0 以下なら
// DefaultPurgeInterval）。ctx にはアプリ寿命 context を渡す。ctx が終わると goroutine は
// 終了し、戻り値の done が閉じる（解放の確認用）。
//
// 期限切れのトークンは Consume まで残るため、これが無いと発行数分だけメモリに残る。
func (t *Tokens) StartPurge(ctx context.Context, interval time.Duration) (done <-chan struct{}) {
	if interval <= 0 {
		interval = DefaultPurgeInterval
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		t.Purge()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t.Purge()
			}
		}
	}()
	return closed
}
