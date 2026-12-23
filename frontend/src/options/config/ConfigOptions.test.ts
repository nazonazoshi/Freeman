import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import ConfigOptions from "./ConfigOptions.svelte";
import { setLocale } from "../../i18n";

const mounted: unknown[] = [];

function renderConfig(data: Record<string, unknown>) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(ConfigOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  setLocale("ja");
});

describe("ConfigOptions", () => {
  it("未変更の状態・見出し・ボタンが出る", () => {
    const target = renderConfig({
      changed: false,
      blocked: "",
      notice: "",
      error: "",
      base_path: "/base",
      csrf_token: "token-1",
    });

    expect(target.textContent).toContain("言語と設定");
    expect(target.textContent).toContain("config.json に変更はありません。");
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();
    const button = target.querySelector<HTMLButtonElement>('button[type="submit"]');
    expect(button?.textContent).toContain("config.json を再読み込み");
    expect(button?.disabled).toBe(false);
    expect(target.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/base/options/config");
  });

  it("Changed なら変更ありの warning を出す", () => {
    const target = renderConfig({
      changed: true,
      blocked: "",
      notice: "",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });

    const alert = target.querySelector('[role="alert"]');
    expect(alert?.className).toContain("alert-warning");
    expect(target.textContent).toContain("config.json が変更されています");
  });

  it("送信成功で changed と notice を更新する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          changed: false,
          blocked: "",
          notice: "config.json を再読み込みしました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderConfig({
      changed: true,
      blocked: "",
      notice: "",
      error: "",
      base_path: "/base",
      csrf_token: "token-1",
    });

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("config.json を再読み込みしました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/config", {
      method: "POST",
      headers: { Accept: "application/json", "X-CSRF-Token": "token-1" },
    });
    expect(target.textContent).toContain("config.json に変更はありません。");
  });

  it("409 は warning Alert にしてボタンを無効化する", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "実行中のため再読み込みできません。" }), { status: 409 }),
      ),
    );

    const target = renderConfig({
      changed: true,
      blocked: "",
      notice: "",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      const alert = target.querySelector('[role="alert"]');
      expect(alert?.className).toContain("alert-warning");
      expect(alert?.textContent).toContain("実行中のため再読み込みできません。");
    });
    expect(target.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true);
  });

  it("500 は error Alert を出し、ボタンは再試行可能", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "再読み込みできませんでした。" }), { status: 500 }),
      ),
    );

    const target = renderConfig({
      changed: true,
      blocked: "",
      notice: "",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      const alert = target.querySelector('[data-toast] [role="alert"]');
      expect(alert?.className).toContain("alert-error");
      expect(alert?.textContent).toContain("再読み込みできませんでした。");
    });
    expect(target.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(false);
  });

  it("トーストの閉じるボタンで通知を消す", () => {
    const target = renderConfig({
      changed: false,
      blocked: "",
      notice: "config.json を再読み込みしました。",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });
    expect(target.querySelector('[data-toast]')).not.toBeNull();
    target.querySelector<HTMLButtonElement>('[data-toast] button[aria-label="通知を閉じる"]')!.click();
    flushSync();
    expect(target.querySelector('[data-toast]')).toBeNull();
  });

  it("blocked 初期値なら warning Alert と disabled ボタン", () => {
    const target = renderConfig({
      changed: false,
      blocked: "ターンを実行中のため実行できません。",
      notice: "",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });
    const alert = target.querySelector('[role="alert"]');
    expect(alert?.className).toContain("alert-warning");
    expect(alert?.textContent).toContain("ターンを実行中のため実行できません。");
    expect(target.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true);
  });

  it("en ロケールでは英語で描画される", () => {
    setLocale("en");
    const target = renderConfig({
      changed: false,
      locale: "en",
      blocked: "",
      notice: "",
      error: "",
      base_path: "",
      csrf_token: "token-1",
    });
    expect(target.textContent).toContain("Language & settings");
    expect(target.textContent).toContain("config.json");
    expect(target.textContent).toContain("config.json has no changes.");
    expect(target.textContent).toContain("Language");
    expect(target.textContent).toContain("Reload config.json");
    expect(target.querySelector('a[aria-current="page"]')?.textContent).toBe("Language & settings");
  });
});
