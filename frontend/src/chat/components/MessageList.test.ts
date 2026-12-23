import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it } from "vitest";
import type { AttachmentDTO, MessageState } from "../reducer";
import MessageList from "./MessageList.svelte";

const mounted: unknown[] = [];

function makeToolBlock(
  key: string,
  opts: { state?: string; failed?: boolean; attachments?: AttachmentDTO[]; duration_ms?: number; started_at?: string; ended_at?: string } = {},
) {
  const failed = Boolean(opts.failed);
  const state = opts.state || (failed ? "failed" : "completed");
  const durationMs = opts.duration_ms ?? 120;
  return {
    type: "tools" as const,
    key,
    group: {
      id: key,
      runs: [
        {
          tool_call_id: `call-${key}`,
          name: "search_text",
          summary: "query",
          kind: "検索",
          state,
          exit_code: failed ? 1 : 0,
          duration_ms: durationMs,
          duration_label: `${durationMs}ms`,
          started_at: opts.started_at,
          ended_at: opts.ended_at,
          started_label: "16:44",
          ended_label: "16:44",
          failed,
          truncated: false,
          output: "",
          preview: "",
          attachments: opts.attachments || [],
        },
      ],
      label: "検索1",
      state,
      failed,
      failed_count: failed ? 1 : 0,
      duration_label: `${durationMs}ms`,
      started_label: "16:44",
      ended_label: "16:44",
    },
  };
}

function renderMessages(messages: MessageState[], activeTurnId = "", hideStreamingText = false, settledTurnId = "") {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(MessageList, {
    target,
    props: { messages, basePath: "", activeTurnId, hideStreamingText, settledTurnId },
  });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
});

