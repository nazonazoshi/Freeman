import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import ActionDialog from "./ActionDialog.svelte";
import type { SessionSettingsDTO } from "../types";

type MountedDialog = { open: () => void };
type FetchResponse = Pick<Response, "ok" | "status" | "json" | "body">;

const mounted: MountedDialog[] = [];

const sampleSettings: SessionSettingsDTO = {
  current_model_index: 1,
  reasoning_effort: "medium",
  reasoning_levels: ["auto", "low", "medium", "high"],
  model_options: [
    { index: 0, provider: "p1", model_id: "model-a", reasoning_levels: ["auto", "low", "high"] },
    { index: 1, provider: "p2", model_id: "model-b", reasoning_levels: ["auto", "medium", "high"] },
  ],
};

function response(body: unknown, status = 200): FetchResponse {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: vi.fn().mockResolvedValue(body),
    body: null,
  };
}

// SSE の本文を模したレスポンス。イベントを 1 度に返してからストリームを閉じる。
function sseResponse(frames: string[]): FetchResponse {
  const chunks = frames.map((frame) => new TextEncoder().encode(frame) as Uint8Array<ArrayBuffer>);
  let index = 0;
  return {
    ok: true,
    status: 200,
    json: vi.fn().mockResolvedValue({}),
    body: {
      getReader: () => ({
        read: async () => index < chunks.length
          ? { done: false, value: chunks[index++] }
          : { done: true, value: undefined },
        cancel: async () => undefined,
      }),
    } as unknown as ReadableStream<Uint8Array<ArrayBuffer>>,
  };
}

function renderDialog(extra: {
  sessionID?: string;
  cwd?: string;
  settings?: SessionSettingsDTO | null;
  navigate?: (href: string) => void;
} = {}) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(ActionDialog, {
    target,
    props: {
      sessionID: "parent",
      cwd: "/work",
      basePath: "",
      csrfToken: "csrf",
      ...extra,
    },
  });
  mounted.push(component);
  flushSync();
  const dialog = target.querySelector<HTMLDialogElement>("#action-dialog")!;
  component.open();
  flushSync();
  return { target, dialog, component };
}

function click(target: HTMLElement, text: string) {
  const button = Array.from(target.querySelectorAll("button")).find((item) => item.textContent?.trim() === text);
  if (!button) throw new Error(`button not found: ${text}`);
  button.click();
  flushSync();
}

