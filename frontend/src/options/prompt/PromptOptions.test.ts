import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import PromptOptions from "./PromptOptions.svelte";

const mounted: unknown[] = [];

function renderPrompt(data: Record<string, string>) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(PromptOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

describe("PromptOptions", () => {
  it("見出し・notice・textarea 初期値・ナビが出る", () => {
    const target = renderPrompt({
      system_prompt_append: "回答は日本語で行う。",
      notice: "システムプロンプトの追記を保存しました。",
      base_path: "/base",
      csrf_token: "token-1",
    });

    expect(target.textContent).toContain("システムプロンプトへの追記");
    expect(target.textContent).toContain("組み込みのプロンプトの末尾に");
    expect(target.textContent).toContain("システムプロンプトの追記を保存しました。");
    expect(target.querySelector('[data-toast] [role="alert"]')).not.toBeNull();
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();

    const textarea = target.querySelector<HTMLTextAreaElement>('textarea[name="system_prompt_append"]');
    expect(textarea?.value).toBe("回答は日本語で行う。");
    expect(textarea?.getAttribute("placeholder")).toBe("例: 回答は日本語で行う。");

    expect(target.textContent).toContain("追加の指示");
    expect(target.textContent).toContain("追記を保存");
    expect(target.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/base/options/prompt");
  });

  it("送信時に JSON API を呼び出し、保存後の値と notice を反映する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          system_prompt_append: "新しい指示",
          notice: "システムプロンプトの追記を保存しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderPrompt({
      system_prompt_append: "古い指示",
      notice: "",
      base_path: "/base",
      csrf_token: "token-1",
    });

    const textarea = target.querySelector<HTMLTextAreaElement>("textarea")!;
    textarea.value = "  新しい指示  ";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("システムプロンプトの追記を保存しました。");
    });

    expect(fetchMock).toHaveBeenCalledWith("/base/options/prompt", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ system_prompt_append: "  新しい指示  " }),
    });
    expect(textarea.value).toBe("新しい指示");
  });

  it("失敗時はエラー Alert を出し、入力値を保持する", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "20,000 文字以内にしてください。" }), { status: 422 }),
      ),
    );

    const target = renderPrompt({
      system_prompt_append: "元の入力",
      notice: "",
      base_path: "",
      csrf_token: "token-1",
    });

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.querySelector('[data-toast] [role="alert"]')?.textContent).toContain("20,000 文字以内にしてください。");
    });
    expect(target.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("元の入力");
  });

  it("トーストの閉じるボタンで通知を消す", () => {
    const target = renderPrompt({
      system_prompt_append: "",
      notice: "システムプロンプトの追記を保存しました。",
      base_path: "",
      csrf_token: "token-1",
    });
    expect(target.querySelector('[data-toast]')).not.toBeNull();
    target.querySelector<HTMLButtonElement>('[data-toast] button[aria-label="通知を閉じる"]')!.click();
    flushSync();
    expect(target.querySelector('[data-toast]')).toBeNull();
  });

  it("notice が空なら Alert を出さない", () => {
    const target = renderPrompt({
      system_prompt_append: "",
      notice: "",
      base_path: "",
      csrf_token: "token-1",
    });
    expect(target.querySelector('[data-toast] [role="alert"]')).toBeNull();
  });
});
