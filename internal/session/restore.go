package session

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"freeman/internal/repository"
)

// ゴミ箱復元のエラー。
var (
	// ErrNotTrashed は削除済みでないセッションの復元を試みたことを表す。
	ErrNotTrashed = errors.New("セッションは削除済みではありません")
	// ErrEphemeralRestore は一時セッションの復元を試みたことを表す。
	// 一時セッションはゴミ箱一覧に出ず復元対象にしない（計画書 §5.1）。
	ErrEphemeralRestore = errors.New("一時セッションは復元できません")
)

// RestorePreview は復元せずに押し出し件数だけを返すプレビュー（計画書 §5.2）。
type RestorePreview struct {
	// EvictCount は復元で上限内へ収めるためにゴミ箱へ移す必要がある最古セッションの件数。
	EvictCount int
	// TargetCWD は復元対象ルートの cwd。
	TargetCWD string
}

// Restore はゴミ箱のルートセッションと子孫を復元する（計画書 §5.2 の鏡像）。
//
// 本体は RestoreByID。
func (m *Manager) Restore(ctx context.Context, id string) error {
	return m.RestoreByID(ctx, id, nil)
}

// RestoreByID は restoreMu 保持中に、件数の再検証→不足分の選定→押し出し→
// RestoreTree を行う（計画書 §5.2 手順2、決定事項13）。選定から押し出しの間に
// 作成やターン開始が割り込んでも上限を超えたまま確定しないよう、選定は
// ロック内で再計算する。実行中判定は SetRunningChecker で注入された
// コールバック（Service 層の判定）を優先し、未注入時は DB の running ターン。
//
// evictIDs はロック外（プレビュー時）で選定された候補だが、そのまま押し出さず、
// ロック内で再検証してから押し出す（実行中になったもの・対象外cwd・削除済みは除く）。
// 再検証後にまだ上限を超える場合は不足分をロック内で選定して押し出す。
// 重複 ID は 1 回だけ処理する。
// 押し出されたセッションは復元が失敗しても戻さない（TrashByID のロールバックに委ね、
// ゴミ箱から再度復元できる。計画書 §5.2、決定事項4）。
func (m *Manager) RestoreByID(ctx context.Context, id string, evictIDs []string) error {
	id = strings.TrimSpace(id)
	m.restoreMu.Lock()
	defer m.restoreMu.Unlock()

	record, err := m.restoreRoot(ctx, id)
	if err != nil {
		return err
	}

	seen := map[string]struct{}{id: {}}
	for _, evictID := range evictIDs {
		evictID = strings.TrimSpace(evictID)
		if evictID == "" {
			continue
		}
		if _, dup := seen[evictID]; dup {
			continue
		}
		seen[evictID] = struct{}{}
		if err := m.evictIfEligible(ctx, evictID, record.CWD); err != nil {
			return err
		}
	}

	// 件数の再検証と不足分の選定・押し出し（ロック内）。
	limit := m.retentionLimit()
	if limit > 0 {
		count, err := m.repos.Sessions.CountLiveRootsByCWD(ctx, record.CWD)
		if err != nil {
			return err
		}
		need := count - limit + 1
		if need > 0 {
			candidates, err := m.selectEvictCandidatesLocked(ctx, record.CWD, need, id)
			if err != nil {
				return err
			}
			for _, candidate := range candidates {
				if _, dup := seen[candidate]; dup {
					continue
				}
				seen[candidate] = struct{}{}
				if err := m.evictIfEligible(ctx, candidate, record.CWD); err != nil {
					return err
				}
			}
		}
	}

	return m.restoreTreeOnly(ctx, id)
}

// evictIfEligible は指定セッションが押し出し対象なら TrashByID する。
// 対象外（存在しない・子・一時・削除済み・別cwd・実行中）は何もしない。
// 呼出し側は restoreMu を保持していること。
func (m *Manager) evictIfEligible(ctx context.Context, evictID, cwd string) error {
	candidate, err := m.repos.Sessions.Get(ctx, evictID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		return err
	}
	if candidate.ParentID != nil || candidate.Ephemeral || candidate.DeletedAt != nil || candidate.CWD != cwd {
		return nil
	}
	running, err := m.isRunning(ctx, evictID)
	if err != nil {
		return err
	}
	if running {
		return nil
	}
	return m.TrashByID(ctx, evictID)
}

