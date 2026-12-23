import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MessageState } from "../reducer";
import Composer from "./Composer.svelte";

type MountedComposer = {
  clearText: () => void;
  getText: () => string;
  focusText: () => void;
  insertText: (value: string) => void;
  insertPath: (path: string) => void;
};

const mounted: MountedComposer[] = [];
// デバウンス（250ms）を超える待ち時間。
const SAVE_DELAY_MS = 300;

function renderComposer(
  draftKey = "chat-draft:session-1",
  extra: { onOpenActions?: () => void; historyMessages?: MessageState[] } = {},
) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(Composer, {
    target,
    props: {
      running: false,
      phaseLabel: "",
      flowLabel: "",
      flowClass: "",
      sending: false,
      injecting: false,
      pendingAttachments: [],
      onSend: vi.fn(),
      onInject: vi.fn(),
      onFollowup: vi.fn(),
      onStop: vi.fn(),
      onUpload: vi.fn(),
      onRemoveAttachment: vi.fn(),
      onOpenActions: extra.onOpenActions || vi.fn(),
      historyMessages: extra.historyMessages || [],
      basePath: "",
      draftKey,
    },
  }) as MountedComposer;
  mounted.push(component);
  flushSync();
  const textarea = target.querySelector<HTMLTextAreaElement>("#composer-text")!;
  return { component, textarea, target };
}

function type(textarea: HTMLTextAreaElement, value: string) {
  textarea.value = value;
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
});

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component);
  document.body.replaceChildren();
  localStorage.clear();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("Composer の下書き保存", () => {
  it("localStorage に保存された下書きを初期表示で復元する", () => {
    localStorage.setItem("chat-draft:session-1", "途中のメッセージ");

    const { textarea } = renderComposer("chat-draft:session-1");

    expect(textarea.value).toBe("途中のメッセージ");
  });

  it("入力内容をデバウンス後に draftKey ごとに保存し、別セッションと混ざらない", () => {
    const { textarea } = renderComposer("chat-draft:session-1");

    type(textarea, "セッション1の下書き");
    // デバウンス中はまだ書き込まれない。
    expect(localStorage.getItem("chat-draft:session-1")).toBeNull();

    vi.advanceTimersByTime(SAVE_DELAY_MS);
    expect(localStorage.getItem("chat-draft:session-1")).toBe("セッション1の下書き");

    const second = renderComposer("chat-draft:session-2");
    expect(second.textarea.value).toBe("");
  });

  it("連続入力では最後の内容だけをデバウンス後に保存する", () => {
    const { textarea } = renderComposer("chat-draft:session-1");

    type(textarea, "あ");
    vi.advanceTimersByTime(100);
    type(textarea, "あい");
    vi.advanceTimersByTime(100);
    type(textarea, "あいう");

    // 入力が続く間はタイマーがリセットされ、まだ書き込まれない。
    expect(localStorage.getItem("chat-draft:session-1")).toBeNull();

    vi.advanceTimersByTime(SAVE_DELAY_MS);
    expect(localStorage.getItem("chat-draft:session-1")).toBe("あいう");
  });

  it("blur 時にデバウンスを待たず保存する", () => {
    const { textarea } = renderComposer("chat-draft:session-1");

    type(textarea, "blur で保存");
    textarea.dispatchEvent(new FocusEvent("blur"));
    flushSync();

    expect(localStorage.getItem("chat-draft:session-1")).toBe("blur で保存");

    // 保留タイマーが残っていても二重保存・古い値の上書きは起きない。
    vi.advanceTimersByTime(SAVE_DELAY_MS);
    expect(localStorage.getItem("chat-draft:session-1")).toBe("blur で保存");
  });

  it("タブが非表示になったときデバウンスを待たず保存する", () => {
    const { textarea } = renderComposer("chat-draft:session-1");

    type(textarea, "タブ切替の下書き");
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    document.dispatchEvent(new Event("visibilitychange"));

    expect(localStorage.getItem("chat-draft:session-1")).toBe("タブ切替の下書き");
  });

  it("pagehide 時にデバウンスを待たず保存する", () => {
    const { textarea } = renderComposer("chat-draft:session-1");

    type(textarea, "離脱時の下書き");
    window.dispatchEvent(new Event("pagehide"));

    expect(localStorage.getItem("chat-draft:session-1")).toBe("離脱時の下書き");
  });

  it("clearText() や空文字入力は即座に localStorage から削除する", () => {
    localStorage.setItem("chat-draft:session-1", "送信予定テキスト");
    const { component, textarea } = renderComposer("chat-draft:session-1");

    component.clearText();
    flushSync();

    expect(textarea.value).toBe("");
    expect(localStorage.getItem("chat-draft:session-1")).toBeNull();

    type(textarea, "再入力");
    vi.advanceTimersByTime(SAVE_DELAY_MS);
    expect(localStorage.getItem("chat-draft:session-1")).toBe("再入力");

    // 空にしたらデバウンスを待たず削除する。
    type(textarea, "");
    expect(localStorage.getItem("chat-draft:session-1")).toBeNull();
  });

  it("localStorage が例外を投げても表示・入力を継続する", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("quota");
    });

    const { textarea } = renderComposer("chat-draft:session-1");
    expect(textarea.value).toBe("");

    type(textarea, "入力継続");
    vi.advanceTimersByTime(SAVE_DELAY_MS);

    expect(textarea.value).toBe("入力継続");
  });
});