async function settle() {
  for (let index = 0; index < 8; index += 1) await Promise.resolve();
  flushSync();
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component);
  document.body.replaceChildren();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("ActionDialog の結果取得", () => {
  it("SSE 切断後も running が続く間は上限なくバックオフして結果を取得する", async () => {
    vi.useFakeTimers();
    const start = response({ run_id: "act-1", session_id: "temporary", turn_id: "turn-1", token: "token", seq: 1 });
    const events = response({}, 200);
    Object.defineProperty(events, "body", {
      value: {
        getReader: () => ({
          read: vi.fn().mockResolvedValue({ done: true, value: undefined }),
          cancel: vi.fn().mockResolvedValue(undefined),
        }),
      },
    });
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(start)
      .mockResolvedValueOnce(events)
      .mockImplementation(() => Promise.resolve(response({
        id: "act-1", action: "git.pull", title: "pull", status: "running", session_id: "temporary",
        prompt_tokens: 0, completion_tokens: 0, cost_known: true,
      })));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    const pull = target.querySelector<HTMLInputElement>('input[value="git.pull"]')!;
    pull.click();
    flushSync();
    click(target, "実行");
    await vi.advanceTimersByTimeAsync(0);
    await settle();

    // 初回 150ms と、その後の 250 / 500 / 1000ms を越えても打ち切らず再試行する。
    await vi.advanceTimersByTimeAsync(150 + 250 + 500 + 1000 + 2000 + 4000 + 8000 + 16000 + 30000 + 30000);
    const resultRequests = fetchMock.mock.calls.filter(([url]) => String(url).includes("/action-runs/act-1"));
    expect(resultRequests.length).toBeGreaterThan(40);
    expect(target.textContent).toContain("キャンセル");
    expect(target.textContent).toContain("準備中…");
    expect(target.textContent).toContain("「キャンセル」でこのターンを中断できます。");
    expect(target.textContent).not.toContain("確定を確認できませんでした");
  });

  it("一時的な結果取得エラーの後も再試行して完了を表示する", async () => {
    const start = response({ run_id: "act-2", session_id: "temporary" });
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(start)
      .mockResolvedValueOnce(response({ error: "一時的な失敗" }, 500))
      .mockResolvedValueOnce(response({
        id: "act-2", action: "git.commit_push", title: "commit", status: "completed", session_id: "temporary",
        result_text: "完了しました", result_html: "<p>完了しました</p>",
        prompt_tokens: 0, completion_tokens: 0, cost_known: true,
      }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    click(target, "実行");
    await vi.waitFor(() => expect(target.textContent).toContain("再試行します"));
    await vi.waitFor(() => expect(target.textContent).toContain("結果（completed）"));
    expect(target.textContent).toContain("結果（completed）");
    expect(target.textContent).toContain("完了しました");
  });

  it("要約して引き継ぐを選んでも要約入力欄を出さず自動要約モードで送る", async () => {
    vi.useFakeTimers();
    const navigate = vi.fn();
    const fetchMock = vi.fn().mockResolvedValueOnce(response({ run_id: "act-sum", session_id: "created" }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ settings: sampleSettings, navigate });

    // 選択肢は「引き継がない」と「要約して引き継ぐ」のみで、全履歴は出さない。
    expect(target.querySelector('input[name="session-inherit"][value="full"]')).toBeNull();
    expect(target.textContent).toContain("要約して引き継ぐ");
    const summaryRadio = target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="summary"]')!;
    summaryRadio.click();
    flushSync();
    expect(target.textContent).toContain("会話全体を要約し、その要約だけを新しいセッションに引き継ぎます。");

    expect(target.querySelector("textarea")).toBeNull();
    expect(target.textContent).not.toContain("引き継ぎ要約");
    click(target, "作成して開く");
    await settle();

    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.params.inherit).toBe("summary");
    expect(sent.params.handoff_summary).toBeUndefined();
    expect(target.textContent).toContain("新しいセッションを作成しました。2秒後に移動します。");
    expect(navigate).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(2000);
    expect(navigate).toHaveBeenCalledWith("/sessions/created");
  });

  it("既定では作成後に新セッションへ遷移し、全タブ共通のモデルと Thinking Level を送る", async () => {
    vi.useFakeTimers();
    const navigate = vi.fn();
    const fetchMock = vi.fn().mockResolvedValueOnce(response({ run_id: "act-3", session_id: "created" }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ settings: sampleSettings, navigate });

    // セッション作成タブにはタイトル欄も指示欄も出さない
    expect(target.textContent).not.toContain("タイトル");
    expect(target.querySelector("textarea")).toBeNull();
    expect(target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="none"]')!.checked).toBe(true);
    expect(target.textContent).toContain("AIを使用せず、新しいセッションを作成します。作成後、新セッションへ遷移します。");

    const modelSelect = target.querySelector<HTMLSelectElement>("#action-model")!;
    const effortSelect = target.querySelector<HTMLSelectElement>("#action-effort")!;
    expect(modelSelect.value).toBe("1");
    expect(effortSelect.value).toBe("medium");

    // モデルを medium 非対応のものに変えると auto に寄せる
    modelSelect.value = "0";
    modelSelect.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();
    expect(effortSelect.value).toBe("auto");

    effortSelect.value = "high";
    effortSelect.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();

    click(target, "作成して開く");
    await settle();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent).toMatchObject({
      action: "session.create",
      model_index: 0,
      reasoning_effort: "high",
      params: { inherit: "none" },
    });
    expect(sent.params.title).toBeUndefined();
    expect(sent.params.instruction).toBeUndefined();
    expect(target.textContent).toContain("新しいセッションを作成しました。2秒後に移動します。");
    expect(navigate).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(2000);
    expect(navigate).toHaveBeenCalledWith("/sessions/created");
  });

  it("Gitタブでも共通のモデルと Thinking Level が表示・送信される", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(response({ run_id: "act-4", session_id: "temp" }))
      .mockResolvedValueOnce(response({
        id: "act-4", action: "git.pull", title: "pull", status: "completed", session_id: "temp",
        prompt_tokens: 0, completion_tokens: 0, cost_known: true,
      }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ settings: sampleSettings });
    click(target, "Git");
    expect(target.querySelector("#action-model")).not.toBeNull();
    expect(target.querySelector("#action-effort")).not.toBeNull();
    const pullRadio = target.querySelector<HTMLInputElement>('input[value="git.pull"]')!;
    pullRadio.click();
    flushSync();
    click(target, "実行");
    await settle();
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent).toMatchObject({
      action: "git.pull",
      model_index: 1,
      reasoning_effort: "medium",
    });
    // 結果取得のタイマーを次のテストへ残さない。
    await vi.waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThan(1));
  });

  it("タブはセッション作成・Git・worktreeで、Gitタブにステータス確認やworktree作成は出ない", async () => {
    // 進捗の購読は即座に終端させ、次のテストへ未解決の fetch を残さない。
    const events = response({}, 200);
    Object.defineProperty(events, "body", {
      value: {
        getReader: () => ({
          read: vi.fn().mockResolvedValue({ done: true, value: undefined }),
          cancel: vi.fn().mockResolvedValue(undefined),
        }),
      },
    });
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(response({ run_id: "act-wt", session_id: "temp", turn_id: "turn-wt", token: "token" }))
      .mockResolvedValueOnce(events)
      .mockReturnValue(new Promise<FetchResponse>(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    const tabButtons = Array.from(target.querySelectorAll<HTMLButtonElement>('[role="tab"]'));
    const tabs = tabButtons.map((item) => item.textContent?.trim());
    expect(tabs).toEqual(["セッション作成", "Git", "worktree", "Freeman設定"]);
    for (const button of tabButtons) {
      expect(button.id).toMatch(/^action-tab-/);
      expect(button.getAttribute("aria-controls")).toBe("action-tabpanel");
      expect(button.tabIndex).toBe(button.getAttribute("aria-selected") === "true" ? 0 : -1);
    }
    const panel = target.querySelector<HTMLElement>('[role="tabpanel"]')!;
    expect(panel.id).toBe("action-tabpanel");
    expect(panel.getAttribute("aria-labelledby")).toBe("action-tab-session");
    click(target, "Git");
    expect(panel.getAttribute("aria-labelledby")).toBe("action-tab-git");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-git");
    expect(target.querySelector('input[value="git.status"]')).toBeNull();
    expect(target.querySelector('input[value="git.worktree"]')).toBeNull();
    // commit + push はブランチとコミットメッセージの入力を出さず、簡単な説明だけを出す。
    expect(target.querySelector("#action-commit-branch")).toBeNull();
    expect(target.querySelector("#action-commit-message")).toBeNull();
    expect(target.textContent).not.toContain("コミットメッセージ");
    expect(target.textContent).toContain("簡単な説明（任意）");
    const commitDescription = target.querySelector<HTMLTextAreaElement>("#action-commit-description")!;
    expect(commitDescription).not.toBeNull();
    click(target, "worktree");
    expect(target.querySelector('input[name="git-action"]')).toBeNull();
    expect(target.querySelector("#action-worktree-branch")).toBeNull();
    expect(target.querySelector("#action-base")).toBeNull();
    expect(target.textContent).not.toContain("新規ブランチ");
    expect(target.textContent).not.toContain("起点");
    expect(target.textContent).toContain("worktree 作成先（親ディレクトリ）");
    expect(target.textContent).not.toContain("新規パス");
    expect(target.textContent).toContain("簡単な説明");
    const worktreeDescription = target.querySelector<HTMLTextAreaElement>("#action-worktree-description")!;
    expect(worktreeDescription.placeholder).toContain("ブランチ名はAIが自動で決めます");
    worktreeDescription.value = "作業用";
    worktreeDescription.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    click(target, "実行");
    await settle();
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("git.worktree");
    expect(sent.params).toMatchObject({ description: "作業用" });
    expect(sent.params.branch).toBeUndefined();
    expect(sent.params.base).toBeUndefined();
  });

  it("タブは矢印・Home・Endで移動し、選択状態と tabpanel のラベルが同期する", async () => {
    const { target } = renderDialog();
    const list = target.querySelector<HTMLElement>('[role="tablist"]')!;
    const panel = target.querySelector<HTMLElement>('[role="tabpanel"]')!;
    const press = (key: string) => {
      list.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
      flushSync();
    };
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-session");
    press("ArrowRight");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-git");
    expect(panel.getAttribute("aria-labelledby")).toBe("action-tab-git");
    expect(document.activeElement?.id).toBe("action-tab-git");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.getAttribute("tabindex")).toBe("0");
    press("End");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-freeman");
    expect(document.activeElement?.id).toBe("action-tab-freeman");
    press("ArrowRight");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-session");
    expect(document.activeElement?.id).toBe("action-tab-session");
    press("ArrowLeft");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-freeman");
    press("Home");
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-session");
  });

  it("TOP ページではセッション作成タブを除いた順でキーボード移動する", async () => {
    const { target } = renderDialog({ sessionID: "" });
    const list = target.querySelector<HTMLElement>('[role="tablist"]')!;
    list.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
    flushSync();
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("action-tab-freeman");
    expect(document.activeElement?.id).toBe("action-tab-freeman");
  });

  it("Freeman設定タブでSkillsを選ぶとURL入力になり、skill_install を送る", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Freeman設定");
    expect(target.querySelector("#action-config-content")).not.toBeNull();
    expect(target.querySelector("#action-skill-url")).toBeNull();
    const skillsRadio = target.querySelector<HTMLInputElement>('input[name="freeman-action"][value="skills"]')!;
    skillsRadio.click();
    flushSync();
    expect(target.querySelector("#action-config-content")).toBeNull();
    const urlInput = target.querySelector<HTMLInputElement>("#action-skill-url")!;
    expect(urlInput).not.toBeNull();
    urlInput.value = "https://github.com/example/skills/tree/main/pdf";
    urlInput.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    click(target, "実行");
    await settle();
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("freeman.skill_install");
    expect(sent.params).toEqual({ url: "https://github.com/example/skills/tree/main/pdf", cwd: "/work" });
  });

  it("Freeman設定タブでconfig.jsonを選ぶと設定内容を入力し、config アクションを送る", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Freeman設定");
    const content = target.querySelector<HTMLTextAreaElement>("#action-config-content")!;
    expect(content).not.toBeNull();
    content.value = "DBHub MCP サーバを追加";
    content.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    click(target, "実行");
    await settle();
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("freeman.config");
    expect(sent.params).toEqual({ content: "DBHub MCP サーバを追加", cwd: "/work" });
  });
});

