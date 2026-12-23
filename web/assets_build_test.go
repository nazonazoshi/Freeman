package web_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"freeman/web"
)

// manifestPath は frontend のビルドが書き出すソースハッシュのマニフェスト。
const manifestPath = "assets/build-manifest.json"

// srcRoot は frontend のソースディレクトリ（Go のテストは web/ から動く）。
const srcRoot = "../frontend/src"

// localesRoot は辞書の正本ディレクトリ（Go のテストは web/ から動く）。
const localesRoot = "../locales"

// manifest は build-manifest.json の中身。
type manifest struct {
	SourceHash string `json:"sourceHash"`
	Files      int    `json:"files"`
}

// hashEntry はハッシュ対象 1 ファイルの接頭辞付き相対パスと実パス。
type hashEntry struct {
	rel  string
	full string
}

// sourceHash は frontend/src と locales 配下の内容ハッシュを返す。
//
// frontend/scripts/write-manifest.mjs と同一の計算にする: 接頭辞付き相対パスを "/" 区切りで
// バイト順に並べ、各ファイルについて「パス + NUL + 内容」を SHA-256 へ流し込む。
func sourceHash(t *testing.T) string {
	t.Helper()
	var entries []hashEntry
	for _, root := range []struct{ dir, prefix string }{
		{srcRoot, "frontend/src/"},
		{localesRoot, "locales/"},
	} {
		err := filepath.WalkDir(root.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(root.dir, path)
			if err != nil {
				return err
			}
			entries = append(entries, hashEntry{
				rel:  root.prefix + filepath.ToSlash(rel),
				full: path,
			})
			return nil
		})
		if err != nil {
			t.Fatalf("%s を走査できませんでした: %v", root.dir, err)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	hash := sha256.New()
	for _, entry := range entries {
		data, err := os.ReadFile(entry.full)
		if err != nil {
			t.Fatalf("%s を読めませんでした: %v", entry.rel, err)
		}
		hash.Write([]byte(entry.rel))
		hash.Write([]byte{0})
		hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// TestChatJSUpToDate は、ビルド済みアセットが現在の frontend/src から作られたことを固定する。
//
// chat.js は Svelte のビルド生成物を go:embed しているため、ソースを変えて
// npm run build（とコミット）を忘れると、古い UI が配信される。
// Node.js 不要の go test だけで鮮度切れに気づけるようにする。
func TestChatJSUpToDate(t *testing.T) {
	raw, err := web.FS.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ビルドマニフェストがありません。frontend で npm run build を実行してください: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("マニフェストを読めませんでした: %v", err)
	}
	got := sourceHash(t)
	if m.SourceHash != got {
		t.Fatalf("frontend/src とビルド済みアセットが一致しません（manifest %s, source %s）。"+
			"frontend で npm run build を実行し web/assets をコミットしてください", m.SourceHash, got)
	}
}

// jsImport は ES モジュールの相対 import（静的 import / from / 動的 import）。
var jsImport = regexp.MustCompile("(?:from|import)\\s*\\(?\\s*[\"'`](\\.\\.?/[^\"'`]+\\.js)[\"'`]")

// jsImports は JS（assets からの相対パス importer）の内容から import 先を列挙する。
// 相対参照は読み込む側のディレクトリ（entry なら assets/、チャンクなら assets/chunks/）が基準。
func jsImports(importer, src string) []string {
	dir := importer[:strings.LastIndex(importer, "/")+1]
	var out []string
	for _, m := range jsImport.FindAllStringSubmatch(src, -1) {
		out = append(out, cleanSlash(dir+m[1]))
	}
	return out
}

// cleanSlash は "./a/../b" のようなパスを解決する。
func cleanSlash(p string) string {
	stack := make([]string, 0)
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "", ".":
		case "..":
			stack = stack[:len(stack)-1]
		default:
			stack = append(stack, part)
		}
	}
	return strings.Join(stack, "/")
}

// TestChatJSChunksExist は、埋め込み済みの entry が import する分割チャンクが実在し、
// どの entry からも到達できない孤児チャンクが残っていないことを固定する。
//
// build:svelte は最初に web/assets/chunks を丸ごと削除するため、途中で失敗すると
// entry だけ残って import 先が消える（ブラウザでモジュール読み込みエラーになる）。
func TestChatJSChunksExist(t *testing.T) {
	entries, err := fs.Glob(web.FS, "assets/*.js")
	if err != nil || len(entries) == 0 {
		t.Fatalf("assets の JS が見つかりません: %v", err)
	}

	reached := map[string]bool{}
	queue := append([]string(nil), entries...)
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if reached[path] {
			continue
		}
		reached[path] = true
		data, err := web.FS.ReadFile(path)
		if err != nil {
			t.Errorf("%s を読めませんでした: %v", path, err)
			continue
		}
		for _, ref := range jsImports(path, string(data)) {
			target := ref
			if _, err := web.FS.ReadFile(target); err != nil {
				t.Errorf("%s が import する %s がありません（npm run build をやり直してください）", path, target)
				continue
			}
			queue = append(queue, target)
		}
	}

	chunks, err := fs.Glob(web.FS, "assets/chunks/*.js")
	if err != nil {
		t.Fatalf("chunks を列挙できませんでした: %v", err)
	}
	for _, chunk := range chunks {
		if !reached[chunk] {
			t.Errorf("%s はどの entry からも参照されていません（古い生成物です。npm run build をやり直してください）", chunk)
		}
	}
}
