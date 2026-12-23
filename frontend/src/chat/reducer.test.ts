import { describe, expect, it } from "vitest";
import {
  appendQueuedFollowup,
  initFromDTO,
  localInject,
  mergeAdjacentToolBlocks,
  reduce,
  removeQueuedFollowup,
  replaceFromDTO,
  startSending,
  type ChatState,
  type ConversationDTO,
  type ToolRunState,
} from "./reducer";

function baseDTO(over: Partial<ConversationDTO> = {}): ConversationDTO {
  return {
    session_id: "s1",
    messages: [
      { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
      { seq: 1, turn_id: "t1", role: "assistant", html: "<p>確定反復</p>", empty: false },
    ],
    footer: { provider: "p", model: "m", context_label: "1.0k", context_percent_label: "1%", cached_label: "0.5k", cost_label: "$0.01", turn_count: 1 },
    active_turn_id: "",
    active_turn_seq: 0,
    followups: [],
    ...over,
  };
}

function tool(name = "bash", id = "call-1") {
  return { state: "started", tool_call_id: id, name, message: "ls", kind: "読取" };
}
function doneTool(over: Record<string, unknown> = {}) {
  return { state: "completed", tool_call_id: "call-1", name: "bash", kind: "読取", exit_code: 0, duration_ms: 1200, ...over };
}

function runOf(id: string): ToolRunState {
  return { tool_call_id: id, name: "bash", summary: "ls", kind: "読取", state: "completed", exit_code: 0, duration_ms: 5, duration_label: "5ms", started_label: "", ended_label: "", failed: false, truncated: false, output: "", preview: "", attachments: [] };
}

function texts(s: ChatState): string[] {
  const out: string[] = [];
  for (const m of s.messages) for (const b of m.blocks) if (b.type === "text") out.push(b.text || b.html);
  return out;
}
function toolRuns(s: ChatState): ToolRunState[] {
  const out: ToolRunState[] = [];
  for (const m of s.messages) for (const b of m.blocks) if (b.type === "tools") out.push(...b.group.runs);
  return out;
}

describe("再入 dedup（§5.3）", () => {
  it("テキスト生成中に再入: snapshot本文が確定反復へ重複せず1ブロックになる", () => {
    const s0 = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    const s1 = reduce(s0, { name: "meta", payload: { turn_id: "t2", model: "m" } });
    const s2 = reduce(s1, { name: "snapshot", payload: { text: "現在の本文", turn: { id: "t2", seq: 2 } } });
    expect(texts(s2)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "現在の本文"]);
    // 同じ snapshot を再送しても増えない
    const s3 = reduce(s2, { name: "snapshot", payload: { text: "現在の本文", turn: { id: "t2", seq: 2 } } });
    expect(texts(s3)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "現在の本文"]);
  });

  it("ツール実行中に再入: snapshot.tool の実行中行が1件だけ残る", () => {
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "snapshot", payload: { text: "", turn: { id: "t2", seq: 2 }, tool: tool() } });
    expect(toolRuns(s)).toHaveLength(1);
    expect(toolRuns(s)[0].state).toBe("running");
    // 完了で同じ行が更新される（新規行を作らない）
    s = reduce(s, { name: "tool", payload: doneTool() });
    expect(toolRuns(s)).toHaveLength(1);
    expect(toolRuns(s)[0].state).toBe("completed");
  });

  it("ツール直後に再入: 完了済み snapshot.tool が新規行を作らない", () => {
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "snapshot", payload: { text: "後続本文", turn: { id: "t2", seq: 2 }, tool: doneTool() } });
    expect(toolRuns(s)).toHaveLength(1);
    expect(toolRuns(s)[0].state).toBe("completed");
    expect(texts(s)).toContain("後続本文");
  });
});

