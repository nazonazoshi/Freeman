import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import ApiTokenOptions, { type ApiTokenOptionsInitialData } from "./ApiTokenOptions.svelte";

const mounted: unknown[] = [];

function renderApi(data: Partial<ApiTokenOptionsInitialData>) {
  const target = document.createElement("div");
  document.body.append(target);
  const full: ApiTokenOptionsInitialData = {
    configured: false,
    from_env: false,
    issued_token: "",
    notice: "",
    base_path: "",
    csrf_token: "token-1",
    ...data,
  };
  const component = mount(ApiTokenOptions, { target, props: { data: full } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

describe("ApiTokenOptions", () => {
  it("未設定状態から発行 API を呼び、トークンを1回表示して設定済みへ切り替える", async () => {
    const issued = "a".repeat(64);
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          configured: true,
          from_env: false,
          issued_token: issued,
          notice: "API トークンを発行しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderApi({ configured: false, from_env: false, base_path: "/base" });
    expect(target.textContent).toContain("未設定（API 無効）");
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.querySelector("code.select-all")?.textContent).toBe(issued);
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/api/issue", {
      method: "POST",
      headers: { Accept: "application/json", "X-CSRF-Token": "token-1" },
    });
    expect(target.textContent).toContain("設定済み");
    expect(target.textContent).toContain("API トークンを発行しました。");
    expect(target.textContent).toContain("トークンを無効化");
  });

  it("設定済み状態から無効化 API を呼び、issued_token と configured をクリアする", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          configured: false,
          from_env: false,
          issued_token: "",
          notice: "API トークンを無効化しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderApi({
      configured: true,
      from_env: false,
      issued_token: "b".repeat(64),
      base_path: "/base",
    });

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("API トークンを無効化しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/api/token", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ action: "clear" }),
    });
    expect(target.querySelector("code.select-all")).toBeNull();
    expect(target.textContent).toContain("未設定（API 無効）");
    expect(target.textContent).toContain("トークンを発行");
  });

  it("発行 API のエラーを error Alert で表示する", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "環境変数が優先です。" }), { status: 403 }),
      ),
    );

    const target = renderApi({ configured: false, from_env: false });
    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      const alert = target.querySelector('[data-toast] [role="alert"]');
      expect(alert?.className).toContain("alert-error");
      expect(alert?.textContent).toContain("環境変数が優先です。");
    });
  });

  it("環境変数由来状態: バッジ・注意文が出て両フォームとも無い", () => {
    const target = renderApi({ configured: true, from_env: true });
    expect(target.textContent).toContain("環境変数 FREEMAN_API_TOKEN で設定済み（画面の値より優先）");
    expect(target.querySelector("form")).toBeNull();
  });
});