// selectEvictCandidatesLocked は保持中ルートを古い順にページを進めながら走査し、
// 実行中のものを除いて need 件まで押し出し候補を選ぶ（M5）。
// excludeID は選定から除外する（呼出し側で自分を守る用。空なら除かない）。
// 呼出し側は restoreMu を保持していること。
func (m *Manager) selectEvictCandidatesLocked(ctx context.Context, cwd string, need int, excludeID string) ([]string, error) {
	if need <= 0 {
		return nil, nil
	}
	const pageSize = 50
	selected := make([]string, 0, need)
	offset := 0
	for len(selected) < need {
		rows, err := m.repos.Sessions.ListLiveRootsByCWDOldestPage(ctx, cwd, pageSize, offset)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if len(selected) >= need {
				break
			}
			if row.ID == excludeID {
				continue
			}
			running, err := m.isRunning(ctx, row.ID)
			if err != nil {
				return nil, err
			}
			if running {
				continue
			}
			selected = append(selected, row.ID)
		}
		offset += len(rows)
		if len(rows) < pageSize {
			break
		}
	}
	return selected, nil
}

// restoreTreeOnly は押し出し済みの前提で、ディレクトリ移動と DB 復元だけを行う。
//
// 手順は TrashByID の鏡像:「全ディレクトリを trash/ から sessions/ へ移動 →
// 1 文で全行の deleted_at を消しルートの updated_at を now（RestoreTree）→
// 失敗したら移動済みを逆順で trash/ へ戻す」。
// 呼出し側（RestoreByID）は restoreMu を保持していること。
func (m *Manager) restoreTreeOnly(ctx context.Context, id string) error {
	targets, err := m.restoreTreeTargets(ctx, id)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(m.root, dirPerm); err != nil {
		return fmt.Errorf("セッションディレクトリの作成に失敗しました: %s: %w", m.root, err)
	}
	moved := make([]string, 0, len(targets))
	for _, target := range targets {
		source := filepath.Join(m.trash, target)
		dest := m.SessionDir(target)
		_, statErr := os.Stat(source)
		switch {
		case statErr == nil:
			// 移動先に既にある場合は上書きせずエラーにする（計画書 §5.2 手順3）。
			if _, err := os.Stat(dest); err == nil {
				restoreErr := m.moveTrashDirsBack(moved)
				return errors.Join(
					fmt.Errorf("%w: %s", fs.ErrExist, dest),
					restoreErr)
			} else if !errors.Is(err, fs.ErrNotExist) {
				restoreErr := m.moveTrashDirsBack(moved)
				return errors.Join(
					fmt.Errorf("セッションディレクトリの確認に失敗しました: %s: %w", dest, err),
					restoreErr)
			}
			if err := os.Rename(source, dest); err != nil {
				restoreErr := m.moveTrashDirsBack(moved)
				return errors.Join(
					fmt.Errorf("セッションディレクトリの移動に失敗しました: %s: %w", source, err),
					restoreErr)
			}
			moved = append(moved, target)
		case errors.Is(statErr, fs.ErrNotExist):
			// ディレクトリの無いセッションは DB の行だけを戻す（削除時と同じ扱い）。
		default:
			restoreErr := m.moveTrashDirsBack(moved)
			return errors.Join(
				fmt.Errorf("セッションディレクトリの確認に失敗しました: %s: %w", source, statErr),
				restoreErr)
		}
	}

	if err := m.repos.Sessions.RestoreTree(ctx, targets, id, time.Now()); err != nil {
		return errors.Join(err, m.moveTrashDirsBack(moved))
	}
	for _, target := range targets {
		m.notifyChanged(ctx, target, ChangedRestored)
	}
	return nil
}

// restoreRoot は復元対象ルートを検証して行を返す。
//
// 分類: 存在しない／子（parent_id 有り）／一時セッション → ErrNotFound または
// ErrEphemeralRestore、削除済みでない → ErrNotTrashed。ErrTrashed は使わない。
// 一時セッションは削除状態によらず ErrEphemeralRestore を返す
// （ErrNotTrashed と区別して Service 層が弾けるようにするため）。
func (m *Manager) restoreRoot(ctx context.Context, id string) (*repository.Session, error) {
	record, err := m.repos.Sessions.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, err
	}
	if record.ParentID != nil {
		// 復元単位はルートだけ。子単体では復元できない（計画書 §5.1）。
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if record.Ephemeral {
		return nil, fmt.Errorf("%w: %s", ErrEphemeralRestore, id)
	}
	if record.DeletedAt == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotTrashed, id)
	}
	return record, nil
}