describe("ActionDialog の結果画面", () => {
  it("実行すると結果画面へ切り替わり、実行中は戻るボタンを押せない", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target, dialog } = renderDialog();
    click(target, "Git");
    click(target, "実行");

    // タブと入力フォームは隠れ、進捗だけが表示される。
    expect(target.querySelector('[role="tablist"]')).toBeNull();
    expect(target.querySelector("textarea")).toBeNull();
    expect(target.textContent).toContain("準備中…");

    const back = Array.from(target.querySelectorAll<HTMLButtonElement>("button"))
      .find((item) => item.textContent?.trim() === "戻る");
    expect(back).toBeDefined();
    expect(back!.disabled).toBe(true);
    back!.click();
    flushSync();
    // 実行中は「戻る」で画面が戻らない。
    expect(target.querySelector('[role="tablist"]')).toBeNull();
    expect(target.textContent).toContain("準備中…");

    // 実行中は「閉じる」で閉じられない（ダイアログは開いたまま）。
    click(target, "閉じる");
    expect(dialog.open).toBe(true);
    // 右上の × とバックドロップも塞ぐ。
    expect(target.querySelector('button[aria-label="閉じる"].btn-square')).toBeNull();
    const backdrop = target.querySelector<HTMLButtonElement>(".modal-backdrop button")!;
    expect(backdrop.disabled).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    // Esc（cancel イベント）でも閉じない。
    const escape = new Event("cancel", { cancelable: true });
    dialog.dispatchEvent(escape);
    expect(escape.defaultPrevented).toBe(true);
    expect(dialog.open).toBe(true);
    // 開始中の「キャンセル」は開始の POST を中断し、空の結果画面を残さずフォームへ戻る。
    click(target, "キャンセル");
    await settle();
    expect(fetchMock.mock.calls[0][1]?.signal).toBeInstanceOf(AbortSignal);
    expect(fetchMock.mock.calls[0][1]?.signal?.aborted).toBe(true);
    expect(fetchMock.mock.calls.every(([url]) => !String(url).includes("/stop"))).toBe(true);
    expect(target.querySelector('[role="tablist"]')).not.toBeNull();
  });

  it("モデルが返す途中の本文を進捗欄に表示する", async () => {
    // 結果取得のタイマーを次のテストへ残さないよう、fake timer で最後まで進める。
    vi.useFakeTimers();
    // SSE は delta を返して終端する。結果取得は何度走っても安全なよう、常に完了を返す。
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      if (String(input).includes("/events")) {
        return Promise.resolve(sseResponse([
          'event: delta\ndata: {"text":"調べています","event_seq":1}\n\n',
          'event: delta\ndata: {"text":"。少しお待ちください。","event_seq":2}\n\n',
          'event: done\ndata: {}\n\n',
        ]));
      }
      if (String(input).includes("/action-runs/")) {
        return Promise.resolve(response({
          id: "act-20", action: "git.pull", title: "pull", status: "completed", session_id: "temp",
          result_text: "完了", prompt_tokens: 1, completion_tokens: 1, cost_known: true,
        }));
      }
      return Promise.resolve(response({ run_id: "act-20", session_id: "temp", turn_id: "turn-20", token: "tok" }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    click(target, "実行");
    await vi.advanceTimersByTimeAsync(0);
    await settle();
    expect(target.textContent).toContain("調べています。少しお待ちください。");
    await vi.advanceTimersByTimeAsync(150);
    await settle();
    expect(target.textContent).toContain("結果（completed）");
  });

  it("ツール実行に移ると途中本文の表示を切り替える", async () => {
    vi.useFakeTimers();
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      if (String(input).includes("/events")) {
        return Promise.resolve(sseResponse([
          'event: delta\ndata: {"text":"調べています","event_seq":1}\n\n',
          'event: tool\ndata: {"name":"bash","state":"running","event_seq":2}\n\n',
          'event: delta\ndata: {"text":"次の応答","event_seq":3}\n\n',
          'event: done\ndata: {}\n\n',
        ]));
      }
      if (String(input).includes("/action-runs/")) {
        return Promise.resolve(response({
          id: "act-21", action: "git.pull", title: "pull", status: "completed", session_id: "temp",
          result_text: "完了", prompt_tokens: 1, completion_tokens: 1, cost_known: true,
        }));
      }
      return Promise.resolve(response({ run_id: "act-21", session_id: "temp", turn_id: "turn-21", token: "tok" }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    click(target, "実行");
    await vi.advanceTimersByTimeAsync(0);
    await settle();
    expect(target.textContent).toContain("次の応答");
    expect(target.textContent).not.toContain("調べています");
    await vi.advanceTimersByTimeAsync(150);
    await settle();
    expect(target.textContent).toContain("結果（completed）");
  });

  it("完了後に戻ると入力値とタブを復元してフォーム画面へ戻り、再実行できる", async () => {
    vi.useFakeTimers();
    // URL で応答を決め、前のテストから残ったタイマーに影響されないようにする。
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const target = String(input);
      if (target.endsWith("/action-runs")) return Promise.resolve(response({ run_id: "act-10", session_id: "temporary" }));
      if (target.includes("/action-runs/act-10")) return Promise.resolve(response({
        id: "act-10", action: "git.commit_push", title: "commit", status: "completed", session_id: "temporary",
        result_text: "完了しました", result_html: "<p>完了しました</p>",
        prompt_tokens: 10, completion_tokens: 5, cost_known: true,
      }));
      return Promise.resolve(response({ run_id: "act-11", session_id: "temporary" }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ settings: sampleSettings });
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("textarea")!;
    textarea.value = "裏で調べる";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    const effortSelect = target.querySelector<HTMLSelectElement>("#action-effort")!;
    effortSelect.value = "high";
    effortSelect.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();
    click(target, "実行");
    await settle();
    // 結果取得は 150ms 後。fake timer を進めながら表示を待つ。
    await vi.waitFor(() => expect(target.textContent).toContain("結果（completed）"), { timeout: 10000 });
    expect(target.textContent).toContain("結果（completed）");
    expect(target.textContent).toContain("完了しました");
    // 完了後の下部ボタンは「戻る」「閉じる」のみで、「別のアクション」は出さない。
    const buttons = Array.from(target.querySelectorAll<HTMLButtonElement>(".modal-action button"))
      .map((item) => item.textContent?.trim());
    expect(buttons).toEqual(["戻る", "閉じる"]);
    const sentOnce = JSON.parse(String((fetchMock.mock.calls[0] as unknown as [RequestInfo | URL, RequestInit])[1].body));
    expect(sentOnce.reasoning_effort).toBe("high");

    click(target, "戻る");
    expect(target.querySelector('[role="tablist"]')).not.toBeNull();
    // タブ・入力値・Thinking Level を実行前のまま復元する。
    const selectedTab = target.querySelector<HTMLButtonElement>('[role="tab"][aria-selected="true"]')!;
    expect(selectedTab.textContent?.trim()).toBe("Git");
    expect(target.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("裏で調べる");
    expect(target.querySelector<HTMLSelectElement>("#action-effort")!.value).toBe("high");
    expect(target.textContent).not.toContain("結果（completed）");

    // 結果を破棄して同じ入力値で再実行できる。
    click(target, "実行");
    await settle();
    const postCalls = fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/action-runs"));
    expect(postCalls).toHaveLength(2);
    const resent = JSON.parse(String((postCalls[1] as unknown as [RequestInfo | URL, RequestInit])[1].body));
    expect(resent.params.description).toBe("裏で調べる");
    expect(resent.reasoning_effort).toBe("high");
  });

  it("セッション作成は POST 成功から2秒後に新セッションへ移動する", async () => {
    vi.useFakeTimers();
    const navigate = vi.fn();
    const fetchMock = vi.fn().mockResolvedValueOnce(response({ run_id: "act-20", session_id: "created" }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ settings: sampleSettings, navigate });
    click(target, "作成して開く");
    await settle();

    expect(target.querySelector('[role="tablist"]')).toBeNull();
    expect(target.textContent).toContain("新しいセッションを作成しました。2秒後に移動します。");
    // セッション作成の結果画面には下部の「戻る」「閉じる」を出さない。
    expect(target.querySelectorAll(".modal-action button")).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1999);
    expect(navigate).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(navigate).toHaveBeenCalledWith("/sessions/created");
  });

  it("セッション作成の実行中は準備中を表示して下部ボタンを出さない", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "作成して開く");
    await settle();
    expect(target.querySelector('[role="tablist"]')).toBeNull();
    expect(target.textContent).toContain("準備中…");
    expect(target.querySelectorAll(".modal-action button")).toHaveLength(0);
  });

  it("セッション作成の失敗は結果画面にエラーを出し、戻るとフォーム画面へ戻る", async () => {
    const navigate = vi.fn();
    const fetchMock = vi.fn().mockResolvedValueOnce(response({ error: "作成できませんでした" }, 500));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ navigate });
    const summary = target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="summary"]')!;
    summary.click();
    flushSync();
    click(target, "作成して開く");
    await settle();
    expect(target.textContent).toContain("作成できませんでした");
    expect(target.querySelector('[role="tablist"]')).toBeNull();
    // 失敗時は遷移せず、戻る／閉じるを出す。
    expect(navigate).not.toHaveBeenCalled();
    const buttons = Array.from(target.querySelectorAll<HTMLButtonElement>(".modal-action button"))
      .map((item) => item.textContent?.trim());
    expect(buttons).toEqual(["戻る", "閉じる"]);
    click(target, "戻る");
    expect(target.querySelector('[role="tablist"]')).not.toBeNull();
    expect(target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="summary"]')!.checked).toBe(true);
  });

  it("セッション作成の結果画面で閉じると2秒後の自動遷移は行わない", async () => {
    vi.useFakeTimers();
    const navigate = vi.fn();
    const fetchMock = vi.fn().mockResolvedValueOnce(response({ run_id: "act-40", session_id: "created" }));
    vi.stubGlobal("fetch", fetchMock);
    const { target, component } = renderDialog({ navigate });
    click(target, "作成して開く");
    await settle();
    expect(target.textContent).toContain("新しいセッションを作成しました。2秒後に移動します。");
    target.querySelector<HTMLButtonElement>('button[aria-label="閉じる"]')!.click();
    flushSync();
    await vi.advanceTimersByTimeAsync(2000);
    expect(navigate).not.toHaveBeenCalled();
    // 開き直しても旧タイマーで遷移しない。
    component.open();
    flushSync();
    await vi.advanceTimersByTimeAsync(2000);
    expect(navigate).not.toHaveBeenCalled();
  });

  it("結果画面から閉じて開き直すとフォーム画面から始め、入力値は初期化される", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target, component, dialog } = renderDialog({ settings: sampleSettings });
    const summary = target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="summary"]')!;
    summary.click();
    flushSync();
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("textarea")!;
    textarea.value = "裏で調べる";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    const effortSelect = target.querySelector<HTMLSelectElement>("#action-effort")!;
    effortSelect.value = "high";
    effortSelect.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();
    click(target, "実行");
    expect(target.querySelector('[role="tablist"]')).toBeNull();

    // 実行中は閉じられないので、キャンセルしてから閉じる。
    click(target, "キャンセル");
    await settle();
    click(target, "閉じる");
    expect(dialog.open).toBe(false);
    component.open();
    flushSync();
    expect(dialog.open).toBe(true);

    // フォーム画面の初期タブ（セッション作成）から始まる。
    const selectedTab = target.querySelector<HTMLButtonElement>('[role="tab"][aria-selected="true"]')!;
    expect(selectedTab.textContent?.trim()).toBe("セッション作成");
    expect(target.querySelector<HTMLInputElement>('input[name="session-inherit"][value="none"]')!.checked).toBe(true);
    click(target, "Git");
    expect(target.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("");
    expect(target.querySelector<HTMLSelectElement>("#action-model")!.value).toBe("1");
    expect(target.querySelector<HTMLSelectElement>("#action-effort")!.value).toBe("medium");
  });

  it("実行中のキャンセルはターンの停止 API を CSRF 付きで呼ぶ", async () => {
    vi.useFakeTimers();
    const events = response({}, 200);
    Object.defineProperty(events, "body", {
      value: {
        getReader: () => ({
          read: vi.fn().mockResolvedValue({ done: true, value: undefined }),
          cancel: vi.fn().mockResolvedValue(undefined),
        }),
      },
    });
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(response({ run_id: "act-60", session_id: "temporary", turn_id: "turn-60", token: "token", seq: 1 }))
      .mockResolvedValueOnce(events)
      .mockResolvedValueOnce(response({}, 204));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    target.querySelector<HTMLInputElement>('input[value="git.pull"]')!.click();
    flushSync();
    click(target, "実行");
    await settle();
    click(target, "キャンセル");
    await settle();

    const stopCalls = fetchMock.mock.calls.filter(([url]) => String(url).includes("/turns/turn-60/stop"));
    expect(stopCalls).toHaveLength(1);
    expect(stopCalls[0][1]).toMatchObject({ method: "POST", headers: { "X-CSRF-Token": "csrf" } });
  });

  it("セッション作成の2秒は POST 成功時点から数える", async () => {
    vi.useFakeTimers();
    const navigate = vi.fn();
    let resolvePost!: (value: FetchResponse) => void;
    const postPromise = new Promise<FetchResponse>((resolve) => { resolvePost = resolve; });
    const fetchMock = vi.fn().mockReturnValueOnce(postPromise);
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ navigate });
    click(target, "作成して開く");
    await settle();
    await vi.advanceTimersByTimeAsync(500);
    expect(navigate).not.toHaveBeenCalled();
    expect(target.textContent).toContain("準備中…");

    resolvePost(response({ run_id: "act-50", session_id: "created" }));
    await settle();
    expect(target.textContent).toContain("新しいセッションを作成しました。2秒後に移動します。");
    await vi.advanceTimersByTimeAsync(1999);
    expect(navigate).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(navigate).toHaveBeenCalledWith("/sessions/created");
  });

  it("running 中は戻るボタンが無効で、押してもフォーム画面へ戻らない", async () => {
    const fetchMock = vi.fn((url: string) => {
      if (String(url).includes("/turns/")) return new Promise<FetchResponse>(() => {});
      return Promise.resolve(response({ run_id: "act-70", session_id: "temporary", turn_id: "turn-70", token: "" }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("textarea")!;
    textarea.value = "調べる";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    click(target, "実行");
    await settle();

    expect(target.textContent).toContain("キャンセル");
    const back = Array.from(target.querySelectorAll<HTMLButtonElement>(".modal-action button"))
      .find((item) => item.textContent?.trim() === "戻る");
    expect(back).toBeDefined();
    expect(back!.disabled).toBe(true);
    back!.click();
    flushSync();
    expect(target.querySelector('[role="tablist"]')).toBeNull();
  });

  it("failed の結果は error_text を結果画面に表示する", async () => {
    vi.useFakeTimers();
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(response({ run_id: "act-80", session_id: "temporary" }))
      .mockResolvedValue(response({
        id: "act-80", action: "git.pull", title: "pull", status: "failed", session_id: "temporary",
        error_text: "失敗しました", prompt_tokens: 0, completion_tokens: 0, cost_known: true,
      }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    target.querySelector<HTMLInputElement>('input[value="git.pull"]')!.click();
    flushSync();
    click(target, "実行");
    await settle();
    await vi.advanceTimersByTimeAsync(150);
    await settle();
    expect(target.textContent).toContain("結果（failed）");
    expect(target.textContent).toContain("失敗しました");
  });

  it("結果画面を閉じた後に実行応答が届いても再表示しない", async () => {
    let resolvePost!: (value: FetchResponse) => void;
    const postPromise = new Promise<FetchResponse>((resolve) => { resolvePost = resolve; });
    const fetchMock = vi.fn().mockReturnValueOnce(postPromise);
    vi.stubGlobal("fetch", fetchMock);
    const { target, component } = renderDialog();
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("textarea")!;
    textarea.value = "調べる";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    click(target, "実行");
    click(target, "閉じる");
    resolvePost(response({ run_id: "act-90", session_id: "temporary" }));
    await settle();
    component.open();
    flushSync();
    // 再オープンではフォーム画面の初期状態から始まる。
    expect(target.querySelector('[role="tablist"]')).not.toBeNull();
    expect(target.textContent).not.toContain("結果（");
  });
});

describe("入力欄の Ctrl+Enter 実行", () => {
  const pressEnter = (el: HTMLElement, init: KeyboardEventInit = {}) => {
    el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...init }));
    flushSync();
  };

  const setValue = (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
    el.value = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
  };

  it("Git タブの入力欄で Ctrl+Enter を押すと実行する", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("#action-commit-description")!;
    setValue(textarea, "変更をまとめる");
    pressEnter(textarea, { ctrlKey: true });
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("git.commit_push");
    expect(sent.params).toMatchObject({ cwd: "/work", description: "変更をまとめる" });
  });

  it("worktree タブの説明欄で Ctrl+Enter を押すと実行する", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "worktree");
    const textarea = target.querySelector<HTMLTextAreaElement>("#action-worktree-description")!;
    setValue(textarea, "作業用");
    pressEnter(textarea, { ctrlKey: true });
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("git.worktree");
    expect(sent.params).toMatchObject({ repo_dir: "/work", dest_dir: "", description: "作業用" });
  });

  it("Freeman設定タブの config.json 欄で Ctrl+Enter を押すと実行する", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Freeman設定");
    const textarea = target.querySelector<HTMLTextAreaElement>("#action-config-content")!;
    setValue(textarea, "{}");
    pressEnter(textarea, { ctrlKey: true });
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("freeman.config");
    expect(sent.params).toEqual({ content: "{}", cwd: "/work" });
  });

  it("Freeman設定タブの Skills URL 欄で Cmd+Enter を押すと実行する", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    click(target, "Freeman設定");
    target.querySelector<HTMLInputElement>('input[name="freeman-action"][value="skills"]')!.click();
    flushSync();
    const urlInput = target.querySelector<HTMLInputElement>("#action-skill-url")!;
    setValue(urlInput, "https://github.com/example/skills/tree/main/pdf");
    pressEnter(urlInput, { metaKey: true });
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const sent = JSON.parse(String(fetchMock.mock.calls[0][1].body));
    expect(sent.action).toBe("freeman.skill_install");
    expect(sent.params).toEqual({ url: "https://github.com/example/skills/tree/main/pdf", cwd: "/work" });
  });

  it("セッション作成タブや修飾キーなしの Enter では実行しない", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog();
    const targetDir = target.querySelector<HTMLInputElement>("#action-target-dir")!;
    pressEnter(targetDir, { ctrlKey: true });
    await settle();
    expect(fetchMock).not.toHaveBeenCalled();
    click(target, "Git");
    const textarea = target.querySelector<HTMLTextAreaElement>("#action-commit-description")!;
    pressEnter(textarea);
    await settle();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("TOP ページの Git タブ入力欄でも Ctrl+Enter で実行する", async () => {
    const fetchMock = vi.fn().mockReturnValue(new Promise(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ sessionID: "", cwd: "/top-work" });
    const textarea = target.querySelector<HTMLTextAreaElement>("#action-commit-description")!;
    setValue(textarea, "TOPから実行");
    pressEnter(textarea, { ctrlKey: true });
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [startURL, startInit] = fetchMock.mock.calls[0];
    expect(String(startURL)).toBe("/action-runs");
    const sent = JSON.parse(String(startInit.body));
    expect(sent.action).toBe("git.commit_push");
    expect(sent.params).toMatchObject({ cwd: "/top-work", description: "TOPから実行" });
  });
});