describe("MessageList の作業ログ折りたたみとコメントアイコン", () => {
  it("完了済みターンで途中コメントとツールを作業ログに折りたたみ、最終結果だけを外に出す", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "b1", text: "", html: "<p>先に確認します。</p>", markdown: "先に確認します。", streaming: false },
          makeToolBlock("g1"),
          { type: "text", key: "b2", text: "", html: "<p>確認が終わりました。</p>", markdown: "確認が終わりました。", streaming: false },
        ],
      },
    ]);
    const workLog = target.querySelector("details.work-log") as HTMLDetailsElement | null;
    expect(workLog).not.toBeNull();
    expect(workLog?.open).toBe(false);
    expect(workLog?.querySelector(".msg-comment-icon")).not.toBeNull();
    expect(workLog?.querySelector(".msg-copy")).toBeNull();
    expect(workLog?.textContent).toContain("作業ログ");
    expect(workLog?.textContent).toContain("ツール1件");

    const finalBlock = target.querySelector(".msg-final .msg-block-assistant");
    expect(finalBlock).not.toBeNull();
    expect(finalBlock?.textContent).toContain("確認が終わりました。");
    expect(finalBlock?.querySelector(".msg-comment-icon")).toBeNull();
    expect(finalBlock?.querySelector(".msg-copy")).not.toBeNull();
  });

  it("ツールを含まない回答やユーザー発言には作業ログもアイコンも出さない", () => {
    const target = renderMessages([
      {
        key: "u1",
        seq: 1,
        turn_id: "t1",
        role: "user",
        attachments: [],
        blocks: [{ type: "text", key: "u1:t", text: "こんにちは", html: "", markdown: "", streaming: false }],
      },
      {
        key: "a1",
        seq: 2,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [{ type: "text", key: "a1:t", text: "", html: "<p>こんにちは！</p>", markdown: "こんにちは！", streaming: false }],
      },
    ]);
    expect(target.querySelector("details.work-log")).toBeNull();
    expect(target.querySelectorAll(".msg-comment-icon")).toHaveLength(0);
  });

  it("同一ターンの連続 assistant メッセージを1つの作業ログにまとめる", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [{ type: "text", key: "a1:t", text: "", html: "<p>調べます。</p>", markdown: "調べます。", streaming: false }],
      },
      {
        key: "a2",
        seq: 2,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [makeToolBlock("g1")],
      },
      {
        key: "a3",
        seq: 3,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [{ type: "text", key: "a3:t", text: "", html: "<p>完了しました。</p>", markdown: "完了しました。", streaming: false }],
      },
    ]);
    const logs = target.querySelectorAll("details.work-log");
    expect(logs).toHaveLength(1);
    expect(logs[0].querySelector(".msg-comment-icon")).not.toBeNull();
    expect(target.querySelector(".msg-final")?.textContent).toContain("完了しました。");
  });

  it("実行中ターンでは作業ログを初期展開する", () => {
    const target = renderMessages(
      [
        {
          key: "a1",
          seq: 1,
          turn_id: "t-run",
          role: "assistant",
          attachments: [],
          blocks: [
            { type: "text", key: "b1", text: "", html: "<p>実行中です。</p>", markdown: "実行中です。", streaming: false },
            makeToolBlock("g1", { state: "running" }),
          ],
        },
      ],
      "t-run",
    );
    const workLog = target.querySelector("details.work-log") as HTMLDetailsElement | null;
    expect(workLog).not.toBeNull();
    expect(workLog?.open).toBe(true);
    expect(workLog?.querySelector("[data-worklog-badge]")?.textContent).toBe("実行中");
  });

  it("作業ログの summary クリックで開閉を切り替えられ、添付画像は外に1回だけ出す", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "b1", text: "", html: "<p>撮ります。</p>", markdown: "撮ります。", streaming: false },
          makeToolBlock("g1", {
            attachments: [{ id: "img-1", kind: "image", filename: "shot.png", width: 10, height: 10 }],
          }),
          { type: "text", key: "b2", text: "", html: "<p>確認してください。</p>", markdown: "確認してください。", streaming: false },
        ],
      },
    ]);
    const workLog = target.querySelector("details.work-log") as HTMLDetailsElement;
    expect(workLog.open).toBe(false);
    expect(target.querySelectorAll("img.tool-attachment-image")).toHaveLength(1);
    expect(workLog.querySelector("img.tool-attachment-image")).toBeNull();

    (workLog.querySelector("summary") as HTMLElement).click();
    flushSync();
    expect(workLog.open).toBe(true);
    expect(target.querySelectorAll("img.tool-attachment-image")).toHaveLength(1);
  });

  it("コメントなしの単一ツール1件は作業ログで包まない", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          makeToolBlock("g1"),
          { type: "text", key: "b2", text: "", html: "<p>完了です。</p>", markdown: "完了です。", streaming: false },
        ],
      },
    ]);
    expect(target.querySelector("details.work-log")).toBeNull();
    expect(target.querySelector(".msg-final")?.textContent).toContain("完了です。");
  });

  it("検索ヒット通知（freeman:reveal）で閉じた作業ログが開いたまま維持される", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "b1", text: "", html: "<p>検索対象コメント</p>", markdown: "検索対象コメント", streaming: false },
          makeToolBlock("g1"),
          { type: "text", key: "b2", text: "", html: "<p>完了です。</p>", markdown: "完了です。", streaming: false },
        ],
      },
    ]);
    const workLog = target.querySelector("details.work-log") as HTMLDetailsElement;
    expect(workLog.open).toBe(false);

    workLog.open = true;
    workLog.dispatchEvent(new CustomEvent("freeman:reveal", { bubbles: false }));
    flushSync();
    expect(workLog.open).toBe(true);

    // 再描画後（クリックで閉じ直すまで）も開いた状態が維持される。
    (workLog.querySelector("summary") as HTMLElement).click();
    flushSync();
    expect(workLog.open).toBe(false);
  });

  it("作業ログの所要時間はツールの最早開始から最遅終了までの経過時間で算出する", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "b1", text: "", html: "<p>調べます。</p>", markdown: "調べます。", streaming: false },
          makeToolBlock("g1", { duration_ms: 120000, started_at: "2026-12-22T01:00:00Z", ended_at: "2026-12-22T01:00:01Z" }),
          makeToolBlock("g2", { duration_ms: 86000, started_at: "2026-12-22T01:20:35Z", ended_at: "2026-12-22T01:20:36Z" }),
          { type: "text", key: "b2", text: "", html: "<p>完了です。</p>", markdown: "完了です。", streaming: false },
        ],
      },
    ]);
    const workLog = target.querySelector("details.work-log");
    const summary = workLog?.querySelector("summary");
    expect(summary?.textContent).toContain("20m36s");
    expect(summary?.textContent).not.toContain("3m26s");
  });

  it("タイムスタンプが欠落している場合は duration_ms の合計へフォールバックする", () => {
    const target = renderMessages([
      {
        key: "a1",
        seq: 1,
        turn_id: "t1",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "b1", text: "", html: "<p>調べます。</p>", markdown: "調べます。", streaming: false },
          makeToolBlock("g1", { duration_ms: 120000 }),
          makeToolBlock("g2", { duration_ms: 86000 }),
          { type: "text", key: "b2", text: "", html: "<p>完了です。</p>", markdown: "完了です。", streaming: false },
        ],
      },
    ]);
    const workLog = target.querySelector("details.work-log");
    expect(workLog?.textContent).toContain("3m26s");
  });

  it("hideStreamingText が有効なときはストリーミング中の assistant 生テキストだけを会話欄から隠す", () => {
    const messages: MessageState[] = [
      {
        key: "live:1",
        seq: null,
        turn_id: "t-run",
        role: "assistant",
        attachments: [],
        blocks: [
          { type: "text", key: "live:1:t0", text: "ツール前の確定コメント", html: "", markdown: "", streaming: false },
          makeToolBlock("g1", { state: "running" }),
          { type: "text", key: "live:1:t1", text: "ツール後の確定テキスト", html: "", markdown: "", streaming: false },
          { type: "text", key: "live:1:t2", text: "生成中のテキスト", html: "", markdown: "", streaming: true },
        ],
      },
    ];
    const hidden = renderMessages(messages, "t-run", true);
    expect(hidden.textContent).toContain("ツール前の確定コメント");
    expect(hidden.textContent).toContain("ツール後の確定テキスト");
    expect(hidden.textContent).not.toContain("生成中のテキスト");

    const shown = renderMessages(messages, "t-run", false);
    expect(shown.textContent).toContain("生成中のテキスト");
  });
});