// restoreTreeTargets は id とその子孫（削除済みを含む全行）を返す。
//
// Children は deleted_at IS NULL の子しか返さないため、ゴミ箱内ツリーの収集には
// 削除済みを含む repository.Tree を使う。移動順は影響しないため並べ直さない。
// Tree は id 自体も含む。存在しない id は空を返すため、事前に restoreRoot で検証する。
func (m *Manager) restoreTreeTargets(ctx context.Context, id string) ([]string, error) {
	targets, err := m.repos.Sessions.Tree(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return targets, nil
}

// moveTrashDirsBack は移動したディレクトリを逆順で trash/ へ戻す（失敗時ロールバック）。
func (m *Manager) moveTrashDirsBack(moved []string) error {
	var errs []error
	for _, id := range slices.Backward(moved) {
		if err := os.MkdirAll(m.trash, dirPerm); err != nil {
			errs = append(errs, fmt.Errorf("trash ディレクトリの作成に失敗しました: %s: %w", m.trash, err))
			continue
		}
		if err := os.Rename(m.SessionDir(id), filepath.Join(m.trash, id)); err != nil {
			errs = append(errs, fmt.Errorf("セッションディレクトリの復元に失敗しました: %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// SelectEvictCandidates は指定 cwd の保持中ルートから押し出し候補を選ぶ公開ヘルパー。
// 読み取り専用のプレビュー用に Service 層から使う（選定自体はロック内で行う形）。
func (m *Manager) SelectEvictCandidates(ctx context.Context, cwd string, need int) ([]string, error) {
	if need <= 0 {
		return nil, nil
	}
	return m.selectEvictCandidatesLocked(ctx, cwd, need, "")
}

// sweepRetentionForCWDLocked は指定 cwd の超過分を古い順にゴミ箱へ送る（第2期）。
// 上限 0（無効）なら何もしない。excludeID は選定から除外する。
// 実行中をスキップした結果の超過残存は許容し、次回再判定される。
// 呼出し側は restoreMu を保持していること。送った件数を返す。
func (m *Manager) sweepRetentionForCWDLocked(ctx context.Context, cwd, excludeID string) (int, error) {
	limit := m.retentionLimit()
	if limit <= 0 {
		return 0, nil
	}
	count, err := m.repos.Sessions.CountLiveRootsByCWD(ctx, cwd)
	if err != nil {
		return 0, err
	}
	need := count - limit
	if need <= 0 {
		return 0, nil
	}
	candidates, err := m.selectEvictCandidatesLocked(ctx, cwd, need, excludeID)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, candidate := range candidates {
		// 選定直後に実行中になった等で対象外なら evictIfEligible が何もしない。
		before, err := m.repos.Sessions.Get(ctx, candidate)
		if err != nil {
			return sent, err
		}
		if before.DeletedAt != nil {
			continue
		}
		if err := m.evictIfEligible(ctx, candidate, cwd); err != nil {
			return sent, err
		}
		after, err := m.repos.Sessions.Get(ctx, candidate)
		if err != nil {
			return sent, err
		}
		if after.DeletedAt != nil {
			sent++
		}
	}
	return sent, nil
}

// SweepSessionRetention は全 cwd を列挙し、cwd ごとに超過分をゴミ箱へ送る（第2期）。
// 1 つの cwd の失敗で他を止めず、エラーは errors.Join で集約する。送った総数を返す。
func (m *Manager) SweepSessionRetention(ctx context.Context) (int, error) {
	m.restoreMu.Lock()
	defer m.restoreMu.Unlock()
	if m.retentionLimit() <= 0 {
		return 0, nil
	}
	cwds, err := m.repos.Sessions.ListLiveCWDs(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, cwd := range cwds {
		sent, err := m.sweepRetentionForCWDLocked(ctx, cwd, "")
		total += sent
		if err != nil {
			errs = append(errs, fmt.Errorf("cwd %s の保持掃除に失敗しました: %w", cwd, err))
		}
	}
	return total, errors.Join(errs...)
}

// RestorePreview は復元せず、検証と押し出し件数の計算だけを行う（計画書 §5.2）。
//
// 読み取り専用（画面の確認表示用）のため restoreMu は取らない。検証エラーは Restore と同じ分類。
// 保持上限は retentionLimitResolver（Service 経由の getter）を優先し、
// 未設定時は cfg.SessionRetention を読む（M2）。
func (m *Manager) RestorePreview(ctx context.Context, id string) (RestorePreview, error) {
	id = strings.TrimSpace(id)
	record, err := m.restoreRoot(ctx, id)
	if err != nil {
		return RestorePreview{}, err
	}

	preview := RestorePreview{TargetCWD: record.CWD}
	limit := m.retentionLimit()
	if limit <= 0 {
		return preview, nil
	}
	count, err := m.repos.Sessions.CountLiveRootsByCWD(ctx, record.CWD)
	if err != nil {
		return RestorePreview{}, err
	}
	if count >= limit {
		preview.EvictCount = count - limit + 1
	}
	return preview, nil
}
