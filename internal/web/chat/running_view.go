package chat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/repository"
	"freeman/internal/run"
)

// RunningSessionsChangedEvent は実行中の別セッション一覧の再取得を促すイベント名。
const RunningSessionsChangedEvent = "changed"

// RunningSessionRow は GET /sessions/:id/running-sessions の1行。
type RunningSessionRow struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	StartedAt time.Time `json:"started_at"`
}

// RunningSessionsView は閲覧中のセッション以外で実行中のターン一覧。
type RunningSessionsView struct {
	Sessions []RunningSessionRow `json:"sessions"`
}

// RunningSessions は両 RunManager の実行中ターンから、閲覧者の家族を除いた一覧を返す。
func (s *Service) RunningSessions(ctx context.Context, viewerID string) (RunningSessionsView, error) {
	turns := s.runs.ActiveTurns()
	if s.subagentRuns != nil {
		turns = append(turns, s.subagentRuns.ActiveTurns()...)
	}
	slices.SortFunc(turns, func(a, b run.ActiveTurn) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})

	excluded := map[string]struct{}{viewerID: {}}
	viewer, err := s.repos.Sessions.Get(ctx, viewerID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return RunningSessionsView{}, err
	}
	if err == nil && viewer.Ephemeral {
		return RunningSessionsView{}, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	if err == nil && viewer.DeletedAt == nil {
		if viewer.Kind == repository.KindSubagent && viewer.ParentID != nil {
			// 子画面では親と兄弟子を除外する（親画面へのリンクが正のため）。
			excluded[*viewer.ParentID] = struct{}{}
			siblings, err := s.repos.Sessions.Children(ctx, *viewer.ParentID)
			if err != nil {
				return RunningSessionsView{}, err
			}
			for _, sibling := range siblings {
				excluded[sibling.ID] = struct{}{}
			}
		} else {
			// ルート画面では自分の子を除外する（サブエージェントパネルが正のため）。
			children, err := s.repos.Sessions.Children(ctx, viewerID)
			if err != nil {
				return RunningSessionsView{}, err
			}
			for _, child := range children {
				excluded[child.ID] = struct{}{}
			}
		}
	}

	ids := make([]string, 0, len(turns))
	for _, turn := range turns {
		if _, ok := excluded[turn.SessionID]; !ok {
			ids = append(ids, turn.SessionID)
		}
	}
	records, err := s.repos.Sessions.ListByIDs(ctx, ids)
	if err != nil {
		return RunningSessionsView{}, err
	}
	byID := make(map[string]repository.Session, len(records))
	for _, record := range records {
		byID[record.ID] = record
	}
	rows := make([]RunningSessionRow, 0, len(records))
	for _, turn := range turns {
		record, ok := byID[turn.SessionID]
		if !ok || record.Ephemeral {
			continue
		}
		title := ""
		if record.Title != nil {
			title = *record.Title
		}
		if record.Kind == repository.KindSubagent {
			title = strings.TrimPrefix(title, "subagent: ")
		}
		title = strings.TrimSpace(title)
		if title == "" {
			title = s.untitledTitle()
		} else {
			title = truncateNameRunes(title)
		}
		rows = append(rows, RunningSessionRow{
			SessionID: record.ID,
			TurnID:    turn.TurnID,
			Title:     title,
			Kind:      record.Kind,
			Provider:  record.Provider,
			Model:     record.Model,
			StartedAt: turn.StartedAt,
		})
	}
	return RunningSessionsView{Sessions: rows}, nil
}

// RunningSubscription は2つの RunManager の横断購読を1本にまとめる。
type RunningSubscription struct {
	service       *Service
	viewerID      string
	ctx           context.Context
	cancel        context.CancelFunc
	subscriptions []*run.ActiveSubscription

	mu     sync.Mutex
	queue  []run.Event
	closed bool
	signal chan struct{}
	done   chan struct{}

	closeOnce  sync.Once
	cancelOnce sync.Once
	wg         sync.WaitGroup
}