describe("Composer のボタン配置とラベル", () => {
  it("入力欄の左は履歴アイコンだけの履歴ボタンで、押すとポップアップが開く", () => {
    const { target, textarea } = renderComposer();
    const history = target.querySelector<HTMLButtonElement>("#history-open")!;
    expect(history).not.toBeNull();
    expect(history.textContent?.trim()).toBe("");
    expect(history.getAttribute("aria-label")).toBe("履歴");
    expect(history.getAttribute("aria-haspopup")).toBe("menu");
    expect(history.querySelector(".icon svg")).not.toBeNull();
    expect(history.compareDocumentPosition(textarea) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    history.click();
    flushSync();
    expect(target.querySelector("#history-popover")).not.toBeNull();
  });

  it("アクションボタンはファイルボタンの左にアイコンのみで置く", () => {
    const onOpenActions = vi.fn();
    const { target } = renderComposer(undefined, { onOpenActions });
    const action = target.querySelector<HTMLButtonElement>("#action-open")!;
    const fileButton = target.querySelector<HTMLButtonElement>("#file-path-open")!;
    expect(action.textContent?.trim()).toBe("");
    expect(action.getAttribute("aria-label")).toBe("アクション");
    expect(action.compareDocumentPosition(fileButton) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    action.click();
    flushSync();
    expect(onOpenActions).toHaveBeenCalledTimes(1);
  });

  it("ファイルパスとファイル添付のボタン名は「ファイル」「添付」", () => {
    const { target } = renderComposer();
    const fileButton = target.querySelector<HTMLButtonElement>("#file-path-open")!;
    const attach = target.querySelector<HTMLLabelElement>("label.btn")!;
    expect(fileButton.textContent?.trim()).toBe("ファイル");
    expect(attach.textContent?.trim()).toBe("添付");
    expect(attach.querySelector("#attachment-input")).not.toBeNull();
  });
});

describe("Composer.insertText", () => {
  it("カーソル位置へ挿入し、長いメッセージの改行もそのまま残す", async () => {
    const { component, textarea } = renderComposer();
    const value = "1行目\n2行目";
    component.insertText(value);
    await Promise.resolve();
    flushSync();
    expect(component.getText()).toBe(value);
    expect(textarea.value).toBe(value);

    type(textarea, "前の文");
    textarea.setSelectionRange("前の文".length, "前の文".length);
    component.insertPath("/tmp/a.txt");
    await Promise.resolve();
    flushSync();
    expect(component.getText()).toBe("前の文 /tmp/a.txt");
    expect(textarea.value).toBe("前の文 /tmp/a.txt");
  });
});
