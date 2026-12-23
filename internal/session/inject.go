package session

import (
	"errors"
	"strings"

	"freeman/internal/transcript"
)

// InjectPrefix は差し込みメッセージの接頭辞。ターン境界に数えず、UI ではこれを落とす。
const InjectPrefix = transcript.InjectPrefix

// ErrEmptyInjection は空のメッセージを差し込もうとしたことを表す。
var ErrEmptyInjection = errors.New("空のメッセージは差し込めません")

// ErrInjectionClosed はターン完了後のセッションへ差し込もうとしたことを表す。
var ErrInjectionClosed = errors.New("差し込み受付は終了しました")

// ErrDuplicateInjection は同一のクライアント差込IDがすでに受け付けられたことを表す。
var ErrDuplicateInjection = errors.New("差込IDはすでに使われています")

// InjectedItem は未反映の差し込み1件。取り込み完了をクライアントへ返すためのIDを併せ持つ。
type InjectedItem struct {
	// ID はクライアントが付けた差込ID。内部からの差し込みでは空。
	ID string
	// Content は差し込む本文（添付を含む場合は parts）。
	Content transcript.Content
}

// Inject は実行中ターンへ利用者メッセージを差し込む内部API。
func (s *Session) Inject(content transcript.Content) error {
	return s.InjectWithIDForTurn(s.CurrentInjectionTurn(), "", content)
}

// InjectWithID は一意なIDを記録して内部差込を追加する。
func (s *Session) InjectWithID(id string, content transcript.Content) error {
	return s.InjectWithIDForTurn(s.CurrentInjectionTurn(), id, content)
}

// CurrentInjectionTurn は現在の受付ターンIDを返す。
func (s *Session) CurrentInjectionTurn() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.injectionTurnID
}

// InjectWithIDForTurn は指定ターンに差込を追加し、クライアントIDの重複を拒否する。
func (s *Session) InjectWithIDForTurn(turnID, id string, content transcript.Content) error {
	if content.Empty() {
		return ErrEmptyInjection
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if turnID == "" || s.injectionClosed || s.injectionTurnID != turnID {
		return ErrInjectionClosed
	}
	if id != "" {
		if s.injectionIDs == nil {
			s.injectionIDs = make(map[string]struct{})
		}
		if _, exists := s.injectionIDs[id]; exists {
			return ErrDuplicateInjection
		}
		s.injectionIDs[id] = struct{}{}
	}
	s.injected = append(s.injected, InjectedItem{ID: id, Content: content})
	return nil
}

// TakeInjectedItems は未反映の差し込みをID付きで取り出す。取り出した内容は再び返らない。
// 取り込み完了の通知に使うため、エージェント側は本文ではなくこちらを使う。
func (s *Session) TakeInjectedItems() []InjectedItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.injected) == 0 {
		return nil
	}
	items := s.injected
	s.injected = nil
	return items
}

// HasInjected は未反映の差し込みメッセージがあるかを返す。
func (s *Session) HasInjected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.injected) > 0
}

// CloseInjection は現在のターンへの差込を原子的に閉じ、未反映の差込が無ければ true を返す。
func (s *Session) CloseInjection() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.injectionClosed = true
	return len(s.injected) == 0
}

// CloseInjectionAndDiscard はターンを閉じ、未消費の利用者差込とID記録を破棄する。
func (s *Session) CloseInjectionAndDiscard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.injectionClosed = true
	s.injected = nil
	s.injectionIDs = nil
	s.injectionTurnID = ""
}

// OpenInjection は同じターンの次のモデル呼び出しに向けて差込受付を再開する。
func (s *Session) OpenInjection() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.injectionClosed = false
}

// OpenInjectionFor はターンIDを照合して受付を開く。新しいターンなら旧キューとID記録を破棄する。
func (s *Session) OpenInjectionFor(turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.injectionTurnID != turnID {
		s.injected = nil
		s.injectionIDs = nil
		s.injectionTurnID = turnID
	}
	s.injectionClosed = false
}

// InjectedMessage は差し込み内容を transcript の user メッセージへ変換する。
//
// 文字列 content は [user] 接頭辞を付け、ターン境界に数えないようにする（R-STS-3）。
// part 配列は先頭に [user] の text part を足す。
func InjectedMessage(content transcript.Content) transcript.Message {
	if !content.IsParts() {
		return transcript.Message{
			Role:    transcript.RoleUser,
			Content: transcript.TextContent(InjectPrefix + " " + content.Text()),
		}
	}
	parts := content.Parts()
	prefixed := make([]transcript.Part, 0, len(parts)+1)
	prefixed = append(prefixed, transcript.Part{Type: "text", Text: InjectPrefix})
	prefixed = append(prefixed, parts...)
	return transcript.Message{Role: transcript.RoleUser, Content: transcript.PartsContent(prefixed...)}
}

// HarnessNote は未反映のハーネスノート1件（第2期の完了通知）。
type HarnessNote struct {
	// RunID は通知元の run ID。確定（MarkNotified）に使う。
	RunID string
	// Text は "[harness] " 接頭辞を含まない本文。
	Text string
}

// ErrEmptyHarnessNote は空のハーネスノートを差し込もうとしたことを表す。
var ErrEmptyHarnessNote = errors.New("空のハーネスノートは差し込めません")

// InjectHarnessNote は実行中ターンへハーネスノートを差し込む（メモリ上のみ）。
func (s *Session) InjectHarnessNote(runID, text string) error {
	if strings.TrimSpace(text) == "" {
		return ErrEmptyHarnessNote
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.injectionClosed {
		return ErrInjectionClosed
	}
	s.harnessNotes = append(s.harnessNotes, HarnessNote{RunID: runID, Text: text})
	return nil
}

// TakeHarnessNotes は未反映ノートを取り出す。同一 run ID の重複は除く。
func (s *Session) TakeHarnessNotes() []HarnessNote {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.harnessNotes) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(s.harnessNotes))
	out := make([]HarnessNote, 0, len(s.harnessNotes))
	for _, note := range s.harnessNotes {
		if note.RunID != "" {
			if seen[note.RunID] {
				continue
			}
			seen[note.RunID] = true
		}
		out = append(out, note)
	}
	s.harnessNotes = nil
	return out
}

// HasHarnessNotes は未反映ノートがあるかを返す。
func (s *Session) HasHarnessNotes() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.harnessNotes) > 0
}
