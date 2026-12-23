package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/i18n"
	"freeman/internal/web/chat"
)

func TestServiceLocaleSetAndGet(t *testing.T) {
	f := newFixture(t, 0)
	if got := f.service.Locale(); got != i18n.LocaleJA {
		t.Fatalf("初期 Locale = %s, want ja", got)
	}
	if err := f.service.SetLocale(t.Context(), "en"); err != nil {
		t.Fatalf("SetLocale(en) が失敗しました: %v", err)
	}
	if got := f.service.Locale(); got != i18n.LocaleEN {
		t.Fatalf("Locale = %s, want en", got)
	}
	value, ok, err := f.repos.Config.Get(t.Context(), config.KeyLocale)
	if err != nil {
		t.Fatalf("DB の読み込みに失敗しました: %v", err)
	}
	if !ok || value != "en" {
		t.Fatalf("DB の %s = %q (ok=%v), want en", config.KeyLocale, value, ok)
	}

	// 不正値は検証エラーにし、DB の値とメモリ上のロケールを変えない。
	err = f.service.SetLocale(t.Context(), "fr")
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Fatalf("不正値のエラー = %v, want validation", err)
	}
	if appErr.Key != "options.config.language.invalid" {
		t.Errorf("Key = %q, want options.config.language.invalid", appErr.Key)
	}
	if got := f.service.Locale(); got != i18n.LocaleEN {
		t.Fatalf("不正値後の Locale = %s, want en", got)
	}
}

func TestSetLocaleDuringRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	if _, err := f.service.Start(t.Context(), sess.ID(), "実行中テスト"); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// 実行中ターンがあってもロケール切り替えはブロックしない。
	if err := f.service.SetLocale(ctx, "en"); err != nil {
		t.Fatalf("実行中の SetLocale が失敗しました: %v", err)
	}
	if got := f.service.Locale(); got != i18n.LocaleEN {
		t.Fatalf("実行中の Locale = %s, want en", got)
	}
}

func TestServiceLocaleConcurrentAccess(t *testing.T) {
	f := newFixture(t, 0)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if worker%2 == 0 {
					_ = f.service.Locale()
					continue
				}
				locale := "ja"
				if i%2 == 0 {
					locale = "en"
				}
				if err := f.service.SetLocale(t.Context(), locale); err != nil {
					t.Errorf("SetLocale(%s) が失敗しました: %v", locale, err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

// TestEnglishUntitledTitleAndModelErrors は英語設定で未設定タイトルとモデル未設定エラーが
// 日本語のままにならないことを確認する。
func TestEnglishUntitledTitleAndModelErrors(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	if err := f.service.SetLocale(t.Context(), "en"); err != nil {
		t.Fatalf("SetLocale(en) が失敗しました: %v", err)
	}

	untitled := f.createSession("model-a")
	rows, err := f.service.ListSessions(t.Context())
	if err != nil {
		t.Fatalf("ListSessions が失敗しました: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.ID == untitled.ID() {
			found = true
			if row.Title != "(Untitled)" {
				t.Errorf("一覧の未設定タイトル = %q, want (Untitled)", row.Title)
			}
		}
	}
	if !found {
		t.Fatal("作成したセッションが一覧にありません")
	}
	row := f.service.SessionRowOf(t.Context(), untitled, nil)
	if row.Title != "(Untitled)" {
		t.Errorf("ヘッダーの未設定タイトル = %q, want (Untitled)", row.Title)
	}
	menu, err := f.service.SessionMenuSessions(t.Context(), "")
	if err != nil {
		t.Fatalf("SessionMenuSessions が失敗しました: %v", err)
	}
	if len(menu) != 1 || menu[0].Title != "(Untitled)" {
		t.Errorf("セッションメニュー = %+v, want タイトル (Untitled)", menu)
	}

	_, err = f.service.CreateSession(t.Context(), chat.CreateSessionInput{
		CWD: f.cwd, Provider: "fake", Model: "",
	})
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Fatalf("モデル未設定のエラー = %v, want validation", err)
	}
	if appErr.Key != "session.error.model_not_configured" {
		t.Errorf("Key = %q, want session.error.model_not_configured", appErr.Key)
	}
	if got := i18n.T(i18n.LocaleEN, appErr.Key, appErr.Args); got == appErr.Key || strings.Contains(got, "モデル") {
		t.Errorf("英語のエラーメッセージ = %q", got)
	}
}
