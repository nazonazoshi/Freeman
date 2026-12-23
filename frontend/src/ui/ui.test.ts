import { createRawSnippet, flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import Alert from "./Alert.svelte";
import Badge from "./Badge.svelte";
import Button from "./Button.svelte";
import CardTitle from "./CardTitle.svelte";
import Dialog from "./Dialog.svelte";
import Input from "./Input.svelte";
import Join from "./Join.svelte";
import List from "./List.svelte";
import Table from "./Table.svelte";
import ToastItem from "./ToastItem.svelte";

const mounted: unknown[] = [];

function render(component: never, props: Record<string, unknown>) {
  const target = document.createElement("div");
  document.body.append(target);
  const instance = mount(component, { target, props: props as never });
  mounted.push(instance);
  flushSync();
  return target;
}

function textSnippet(text: string) {
  return createRawSnippet(() => ({
    render: () => `<span>${text}</span>`,
  }));
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
});

describe("Button", () => {
  it("tone が btn-primary クラスになり onclick が呼ばれる", () => {
    const onclick = vi.fn();
    const target = render(Button as never, {
      tone: "primary",
      onclick,
      children: textSnippet("送信"),
    });
    const button = target.querySelector("button");
    expect(button?.className).toContain("btn-primary");
    expect(button?.textContent).toContain("送信");
    button?.click();
    expect(onclick).toHaveBeenCalledTimes(1);
  });
});

describe("Badge", () => {
  it("tone が badge クラスになる", () => {
    const target = render(Badge as never, {
      tone: "info",
      children: textSnippet("実行中"),
    });
    const badge = target.querySelector("span");
    expect(badge?.className).toContain("badge-info");
    expect(badge?.className).toContain("badge-soft");
    expect(badge?.textContent).toContain("実行中");
  });
});

describe("Alert", () => {
  it("role=alert と tone クラスが付く", () => {
    const target = render(Alert as never, {
      tone: "error",
      children: textSnippet("失敗しました"),
    });
    const alert = target.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert?.className).toContain("alert-error");
    expect(alert?.textContent).toContain("失敗しました");
  });
});

describe("ToastItem", () => {
  it("固定領域に tone 付きのトーストを出し、閉じるボタンで onclose を呼ぶ", () => {
    const onclose = vi.fn();
    const target = render(ToastItem as never, {
      message: "保存しました",
      tone: "error",
      onclose,
    });
    const toast = target.querySelector("[data-toast]");
    expect(toast).not.toBeNull();
    expect(toast?.className).toContain("fixed");
    const alert = toast?.querySelector('[role="alert"]');
    expect(alert?.className).toContain("alert-error");
    expect(alert?.textContent).toContain("保存しました");
    target.querySelector<HTMLButtonElement>('button[aria-label="通知を閉じる"]')?.click();
    expect(onclose).toHaveBeenCalledTimes(1);
  });

  it("message が空なら何も出さない", () => {
    const target = render(ToastItem as never, { message: "" });
    expect(target.querySelector("[data-toast]")).toBeNull();
  });
});

describe("Input", () => {
  it("value が表示される", () => {
    const target = render(Input as never, { value: "こんにちは" });
    const input = target.querySelector("input");
    expect(input?.value).toBe("こんにちは");
    expect(input?.className).toContain("input");
  });
});

describe("CardTitle", () => {
  it("card-title クラスと id が付く", () => {
    const target = render(CardTitle as never, {
      id: "title-1",
      class: "text-base",
      children: textSnippet("見出し"),
    });
    const heading = target.querySelector("h2");
    expect(heading?.id).toBe("title-1");
    expect(heading?.className).toContain("card-title");
    expect(heading?.className).toContain("text-base");
    expect(heading?.textContent).toContain("見出し");
  });
});

describe("Join", () => {
  it("join クラスが付く", () => {
    const target = render(Join as never, {
      class: "w-full",
      children: textSnippet("中身"),
    });
    const div = target.querySelector("div");
    expect(div?.className).toContain("join");
    expect(div?.className).toContain("w-full");
    expect(div?.textContent).toContain("中身");
  });
});

describe("List", () => {
  it("panel と dataAttrs が付く", () => {
    const target = render(List as never, {
      panel: true,
      class: "max-h-80",
      dataAttrs: { "data-model-list": "" },
      children: textSnippet("行"),
    });
    const list = target.querySelector("ul");
    expect(list?.className).toContain("list");
    expect(list?.className).toContain("panel");
    expect(list?.className).toContain("max-h-80");
    expect(list?.hasAttribute("data-model-list")).toBe(true);
  });
});

describe("Table", () => {
  it("table-sm と sr-only の caption が付く", () => {
    const target = render(Table as never, {
      caption: "状態",
      children: textSnippet("表"),
    });
    const table = target.querySelector("table");
    expect(table?.className).toContain("table");
    expect(table?.className).toContain("table-sm");
    expect(table?.querySelector("caption")?.className).toContain("sr-only");
    expect(table?.querySelector("caption")?.textContent).toBe("状態");
  });
});

describe("Input size", () => {
  it("size が input-sm クラスになる", () => {
    const target = render(Input as never, { value: "", size: "sm" });
    const input = target.querySelector("input");
    expect(input?.className).toContain("input-sm");
  });

  it("joinItem が join-item クラスになる", () => {
    const target = render(Input as never, { value: "", joinItem: true });
    const input = target.querySelector("input");
    expect(input?.className).toContain("join-item");
  });
});

describe("Dialog", () => {
  it("native dialog として描画されタイトル・本文が表示される", () => {
    const target = render(Dialog as never, {
      title: "確認",
      titleId: "confirm-title",
      open: true,
      children: textSnippet("本文"),
    });
    const dialog = target.querySelector("dialog");
    expect(dialog).not.toBeNull();
    expect(dialog?.hasAttribute("open")).toBe(true);
    expect(dialog?.getAttribute("aria-labelledby")).toBe("confirm-title");
    expect(target.textContent).toContain("確認");
    expect(target.textContent).toContain("本文");
  });
});