describe("差し込み・追記キュー", () => {
  it("差し込み直後は保留中。取り込み後に本編の正しい位置へ確定する", () => {
    let s = initFromDTO(baseDTO());
    // startSending相当: metaでライブ開始
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "前半" } });
    s = localInject(s, "追加指示", [], "i-new");
    // 保留中は本編に入らない。生成中の後半は前半に続く（順序がずれない）。
    expect(texts(s)).not.toContain("追加指示");
    expect(s.pending_injects.map((p) => p.text)).toEqual(["追加指示"]);
    s = reduce(s, { name: "delta", payload: { text: "後半" } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前半後半"]);
    // 取り込み完了で、生成全体の後・次の応答の前へ確定する。
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i-new"] } });
    expect(s.pending_injects).toEqual([]);
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前半後半", "追加指示"]);
    s = reduce(s, { name: "delta", payload: { text: "次" } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前半後半", "追加指示", "次"]);
  });

  it("自分の差し込みは SSE inject で二重表示しない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = localInject(s, "追加指示", [], "i1");
    s = reduce(s, { name: "inject", payload: { inject_id: "i1", text: "追加指示" } });
    // SSE は保留への追加として扱い、二重にしない。
    expect(s.pending_injects).toHaveLength(1);
    expect(texts(s)).not.toContain("追加指示");
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i1"] } });
    expect(texts(s).filter((t) => t === "追加指示")).toHaveLength(1);
    expect(s.pending_injects).toEqual([]);
  });

  it("添付付きの自分の差し込みはSSEで二重表示せず、添付を保持する", () => {
    const attachment = { id: "a1", kind: "image", filename: "image.png", width: 10, height: 20 };
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = localInject(s, "見て", [attachment], "i2");
    s = reduce(s, { name: "inject", payload: { inject_id: "i2", text: "見て", attachments: [attachment] } });
    expect(s.pending_injects).toHaveLength(1);
    expect(s.pending_injects[0].attachments).toEqual([attachment]);
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i2"] } });
    const injected = s.messages.find((message) => message.attachments.some((item) => item.id === "a1"));
    expect(injected?.attachments).toEqual([attachment]);
    expect(texts(s).filter((text) => text === "見て")).toHaveLength(1);
  });

  it("連続した自分の差し込みはSSE到着順が前後しても二重表示しない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = localInject(s, "一つ目", [], "i-first");
    s = localInject(s, "二つ目", [], "i-second");
    s = reduce(s, { name: "inject", payload: { inject_id: "i-second", text: "二つ目" } });
    s = reduce(s, { name: "inject", payload: { inject_id: "i-first", text: "一つ目" } });
    expect(s.pending_injects.map((p) => p.id)).toEqual(["i-first", "i-second"]);
    // サーバー側の順序で確定する。
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i-first", "i-second"] } });
    expect(texts(s).filter((text) => text === "一つ目")).toHaveLength(1);
    expect(texts(s).filter((text) => text === "二つ目")).toHaveLength(1);
    expect(texts(s).indexOf("一つ目")).toBeLessThan(texts(s).indexOf("二つ目"));
    expect(s.pending_injects).toEqual([]);
  });

  it("他端末の差し込みは保留され、取り込み後に本編へ入る", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "前" } });
    s = reduce(s, { name: "inject", payload: { inject_id: "i-other", text: "横から" } });
    expect(s.pending_injects.map((p) => p.text)).toEqual(["横から"]);
    expect(texts(s)).not.toContain("横から");
    s = reduce(s, { name: "delta", payload: { text: "後" } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前後"]);
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i-other"] } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前後", "横から"]);
    s = reduce(s, { name: "delta", payload: { text: "次" } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前後", "横から", "次"]);
  });

  it("snapshot の pending_injects で保留リストを復元する", () => {
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, {
      name: "snapshot",
      payload: { text: "現在", turn: { id: "t2", seq: 2 }, pending_injects: [{ inject_id: "i-snap", text: "復元" }] },
    });
    expect(s.pending_injects.map((p) => p.id)).toEqual(["i-snap"]);
    expect(texts(s)).toContain("現在");
    s = reduce(s, { name: "inject_applied", payload: { inject_ids: ["i-snap"] } });
    expect(texts(s)).toContain("復元");
    expect(s.pending_injects).toEqual([]);
  });

  it("snapshot の空ID保留は除外する", () => {
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, {
      name: "snapshot",
      payload: { text: "現在", turn: { id: "t2", seq: 2 }, pending_injects: [{ text: "内部" }, { inject_id: "i-ok", text: "有効" }] },
    });
    expect(s.pending_injects.map((p) => p.id)).toEqual(["i-ok"]);
  });

  it("ID無し inject は即本編へ入れ、ID無し localInject は積まない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "前" } });
    const before = s;
    expect(localInject(s, "積まれない")).toBe(before);
    s = reduce(s, { name: "inject", payload: { text: "即時" } });
    expect(s.pending_injects).toEqual([]);
    expect(texts(s)).toContain("即時");
    s = reduce(s, { name: "delta", payload: { text: "次" } });
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "前", "即時", "次"]);
  });

  it("ターン終了時の未取り込み差し込みは破棄表示へ残り、再取得後も存続し次ターンで消える", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "前" } });
    s = reduce(s, { name: "inject", payload: { inject_id: "i-drop", text: "捨てる" } });
    s = reduce(s, { name: "done", payload: { usage: { cost_known: true, cost: 0.1 } } });
    expect(s.pending_injects).toEqual([]);
    expect(s.discarded_injects.map((p) => p.text)).toEqual(["捨てる"]);
    expect(texts(s)).not.toContain("捨てる");
    const replaced = replaceFromDTO(s, baseDTO());
    expect(replaced.discarded_injects.map((p) => p.text)).toEqual(["捨てる"]);
    const next = startSending(replaced, "t3");
    expect(next.discarded_injects).toEqual([]);

    let e = initFromDTO(baseDTO());
    e = reduce(e, { name: "meta", payload: { turn_id: "t2" } });
    e = reduce(e, { name: "inject", payload: { inject_id: "i-drop2", text: "失敗で破棄" } });
    e = reduce(e, { name: "error", payload: { message: "失敗" } });
    expect(e.discarded_injects.map((p) => p.text)).toEqual(["失敗で破棄"]);
  });

  it("新しいターン開始で前ターンのエラーを消す（同じ文言でも再表示できる）", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t1" } });
    s = reduce(s, { name: "error", payload: { message: "同じ失敗" } });
    expect(s.error).toBe("同じ失敗");
    s = startSending(s, "t2");
    expect(s.error).toBeNull();
    s = reduce(s, { name: "error", payload: { message: "同じ失敗" } });
    expect(s.error).toBe("同じ失敗");
  });

  it("追記キュー開始失敗（破棄）で待機表示が除去される", () => {
    let s = initFromDTO(baseDTO());
    s = appendQueuedFollowup(s, { id: "f-1", text: "次", attachment_ids: [], attachments: [] });
    expect(s.followups).toHaveLength(1);
    s = reduce(s, { name: "followup_failed", payload: { followup_id: "f-1", message: "開始失敗", requeued: false } });
    expect(s.followups).toHaveLength(0);
    expect(texts(s)).not.toContain("次");
    expect(s.error).toContain("実行されませんでした");
  });

  it("追記キュー再投入時は待機表示を残す", () => {
    let s = initFromDTO(baseDTO());
    s = appendQueuedFollowup(s, { id: "f-1", text: "次", attachment_ids: [], attachments: [] });
    s = reduce(s, { name: "followup_failed", payload: { followup_id: "f-1", message: "開始失敗", requeued: true } });
    expect(s.followups).toHaveLength(1);
    expect(s.error).toContain("順番待ちへ戻しました");
  });

  it("追記は会話列へ吹き出しを作らずリストだけに残る", () => {
    let s = initFromDTO(baseDTO());
    const before = texts(s).length;
    s = appendQueuedFollowup(s, { id: "f-1", text: "次の指示", attachment_ids: [], attachments: [] });
    expect(s.followups).toHaveLength(1);
    expect(texts(s)).toHaveLength(before);
    expect(texts(s)).not.toContain("次の指示");
    s = removeQueuedFollowup(s, "f-1");
    expect(s.followups).toHaveLength(0);
  });
});

