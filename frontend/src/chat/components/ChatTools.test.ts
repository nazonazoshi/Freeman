import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { sessionMenuState } from "../sessionMenuState.svelte";
import ChatTools from "./ChatTools.svelte";

const mounted: object[] = [];

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component);
  sessionMenuState.open = false;
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("ChatTools", () => {
  it("既存セッションメニューが開いている間は検索・ターン移動ツールバーを隠す", () => {
    const target = document.createElement("div");
    document.body.append(target);
    mounted.push(mount(ChatTools, { target, props: { revision: "r1", onJump: () => {} } }));
    flushSync();

    expect(target.querySelector('[aria-label="会話内を検索"]')).not.toBeNull();
    expect(target.querySelector('[aria-label="前のターンへ"]')).not.toBeNull();

    sessionMenuState.open = true;
    flushSync();
    expect(target.querySelector('[aria-label="会話内を検索"]')).toBeNull();
    expect(target.querySelector('[aria-label="前のターンへ"]')).toBeNull();
    expect(target.querySelector('[aria-label="次のターンへ"]')).toBeNull();

    sessionMenuState.open = false;
    flushSync();
    expect(target.querySelector('[aria-label="会話内を検索"]')).not.toBeNull();
  });

  it("入力欄フォーカス中でも Alt+↑/↓・Alt+@・Alt+/・Alt+R・Alt+O が効く", () => {
    const target = document.createElement("div");
    const conv = document.createElement("div");
    conv.id = "conversation";
    const turn1 = document.createElement("div");
    turn1.setAttribute("data-turn-start", "1");
    turn1.getBoundingClientRect = () => ({ top: 0 } as DOMRect);
    const turn2 = document.createElement("div");
    turn2.setAttribute("data-turn-start", "2");
    turn2.getBoundingClientRect = () => ({ top: 400 } as DOMRect);
    conv.append(turn1, turn2);
    const textarea = document.createElement("textarea");
    textarea.id = "composer-text";
    document.body.append(conv, textarea, target);

    const onJump = vi.fn();
    const onOpenFilePicker = vi.fn();
    const onOpenActions = vi.fn();
    const onToggleHistory = vi.fn();
    mounted.push(mount(ChatTools, {
      target,
      props: { revision: "r1", onJump, onOpenFilePicker, onOpenActions, onToggleHistory },
    }));
    flushSync();

    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", altKey: true, bubbles: true, cancelable: true }));
    expect(onJump).toHaveBeenCalledTimes(1);

    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "@", altKey: true, bubbles: true, cancelable: true }));
    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "@", altKey: true, shiftKey: true, bubbles: true, cancelable: true }));
    expect(onOpenFilePicker).toHaveBeenCalledTimes(2);

    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "/", altKey: true, bubbles: true, cancelable: true }));
    expect(onOpenActions).toHaveBeenCalledTimes(1);

    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "r", altKey: true, bubbles: true, cancelable: true }));
    expect(onToggleHistory).toHaveBeenCalledTimes(1);

    // SessionMenu が無い画面（サブエージェント画面など）では Alt+O を消費しない。
    const menuButton = document.createElement("button");
    let clicked = 0;
    menuButton.id = "session-menu-open";
    menuButton.addEventListener("click", () => { clicked += 1; });
    const withoutMenu = new KeyboardEvent("keydown", { key: "o", altKey: true, bubbles: true, cancelable: true });
    textarea.dispatchEvent(withoutMenu);
    expect(withoutMenu.defaultPrevented).toBe(false);
    expect(clicked).toBe(0);

    // SessionMenu がある画面では Alt+O で開閉ボタンを押す。
    document.body.append(menuButton);
    const withMenu = new KeyboardEvent("keydown", { key: "o", altKey: true, bubbles: true, cancelable: true });
    textarea.dispatchEvent(withMenu);
    expect(withMenu.defaultPrevented).toBe(true);
    expect(clicked).toBe(1);

    // macOS の Option+O は e.key が "ø" になるため、物理キー（e.code）でも判定する。
    const optionO = new KeyboardEvent("keydown", { key: "ø", code: "KeyO", altKey: true, bubbles: true, cancelable: true });
    textarea.dispatchEvent(optionO);
    expect(optionO.defaultPrevented).toBe(true);
    expect(clicked).toBe(2);

    // キーリピートでは開閉しない。
    const repeatO = new KeyboardEvent("keydown", { key: "o", altKey: true, repeat: true, bubbles: true, cancelable: true });
    textarea.dispatchEvent(repeatO);
    expect(repeatO.defaultPrevented).toBe(true);
    expect(clicked).toBe(2);

    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "f", ctrlKey: true, bubbles: true, cancelable: true }));
    flushSync();
    expect(target.querySelector('input[type="search"]')).not.toBeNull();
  });

  it("Alt+[ / Alt+] で同じ cwd の前後のセッションへ移動し、端では移動しない", async () => {
    const fetchMock = vi.fn().mockImplementation(async () => ({
      ok: true,
      json: async () => ({
        groups: [
          { rows: [{ id: "other" }] },
          { rows: [{ id: "prev-id" }, { id: "cur-id" }, { id: "next-id" }] },
        ],
      }),
    }));
    vi.stubGlobal("fetch", fetchMock);

    const onNavigate = vi.fn();
    const target = document.createElement("div");
    document.body.append(target);
    mounted.push(mount(ChatTools, {
      target,
      props: { revision: "r1", onJump: () => {}, basePath: "/app", sessionID: "cur-id", onNavigate },
    }));
    flushSync();

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "[", altKey: true, cancelable: true }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onNavigate).toHaveBeenLastCalledWith("/app/sessions/prev-id");

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "]", altKey: true, cancelable: true }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onNavigate).toHaveBeenLastCalledWith("/app/sessions/next-id");
    expect(fetchMock).toHaveBeenCalledWith("/app/session-list", { headers: { Accept: "application/json" } });

    fetchMock.mockImplementationOnce(async () => ({
      ok: true,
      json: async () => ({ groups: [{ rows: [{ id: "cur-id" }] }] }),
    }));
    onNavigate.mockClear();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "[", altKey: true, cancelable: true }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onNavigate).not.toHaveBeenCalled();
  });
});
