// SSE イベント → 状態の純粋関数リデューサ（JSON+Svelte5化計画 S1-2）。
//
// 現行 chat.js の状態遷移を DOM なしで再現する。描画は Svelte 側がこの状態から行う。
// DTO（§4）の形を正とし、ライブ中の本文は raw text、確定済み本文はサニタイズ済み HTML で持つ。

export interface AttachmentDTO {
  id: string;
  kind: string;
  filename: string;
  width?: number;
  height?: number;
}

export interface ToolRunState {
  tool_call_id: string;
  name: string;
  summary: string;
  kind: string;
  state: string; // running / completed / failed
  exit_code: number;
  duration_ms: number | null;
  duration_label: string;
  started_at?: string;
  ended_at?: string;
  started_label: string;
  ended_label: string;
  failed: boolean;
  truncated: boolean;
  output: string; // エスケープ済みの生テキスト（Markdown 変換はしない）
  preview: string;
  attachments: AttachmentDTO[];
}

export interface ToolGroupState {
  id: string; // 先頭 run の tool_call_id
  runs: ToolRunState[];
  label: string;
  state: string; // running / completed / failed / partial_failed
  failed: boolean;
  failed_count: number;
  duration_label: string;
  started_label: string;
  ended_label: string;
}

export function formatClockTime(value: string | undefined): string {
  if (!value) return "";
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return "";
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

export interface TextBlock {
  type: "text";
  key: string;
  text: string; // ライブ中（raw）
  html: string; // 確定済み（サニタイズ済み）
  markdown: string; // コピー用生本文（assistant の Markdown 原文）。表示には使わない
  streaming: boolean;
}

export interface ToolBlock {
  type: "tools";
  key: string;
  group: ToolGroupState;
}

export type Block = TextBlock | ToolBlock;

export interface MessageState {
  key: string;
  seq: number | null;
  turn_id: string;
  role: string; // user / assistant
  // 表示種別。handoff_summary は前セッションからの引き継ぎ要約カード。
  kind?: string;
  blocks: Block[];
  attachments: AttachmentDTO[];
}

export interface FollowupState {
  id: string;
  text: string;
  attachment_ids: string[];
  attachments: AttachmentDTO[];
}

// 保留中の差し込み。受け付け直後は本編へ入れず、取り込み完了（inject_applied）で
// 本編の正しい位置へ確定させるため、会話列とは別に持つ。
export interface PendingInjectState {
  id: string;
  text: string;
  attachments: AttachmentDTO[];
}

export interface FooterState {
  model: string;
  provider: string;
  context_label: string;
  context_percent_label: string;
  cached_label: string;
  cost_label: string;
  turn_count: number;
}

export interface ChatState {
  session_id: string;
  title: string;
  messages: MessageState[];
  followups: FollowupState[];
  footer: FooterState;
  active_turn_id: string;
  active_turn_seq: number;
  phase: string;
  // モデルとの送受信の向き。sending=送信中（最初の本文受信前）、receiving=受信中（本文の差分受信後）。
  flow: "sending" | "receiving" | "";
  live_key: string | null; // 実行中ターンの assistant メッセージの key
  live_counter: number;
  // モデルへ未取り込みの差し込み。会話列（messages）には入れず保留中として分けて持つ。
  pending_injects: PendingInjectState[];
  // ターン終了時に未取り込みのまま破棄された差し込み。消えたことが分かるよう残して表示する。
  discarded_injects: PendingInjectState[];
  error: string | null;
}

export interface ConversationDTO {
  session_id: string;
  messages: Array<{
    seq: number; turn_id: string; role: string; kind?: string; html: string; markdown?: string; empty: boolean;
    tool_groups?: Array<{
      id: string; label: string; state: string; failed: boolean; failed_count?: number; duration_label: string; started_label?: string; ended_label?: string;
      runs: Array<Partial<ToolRunState>>;
    }> | null;
    attachments?: AttachmentDTO[] | null;
  }>;
  footer: {
    provider: string; model: string; context_label: string; context_percent_label: string;
    cached_label: string; cost_label: string; turn_count: number;
  };
  active_turn_id: string;
  active_turn_seq: number;
  turn_error?: string;
  followups?: FollowupState[];
}

export interface SseEvent {
  name: string;
  payload: Record<string, unknown>;
}

const TOOL_KIND_ORDER = ["検索", "読取", "実行", "編集", "書込"];
const TOOL_KIND_KEY: Record<string, string> = {
  検索: "tools.kind.search",
  読取: "tools.kind.read",
  実行: "tools.kind.run",
  編集: "tools.kind.edit",
  書込: "tools.kind.write",
};

export function formatDuration(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.floor(ms / 60000)}m${Math.floor((ms % 60000) / 1000)}s`;
}



function recomputeGroup(group: ToolGroupState): ToolGroupState {
  const counts = new Map<string, number>();
  let failedCount = 0;
  let running = false;
  let total = 0;
  let complete = group.runs.length > 0;
  for (const run of group.runs) {
    if (run.kind) counts.set(run.kind, (counts.get(run.kind) || 0) + 1);
    if (run.state === "running") running = true;
    if (run.failed) failedCount++;
    if (run.duration_ms == null) complete = false;
    else total += run.duration_ms;
  }
  const label = TOOL_KIND_ORDER.filter((k) => counts.has(k))
    .map((k) => `${t(TOOL_KIND_KEY[k] ?? k)}${counts.get(k)}`).join(t("views.group_separator"));
  const startedLabel = group.runs.find((r) => r.started_label)?.started_label || "";
  const endedLabel = [...group.runs].reverse().find((r) => r.ended_label)?.ended_label || "";
  // 一部だけの失敗を全体の失敗と区別する（全件失敗のときだけ failed）。
  const state = failedCount > 0 && failedCount === group.runs.length
    ? "failed"
    : failedCount > 0
      ? "partial_failed"
      : running ? "running" : "completed";
  return {
    ...group,
    label,
    failed: failedCount > 0,
    failed_count: failedCount,
    state,
    duration_label: complete && total > 0 ? formatDuration(total) : "",
    started_label: startedLabel,
    ended_label: endedLabel,
  };
}

function emptyRun(p: Record<string, unknown>): ToolRunState {
  const startedAt = typeof p.started_at === "string" ? p.started_at : undefined;
  const endedAt = typeof p.ended_at === "string" ? p.ended_at : undefined;
  return {
    tool_call_id: String(p.tool_call_id || ""),
    name: String(p.name || ""),
    summary: String(p.message || p.summary || ""),
    kind: String(p.kind || ""),
    state: "running",
    exit_code: typeof p.exit_code === "number" ? p.exit_code : 0,
    duration_ms: typeof p.duration_ms === "number" ? p.duration_ms : null,
    duration_label: typeof p.duration_ms === "number" ? formatDuration(p.duration_ms) : "",
    started_at: startedAt,
    ended_at: endedAt,
    started_label: formatClockTime(startedAt),
    ended_label: formatClockTime(endedAt),
    failed: p.state === "failed",
    truncated: Boolean(p.truncated),
    output: String(p.output || ""),
    preview: String(p.preview || ""),
    attachments: (Array.isArray(p.attachments) ? p.attachments : []) as AttachmentDTO[],
  };
}

function withMessage(state: ChatState, key: string, fn: (m: MessageState) => MessageState): ChatState {
  const idx = state.messages.findIndex((m) => m.key === key);
  if (idx < 0) return state;
  const messages = state.messages.slice();
  messages[idx] = fn(messages[idx]);
  return { ...state, messages };
}

// hasVisibleText は本文ブロックが実際に表示される内容を持つかを返す。
//
// ライブでは text に本文が入るが、DTO 復元では html だけに入り text は空のため、
// text だけで空判定すると本文ごと消してしまう。
function hasVisibleText(b: TextBlock): boolean {
  return b.text.trim() !== "" || b.html.trim() !== "";
}

// appendToNearestGroup は run を同じライブメッセージ内の直近ツールグループへ足す。
//
// サーバは本文を持たない応答のツールだけを直前グループへまとめる（groupConversationTools）。
// 本文を持つ応答は新しい反復の区切りなので、本文がツールより後ろにある間は結合しない
// （結合すると次の反復のツールが前のグループに紛れ、本文の位置も崩れる）。
// 前のメッセージ（前の反復・ターン）へは結合せず、グループが無ければ null。
function appendToNearestGroup(state: ChatState, liveKey: string, run: ToolRunState): ChatState | null {
  const idx = state.messages.findIndex((m) => m.key === liveKey);
  if (idx < 0) return null;
  const msg = state.messages[idx];
  for (let bi = msg.blocks.length - 1; bi >= 0; bi--) {
    const b = msg.blocks[bi];
    // 空の本文セグメントは区切りにしない（サーバも本文なしの応答は直前グループへまとめる）。
    if (b.type === "text") {
      if (!hasVisibleText(b)) continue;
      return null;
    }
    if (b.type !== "tools") continue;
    const group = recomputeGroup({ ...b.group, runs: [...b.group.runs, run] });
    const blocks = msg.blocks.slice();
    blocks[bi] = { ...b, group };
    const messages = state.messages.slice();
    messages[idx] = { ...msg, blocks };
    return { ...state, messages };
  }
  return null;
}

function ensureLive(state: ChatState, turnID: string): ChatState {
  if (state.live_key && state.messages.some((m) => m.key === state.live_key)) {
    return state.active_turn_id === turnID ? state : { ...state, active_turn_id: turnID };
  }
  const counter = state.live_counter + 1;
  const key = `live:${turnID || "local"}:${counter}`;
  const msg: MessageState = { key, seq: null, turn_id: turnID, role: "assistant", blocks: [], attachments: [] };
  return { ...state, messages: [...state.messages, msg], live_key: key, live_counter: counter, active_turn_id: turnID || state.active_turn_id };
}

function findOpenText(msg: MessageState): TextBlock | null {
  for (let i = msg.blocks.length - 1; i >= 0; i--) {
    const b = msg.blocks[i];
    if (b.type === "text" && b.streaming) return b;
  }
  return null;
}

function closeSegmentIn(msg: MessageState): MessageState {
  const open = findOpenText(msg);
  if (!open) return msg;
  const text = open.text.replace(/\n+$/, "");
  const blocks = msg.blocks.filter((b) => b.key !== open.key);
  if (text !== "") {
    blocks.splice(msg.blocks.findIndex((b) => b.key === open.key), 0, { ...open, text, streaming: false });
  }
  return { ...msg, blocks };
}

function openTextBlock(key: string): TextBlock {
  return { type: "text", key, text: "", html: "", markdown: "", streaming: true };
}

function applySnapshotText(state: ChatState, text: string): ChatState {
  if (!state.live_key) return state;
  return withMessage(state, state.live_key, (msg) => {
    const open = findOpenText(msg);
    if (open) {
      return { ...msg, blocks: msg.blocks.map((b) => (b.key === open.key && b.type === "text" ? { ...b, text } : b)) };
    }
    if (text === "") return msg;
    const block = { ...openTextBlock(`${msg.key}:t${msg.blocks.length}`), text };
    return { ...msg, blocks: [...msg.blocks, block] };
  });
}

function appendDelta(state: ChatState, delta: string): ChatState {
  if (!state.live_key) return state;
  return withMessage(state, state.live_key, (msg) => {
    const open = findOpenText(msg);
    if (open) {
      return { ...msg, blocks: msg.blocks.map((b) => (b.key === open.key && b.type === "text" ? { ...b, text: b.text + delta } : b)) };
    }
    const block = { ...openTextBlock(`${msg.key}:t${msg.blocks.length}`), text: delta };
    return { ...msg, blocks: [...msg.blocks, block] };
  });
}

function findRun(state: ChatState, payload: Record<string, unknown>): { msgKey: string; blockKey: string; run: ToolRunState } | null {
  const id = String(payload.tool_call_id || "");
  // ID 一致を優先（完了済みも含む。snapshot 再送時の重複防止）。
  if (id) {
    for (const m of state.messages) {
      for (const b of m.blocks) {
        if (b.type !== "tools") continue;
        const run = b.group.runs.find((r) => r.tool_call_id === id);
        if (run) return { msgKey: m.key, blockKey: b.key, run };
      }
    }
  }
  // ID が無い行は名前で対応付ける（chat.js と同順）。片方だけ ID がある場合も名前で寄せる。
  if (payload.name) {
    for (const m of state.messages) {
      for (const b of m.blocks) {
        if (b.type !== "tools") continue;
        const run = b.group.runs.find(
          (r) => (r.tool_call_id === "" || id === "") && r.state === "running" && r.name === payload.name,
        );
        if (run) return { msgKey: m.key, blockKey: b.key, run };
      }
    }
  }
  return null;
}

function applyToolPayload(state: ChatState, payload: Record<string, unknown>, opts?: { fromSnapshot?: boolean }): ChatState {
  const isStart = payload.state === "started";
  const existing = findRun(state, payload);
  if (existing) {
    // 既存行を更新（開始→完了の名前差し替え、snapshot 再送の重複防止）。
    const status = payload.state === "failed" ? "failed" : isStart ? "running" : "completed";
    return withMessage(state, existing.msgKey, (msg) => ({
      ...msg,
      blocks: msg.blocks.map((b) => {
        if (b.type !== "tools" || b.key !== existing.blockKey) return b;
        const runs = b.group.runs.map((r) => {
          if (r !== existing.run) return r;
          const updated: ToolRunState = { ...r, state: status };
          if (payload.name) updated.name = String(payload.name);
          if (payload.kind) updated.kind = String(payload.kind);
          if (payload.message) updated.summary = String(payload.message);
          if (typeof payload.output === "string" && payload.output) updated.output = payload.output;
          if (Array.isArray(payload.attachments) && payload.attachments.length) updated.attachments = payload.attachments as AttachmentDTO[];
          if (typeof payload.preview === "string" && payload.preview) updated.preview = payload.preview;
          if (payload.tool_call_id) updated.tool_call_id = String(payload.tool_call_id);
          if (typeof payload.exit_code === "number") updated.exit_code = payload.exit_code;
          if (typeof payload.duration_ms === "number") {
            updated.duration_ms = payload.duration_ms;
            updated.duration_label = formatDuration(payload.duration_ms);
          }
          if (typeof payload.started_at === "string") {
            updated.started_at = payload.started_at;
            updated.started_label = formatClockTime(payload.started_at);
          }
          if (typeof payload.ended_at === "string") {
            updated.ended_at = payload.ended_at;
            updated.ended_label = formatClockTime(payload.ended_at);
          }
          if (payload.state === "failed") updated.failed = true;
          return updated;
        });
        return { ...b, group: recomputeGroup({ ...b.group, runs }) };
      }),
    }));
  }
  // 新規行。現在反復の本文セグメントを閉じてから末尾へ積む。
  // ただし snapshot.tool の新規行だけは、既存の本文セグメントを閉じない:
  // snapshot は「現在反復の本文は終わっている」ことを意味しないため（applySnapshotText が
  // 後から本文を置く）。閉じてしまうと、DTO が末尾にまとめたグループが
  // [グループ][snapshot本文][新規ツール行] と割れてバラバラに見える。
  let base = state;
  if (state.live_key && !opts?.fromSnapshot) {
    base = withMessage(state, state.live_key, closeSegmentIn);
  }
  const run = emptyRun(payload);
  if (!isStart) {
    run.state = payload.state === "failed" ? "failed" : "completed";
    run.failed = payload.state === "failed";
  }
  const liveKey = base.live_key;
  if (!liveKey) return base;
  // snapshot.tool の新規行は、ライブ側に本文が無ければ直前のメッセージ末尾グループへ
  // 付け直す（見た目の順序を保つ）。DTO は確定反復を直前のグループへまとめるため、
  // ライブ側が空のまま新規ブロックを作ると「グループ+単独行」と割れて見える。
  // ただしライブ側に本文セグメントがある場合は結合しない（テキスト順序を壊さない）。
  if (opts?.fromSnapshot) {
    const liveMsg = base.messages.find((m) => m.key === liveKey);
    const liveHasText = liveMsg ? liveMsg.blocks.some((b) => b.type === "text") : false;
    if (liveMsg && !liveHasText) {
      // 直前メッセージ（ライブ以外）の末尾ツールグループを探す
      const idx = base.messages.findIndex((m) => m.key === liveKey);
      for (let mi = idx - 1; mi >= 0; mi--) {
        const prev = base.messages[mi];
        const lastToolsIdx = (() => { for (let i = prev.blocks.length - 1; i >= 0; i--) if (prev.blocks[i].type === "tools") return i; return -1; })();
        if (lastToolsIdx < 0) break;
        const hasTextAfterTools = prev.blocks.slice(lastToolsIdx + 1).some((b) => b.type === "text");
        if (hasTextAfterTools) break;
        const target = prev.blocks[lastToolsIdx];
        if (target.type !== "tools") break;
        const group = recomputeGroup({ ...target.group, runs: [...target.group.runs, run] });
        const prevBlocks = prev.blocks.slice();
        prevBlocks[lastToolsIdx] = { ...target, group };
        const messages2 = base.messages.slice();
        messages2[mi] = { ...prev, blocks: prevBlocks };
        return { ...base, messages: messages2 };
      }
    }
  }
  // 新規行は、同じライブメッセージ内にグループがあれば（本文が挟まっても）その直近グループへ
  // 結合する。DTO は同じ反復を1グループにまとめるので、ここで新規ブロックを作ると
  // 「まとめ済みグループ + 単独行」と割れて見える（サブエージェント画面で発生）。
  // 本文だけが置かれている場合は結合先が無いので、本文の後ろに新しいグループを作る。
  // 前のメッセージ（前の反復・ターン）へは結合しない。
  // 通常の tool イベントも同じ規則で結合する。appendToNearestGroup は本文（空でない）が
  // ツールより後ろにある間は結合しないので、次の反復の区切りは崩さない。
  const merged = appendToNearestGroup(base, liveKey, run);
  if (merged) return merged;
  return withMessage(base, liveKey, (msg) => {
    const last = msg.blocks[msg.blocks.length - 1];
    if (last && last.type === "tools") {
      const group = recomputeGroup({ ...last.group, runs: [...last.group.runs, run] });
      return { ...msg, blocks: [...msg.blocks.slice(0, -1), { ...last, group }] };
    }
    const group: ToolGroupState = { id: run.tool_call_id, runs: [run], label: "", state: run.state, failed: run.failed, failed_count: run.failed ? 1 : 0, duration_label: run.duration_label, started_label: run.started_label, ended_label: run.ended_label };
    const block: ToolBlock = { type: "tools", key: `tools:${run.tool_call_id || `${msg.key}:${msg.blocks.length}`}`, group: recomputeGroup(group) };
    return { ...msg, blocks: [...msg.blocks, block] };
  });
}

// mergeAdjacentToolBlocks は、本文を挟まずに連続するツールブロックを 1 つへまとめる。
//
// サーバは本文なしの連続する assistant 応答を1グループにする（groupConversationTools）。
// ライブ表示では同じ反復のツールが別ブロックとして届くことがあるため、描画前に揃える。
export function mergeAdjacentToolBlocks(blocks: readonly Block[]): Block[] {
  const out: Block[] = [];
  for (const b of blocks) {
    // 空の本文は描画されないので、区切りとしても数えない。
    if (b.type === "text" && !hasVisibleText(b)) continue;
    const prev = out[out.length - 1];
    if (b.type === "tools" && prev && prev.type === "tools") {
      out[out.length - 1] = { ...prev, group: recomputeGroup({ ...prev.group, runs: [...prev.group.runs, ...b.group.runs] }) };
      continue;
    }
    out.push(b);
  }
  return out;
}

// cache は直前呼び出し基準（status / DTO と定義をそろえる）。
// cost はターン累計のため、実行中はフッターに反映せず、完了時 DTO で確定する。

export function initFromDTO(dto: ConversationDTO, title = ""): ChatState {
  const messages: MessageState[] = [];
  for (const m of dto.messages || []) {
    const blocks: Block[] = [];
    if (!m.empty && m.html) {
      blocks.push({ type: "text", key: `m${m.seq}:t`, text: "", html: m.html, markdown: m.markdown || "", streaming: false });
    }
    for (const g of m.tool_groups || []) {
      const runs: ToolRunState[] = (g.runs || []).map((r) => ({
        tool_call_id: String(r.tool_call_id || ""), name: String(r.name || ""), summary: String(r.summary || ""),
        kind: String(r.kind || ""), state: String(r.state || "completed"), exit_code: r.exit_code || 0,
        duration_ms: r.duration_ms ?? null, duration_label: String(r.duration_label || ""),
        started_at: r.started_at, ended_at: r.ended_at,
        started_label: String(r.started_label || formatClockTime(r.started_at)),
        ended_label: String(r.ended_label || formatClockTime(r.ended_at)),
        failed: Boolean(r.failed), truncated: Boolean(r.truncated), output: String(r.output || ""), preview: String(r.preview || ""), attachments: Array.isArray(r.attachments) ? r.attachments : [],
      }));
      const block: ToolBlock = {
        type: "tools", key: `m${m.seq}:g${g.id}`,
        group: { id: g.id, runs, label: g.label, state: g.state, failed: Boolean(g.failed), failed_count: g.failed_count ?? runs.filter((r) => r.failed).length, duration_label: g.duration_label, started_label: String(g.started_label || ""), ended_label: String(g.ended_label || "") },
      };
      blocks.push(block);
    }
    // ツールを直前グループへ移した空 assistant は落とす（残すと空 <article> が gap で隙間になる）。
    if (m.role === "assistant" && blocks.length === 0 && !(m.attachments?.length)) continue;
    messages.push({ key: `m${m.seq}`, seq: m.seq, turn_id: m.turn_id, role: m.role, kind: m.kind || "", blocks, attachments: m.attachments || [] });
  }
  // 本文なしの連続応答でツールが別メッセージに分かれても、DTO と同じ見た目（1グループ）に揃える。
  const merged: MessageState[] = [];
  for (const m of messages) {
    const prev = merged[merged.length - 1];
    if (prev && m.role === "assistant" && m.blocks.every((b) => b.type === "tools") && prev.role === "assistant" && prev.seq !== null && m.seq !== null && prev.turn_id === m.turn_id) {
      const blocks = prev.blocks.slice();
      for (const b of m.blocks) {
        if (b.type !== "tools") continue;
        const last = blocks[blocks.length - 1];
        if (last && last.type === "tools") blocks[blocks.length - 1] = { ...last, group: recomputeGroup({ ...last.group, runs: [...last.group.runs, ...b.group.runs] }) };
        else blocks.push(b);
      }
      merged[merged.length - 1] = { ...prev, blocks };
      continue;
    }
    merged.push(m);
  }
  return {
    session_id: dto.session_id,
    title,
    messages: merged,
    followups: dto.followups || [],
    footer: {
      model: dto.footer.model, provider: dto.footer.provider,
      context_label: dto.footer.context_label, context_percent_label: dto.footer.context_percent_label || "",
      cached_label: dto.footer.cached_label, cost_label: dto.footer.cost_label,
      turn_count: dto.footer.turn_count,
    },
    active_turn_id: dto.active_turn_id || "",
    active_turn_seq: dto.active_turn_seq || 0,
    phase: "",
    flow: "",
    live_key: null,
    live_counter: 0,
    pending_injects: [],
    discarded_injects: [],
    error: dto.turn_error || null,
  };
}

// 完了時 JSON 再取得で状態を置換する（S1-4）。
// 破棄された差し込みの表示は再取得で消さない（次ターン開始まで残す）。
export function replaceFromDTO(state: ChatState, dto: ConversationDTO): ChatState {
  return { ...initFromDTO(dto, state.title), discarded_injects: state.discarded_injects };
}

export function appendLocalUser(state: ChatState, text: string, attachments: AttachmentDTO[] = []): ChatState {
  const blocks: Block[] = text ? [{ type: "text", key: `local:${state.messages.length}:t`, text, html: "", markdown: "", streaming: false }] : [];
  const msg: MessageState = { key: `local:${state.messages.length}`, seq: null, turn_id: "", role: "user", blocks, attachments };
  return { ...state, messages: [...state.messages, msg] };
}

// 追記キューの待機表示は吹き出しにせず下部のリストだけで出す。
// appendQueuedFollowup はリストへ積むだけで、会話列（messages）へは入れない。

// 自分の差し込みを保留中として積む。本編（messages）には入れず、
// 取り込み完了（inject_applied / snapshot の pending_injects）で確定させる。
// これで生成中の後半が差し込みより前に見えるずれを防ぐ。
export function localInject(state: ChatState, text: string, attachments: AttachmentDTO[] = [], injectID = ""): ChatState {
  // ID が無い楽観表示は取り込み完了と照合できないため積まない（サーバー通知で保留に入る）。
  if (!injectID) return state;
  const id = injectID;
  if (state.pending_injects.some((p) => p.id === id)) return state;
  if (state.messages.some((m) => m.key === `m-inject:${id}`)) return state;
  return {
    ...state,
    pending_injects: [...state.pending_injects, { id, text, attachments }],
  };
}

// 保留中の差し込み1件を本編へ確定させる。
// 取り込み時点で live は直前反復の応答を保持するので、その後ろへ挿入する
// （履歴順: 応答全体 → 差し込み → 次の応答）。空の live は次の応答用なので前に挿れる。
// live セグメントを閉じてから挿入し、新しい live を作り直す。
function applyPendingInject(state: ChatState, pending: PendingInjectState): ChatState {
  const key = pending.id ? `m-inject:${pending.id}` : undefined;
  if (key && state.messages.some((m) => m.key === key)) {
    return { ...state, pending_injects: state.pending_injects.filter((p) => p.id !== pending.id) };
  }
  let next = state.live_key ? withMessage(state, state.live_key, closeSegmentIn) : state;
  const blocks: Block[] = pending.text
    ? [{ type: "text", key: `${key || "m-inject"}:t`, text: pending.text, html: "", markdown: "", streaming: false }]
    : [];
  const msg: MessageState = {
    key: key || `m-inject:${next.messages.length}`,
    seq: null,
    turn_id: next.active_turn_id,
    role: "user",
    blocks,
    attachments: pending.attachments || [],
  };
  const liveIdx = next.live_key ? next.messages.findIndex((m) => m.key === next.live_key) : -1;
  const messages = next.messages.slice();
  const liveMsg = liveIdx >= 0 ? messages[liveIdx] : undefined;
  const liveHasContent = liveMsg && liveMsg.blocks.length > 0;
  if (liveIdx >= 0 && liveHasContent) messages.splice(liveIdx + 1, 0, msg);
  else if (liveIdx >= 0) messages.splice(liveIdx, 0, msg);
  else messages.push(msg);
  next = {
    ...next,
    messages,
    pending_injects: next.pending_injects.filter((p) => p.id !== pending.id),
    live_key: null,
  };
  return ensureLive(next, next.active_turn_id);
}

// inject_applied で指定された差し込みを順に本編へ確定させる。
function applyInjectApplied(state: ChatState, injectIDs: string[]): ChatState {
  let next = state;
  for (const inst_id of injectIDs) {
    const pending = next.pending_injects.find((p) => p.id === inst_id);
    if (!pending) continue;
    next = applyPendingInject(next, pending);
  }
  return next;
}

// snapshot の pending_injects を正として保留リストを差し替える（再接続・再基準化）。
function applySnapshotPending(state: ChatState, raw: unknown): ChatState {
  if (!Array.isArray(raw)) return state;
  const pending: PendingInjectState[] = [];
  for (const item of raw as Array<Record<string, unknown>>) {
    const id = String(item.inject_id || item.id || "");
    const text = String(item.text || "");
    const attachments = (Array.isArray(item.attachments) ? item.attachments : []) as AttachmentDTO[];
    if (!text && attachments.length === 0) continue;
    // 空ID（内部差し込み）は inject_applied で照合できないため保留に入れない。
    if (!id) continue;
    if (pending.some((p) => p.id === id)) continue;
    pending.push({ id, text, attachments });
  }
  return { ...state, pending_injects: pending };
}

export function appendQueuedFollowup(state: ChatState, f: FollowupState): ChatState {
  return { ...state, followups: [...state.followups, f] };
}

// 追記キュー 1 件を取り消す（サーバーで取消できた後、または取消失敗時の再取得で使う）。
export function removeQueuedFollowup(state: ChatState, id: string): ChatState {
  return { ...state, followups: state.followups.filter((f) => f.id !== id) };
}

export function startSending(state: ChatState, turnID: string): ChatState {
  // 新ターン開始で破棄表示を片付ける。
  // error も消す。残すと次のターンが同じ文言で失敗したとき、表示側の
  // 「前回と違うか」判定で変化なしとなり再表示されない。
  return ensureLive({ ...clearError(state), active_turn_id: turnID, discarded_injects: [] }, turnID);
}

export function clearError(state: ChatState): ChatState {
  return state.error ? { ...state, error: null } : state;
}

function finishStreaming(state: ChatState): ChatState {
  let next = state;
  if (state.live_key) next = withMessage(state, state.live_key, closeSegmentIn);
  // ターン終了時点で未取り込みの差し込みは破棄される。消えたことが分かるよう別リストへ移す。
  // 確定状態は完了時の DTO 再取得で得る。次ターンの同文を誤判定しないよう保留からは外す。
  const discarded_injects = state.pending_injects.length
    ? [...state.discarded_injects, ...state.pending_injects]
    : state.discarded_injects;
  return { ...next, live_key: null, active_turn_id: "", phase: "", flow: "", pending_injects: [], discarded_injects };
}

export function reduce(state: ChatState, event: SseEvent): ChatState {
  const p = event.payload || {};
  switch (event.name) {
    case "meta": {
      const turnID = String(p.turn_id || state.active_turn_id || "");
      let next: ChatState = { ...state };
      if (p.model) {
        next = { ...next, footer: { ...next.footer, model: String(p.model), provider: String(p.provider || next.footer.provider) } };
      }
      if (p.title) next = { ...next, title: String(p.title) };
      if (turnID) next = ensureLive(next, turnID);
      return next;
    }
    case "phase": {
      // モデルへ送信を始めたら送信中。他の段階では矢印を出さない。
      const phase = String(p.phase || "");
      return { ...state, phase, flow: phase === "model" ? "sending" : "" };
    }
    case "snapshot": {
      const turn = (p.turn || {}) as { id?: string; seq?: number };
      let next = state;
      if (turn.id && turn.id !== state.active_turn_id) next = ensureLive(next, turn.id);
      if (typeof turn.seq === "number") next = { ...next, active_turn_seq: turn.seq };
      if (p.tool) next = applyToolPayload(next, p.tool as Record<string, unknown>, { fromSnapshot: true });
      const text = String(p.text || "");
      next = applySnapshotText(next, text);
      if (p.phase) {
        const phase = String(p.phase);
        // 再接続時: モデル通信中で本文が既にあれば受信中とみなす。
        const flow = phase === "model" ? (text ? "receiving" : "sending") : "";
        next = { ...next, phase, flow };
      }
      // 再接続時もセッション累計コストを復元する。
      if (p.session_cost_label != null) {
        next = { ...next, footer: { ...next.footer, cost_label: String(p.session_cost_label) } };
      }
      // snapshot は保留中差し込みの正。無ければ（取り込み済み）保留を解消する。
      next = applySnapshotPending(next, p.pending_injects ?? []);
      return next;
    }
    case "delta": {
      const next = appendDelta(state, String(p.text || ""));
      // モデル通信中に本文の差分が届いたら受信へ切り替える。
      return next.phase === "model" ? { ...next, flow: "receiving" } : next;
    }
    case "tool":
      return applyToolPayload(state, p);
    case "status": {
      const footer = { ...state.footer };
      if (p.contextLabel != null) footer.context_label = String(p.contextLabel);
      if (p.contextPercentLabel !== undefined) footer.context_percent_label = p.contextPercentLabel ? String(p.contextPercentLabel) : "";
      // cache は直前呼び出し基準で DTO と定義をそろえるため、実行中も status で更新する。
      // costLabel はセッション累計のため、そのままフッターへ反映する（途中更新）。
      if (p.cachedLabel != null) footer.cached_label = String(p.cachedLabel);
      if (p.costLabel != null) footer.cost_label = String(p.costLabel);
      if (typeof p.turn === "number" && p.turn > 0) footer.turn_count = p.turn;
      return { ...state, footer };
    }
    case "usage": {
      // session_cost_label はセッション累計のため、そのままフッターへ反映する（途中更新）。
      // cost（ターン累計）だけの場合は過去ターンを含まないので使わない。
      if (p.session_cost_label != null) {
        return { ...state, footer: { ...state.footer, cost_label: String(p.session_cost_label) } };
      }
      return state;
    }
    case "inject": {
      const text = String(p.text || "");
      const attachments = (Array.isArray(p.attachments) ? p.attachments : []) as AttachmentDTO[];
      const injectID = String(p.inject_id || "");
      if (!text && attachments.length === 0) return state;
      // 受け付け直後は保留中として積むだけ。本編へは入れない（順序ずれ防止）。
      // 自端末の楽観表示と重なる場合は二重にしない。
      if (injectID && state.pending_injects.some((pending) => pending.id === injectID)) return state;
      if (injectID && state.messages.some((message) => message.key === `m-inject:${injectID}`)) return state;
      // IDの無い差し込みは inject_applied で照合できないため、保留にせず即本編へ入れる。
      // （サーバーは必ずIDを付ける。通常経路は下の保留になる。）
      if (!injectID) {
        const id = `local-${state.live_counter}-${state.pending_injects.length}-${state.messages.length}`;
        return applyPendingInject(state, { id, text, attachments });
      }
      return {
        ...state,
        pending_injects: [...state.pending_injects, { id: injectID, text, attachments }],
      };
    }
    case "inject_applied": {
      const ids = (Array.isArray(p.inject_ids) ? p.inject_ids : []).map((value) => String(value));
      if (ids.length === 0) return state;
      return applyInjectApplied(state, ids);
    }
    case "followup_failed": {
      const message = String(p.message || t("chat.followup_failed"));
      const error = p.requeued
        ? t("chat.followup_requeued", { message })
        : t("chat.followup_not_run", { message });
      if (p.requeued) return { ...state, error };
      const id = String(p.followup_id || "");
      return {
        ...state,
        error,
        followups: state.followups.filter((f) => f.id !== id),
      };
    }
    case "done": {
      // done.usage.session_cost_label があればフッターへ反映する（完了時 JSON 再取得でも確定する）。
      const usage = (p.usage || {}) as Record<string, unknown>;
      const next = finishStreaming(state);
      if (usage.session_cost_label != null) {
        return clearError({ ...next, footer: { ...next.footer, cost_label: String(usage.session_cost_label) } });
      }
      return clearError(next);
    }
    case "session_created":
      // 状態は変えない。Chat.svelte が新しいセッションへ切り替える。
      return state;
    case "error":
      return { ...finishStreaming(state), error: String(p.message || t("views.turn_failed")) };
    default:
      return state;
  }
}import { t } from "../i18n";