describe("ツール対応付け・グループ化", () => {
  it("メタツール経由の完了名差し替え: tool_call_id で対応付け、同時に行が増えない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", name: "bash", tool_call_id: "call-9", message: "bash" } });
    s = reduce(s, { name: "tool", payload: { state: "completed", name: "bash", tool_call_id: "call-9", kind: "読取", duration_ms: 500 } });
    expect(toolRuns(s)).toHaveLength(1);
    expect(toolRuns(s)[0].name).toBe("bash");
    expect(toolRuns(s)[0].state).toBe("completed");
  });

  it("ID無し行は名前で完了へ対応付ける", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", name: "bash", message: "ls", kind: "読取" } });
    s = reduce(s, { name: "tool", payload: { state: "failed", name: "bash", exit_code: 1, duration_ms: 10 } });
    expect(toolRuns(s)).toHaveLength(1);
    expect(toolRuns(s)[0].state).toBe("failed");
  });

  it("一部だけ失敗したグループは partial_failed になり全体失敗にしない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c1", name: "bash", message: "ls", kind: "実行" } });
    s = reduce(s, { name: "tool", payload: { state: "failed", tool_call_id: "c1", name: "bash", kind: "実行", exit_code: 1, duration_ms: 10 } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c2", name: "bash", message: "ls", kind: "実行" } });
    s = reduce(s, { name: "tool", payload: { state: "completed", tool_call_id: "c2", name: "bash", kind: "実行", exit_code: 0, duration_ms: 20 } });
    const blocks = s.messages[s.messages.length - 1].blocks.filter((b) => b.type === "tools");
    expect(blocks).toHaveLength(1);
    if (blocks[0].type === "tools") {
      expect(blocks[0].group.failed_count).toBe(1);
      expect(blocks[0].group.state).toBe("partial_failed");
    }
  });

  it("全件失敗したグループは failed になる", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c1", name: "bash", message: "ls", kind: "実行" } });
    s = reduce(s, { name: "tool", payload: { state: "failed", tool_call_id: "c1", name: "bash", kind: "実行", exit_code: 1, duration_ms: 10 } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c2", name: "bash", message: "ls", kind: "実行" } });
    s = reduce(s, { name: "tool", payload: { state: "failed", tool_call_id: "c2", name: "bash", kind: "実行", exit_code: 1, duration_ms: 20 } });
    const blocks = s.messages[s.messages.length - 1].blocks.filter((b) => b.type === "tools");
    expect(blocks).toHaveLength(1);
    if (blocks[0].type === "tools") {
      expect(blocks[0].group.failed_count).toBe(2);
      expect(blocks[0].group.state).toBe("failed");
    }
  });

  it("DTO の一部失敗グループは state を引き継ぐ", () => {
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        {
          seq: 1, turn_id: "t1", role: "assistant", html: "", empty: true,
          tool_groups: [{
            id: "c1", label: "実行2", state: "partial_failed", failed: true, failed_count: 1, duration_label: "30ms",
            runs: [
              { tool_call_id: "c1", name: "bash", summary: "ls", kind: "実行", state: "failed", exit_code: 1, duration_ms: 10, duration_label: "10ms", failed: true, truncated: false, output: "", preview: "" },
              { tool_call_id: "c2", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 20, duration_label: "20ms", failed: false, truncated: false, output: "", preview: "" },
            ],
          }],
        },
      ],
    });
    const s = initFromDTO(dto);
    const blocks = s.messages[s.messages.length - 1].blocks.filter((b) => b.type === "tools");
    expect(blocks).toHaveLength(1);
    if (blocks[0].type === "tools") {
      expect(blocks[0].group.failed_count).toBe(1);
      expect(blocks[0].group.state).toBe("partial_failed");
    }
  });

  it("1件→2件目で単独行からグループへ移る", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: tool("bash", "c1") });
    s = reduce(s, { name: "tool", payload: tool("bash", "c2") });
    const blocks = s.messages[s.messages.length - 1].blocks.filter((b) => b.type === "tools");
    expect(blocks).toHaveLength(1);
    if (blocks[0].type === "tools") {
      expect(blocks[0].group.runs).toHaveLength(2);
      expect(blocks[0].group.label).toBe("読取2");
    }
  });
});

