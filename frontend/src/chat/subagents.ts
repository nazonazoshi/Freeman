// パネル間で再利用する SSE の純関数 logic（SSE 化計画書 §5.5 / §8.3）。
// フレームのパース・経過時間の算出・ウォッチドッグ判定・changed 追従制御を置き、
// コンポーネントは $state と副作用だけを持つ（reducer.ts の流儀に合わせる）。
/** changed イベントの payload（wire 名 `changed`）。 */
export interface ChangedPayload {
  run_id: string;
}

/** 1 フレーム分の SSE イベント。data は複数 data 行を "\n" で結合した生文字列。 */
export interface SseEvent {
  name: string;
  data: string;
}

/** ウォッチドッグ: この時間イベントを受信しなければ購読を貼り直す。 */
export const WATCHDOG_MS = 30_000;

/**
 * SSE フレームを切り出す純関数。
 * buffer は前回までの残り（途中分割されたフレーム）を含む生文字列。
 * フレーム区切りは "\n\n" で、完結したものだけ events へ入れ、残りを rest として返す。
 * コメント行（":" 始まり）は無視し、`event:` のないフレーム名は "message" とする。
 * data 行が複数ある場合は "\n" で結合する（改行を含む data の切り出し）。
 */
export function parseSseFrames(buffer: string): { events: SseEvent[]; rest: string } {
  const events: SseEvent[] = [];
  let rest = buffer;
  for (;;) {
    const index = rest.indexOf("\n\n");
    if (index < 0) break;
    const frame = rest.slice(0, index);
    rest = rest.slice(index + 2);
    let name = "message";
    const dataLines: string[] = [];
    for (const line of frame.split("\n")) {
      if (line.startsWith(":")) continue;
      if (line.startsWith("event:")) name = line.slice("event:".length).trim();
      else if (line.startsWith("data:")) dataLines.push(line.slice("data:".length).replace(/^ /, ""));
    }
    // 空フレーム（連続する区切り等）は捨てる。
    if (name === "message" && dataLines.length === 0) continue;
    events.push({ name, data: dataLines.join("\n") });
  }
  return { events, rest };
}

/** SSE イベントの data を JSON として取り出す。パース失敗時は null。 */
export function parseJsonEvent<T>(event: SseEvent): T | null {
  try {
    return JSON.parse(event.data) as T;
  } catch {
    return null;
  }
}

/**
 * 経過時間（ms）を算出する純関数。
 * running 中は now - started_at を使い、elapsed_ms（スナップショット時点の値）は使わない。
 * ended_at があれば終了済みとして ended_at - started_at に固定する。
 * started_at が不正な場合は 0、負値にはしない。
 */
export function elapsedMs(run: { started_at: string; ended_at?: string }, now: number): number {
  const started = Date.parse(run.started_at);
  if (!Number.isFinite(started)) return 0;
  if (run.ended_at) {
    const ended = Date.parse(run.ended_at);
    if (Number.isFinite(ended)) return Math.max(0, ended - started);
  }
  return Math.max(0, now - started);
}

/** 経過時間の表示書式（現行どおり）: 1 秒未満は ms、以上は小数 1 桁の s。 */
export function formatElapsed(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

/** 行の経過時間ラベル。running 中もローカル時刻 now で再計算する。 */
export function elapsedLabel(run: { started_at: string; ended_at?: string }, now: number): string {
  return formatElapsed(elapsedMs(run, now));
}

/**
 * 相対時刻のラベル（サーバの render.TimeAgo と同じ粒度）。
 * 子画面ヘッダーの「○○分前に開始」を、開いた時点の固定値から更新するために使う。
 */
export function relativeLabel(at: number, now: number): string {
  const elapsed = Math.max(0, now - at);
  if (elapsed < 60_000) return t("timeago.just_now");
  if (elapsed < 3_600_000) return t("timeago.minutes_ago", { n: Math.floor(elapsed / 60_000) });
  if (elapsed < 86_400_000) return t("timeago.hours_ago", { n: Math.floor(elapsed / 3_600_000) });
  if (elapsed < 30 * 86_400_000) return t("timeago.days_ago", { n: Math.floor(elapsed / 86_400_000) });
  // サーバの TimeAgo は "2006-01-02" 形式。ロケール依存の表記にしない。
  const d = new Date(at);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/** ウォッチドッグ判定: 最終受信から WATCHDOG_MS 以上経っていれば貼り直しが必要。 */
export function shouldReconnect(lastReceivedAt: number, now: number): boolean {
  return now - lastReceivedAt >= WATCHDOG_MS;
}

/**
 * changed 追従制御の状態。inFlight 中の後続要求は捨てず pending として
 * 「最終要求のみ」保持し、完了後に 1 回だけ追従再取得する。
 */
export interface ChangedFollowState {
  inFlight: boolean;
  pending: boolean;
}

export function initialChangedFollowState(): ChangedFollowState {
  return { inFlight: false, pending: false };
}

/** 再取得要求を受け付ける。実行中でなければ即取得可、実行中は最終要求のみ保持する。 */
export function requestChanged(state: ChangedFollowState): { state: ChangedFollowState; shouldLoad: boolean } {
  if (state.inFlight) return { state: { ...state, pending: true }, shouldLoad: false };
  return { state: { inFlight: true, pending: false }, shouldLoad: true };
}

/** 実行中の再取得が完了したときに呼ぶ。保持中の要求があれば 1 回だけ追従取得する。 */
export function finishChanged(state: ChangedFollowState): { state: ChangedFollowState; shouldLoad: boolean } {
  if (state.pending) return { state: { inFlight: true, pending: false }, shouldLoad: true };
  return { state: { inFlight: false, pending: false }, shouldLoad: false };
}import { t } from "../i18n";

