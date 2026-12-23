package app_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"freeman/internal/testutil"
)

// quoteJSONForPageTest は文字列を HTML に埋め込まれる JSON 文字列へ変換する。
//
// ページ内の初期データ JSON と同じく json.Marshal で作る（Windows の `\` も `\\` になる）。
func quoteJSONForPageTest(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatalf("JSON 化に失敗しました: %v", err)
	}
	return string(encoded)
}

// topInitialDataForTest はトップ画面の初期データ DTO（P1-2）。
type topInitialDataForTest struct {
	Groups []struct {
		ID      string `json:"id"`
		Path    string `json:"path"`
		HasPath bool   `json:"has_path"`
		Label   string `json:"label"`
		Running bool   `json:"running"`
		Rows    []struct {
			ID             string `json:"id"`
			Title          string `json:"title"`
			UpdatedAtLabel string `json:"updated_at_label"`
			Running        bool   `json:"running"`
			Children       []struct {
				ID             string `json:"id"`
				DisplayTitle   string `json:"display_title"`
				Preset         string `json:"preset"`
				UpdatedAtLabel string `json:"updated_at_label"`
				Running        bool   `json:"running"`
			} `json:"children"`
		} `json:"rows"`
	} `json:"groups"`
	DefaultCWD       string `json:"default_cwd"`
	DefaultSelection struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Options  []struct {
			Index    int    `json:"index"`
			Provider string `json:"provider"`
			ID       string `json:"id"`
			Selected bool   `json:"selected"`
		} `json:"options"`
	} `json:"default_selection"`
	Notice    string `json:"notice"`
	BasePath  string `json:"base_path"`
	CSRFToken string `json:"csrf_token"`
}

// extractTopData はトップページ shell の初期データ JSON を取り出す。
func extractTopData(t *testing.T, page string) topInitialDataForTest {
	t.Helper()
	start := strings.Index(page, `id="initial-data"`)
	if start < 0 {
		t.Fatal("初期データ JSON が埋め込まれていません")
	}
	open := strings.Index(page[start:], ">")
	contentStart := start + open + 1
	end := strings.Index(page[contentStart:], "</script>")
	if end < 0 {
		t.Fatal("初期データ JSON が閉じられていません")
	}
	var data topInitialDataForTest
	if err := json.Unmarshal([]byte(page[contentStart:contentStart+end]), &data); err != nil {
		t.Fatalf("初期データ JSON の復号に失敗しました: %v", err)
	}
	return data
}

// readTopSvelteSources は frontend/src/top と Tabs 部品のソースを連結して返す。
func readTopSvelteSources(t *testing.T) string {
	t.Helper()
	root := "../../frontend/src/top"
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".svelte") {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			b.Write(data)
			b.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Svelte ソースを読めませんでした: %v", err)
	}
	tabs, err := os.ReadFile("../../frontend/src/ui/Tabs.svelte")
	if err != nil {
		t.Fatalf("Tabs.svelte を読めませんでした: %v", err)
	}
	b.Write(tabs)
	return b.String()
}

// TestRootPageHasPanesAndDirectoryPicker はトップページ shell と Svelte 側の結線を確認する。
// P1-2: 本体は Svelte アイランド。shell は top-root・初期データ・top.js だけを持つ。
func TestRootPageHasPanesAndDirectoryPicker(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	status, page := b.get("/")
	if status != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", status)
	}
	for _, want := range []string{`id="top-root"`, `id="initial-data"`, "assets/top.js", `id="confirm-root"`} {
		if !strings.Contains(page, want) {
			t.Errorf("トップページ shell に %q がありません", want)
		}
	}
	for _, unwanted := range []string{"session-list.js", "session-tabs.js", "session-running.js", "dir-picker.js"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("トップページ shell に旧 JS %q が残っています", unwanted)
		}
	}
	svelte := readTopSvelteSources(t)
	for _, want := range []string{
		`aria-labelledby="session-list-title"`,
		`aria-labelledby="new-session-title"`,
		`id="new-session-title"`,
		`id="cwd-browse"`,
		`id="dir-picker"`,
		`t("top.browse")`,
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
}

