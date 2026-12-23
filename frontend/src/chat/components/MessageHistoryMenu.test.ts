import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { MessageState } from "../reducer";
import MessageHistoryMenu from "./MessageHistoryMenu.svelte";

const mounted: object[] = [];

function userMessage(key: string, block: { text?: string; html?: string }): MessageState {
  return {
    key,
    seq: 1,
    turn_id: "t1",
    role: "user",
    attachments: [],
    blocks: [{ type: "text", key: `${key}:t`, text: block.text || "", html: block.html || "", markdown: "", streaming: false }],
  };
}

function renderMenu(messages: MessageState[], onSelect = vi.fn()) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(MessageHistoryMenu, { target, props: { messages, onSelect } });
  mounted.push(component);
  flushSync();
  return { target, component, onSelect };
}

function openMenu(target: HTMLElement) {
  target.querySelector<HTMLButtonElement>("#history-open")!.click();
  flushSync();
  return target.querySelector<HTMLElement>("#history-popover")!;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component);
  document.body.replaceChildren();
});

describe("MessageHistoryMenu", () => {
  it("履歴ボタンを押すとボタン直上のポップオーバーメニューが開く", () => {
    const { target } = renderMenu([
      userMessage("u1", { html: "最初 &amp; 質問" }),
      { ...userMessage("a1", { html: "<p>回答</p>" }), role: "assistant" },
      userMessage("u2", { text: "次の質問" }),
    ]);
    const button = target.querySelector<HTMLButtonElement>("#history-open")!;
    expect(target.querySelector("#history-popover")).toBeNull();
    expect(button.getAttribute("aria-haspopup")).toBe("menu");
    expect(button.getAttribute("aria-expanded")).toBe("false");

    const popover = openMenu(target);
    expect(popover.getAttribute("role")).toBe("menu");
    expect(popover.className).toContain("bottom-full");
    expect(popover.className).toContain("absolute");
    expect(button.getAttribute("aria-expanded")).toBe("true");
    const items = [...popover.querySelectorAll<HTMLButtonElement>("#history-list .history-item")];
    expect(items.map((b) => b.textContent?.trim())).toEqual(["次の質問", "最初 & 質問"]);
    expect(items.every((b) => b.getAttribute("role") === "menuitem")).toBe(true);
  });

  it("長いメッセージは省略表示し、選択すると全文を渡して閉じる", () => {
    const longText = "長".repeat(120);
    const { target, onSelect } = renderMenu([userMessage("u1", { text: longText })]);
    const popover = openMenu(target);
    const button = popover.querySelector<HTMLButtonElement>("#history-list .history-item")!;
    expect(button.textContent?.trim()).toBe(`${"長".repeat(80)}…`);
    expect(button.getAttribute("title")).toBe(longText);
    button.click();
    flushSync();
    expect(onSelect).toHaveBeenCalledWith(longText);
    expect(target.querySelector("#history-popover")).toBeNull();
  });

  it("外側クリックと Escape で閉じる", () => {
    const { target } = renderMenu([userMessage("u1", { text: "質問" })]);
    const button = target.querySelector<HTMLButtonElement>("#history-open")!;
    openMenu(target);

    document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    flushSync();
    expect(target.querySelector("#history-popover")).toBeNull();

    openMenu(target);
    const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    document.dispatchEvent(escape);
    flushSync();
    expect(target.querySelector("#history-popover")).toBeNull();
    expect(escape.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(button);
  });

  it("上下キーで履歴を選択し、Enter で取り込んで閉じる", async () => {
    const { target, onSelect } = renderMenu([
      userMessage("u1", { text: "1つ目" }),
      userMessage("u2", { text: "2つ目" }),
      userMessage("u3", { text: "3つ目" }),
    ]);
    const popover = openMenu(target);
    await tick();
    const items = [...popover.querySelectorAll<HTMLButtonElement>("#history-list .history-item")];
    // 入力欄に近い一番下の項目を既定で選択する。
    expect(document.activeElement).toBe(items[2]);
    expect(items[2].className).toContain("bg-surface-700!");

    // 末尾から ArrowDown で先頭へ循環する。
    const down = new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true });
    document.dispatchEvent(down);
    flushSync();
    expect(down.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(items[0]);
    expect(items[0].className).toContain("bg-surface-700!");

    // 先頭から ArrowUp で末尾へ、もう1回で 1 つ上へ移動する。
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
    flushSync();
    expect(document.activeElement).toBe(items[2]);
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
    flushSync();
    expect(document.activeElement).toBe(items[1]);

    const enter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    document.dispatchEvent(enter);
    flushSync();
    expect(enter.defaultPrevented).toBe(true);
    expect(onSelect).toHaveBeenCalledWith("2つ目");
    expect(target.querySelector("#history-popover")).toBeNull();
  });

  it("過去の自分のメッセージが無ければ空表示になる", () => {
    const { target } = renderMenu([]);
    const popover = openMenu(target);
    expect(popover.textContent).toContain("過去の自分のメッセージはありません。");
    expect(popover.querySelector("#history-list")).toBeNull();
  });
});
