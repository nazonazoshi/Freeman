package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"freeman/internal/repository"
)

const (
	// runIDPrefix は subagent_runs.id の接頭辞（仕様書 §6）。
	runIDPrefix = "sub_"
	// runIDRandomBytes は run ID 末尾の uuid8（8 hex 文字）のバイト数。
	runIDRandomBytes = 4
	// taskStoreMaxRunes は subagent_runs.task に保存する先頭の文字数（仕様書 §6）。
	// 全文は子セッションの transcript にある。
	taskStoreMaxRunes = 2000
)

// store は subagent_runs の読み書きを担う。
//
// 状態変換（Outcome.Status → subagent_runs.status）はここ 1 箇所だけに置く。
type store struct {
	runs *repository.SubagentRuns
	// onFinish は finish 成功直後に1回だけ呼ぶフック。Manager が横断ハブ発行を配線する。
	// parentID は Outcome.ParentSessionID 由来。nil なら発行しない。
	onFinish func(parentID, runID string)
	// onCreate は create 成功直後に1回だけ呼ぶフック。行作成（実行開始）を即時に通知する。
	// nil なら発行しない。
	onCreate func(parentID, runID string)
}

// newStore は repository の薄いラッパを作る。
func newStore(runs *repository.SubagentRuns) *store {
	return &store{runs: runs}
}

// newRunID は sub_<uuid8> 形式の run ID を採番する。
func newRunID() (string, error) {
	buf := make([]byte, runIDRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("乱数の生成に失敗しました: %w", err)
	}
	return runIDPrefix + hex.EncodeToString(buf), nil
}

// create は run を 1 行作る。task は先頭 2,000 ルーンまで保存する。
// 成功直後に作成フックを呼ぶ（行が出来た時点で右ペインへ即時反映させるため）。
func (s *store) create(ctx context.Context, run repository.Run) error {
	run.Task = truncateRunes(run.Task, taskStoreMaxRunes)
	if err := s.runs.Create(ctx, run); err != nil {
		return err
	}
	if s.onCreate != nil && strings.TrimSpace(run.ParentSessionID) != "" {
		s.onCreate(run.ParentSessionID, run.ID)
	}
	return nil
}

// finish は run の結果を書く。
//
// 第1期 foreground は notified_at を ended_at と同じ値にする（R-SUB-17a）。
// 第2期 async は notified_at を NULL のまま残し、親の次のターンで drain して確定する
// （第2期計画書 §5.3）。SuppressNotify（起動失敗の後片付け）では async でも埋める。
func (s *store) finish(ctx context.Context, runID string, outcome Outcome) error {
	status, ok := runStatus(outcome.Status)
	if !ok {
		// skipped は子も runs 行も作らないので、更新する行が無い。
		return nil
	}
	ended := time.Now()
	notifiedAt := &ended
	if outcome.Async && !outcome.SuppressNotify {
		notifiedAt = nil
	}
	finish := repository.RunFinish{
		Status:           status,
		Calls:            outcome.Calls,
		PromptTokens:     outcome.Usage.PromptTokens,
		CompletionTokens: outcome.Usage.CompletionTokens,
		CachedTokens:     outcome.Usage.CachedTokens,
		CostUSD:          outcome.Usage.CostUSD,
		EndedAt:          ended,
		NotifiedAt:       notifiedAt,
	}
	if turnID := strings.TrimSpace(outcome.ChildTurnID); turnID != "" {
		finish.ChildTurnID = &turnID
	}
	if reason := strings.TrimSpace(outcome.Error); reason != "" {
		finish.Error = &reason
	}
	// 既に終端確定済みなら、実行側の確定を尊重して何もしない（冪等）。
	if err := s.runs.Finish(ctx, runID, finish); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		return err
	}
	// 成功直後に横断ハブへ changed を発行する（SuppressNotify の launch 失敗確定も含む）。
	if s.onFinish != nil && strings.TrimSpace(outcome.ParentSessionID) != "" {
		s.onFinish(outcome.ParentSessionID, runID)
	}
	return nil
}

// runStatus は Outcome.Status を subagent_runs.status へ落とす（仕様書 §6）。
//
// 上限停止の 2 値は stopped にまとめる。skipped は行を作らないので ok=false。
func runStatus(status string) (repository.RunStatus, bool) {
	switch status {
	case StatusCompleted:
		return repository.RunCompleted, true
	case StatusFailed:
		return repository.RunFailed, true
	case StatusInterrupted:
		return repository.RunInterrupted, true
	case StatusStoppedMaxDuration, StatusStoppedMaxCost:
		return repository.RunStopped, true
	default:
		return "", false
	}
}