// TestRootPageDefaultCWD はトップページの初期パスが前回作成セッションの CWD になり、
// セッションが無ければホームディレクトリになることを確認する。
func TestRootPageDefaultCWD(t *testing.T) {
	home := t.TempDir()
	testutil.SetUserHome(t, home)
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	if _, page := b.get("/"); extractTopData(t, page).DefaultCWD != home {
		t.Errorf("初回表示の default_cwd にホーム %q が入っていません", home)
	}

	cwd := t.TempDir()
	createSession(t, b, cwd)
	if _, page := b.get("/"); extractTopData(t, page).DefaultCWD != cwd {
		t.Errorf("前回作成した CWD %q が初期値に入っていません", cwd)
	}
}

// TestDirectoriesAPI はディレクトリ参照 API が 1 階層分の一覧と親を返すことを確認する。
func TestDirectoriesAPI(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	root := t.TempDir()
	for _, name := range []string{"beta", "alpha", ".hidden"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
		}
	}

	status, body := b.getJSON("/directories?path=" + root)
	if status != http.StatusOK {
		t.Fatalf("GET /directories のステータス = %d, want 200: %s", status, body)
	}
	var response struct {
		Path        string   `json:"path"`
		Parent      string   `json:"parent"`
		Directories []string `json:"directories"`
		Files       []string `json:"files"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("応答の解析に失敗しました: %v", err)
	}
	if response.Path != root {
		t.Errorf("path = %q, want %q", response.Path, root)
	}
	if response.Parent != filepath.Dir(root) {
		t.Errorf("parent = %q, want %q", response.Parent, filepath.Dir(root))
	}
	// 隠しディレクトリも一覧に出す（プロジェクトがドット付きのことがある）。
	if strings.Join(response.Directories, ",") != ".hidden,alpha,beta" {
		t.Errorf("directories = %v, want [.hidden alpha beta]", response.Directories)
	}
	// ファイルパスの参照で使うため、ファイルも名前順に返す。
	root = t.TempDir()
	for _, name := range []string{"b.txt", "a.md"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatalf("ファイルの作成に失敗しました: %v", err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
	}
	status, body = b.getJSON("/directories?path=" + root)
	if status != http.StatusOK {
		t.Fatalf("GET /directories のステータス = %d, want 200: %s", status, body)
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("応答の解析に失敗しました: %v", err)
	}
	if strings.Join(response.Files, ",") != "a.md,b.txt" {
		t.Errorf("files = %v, want [a.md b.txt]", response.Files)
	}
	if strings.Join(response.Directories, ",") != "dir" {
		t.Errorf("directories = %v, want [dir]", response.Directories)
	}

	status, _ = b.getJSON("/directories?path=" + filepath.Join(root, "missing"))
	if status != http.StatusUnprocessableEntity {
		t.Errorf("存在しないパスのステータス = %d, want 422", status)
	}
}

// TestSessionPageHasFilePathPicker は、セッション画面の「ファイルパス」ボタンとダイアログの
// 結線を固定する。ブラウザはサーバのファイルを直接選べないため、/directories を参照する
// ダイアログからパスをメッセージ欄へ挿入する。
func TestSessionPageHasFilePathPicker(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	cwd := t.TempDir()
	sessionID := createSession(t, b, cwd)

	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d, want 200", status)
	}
	// S1-3: ファイルピッカーは Svelte アイランド（Chat.svelte）で描く。
	// HTML には chat-root と初期データ JSON（cwd を含む）が埋め込まれる。
	// cwd は JSON 文字列として埋め込まれるため、Windows の `\` は `\\` になる。
	cwdJSON := quoteJSONForPageTest(t, cwd)
	for _, want := range []string{
		`id="chat-root"`,
		`id="initial-data"`,
		cwdJSON,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("セッション画面に %q がありません", want)
		}
	}
	// Svelte ソース側で結線（ボタン id と dialog・composer-text）を固定する。
	svelte := readSvelteSources(t)
	for _, want := range []string{
		`id="file-path-open"`,
		`id="file-picker"`,
		`aria-controls="file-picker"`,
		`id="file-picker-list"`,
		`id="file-picker-select"`,
		`id="composer-text"`,
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Svelte ソースに %q がありません", want)
		}
	}
	if strings.Index(svelte, `id="file-path-open"`) > strings.Index(svelte, `id="attachment-input"`) {
		t.Error("「ファイルパス」ボタンが「ファイルを添付」より右にあります")
	}
	// 旧 file-picker.js は Svelte 化で読み込まない（Chat.svelte が担う）。
	if regexp.MustCompile(`/assets/file-picker\.js\?v=[0-9a-f]{8}`).MatchString(page) {
		t.Error("file-picker.js が読み込まれています（Svelte 化済みのはず）")
	}
}
func (b *browser) getRaw(path string) (int, string) {
	b.t.Helper()
	resp, err := b.http.Get(b.base + path)
	if err != nil {
		b.t.Fatalf("GET %s が失敗しました: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, string(body)
}

// getJSON は Accept: application/json で GET し、ステータスと本文を返す。
func (b *browser) getJSON(path string) (int, string) {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.base+path, nil)
	if err != nil {
		b.t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := b.http.Do(req)
	if err != nil {
		b.t.Fatalf("GET %s が失敗しました: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, string(body)
}

// TestSessionListShowsTitleTimeAndDelete は一覧がタイトル・時間・削除ボタンだけを出すことを固定する。
//
// 一覧は狭い左ペインに置くため、モデルや cwd・本文の抜粋まで並べるとタイトルが読めなくなる。
func TestSessionListShowsTitleTimeAndDelete(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()
	sessionID := createSession(t, b, t.TempDir())

	status, page := b.get("/")
	if status != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", status)
	}
	data := extractTopData(t, page)
	found := false
	for _, g := range data.Groups {
		for _, row := range g.Rows {
			if row.ID == sessionID {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("初期データに作成したセッションがありません")
	}
	// 削除フォーム契約は Svelte ソース側で固定する（POST + data-confirm + CSRF）。
	svelte := readTopSvelteSources(t)
	for _, want := range []string{
		`action="{basePath}/sessions/{row.id}/delete"`,
		`data-confirm={t("session.delete_confirm")}`,
		`name="_csrf_token"`,
		"session-item",
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
	for _, unwanted := range []string{"Model · ", "パスを直接入力するか", "プロファイルと既定モデルは"} {
		if strings.Contains(page, unwanted) || strings.Contains(svelte, unwanted) {
			t.Errorf("トップページに %q が残っています", unwanted)
		}
	}
}

// TestIndexHeaderShowsAppIcon はトップページのヘッダーにロゴを出すことを固定する。
func TestIndexHeaderShowsAppIcon(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	_, page := b.get("/")
	if !regexp.MustCompile(`<img src="/assets/freeman-logo\.png\?v=[0-9a-f]{8}"`).MatchString(page) {
		t.Error("トップページのヘッダーにロゴがありません")
	}

	// ロゴは埋め込みアセットとして配信する。
	status, body := b.getRaw("/assets/freeman-logo.png")
	if status != http.StatusOK {
		t.Fatalf("ロゴのステータス = %d, want 200", status)
	}
	if !strings.HasPrefix(body, "\x89PNG\r\n\x1a\n") {
		t.Error("ロゴが PNG ではありません")
	}
}

// TestConfirmDialogReplacesWindowConfirm は、削除の確認をブラウザの window.confirm
// ではなく dialog で行うための結線を固定する。削除フォームは data-confirm を持ち、
// Svelte の ConfirmDialog（confirm.js）が form[data-confirm] を横断的に扱って #confirm-dialog を開く
// ため、shell は #confirm-root と confirm.js だけを持つ。
func TestConfirmDialogReplacesWindowConfirm(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	sessionID := createSession(t, b, t.TempDir())

	// トップページはセッションの削除確認を含む。
	status, index := b.get("/")
	if status != http.StatusOK {
		t.Fatalf("トップページのステータス = %d, want 200", status)
	}
	for _, want := range []string{
		`id="confirm-root"`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("トップページに %q がありません", want)
		}
	}
	if !regexp.MustCompile(`/assets/confirm\.js\?v=[0-9a-f]{8}`).MatchString(index) {
		t.Error("confirm.js が読み込まれていません")
	}
	// トップページの削除フォームは Svelte 側にある（P1-2）。
	// shell ではなく Top.svelte のソースで method/action/data-confirm/CSRF を固定する。
	svelte := readTopSvelteSources(t)
	for _, want := range []string{
		`action="{basePath}/sessions/{row.id}/delete"`,
		`data-confirm={t("session.delete_confirm")}`,
		`name="_csrf_token"`,
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
	// 削除対象のセッションが初期データに入っていること（action の差し替え先）。
	found := false
	for _, g := range extractTopData(t, index).Groups {
		for _, row := range g.Rows {
			if row.ID == sessionID {
				found = true
			}
		}
	}
	if !found {
		t.Error("トップページの初期データに削除対象セッションがありません")
	}

	// セッション画面にも同じダイアログを置く。
	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d, want 200", status)
	}
	if !strings.Contains(page, `id="confirm-root"`) {
		t.Error("セッション画面に確認ダイアログのマウント先がありません")
	}
	if !regexp.MustCompile(`<form\b[^>]*\baction="/sessions/` + sessionID + `[^"]*/delete"[^>]*>`).MatchString(page) {
		t.Error("セッション画面の削除フォームに /delete の action がありません（通常フォーム送信）")
	}
	if !regexp.MustCompile(`<form\b[^>]*\bdata-confirm="このセッションを削除して trash へ移します。よろしいですか？"`).MatchString(page) {
		t.Error("セッション画面の削除フォームに data-confirm がありません")
	}
	if strings.Contains(page, "window.confirm") {
		t.Error("window.confirm を直接呼んでいます")
	}
	// ゴミ箱の片付け画面は JSON API 化に伴い Svelte の <Dialog> で確認する（confirm.js 不要）。
	status, maint := b.get("/options/maintenance")
	if status != http.StatusOK {
		t.Fatalf("ゴミ箱の片付け画面のステータス = %d, want 200", status)
	}
	maintSrc, err := os.ReadFile("../../frontend/src/options/maintenance/MaintenanceOptions.svelte")
	if err != nil {
		t.Fatalf("MaintenanceOptions.svelte を読めませんでした: %v", err)
	}
	if !strings.Contains(string(maintSrc), `id="maintenance-confirm-dialog"`) {
		t.Error("ゴミ箱の片付け画面に確認 Dialog がありません")
	}
	if strings.Contains(string(maintSrc), "window.confirm") {
		t.Error("ゴミ箱の片付け画面で window.confirm を呼んでいます")
	}
	if regexp.MustCompile(`/assets/confirm\.js\?v=[0-9a-f]{8}`).MatchString(maint) {
		t.Error("ゴミ箱の片付け画面に confirm.js が残っています（Svelte Dialog へ移行済み）")
	}
	if regexp.MustCompile(`/assets/maintenance\.js\?`).MatchString(maint) {
		t.Error("ゴミ箱の片付け画面が旧専用スクリプトを読み込んでいます")
	}
}

// readSvelteSources は frontend/src/chat 配下の Svelte/TS を連結して返す。
func readSvelteSources(t *testing.T) string {
	t.Helper()
	root := "../../frontend/src/chat"
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".svelte") || strings.HasSuffix(path, ".ts") {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			b.Write(data)
			b.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Svelte ソースを読めませんでした: %v", err)
	}
	return b.String()
}