describe("フッター usage", () => {
  it("実行中は status.costLabel / usage.session_cost_label で cost を途中更新する", () => {
    let s = initFromDTO(baseDTO());
    expect(s.footer.cached_label).toBe("0.5k");
    expect(s.footer.context_percent_label).toBe("1%");
    expect(s.footer.cost_label).toBe("$0.01");
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    // status.costLabel はセッション累計のためそのまま反映する。
    s = reduce(s, { name: "status", payload: { contextLabel: "2.0k", contextPercentLabel: "2%", cachedLabel: "9.9k", cachedHitLabel: "99%", costLabel: "$0.110000" } });
    expect(s.footer.context_label).toBe("2.0k");
    expect(s.footer.context_percent_label).toBe("2%");
    expect(s.footer.cached_label).toBe("9.9k");
    expect(s.footer.cost_label).toBe("$0.110000");
    // usage の cost（ターン累計）だけでは上書きしない。session_cost_label があれば反映する。
    s = reduce(s, { name: "usage", payload: { cached_tokens: 500, cost: 0.1, cost_known: true } });
    expect(s.footer.cost_label).toBe("$0.110000");
    s = reduce(s, { name: "usage", payload: { cached_tokens: 500, cost: 0.12, cost_known: true, session_cost_label: "$0.130000" } });
    expect(s.footer.cost_label).toBe("$0.130000");
    // snapshot（再接続）でも復元する。
    s = reduce(s, { name: "snapshot", payload: { text: "", turn: { id: "t2", seq: 2 }, session_cost_label: "$0.140000" } });
    expect(s.footer.cost_label).toBe("$0.140000");
    // done のターン累計だけでは上書きせず、session_cost_label があれば反映する。
    s = reduce(s, { name: "done", payload: { usage: { cached_tokens: 500, cost_known: true, cost: 0.1 } } });
    expect(s.footer.cost_label).toBe("$0.140000");
    const s2 = initFromDTO(baseDTO());
    const done = reduce(s2, { name: "done", payload: { usage: { cost_known: true, cost: 0.1, session_cost_label: "$0.150000" } } });
    expect(done.footer.cost_label).toBe("$0.150000");
  });

  it("完了時JSON再取得で cache / cost が確定する", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "usage", payload: { cached_tokens: 500, cost_known: true, cost: 0.1 } });
    const replaced = replaceFromDTO(s, baseDTO({
      footer: { provider: "p", model: "m", context_label: "1.0k", context_percent_label: "1%", cached_label: "2.0k", cost_label: "$0.200000", turn_count: 2 },
    }));
    expect(replaced.footer.context_percent_label).toBe("1%");
    expect(replaced.footer.cached_label).toBe("2.0k");
    expect(replaced.footer.cached_label).toBe("2.0k");
    expect(replaced.footer.cost_label).toBe("$0.200000");
  });

  it("done でライブが閉じ、再取得置換で二重化しない", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "途中" } });
    s = reduce(s, { name: "done", payload: { usage: { cost_known: true, cost: 0.1 } } });
    expect(s.live_key).toBeNull();
    const replaced = replaceFromDTO(s, baseDTO({
      messages: [{ seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false }, { seq: 2, turn_id: "t2", role: "assistant", html: "<p>途中</p>", empty: false }],
    }));
    expect(texts(replaced)).toEqual(["<p>質問</p>", "<p>途中</p>"]);
  });
});