describe("MessageList の引き継ぎ要約カード", () => {
  it("kind=handoff_summary を専用カードとして表示し、ユーザーターンとして扱わない", () => {
    const target = renderMessages([
      {
        key: "m0",
        seq: 0,
        turn_id: "",
        role: "user",
        kind: "handoff_summary",
        attachments: [],
        blocks: [
          { type: "text", key: "m0:t", text: "", html: "<ul><li>要点1</li></ul>", markdown: "- 要点1", streaming: false },
        ],
      },
      {
        key: "m1",
        seq: 1,
        turn_id: "t1",
        role: "user",
        attachments: [],
        blocks: [{ type: "text", key: "m1:t", text: "", html: "次の依頼", markdown: "", streaming: false }],
      },
    ]);
    const card = target.querySelector("[data-handoff-summary]");
    expect(card).not.toBeNull();
    expect(card?.textContent).toContain("前セッションからの引き継ぎ要約");
    expect(card?.querySelector(".msg-summary-body .markdown ul li")?.textContent).toBe("要点1");
    expect(card?.hasAttribute("data-turn-start")).toBe(false);
    expect(target.querySelectorAll("[data-turn-start]")).toHaveLength(1);
  });
});

describe("MessageList の最終結果ハイライト", () => {
  it("settledTurnId が一致するターンの最終結果にだけ is-settled クラスが付く", () => {
    const messages: MessageState[] = [
      {
        key: "a1",
        seq: 1,
        turn_id: "t-old",
        role: "assistant",
        attachments: [],
        blocks: [{ type: "text", key: "a1:t", text: "", html: "<p>前の回答</p>", markdown: "前の回答", streaming: false }],
      },
      {
        key: "a2",
        seq: 2,
        turn_id: "t-new",
        role: "assistant",
        attachments: [],
        blocks: [
          makeToolBlock("g1"),
          { type: "text", key: "a2:t", text: "", html: "<p>新しい回答</p>", markdown: "新しい回答", streaming: false },
        ],
      },
    ];
    const target = renderMessages(messages, "", false, "t-new");
    const settled = target.querySelectorAll(".is-settled");
    expect(settled).toHaveLength(1);
    expect(settled[0].textContent).toContain("新しい回答");
    expect(settled[0].classList.contains("msg-final")).toBe(true);

    const none = renderMessages(messages, "", false, "");
    expect(none.querySelectorAll(".is-settled")).toHaveLength(0);
  });
});
