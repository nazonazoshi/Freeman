package agent_test

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/agent"
	"freeman/internal/prompt"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// createSessionFile は <home>/sessions/<id>/transcript.json を作る。
func createSessionFile(t *testing.T, home, id string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "transcript.json")
	if err := os.WriteFile(path, []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func refNotes(messages []transcript.Message) []transcript.Message {
	var notes []transcript.Message
	for _, m := range messages {
		if m.Role == transcript.RoleUser && strings.HasPrefix(m.Content.Text(), "[harness] Referenced session: ") {
			notes = append(notes, m)
		}
	}
	return notes
}

func TestRunTurnInjectsSessionRefs(t *testing.T) {
	f := newFixture(t)
	idA := "ses_20261219-100000-aaaaaaaa"
	idB := "ses_20261219-100001-bbbbbbbb"
	idMissing := "ses_20261219-100002-cccccccc"
	idEmptyDir := "ses_20261219-100003-dddddddd"
	idTrashed := "ses_20261219-100004-eeeeeeee"
	idBoundLeft := "ses_20261219-100005-11111111"
	idBoundRight := "ses_20261219-100006-22222222"

	createSessionFile(t, f.home, idA)
	createSessionFile(t, f.home, idB)
	createSessionFile(t, f.home, idBoundLeft)
	createSessionFile(t, f.home, idBoundRight)
	// transcript.json が無い空ディレクトリ。
	if err := os.MkdirAll(filepath.Join(f.home, "sessions", idEmptyDir), 0o700); err != nil {
		t.Fatal(err)
	}
	// trash/ に移動済みのセッション。
	trashedDir := filepath.Join(f.home, "trash", idTrashed)
	if err := os.MkdirAll(trashedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trashedDir, "transcript.json"), []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	f.textStep("確認しました")
	f.textStep("2ターン目")

	a, err := agent.New(agent.Options{
		Session: f.session,
		Chat:    f.chat,
		Config:  f.cfg,
		Models:  provider.NewModelsStore(f.home),
		Events:  f.events.events(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}

	input := fmt.Sprintf(
		"%s %s と %s と %s と %s と %s、さらに x_%s と %sz、そして自分 %s を確認して",
		idA, idB, idA, idMissing, idEmptyDir, idTrashed, idBoundLeft, idBoundRight, f.session.ID(),
	)
	outcome := f.runTurn(t.Context(), a, input)
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}

	notes := refNotes(readMessages(t, f.session))
	if len(notes) != 2 {
		t.Fatalf("参照ノートの件数 = %d, want 2: %+v", len(notes), notes)
	}
	wantA := fmt.Sprintf("[harness] Referenced session: %s\nUse tool_search to find \"history_inspect\", then invoke it with session_id=%q.", idA, idA)
	wantB := fmt.Sprintf("[harness] Referenced session: %s\nUse tool_search to find \"history_inspect\", then invoke it with session_id=%q.", idB, idB)
	if notes[0].Content.Text() != wantA {
		t.Errorf("notes[0] = %q, want %q", notes[0].Content.Text(), wantA)
	}
	if notes[1].Content.Text() != wantB {
		t.Errorf("notes[1] = %q, want %q", notes[1].Content.Text(), wantB)
	}
	for i, note := range notes {
		if strings.Contains(note.Content.Text(), "transcript.json") || strings.Contains(note.Content.Text(), f.home) {
			t.Errorf("notes[%d] に実パスが含まれています: %q", i, note.Content.Text())
		}
	}
	// UI 本文・ターン境界の対象外（IsNote == true）であること。
	for i, note := range notes {
		if !transcript.IsNote(note) {
			t.Errorf("notes[%d] が IsNote ではありません: %+v", i, note)
		}
	}
	// SSE status イベントには出ないこと。
	for _, status := range f.events.Statuses() {
		if strings.Contains(status, "Referenced session") {
			t.Errorf("参照ノートが SSE status に漏れています: %q", status)
		}
	}

	// 2ターン目でセッションIDを含めなければ、過去ターンや注入済みノートから再注入されないこと。
	outcome = f.runTurn(t.Context(), a, "続きをお願い")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("2ターン目 Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	notesAfter := refNotes(readMessages(t, f.session))
	if len(notesAfter) != 2 {
		t.Fatalf("2ターン目後の参照ノート件数 = %d, want 2（再注入されています）: %+v", len(notesAfter), notesAfter)
	}
}

func TestRunTurnIgnoresContextParentSessionUnlessExplicit(t *testing.T) {
	t.Run("context の parent_session は拾わない", func(t *testing.T) {
		f := newFixture(t)
		parentID := "ses_20261219-110000-aaaaaaaa"
		createSessionFile(t, f.home, parentID)
		f.textStep("ok")

		a, err := agent.New(agent.Options{
			Session: f.session,
			Chat:    f.chat,
			Config:  f.cfg,
			Models:  provider.NewModelsStore(f.home),
			Context: &prompt.ContextOptions{
				CWD:            f.cwd,
				SessionID:      f.session.ID(),
				ParentSession:  parentID,
				Provider:       f.cfg.DefaultProvider,
				Model:          "kimi-k3",
				TranscriptPath: f.session.TranscriptPath(),
			},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		outcome := f.runTurn(t.Context(), a, "親IDは本文に書かない")
		if outcome.Status != repository.TurnReplied {
			t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
		}
		if notes := refNotes(readMessages(t, f.session)); len(notes) != 0 {
			t.Fatalf("<context> の parent_session が誤検出されました: %+v", notes)
		}
	})

	t.Run("依頼文に親IDが明示されれば注入する", func(t *testing.T) {
		f := newFixture(t)
		parentID := "ses_20261219-110001-bbbbbbbb"
		createSessionFile(t, f.home, parentID)
		f.textStep("ok")

		a, err := agent.New(agent.Options{
			Session: f.session,
			Chat:    f.chat,
			Config:  f.cfg,
			Models:  provider.NewModelsStore(f.home),
			Context: &prompt.ContextOptions{
				CWD:            f.cwd,
				SessionID:      f.session.ID(),
				ParentSession:  parentID,
				Provider:       f.cfg.DefaultProvider,
				Model:          "kimi-k3",
				TranscriptPath: f.session.TranscriptPath(),
			},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		outcome := f.runTurn(t.Context(), a, "親セッション "+parentID+" を調べて")
		if outcome.Status != repository.TurnReplied {
			t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
		}
		notes := refNotes(readMessages(t, f.session))
		if len(notes) != 1 {
			t.Fatalf("参照ノート件数 = %d, want 1: %+v", len(notes), notes)
		}
		want := fmt.Sprintf("[harness] Referenced session: %s\nUse tool_search to find \"history_inspect\", then invoke it with session_id=%q.", parentID, parentID)
		if notes[0].Content.Text() != want {
			t.Errorf("notes[0] = %q, want %q", notes[0].Content.Text(), want)
		}
	})
}

func TestRunTurnSkipsSymlinkedSessionRef(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(target, []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "ses_20261219-120000-abcdef01"
	dir := filepath.Join(f.home, "sessions", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "transcript.json")); err != nil {
		t.Skipf("シンボリックリンクを作成できません: %v", err)
	}
	f.textStep("ok")

	a, err := agent.New(agent.Options{
		Session: f.session,
		Chat:    f.chat,
		Config:  f.cfg,
		Models:  provider.NewModelsStore(f.home),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome := f.runTurn(t.Context(), a, "参照 "+id)
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	if notes := refNotes(readMessages(t, f.session)); len(notes) != 0 {
		t.Fatalf("シンボリックリンクの transcript.json が注入されました: %+v", notes)
	}
}