describe("DTO復元で空になったassistant", () => {
  it("ツールを直前グループへ移した空assistantは隙間にならないよう落とす", () => {
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        {
          seq: 1, turn_id: "t1", role: "assistant", html: "<p>前の本文</p>", empty: false,
          tool_groups: [{
            id: "c1", label: "実行2", state: "completed", failed: false, failed_count: 0, duration_label: "30ms",
            runs: [
              { tool_call_id: "c1", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 10, duration_label: "10ms", failed: false, truncated: false, output: "", preview: "" },
              { tool_call_id: "c2", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 20, duration_label: "20ms", failed: false, truncated: false, output: "", preview: "" },
            ],
          }],
        },
        // 空反復: ツールは seq1 グループへ移済みで、この行には何も残らない
        { seq: 2, turn_id: "t1", role: "assistant", html: "", empty: true },
        { seq: 3, turn_id: "t1", role: "assistant", html: "<p>設計を固めました</p>", empty: false },
      ],
    });
    const s = initFromDTO(dto);
    expect(s.messages.map((m) => m.seq)).toEqual([0, 1, 3]);
    // 添付だけ残る空assistantは落とさない
    const withAtt = initFromDTO(baseDTO({
      messages: [
        { seq: 9, turn_id: "t1", role: "assistant", html: "", empty: true, attachments: [{ id: "a1", kind: "image", filename: "x.png", width: 10, height: 10 }] },
      ],
    }));
    expect(withAtt.messages).toHaveLength(1);
  });
});

