package session

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"freeman/internal/repository"
)

// 物理削除の調整値。
const (
	// purgeBatch は 1 回のクエリで取り出すセッション数。
	purgeBatch = 100
	// purgeMaxRounds は 1 回の Purge で繰り返すバッチ数の上限。無限ループを防ぐ。
	purgeMaxRounds = 1000
	// orphanGrace は trash の孤児ディレクトリを消すまでの猶予。進行中の Trash と競合しない。
	orphanGrace = time.Hour
)

// PurgeResult は trash の物理削除の結果。
type PurgeResult struct {
	// Sessions は DB から物理削除したセッション数。
	Sessions int
	// Orphans は DB に行の無い trash ディレクトリを消した数。
	Orphans int
	// Warnings は個別の失敗。処理は続行している。
	Warnings []string
}

// AllTrashBefore は手動の全件片付けで PurgeTrash に渡す基準日時を返す。
//
// deleted_at は未来にならないため、現在時刻よりわずかに先を渡して削除済みを
// すべて対象にする。意図を明示するため、呼び出し側はこのヘルパーを使う。
func AllTrashBefore(now time.Time) time.Time {
	return now.Add(time.Second)
}

// PurgeTrash は trash/ のセッションを DB とディスクの両方から物理削除する。
//
// before より前に deleted_at が立ったルートだけを対象にする。手動で全件を消すときは
// AllTrashBefore を渡す。before がゼロ値なら何もしない（期限計算の誤りで全件を
// 消してしまわないようにする安全側の既定）。orphan（DB に行の無い trash の
// ディレクトリ）は基準日時によらず毎回回収する。
//
// 手順は「DB の DELETE（子孫は CASCADE）→ trash/<id> の削除」の順にする。逆にすると
// 行だけが残り、実体の無いセッションが一覧に現れる。DB を先に消せば、途中で失敗しても
// 残るのはゴミのディレクトリだけで、次の Purge が孤児として回収する。
//
// 実行中のターンや開いたままのセッションがあると、削除したディレクトリへ transcript を
// 書き戻して復活しうる。呼び出し側がそれらを止めてから呼ぶこと。
func (m *Manager) PurgeTrash(ctx context.Context, before time.Time) (PurgeResult, error) {
	// 復元と直列化する（M3）。復元中の対象セッションを物理削除しないため。
	// 本メソッドは内部で Restore・Create・StartTurn を呼ばないため、
	// restoreMu を保持したまま呼んでもデッドロックしない。
	m.restoreMu.Lock()
	defer m.restoreMu.Unlock()

	result := PurgeResult{}
	// ゼロ値は対象なし（安全側の既定）。期限計算の誤りで全件を消さないよう、
	// セッションの物理削除は行わず孤児回収だけを実行する。
	if before.IsZero() {
		orphans, warnings := m.removeOrphanTrashDirs(ctx)
		result.Orphans = orphans
		result.Warnings = append(result.Warnings, warnings...)
		return result, nil
	}

	for range purgeMaxRounds {
		targets, err := m.repos.Sessions.ListPurgeable(ctx, before, purgeBatch)
		if err != nil {
			return result, err
		}
		if len(targets) == 0 {
			break
		}
		for _, target := range targets {
			// CASCADE で行が消える子孫も、ディレクトリは別に消す必要がある。
			// 削除の前に列挙し、DB の行が消えてからまとめて片付ける。
			tree, err := m.repos.Sessions.Tree(ctx, target.ID)
			if err != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("%s の子孫を取得できませんでした: %v", target.ID, err))
				continue
			}
			if err := m.repos.Sessions.Delete(ctx, target.ID); err != nil {
				// 別経路で既に消えているなら、ディレクトリだけ回収すればよい。
				if !errors.Is(err, repository.ErrNotFound) {
					result.Warnings = append(result.Warnings,
						fmt.Sprintf("%s の DB 行を削除できませんでした: %v", target.ID, err))
					continue
				}
			}
			result.Sessions++
			for _, id := range tree {
				if err := m.removeTrashDir(id); err != nil {
					result.Warnings = append(result.Warnings,
						fmt.Sprintf("%s のディレクトリを削除できませんでした: %v", id, err))
				}
			}
		}
		if len(targets) < purgeBatch {
			break
		}
	}

	orphans, warnings := m.removeOrphanTrashDirs(ctx)
	result.Orphans = orphans
	result.Warnings = append(result.Warnings, warnings...)
	return result, nil
}

// removeTrashDir は trash/<id> を丸ごと削除する。無ければ成功として扱う。
func (m *Manager) removeTrashDir(id string) error {
	if id == "" || id != filepath.Base(id) || id == "." || id == ".." {
		return fmt.Errorf("不正なセッション ID です: %q", id)
	}
	path := filepath.Join(m.trash, id)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	// trash/ 配下はアプリが作るが、外部で置かれたリンクを辿らないよう念のため確認する。
	if !info.IsDir() {
		return fmt.Errorf("ディレクトリではありません: %s", path)
	}
	return os.RemoveAll(path)
}

// removeOrphanTrashDirs は DB に行の無い trash のディレクトリを削除する。
//
// 過去の Purge が途中で落ちた場合に残る。猶予より新しいディレクトリは、進行中の
// Trash が作りかけの可能性があるため触らない。
func (m *Manager) removeOrphanTrashDirs(ctx context.Context) (int, []string) {
	entries, err := os.ReadDir(m.trash)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, []string{fmt.Sprintf("trash を読めませんでした: %v", err)}
	}
	removed := 0
	var warnings []string
	cutoff := time.Now().Add(-orphanGrace)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s を確認できませんでした: %v", entry.Name(), err))
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		record, err := m.repos.Sessions.Get(ctx, entry.Name())
		if err == nil {
			// 行が残っている＝purge 対象。ListPurgeable 側で処理済み。
			if record.DeletedAt == nil {
				// 削除の移動だけ成功して deleted_at が立たなかった残骸。
				// 行は生きているため一覧から開けない状態になる。自動では直さない。
				warnings = append(warnings,
					fmt.Sprintf("%s は trash にありますが削除済みではありません", entry.Name()))
			}
			continue
		}
		if !errors.Is(err, repository.ErrNotFound) {
			warnings = append(warnings, fmt.Sprintf("%s の行を確認できませんでした: %v", entry.Name(), err))
			continue
		}
		if err := m.removeTrashDir(entry.Name()); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s を削除できませんでした: %v", entry.Name(), err))
			continue
		}
		removed++
	}
	return removed, warnings
}
