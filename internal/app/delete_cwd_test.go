package app_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestDeleteCWDDeletesGroup は POST /sessions/delete-cwd が指定 cwd のまとまりだけを
// trash へ移すことと、トップ画面に一括削除フォームがあることを固定する。
func TestDeleteCWDDeletesGroup(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	targetCWD := t.TempDir()
	otherCWD := t.TempDir()
	first := createSession(t, b, targetCWD)
	second := createSession(t, b, targetCWD)
	other := createSession(t, b, otherCWD)

	// cwd が無いフォームは 422 で拒否する。
	missing := b.postForm("/sessions/delete-cwd", url.Values{})
	_ = missing.Body.Close()
	if missing.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("cwd なしの一括削除のステータス = %d, want 422", missing.StatusCode)
	}

	resp := b.postForm("/sessions/delete-cwd", url.Values{"cwd": {targetCWD}})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("一括削除のステータス = %d, want 303", resp.StatusCode)
	}
	for _, id := range []string{first, second} {
		if status, _ := b.get("/sessions/" + id); status != http.StatusNotFound {
			t.Errorf("削除後のセッション %s の画面 = %d, want 404", id, status)
		}
	}
	if status, _ := b.get("/sessions/" + other); status != http.StatusOK {
		t.Errorf("別 cwd のセッション画面 = %d, want 200", status)
	}

	svelte := readTopSvelteSources(t)
	for _, want := range []string{
		`action="{basePath}/sessions/delete-cwd"`,
		`name="cwd" value={group.has_path ? group.path : ""}`,
		`data-confirm={groupDeleteConfirm(group)}`,
		`title={t("top.delete_all_title", { path: groupPathLabel(group) })}`,
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
}

// TestDeleteCWDRejectsRunningGroup は実行中のセッションを含むまとまりの一括削除が
// 409 で拒否され、同じまとまりの他のセッションも残ることを固定する。
func TestDeleteCWDRejectsRunningGroup(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, "実行中")
	defer release.Do(func() { close(gate) })
	useFakeProvider(cfg, providerServer.URL)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	cwd := t.TempDir()
	running := createSession(t, b, cwd)
	idle := createSession(t, b, cwd)

	resp, body := b.postJSON("/sessions/"+running+"/turns", map[string]string{"text": "実行中にする"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}

	remove := b.postForm("/sessions/delete-cwd", url.Values{"cwd": {cwd}})
	_ = remove.Body.Close()
	if remove.StatusCode != http.StatusConflict {
		t.Fatalf("実行中を含む一括削除のステータス = %d, want 409", remove.StatusCode)
	}
	for _, id := range []string{running, idle} {
		if status, body := b.get("/sessions/" + id); status != http.StatusOK {
			t.Errorf("拒否後のセッション %s の画面 = %d, want 200: %s", id, status, body)
		}
	}
}