describe("再入でツールグループが割れる問題", () => {
  it("snapshot.tool の新規実行中行が末尾グループに結合され割れない", () => {
    // DTO: 確定反復が「前の本文 + グループ(2件完了)」で終わる
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        {
          seq: 1, turn_id: "t1", role: "assistant", html: "<p>前の本文</p>", empty: false,
          tool_groups: [{
            id: "c1", label: "実行2", state: "completed", failed: false, failed_count: 0, duration_label: "30ms",
            runs: [
              { tool_call_id: "c1", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 10, duration_label: "10ms", failed: false, truncated: false, output: "", preview: "" },
              { tool_call_id: "c2", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 20, duration_label: "20ms", failed: false, truncated: false, output: "", preview: "" },
            ],
          }],
        },
      ],
      active_turn_id: "t2", active_turn_seq: 2,
    });
    let s = initFromDTO(dto);
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    // 再入 snapshot: 現在反復は本文なしでツール実行中
    s = reduce(s, { name: "snapshot", payload: { text: "", turn: { id: "t2", seq: 2 }, tool: { state: "started", tool_call_id: "c3", name: "subagent", message: "レビュー", kind: "実行" } } });
    // 実行中行は末尾グループ(2件)へ結合され、3件グループになる（割れない）
    const toolBlocks: Array<{ runs: unknown[] }> = [];
    for (const m of s.messages) for (const b of m.blocks) if (b.type === "tools") toolBlocks.push(b.group as unknown as { runs: unknown[] });
    expect(toolBlocks).toHaveLength(1);
    expect(toolBlocks[0].runs).toHaveLength(3);
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>前の本文</p>"]);
  });

  it("本文がツールより後ろにある間は snapshot.tool を前のグループへ結合しない", () => {
    // サーバも本文を持つ応答はグループの区切りにする（groupConversationTools）。
    // ライブで結合すると次の反復のツールが前のグループに紛れ、本文の位置も崩れる。
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "snapshot", payload: { text: "", turn: { id: "t2", seq: 2 }, tool: { state: "started", tool_call_id: "c1", name: "bash", message: "ls", kind: "読取" } } });
    s = reduce(s, { name: "snapshot", payload: { text: "途中の本文", turn: { id: "t2", seq: 2 } } });
    s = reduce(s, { name: "snapshot", payload: { text: "途中の本文", turn: { id: "t2", seq: 2 }, tool: { state: "completed", tool_call_id: "c2", name: "bash", message: "cat", kind: "読取", duration_ms: 5 } } });
    const groups = s.messages.flatMap((m) => m.blocks.filter((b) => b.type === "tools"));
    expect(groups).toHaveLength(2);
    expect(texts(s)).toEqual(["<p>質問</p>", "<p>確定反復</p>", "途中の本文"]);
  });

  it("空の本文セグメントはグループの区切りにしない", () => {
    // 子画面の実測: [グループ][空の本文][同じ反復の続きツール] で割れていた。
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c1", name: "bash", kind: "読取" } });
    s = reduce(s, { name: "snapshot", payload: { text: " ", turn: { id: "t2", seq: 2 } } });
    s = reduce(s, { name: "snapshot", payload: { text: " ", turn: { id: "t2", seq: 2 }, tool: { state: "completed", tool_call_id: "c2", name: "bash", kind: "読取", duration_ms: 5 } } });
    const groups = s.messages.flatMap((m) => m.blocks.filter((b) => b.type === "tools"));
    expect(groups).toHaveLength(1);
    expect(groups[0].type === "tools" && groups[0].group.runs.map((r) => r.tool_call_id)).toEqual(["c1", "c2"]);
  });

  it("通常の tool イベントは空の本文の後なら直近グループへ結合する", () => {
    // 子画面の実測: [グループ][空の本文][同じ反復の続きツール] で割れていた。
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c1", name: "bash", kind: "読取" } });
    s = reduce(s, { name: "snapshot", payload: { text: " ", turn: { id: "t2", seq: 2 } } });
    s = reduce(s, { name: "tool", payload: { state: "completed", tool_call_id: "c2", name: "bash", kind: "読取", duration_ms: 5 } });
    expect(toolRuns(s).map((r) => r.tool_call_id)).toEqual(["c1", "c2"]);
  });

  it("通常の tool イベントは本文の後ろでは前のグループへ結合しない", () => {
    // 本文を持つ応答はサーバもグループの区切りにする（groupConversationTools）。
    let s = initFromDTO(baseDTO({ active_turn_id: "t2", active_turn_seq: 2 }));
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { state: "started", tool_call_id: "c1", name: "bash", kind: "読取" } });
    s = reduce(s, { name: "snapshot", payload: { text: "途中の本文", turn: { id: "t2", seq: 2 } } });
    s = reduce(s, { name: "tool", payload: { state: "completed", tool_call_id: "c2", name: "bash", kind: "読取", duration_ms: 5 } });
    const groups = s.messages.flatMap((m) => m.blocks.filter((b) => b.type === "tools"));
    expect(groups).toHaveLength(2);
  });

  it("空の本文は統合の区切りにせず、空の本文自体も描画しない", () => {
    const blocks = mergeAdjacentToolBlocks([
      { type: "tools", key: "g1", group: { id: "g1", runs: [runOf("c1")], label: "", state: "completed", failed: false, failed_count: 0, duration_label: "", started_label: "", ended_label: "" } },
      { type: "text", key: "t1", text: "  ", html: "", markdown: "", streaming: true },
      { type: "tools", key: "g2", group: { id: "g2", runs: [runOf("c2")], label: "", state: "completed", failed: false, failed_count: 0, duration_label: "", started_label: "", ended_label: "" } },
    ]);
    expect(blocks).toHaveLength(1);
    expect(blocks[0].type === "tools" && blocks[0].group.runs.map((r) => r.tool_call_id)).toEqual(["c1", "c2"]);
  });

  it("連続するツールブロックは表示前に1グループへ統合する", () => {
    const blocks = mergeAdjacentToolBlocks([
      { type: "text", key: "t1", text: "本文", html: "", markdown: "", streaming: false },
      { type: "tools", key: "g1", group: { id: "g1", runs: [runOf("c1")], label: "", state: "completed", failed: false, failed_count: 0, duration_label: "", started_label: "", ended_label: "" } },
      { type: "tools", key: "g2", group: { id: "g2", runs: [runOf("c2")], label: "", state: "completed", failed: false, failed_count: 0, duration_label: "", started_label: "", ended_label: "" } },
    ]);
    expect(blocks.map((b) => b.type)).toEqual(["text", "tools"]);
    expect(blocks[1].type === "tools" && blocks[1].group.runs.map((r) => r.tool_call_id)).toEqual(["c1", "c2"]);
  });

  it("DTO 復元で本文なし応答のツールは直前グループへ寄る", () => {
    const run = (id: string) => ({ tool_call_id: id, name: "bash", summary: "ls", kind: "読取", state: "completed", exit_code: 0, duration_ms: 5, duration_label: "5ms", failed: false, truncated: false, output: "", preview: "" });
    const s = initFromDTO(baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        { seq: 1, turn_id: "t1", role: "assistant", html: "", empty: true, tool_groups: [{ id: "g1", label: "", state: "completed", failed: false, failed_count: 0, duration_label: "5ms", runs: [run("c1")] }] },
        { seq: 2, turn_id: "t1", role: "assistant", html: "", empty: true, tool_groups: [{ id: "g2", label: "", state: "completed", failed: false, failed_count: 0, duration_label: "5ms", runs: [run("c2")] }] },
      ],
    }));
    const groups = s.messages.flatMap((m) => m.blocks.filter((b) => b.type === "tools"));
    expect(groups).toHaveLength(1);
  });

  it("snapshot の本文がツールより後にある間は新規snapshot行を末尾へ積むだけにする", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "本文" } });
    s = reduce(s, { name: "snapshot", payload: { text: "本文", turn: { id: "t2", seq: 2 }, tool: { state: "started", tool_call_id: "c9", name: "bash", message: "ls", kind: "実行" } } });
    // 本文ブロックがツールより前に残る（順序を壊さない）
    const live = s.messages[s.messages.length - 1];
    expect(live.blocks.map((b) => b.type)).toEqual(["text", "tools"]);
  });

  it("新ターンの本文があるときは前メッセージのグループへ結合しない", () => {
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        {
          seq: 1, turn_id: "t1", role: "assistant", html: "<p>前の本文</p>", empty: false,
          tool_groups: [{
            id: "c1", label: "実行2", state: "completed", failed: false, failed_count: 0, duration_label: "30ms",
            runs: [
              { tool_call_id: "c1", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 10, duration_label: "10ms", failed: false, truncated: false, output: "", preview: "" },
              { tool_call_id: "c2", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 20, duration_label: "20ms", failed: false, truncated: false, output: "", preview: "" },
            ],
          }],
        },
      ],
      active_turn_id: "t2", active_turn_seq: 2,
    });
    let s = initFromDTO(dto);
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "delta", payload: { text: "新しい本文" } });
    s = reduce(s, { name: "snapshot", payload: { text: "新しい本文", turn: { id: "t2", seq: 2 }, tool: { state: "started", tool_call_id: "c3", name: "bash", message: "pwd", kind: "読取" } } });
    // 前のメッセージのグループは変化しない
    const prev = s.messages.find((m) => m.seq === 1);
    const prevGroup = prev?.blocks.find((b) => b.type === "tools");
    expect(prevGroup?.type === "tools" && prevGroup.group.runs.map((r) => r.tool_call_id)).toEqual(["c1", "c2"]);
    // ライブメッセージでは本文の後ろに新しいグループを作る
    const live = s.messages[s.messages.length - 1];
    expect(live.blocks.map((b) => b.type)).toEqual(["text", "tools"]);
    const liveGroup = live.blocks.find((b) => b.type === "tools");
    expect(liveGroup?.type === "tools" && liveGroup.group.runs.map((r) => r.tool_call_id)).toEqual(["c3"]);
  });
});

