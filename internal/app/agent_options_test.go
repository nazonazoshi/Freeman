package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOptionsAgentGetAndSave(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Agent.MaxDurationMin = 10
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/agent")
	if status != http.StatusOK {
		t.Fatalf("GET /options/agent のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		`id="options-agent-root"`,
		`assets/options-agent.js`,
		`"max_duration_m":10`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("GET /options/agent に %q がありません", want)
		}
	}

	// 保存（正の値）
	resp, body := b.postJSON("/options/agent", map[string]int{"max_duration_m": 45})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /options/agent のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"max_duration_m":45`) {
		t.Errorf("保存応答 = %s", body)
	}
	if reloaded := reloadConfig(t, cfg); reloaded.Agent.MaxDurationMin != 45 {
		t.Errorf("再読み込み後の agent.max_duration_m = %d, want 45", reloaded.Agent.MaxDurationMin)
	}

	// 保存（0 = 無制限）
	resp, body = b.postJSON("/options/agent", map[string]int{"max_duration_m": 0})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /options/agent(0) のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if reloaded := reloadConfig(t, cfg); reloaded.Agent.MaxDurationMin != 0 {
		t.Errorf("再読み込み後の agent.max_duration_m = %d, want 0", reloaded.Agent.MaxDurationMin)
	}

	// 負値・上限超過は 422
	resp, body = b.postJSON("/options/agent", map[string]int{"max_duration_m": -1})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("負値 POST /options/agent のステータス = %d, want 422: %s", resp.StatusCode, body)
	}
	resp, body = b.postJSON("/options/agent", map[string]int{"max_duration_m": 10081})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("上限超過 POST /options/agent のステータス = %d, want 422: %s", resp.StatusCode, body)
	}
	// 必須項目欠落は 422
	resp, body = b.postJSON("/options/agent", map[string]any{})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("欠落 POST /options/agent のステータス = %d, want 422: %s", resp.StatusCode, body)
	}
}

func TestOptionsSubagentMaxDurationGetAndSave(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Subagent.MaxDurationMin = 30
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	status, jsonBody := b.getJSON("/options/subagent")
	if status != http.StatusOK {
		t.Fatalf("GET /options/subagent のステータス = %d, want 200", status)
	}
	var dto struct {
		MaxDurationMin int `json:"max_duration_m"`
	}
	if err := json.Unmarshal([]byte(jsonBody), &dto); err != nil {
		t.Fatalf("GET /options/subagent JSON 解析に失敗しました: %v", err)
	}
	if dto.MaxDurationMin != 30 {
		t.Errorf("GET /options/subagent max_duration_m = %d, want 30", dto.MaxDurationMin)
	}

	resp, body := b.postJSON("/options/subagent/max-duration", map[string]int{"max_duration_m": 60})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /options/subagent/max-duration のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"max_duration_m":60`) {
		t.Errorf("保存応答 = %s", body)
	}
	if reloaded := reloadConfig(t, cfg); reloaded.Subagent.MaxDurationMin != 60 {
		t.Errorf("再読み込み後の subagent.max_duration_m = %d, want 60", reloaded.Subagent.MaxDurationMin)
	}

	// 0（無制限）
	resp, body = b.postJSON("/options/subagent/max-duration", map[string]int{"max_duration_m": 0})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /options/subagent/max-duration(0) のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if reloaded := reloadConfig(t, cfg); reloaded.Subagent.MaxDurationMin != 0 {
		t.Errorf("再読み込み後の subagent.max_duration_m = %d, want 0", reloaded.Subagent.MaxDurationMin)
	}

	// 負値・上限超過は 422
	resp, body = b.postJSON("/options/subagent/max-duration", map[string]int{"max_duration_m": -5})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("負値 POST /options/subagent/max-duration のステータス = %d, want 422: %s", resp.StatusCode, body)
	}
	resp, body = b.postJSON("/options/subagent/max-duration", map[string]int{"max_duration_m": 10081})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("上限超過 POST /options/subagent/max-duration のステータス = %d, want 422: %s", resp.StatusCode, body)
	}
}