// SubscribeRunningSessions は初回 snapshot の後に changed / heartbeat を返す購読を作る。
// 初回一覧の取得に失敗しても購読は成立させ、空の snapshot を返す。
func (s *Service) SubscribeRunningSessions(ctx context.Context, viewerID string) *RunningSubscription {
	ctx, cancel := context.WithCancel(ctx)
	sub := &RunningSubscription{
		service:       s,
		viewerID:      viewerID,
		ctx:           ctx,
		cancel:        cancel,
		signal:        make(chan struct{}, 1),
		done:          make(chan struct{}),
		subscriptions: []*run.ActiveSubscription{s.runs.SubscribeActive()},
	}
	if s.subagentRuns != nil {
		sub.subscriptions = append(sub.subscriptions, s.subagentRuns.SubscribeActive())
	}
	view, err := s.RunningSessions(ctx, viewerID)
	if err != nil {
		view = RunningSessionsView{Sessions: []RunningSessionRow{}}
	}
	sub.queue = []run.Event{{Name: run.ActiveSnapshotEvent, Payload: view}}
	for _, active := range sub.subscriptions {
		sub.wg.Go(func() { sub.forward(ctx, active) })
	}
	go func() {
		sub.wg.Wait()
		for _, active := range sub.subscriptions {
			active.Cancel()
		}
		sub.close()
	}()
	return sub
}

// forward は1つの Manager のイベントを changed / heartbeat へ変換して合流させる。
func (s *RunningSubscription) forward(ctx context.Context, active *run.ActiveSubscription) {
	first := true
	for {
		event, ok := active.Next(ctx)
		if !ok {
			return
		}
		// SubscribeActive が最初に積む snapshot は、組立済みの初回 snapshot と重複するため捨てる。
		if first && event.Name == run.ActiveSnapshotEvent {
			first = false
			continue
		}
		first = false
		if event.Name == run.ActiveHeartbeatEvent {
			s.push(event)
			continue
		}
		// 一覧はクライアントが再取得するため、ここでは changed だけを積む。
		// 再取得に失敗した場合はクライアントが前回表示を保持し、次のイベントで回復する。
		s.push(run.Event{Name: RunningSessionsChangedEvent, Payload: struct{}{}})
	}
}

// Next は次のイベントを返す。ctx の終了と Cancel のいずれでも速やかに終了する。
func (s *RunningSubscription) Next(ctx context.Context) (run.Event, bool) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return run.Event{}, false
		}
		if len(s.queue) > 0 {
			event := s.queue[0]
			s.queue[0] = run.Event{}
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return event, true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return run.Event{}, false
		case <-s.ctx.Done():
			return run.Event{}, false
		case <-s.done:
			return run.Event{}, false
		case <-s.signal:
		}
	}
}

// push は通知をキューへ積む。changed は最新一覧へ再取得すればよいため1件にまとめる。
func (s *RunningSubscription) push(event run.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if event.Name == RunningSessionsChangedEvent {
		for _, queued := range s.queue {
			if queued.Name == RunningSessionsChangedEvent {
				return
			}
		}
	}
	// 初回 snapshot を heartbeat で押し出さない。changed は直前で1件に集約済みなので、
	// 満杯は heartbeat だけが原因であり、古い heartbeat を捨てて最新状態への追従を優先する。
	if len(s.queue) >= run.ActiveSubscriptionBuffer {
		if event.Name == run.ActiveHeartbeatEvent {
			return
		}
		for i, queued := range s.queue {
			if queued.Name == run.ActiveHeartbeatEvent {
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				break
			}
		}
	}
	s.queue = append(s.queue, event)
	s.notify()
}

// Cancel は両 Manager の購読を解除し、転送 goroutine の終了を待つ。冪等。
func (s *RunningSubscription) Cancel() {
	s.cancelOnce.Do(func() {
		s.cancel()
		for _, active := range s.subscriptions {
			active.Cancel()
		}
		s.close()
	})
	s.wg.Wait()
}

func (s *RunningSubscription) close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.queue = nil
		s.mu.Unlock()
		close(s.done)
		s.notify()
	})
}

func (s *RunningSubscription) notify() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}