describe("ツール開始・終了時刻", () => {
  it("started の started_at から開始時刻、完了の ended_at から終了時刻を表示用に持つ", () => {
    const started = new Date(2026, 11, 15, 3, 27).toISOString();
    const ended = new Date(2026, 11, 15, 3, 27, 12).toISOString();
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, { name: "tool", payload: { ...tool(), started_at: started } });
    let runs = toolRuns(s);
    expect(runs).toHaveLength(1);
    expect(runs[0].started_label).toBe("03:27");
    s = reduce(s, { name: "tool", payload: { ...doneTool(), ended_at: ended } });
    runs = toolRuns(s);
    expect(runs[0].started_label).toBe("03:27");
    expect(runs[0].ended_label).toBe("03:27");
  });

  it("DTO の started_label / ended_label を引き継ぐ", () => {
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "user", html: "<p>質問</p>", empty: false },
        {
          seq: 1, turn_id: "t1", role: "assistant", html: "", empty: true,
          tool_groups: [{
            id: "c1", label: "実行1", state: "completed", failed: false, failed_count: 0, duration_label: "12ms", started_label: "03:27", ended_label: "03:27",
            runs: [
              { tool_call_id: "c1", name: "bash", summary: "ls", kind: "実行", state: "completed", exit_code: 0, duration_ms: 12, duration_label: "12ms", started_label: "03:27", ended_label: "03:27", failed: false, truncated: false, output: "", preview: "" },
            ],
          }],
        },
      ],
    });
    const s = initFromDTO(dto);
    const blocks = s.messages[s.messages.length - 1].blocks.filter((b) => b.type === "tools");
    expect(blocks).toHaveLength(1);
    if (blocks[0].type === "tools") {
      expect(blocks[0].group.started_label).toBe("03:27");
      expect(blocks[0].group.ended_label).toBe("03:27");
      expect(blocks[0].group.runs[0].started_label).toBe("03:27");
    }
  });
});