describe("TOP ページからのアクション", () => {
  it("セッション作成タブを出さず、Git から始まり親なしの API で実行・結果取得する", async () => {
    vi.useFakeTimers();
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(response({ run_id: "act-top", session_id: "temporary" }))
      .mockResolvedValue(response({
        id: "act-top", action: "git.commit_push", title: "commit", status: "completed", session_id: "temporary",
        result_text: "完了しました", result_html: "<p>完了しました</p>",
        prompt_tokens: 0, completion_tokens: 0, cost_known: true,
      }));
    vi.stubGlobal("fetch", fetchMock);
    const { target } = renderDialog({ sessionID: "", cwd: "/top-work", settings: sampleSettings });

    const tabs = Array.from(target.querySelectorAll('[role="tab"]')).map((tab) => tab.textContent?.trim());
    expect(tabs).toEqual(["Git", "worktree", "Freeman設定"]);
    expect(target.querySelector('[role="tab"][aria-selected="true"]')?.textContent?.trim()).toBe("Git");

    click(target, "実行");
    await settle();
    await vi.advanceTimersByTimeAsync(150);
    await settle();

    const [startURL, startInit] = fetchMock.mock.calls[0];
    expect(String(startURL)).toBe("/action-runs");
    expect(startInit).toMatchObject({ method: "POST" });
    expect(JSON.parse(String(startInit?.body))).toMatchObject({
      action: "git.commit_push",
      params: { cwd: "/top-work" },
    });
    expect(fetchMock.mock.calls.some(([url]) => String(url) === "/action-runs/act-top")).toBe(true);
    expect(target.textContent).toContain("結果（completed）");
    expect(target.textContent).toContain("完了しました");
  });
});