describe("モデル通信中の送受信の向き", () => {
  it("phase=model で送信中、delta 受信で受信中、tool で消える", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "phase", payload: { phase: "model" } });
    expect(s.flow).toBe("sending");
    s = reduce(s, { name: "delta", payload: { text: "本文" } });
    expect(s.flow).toBe("receiving");
    s = reduce(s, { name: "phase", payload: { phase: "tool" } });
    expect(s.flow).toBe("");
  });

  it("既存本文がある snapshot 再接続では受信中から再開する", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "snapshot", payload: { text: "途中の本文", turn: { id: "t2", seq: 2 }, phase: "model" } });
    expect(s.flow).toBe("receiving");
    s = reduce(s, { name: "snapshot", payload: { text: "", turn: { id: "t2", seq: 2 }, phase: "model" } });
    expect(s.flow).toBe("sending");
  });

  it("done で矢印が消える", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "phase", payload: { phase: "model" } });
    s = reduce(s, { name: "done", payload: { usage: { cost_known: true, cost: 0.1 } } });
    expect(s.flow).toBe("");
  });
});

describe("ツール画像", () => {
  const att = { id: "att-1", kind: "image", filename: "image.png", width: 3, height: 2 };

  it("tool 完了イベントで実行中行へ添付が付く", () => {
    let s = initFromDTO(baseDTO());
    s = reduce(s, { name: "meta", payload: { turn_id: "t2" } });
    s = reduce(s, {
      name: "tool",
      payload: { state: "started", tool_call_id: "call-9", name: "mcp__chrome__take_screenshot", message: "screenshot", kind: "実行" },
    });
    s = reduce(s, {
      name: "tool",
      payload: { state: "completed", tool_call_id: "call-9", name: "mcp__chrome__take_screenshot", kind: "実行", exit_code: 0, duration_ms: 10, output: "[image]", attachments: [att] },
    });
    const runs = toolRuns(s);
    expect(runs).toHaveLength(1);
    expect(runs[0].attachments).toEqual([att]);
  });

  it("DTO のツール添付を引き継ぐ", () => {
    const dto = baseDTO({
      messages: [
        { seq: 0, turn_id: "t1", role: "assistant", html: "", empty: true,
          tool_groups: [{
            id: "c1", label: "実行1", state: "completed", failed: false, failed_count: 0, duration_label: "12ms",
            runs: [
              { tool_call_id: "c1", name: "mcp__chrome__take_screenshot", summary: "screenshot", kind: "実行", state: "completed", exit_code: 0, duration_ms: 12, duration_label: "12ms", started_label: "", ended_label: "", failed: false, truncated: false, output: "[image]", preview: "", attachments: [att] },
            ],
          }] },
      ],
    });
    const s = initFromDTO(dto);
    const runs = toolRuns(s);
    expect(runs).toHaveLength(1);
    expect(runs[0].attachments).toEqual([att]);
  });
});

describe("初期表示のターンエラー", () => {
  it("DTO の turn_error を error に復元し、空なら null にする", () => {
    expect(initFromDTO(baseDTO({ turn_error: "JSON 不正" })).error).toBe("JSON 不正");
    expect(initFromDTO(baseDTO({ turn_error: "" })).error).toBeNull();
    expect(initFromDTO(baseDTO()).error).toBeNull();
  });

  it("新ターン開始で初期エラーを消す", () => {
    const s = initFromDTO(baseDTO({ turn_error: "JSON 不正" }));
    expect(startSending(s, "t2").error).toBeNull();
  });
});
