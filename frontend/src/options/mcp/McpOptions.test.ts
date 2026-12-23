import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import McpOptions from "./McpOptions.svelte";

const mounted: unknown[] = [];

function renderMcp(data: Record<string, unknown>) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(McpOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

function baseData(overrides: Record<string, unknown> = {}) {
  return {
    notice: "",
    base_path: "/base",
    csrf_token: "token-1",
    mcp: {
      servers: [
        {
          name: "docs",
          transport: "http",
          target: "https://example.com/mcp",
          enabled: true,
          state_label: "使用可能",
          state_tone: "info",
          cached_tools: 2,
          published_tools: 1,
          cached: true,
          stale: true,
          last_error: "",
          pending_restart: false,
          enabled_action: "/options/mcp/docs/enabled",
        },
        {
          name: "local",
          transport: "stdio",
          target: "npx",
          enabled: false,
          state_label: "未反映",
          state_tone: "ghost",
          cached_tools: 0,
          published_tools: 0,
          cached: false,
          stale: false,
          last_error: "接続に失敗しました",
          pending_restart: true,
          enabled_action: "/options/mcp/local/enabled",
        },
      ],
      counts: { published: 1, cached: 2, dropped: 1 },
      max_tools: 1,
      config_changed: true,
      error: "致命的な失敗",
      last_refresh: { at_label: "2026-01-02 15:04:05", lines: ["docs: 成功（1 件）", "local: 失敗（接続エラー）"] },
      always_public_tools: 1,
    },
    ...overrides,
  };
}

describe("McpOptions", () => {
  it("見出し・notice・件数・サーバ行・状態バッジ・警告が出る", () => {
    const target = renderMcp(baseData({ notice: "MCP サーバへ接続し、ツール一覧を更新しました。次に開始するターンから使えます。" }));

    expect(target.textContent).toContain("MCP サーバの設定");
    expect(target.textContent).toContain("MCP サーバへ接続し、ツール一覧を更新しました。次に開始するターンから使えます。");
    expect(target.querySelector('[data-toast] [role="alert"]')?.className).toContain("alert-success");

    expect(target.textContent).toContain("MCP サーバ");
    expect(target.textContent).toContain("常時公開 1 / MCP検索対象 1 / キャッシュ 2");
    expect(target.textContent).toContain("config.json を読み直し");
    expect(target.textContent).toContain("件数は現在の config.json の tools 節と MCP 一覧に基づきます");
    expect(target.textContent).toContain("実行中のセッションは開始時のスナップショットを使うため、表示と異なる場合があります");

    // config_changed / error / dropped の警告（トーストは上の 1 つだけなので、常設の警告だけを数える）
    const alerts = Array.from(target.querySelectorAll('[role="alert"]')).filter(
      (alert) => !alert.closest("[data-toast]"),
    );
    expect(alerts[0]?.className).toContain("alert-warning");
    expect(alerts[0]?.textContent).toContain("config.json が変更されています。「最新の状態に更新」で MCP のツール一覧を反映してください。MCP 以外の設定は「言語と設定」（オプション）で新しいセッションへ反映できます。");
    expect(alerts[1]?.className).toContain("alert-error");
    expect(alerts[1]?.textContent).toContain("致命的な失敗");
    expect(alerts[2]?.className).toContain("alert-warning");
    expect(alerts[2]?.textContent).toContain("mcp.max_tools（1 件）を超えたため、1 件が検索対象から外れています。");

    // サーバ行
    const rows = target.querySelectorAll("tbody tr");
    expect(rows.length).toBe(2);
    expect(rows[0].textContent).toContain("docs");
    expect(rows[0].textContent).toContain("https://example.com/mcp");
    expect(rows[0].textContent).toContain("http");
    expect(rows[0].textContent).toContain("キャッシュが古い");
    expect(rows[0].textContent).not.toContain("「最新の状態に更新」で反映");
    expect(rows[0].textContent).toContain("使用可能");
    expect(Array.from(rows[0].querySelectorAll(".badge")).some((b) => b.className.includes("badge-info"))).toBe(true);
    expect(rows[0].textContent).toContain("1 / 2");
    expect(rows[0].textContent).toContain("有効");
    expect(rows[0].textContent).toContain("無効にする");

    expect(rows[1].textContent).toContain("local");
    expect(rows[1].textContent).toContain("npx");
    expect(rows[1].textContent).toContain("未反映");
    expect(rows[1].textContent).toContain("「最新の状態に更新」で反映");
    expect(rows[1].textContent).toContain("—");
    expect(rows[1].textContent).toContain("接続に失敗しました");
    expect(rows[1].textContent).toContain("有効にする");
    expect(rows[1].querySelector(".text-error")?.textContent).toBe("接続に失敗しました");

    expect(target.querySelector("caption")?.textContent).toBe("MCP サーバの状態");
    expect(target.querySelector("table")?.className).toContain("table-sm");

    const navLink = target.querySelector('a[aria-current="page"]');
    expect(navLink?.getAttribute("href")).toBe("/base/options/mcp");
  });

  it("有効/無効トグルで JSON API を呼び、応答の mcp と notice を反映する", async () => {
    const updatedMcp = baseData().mcp as Record<string, unknown>;
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          notice: "MCP サーバを無効にしました。",
          mcp: {
            ...updatedMcp,
            servers: [
              {
                ...(updatedMcp.servers as Record<string, unknown>[])[0],
                enabled: false,
                pending_restart: true,
              },
              (updatedMcp.servers as Record<string, unknown>[])[1],
            ],
          },
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMcp(baseData());
    const forms = Array.from(target.querySelectorAll("form"));
    expect(forms.length).toBe(3);
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();

    forms[0].dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("MCP サーバを無効にしました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/mcp/docs/enabled", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ enabled: false }),
    });
    expect(forms[0].textContent).toContain("有効にする");
  });

  it("更新フォーム・直近結果・注意枠が出て、更新完了でボタンが復帰する", async () => {
    let resolveFetch!: (value: Response) => void;
    const fetchMock = vi.fn().mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveFetch = resolve;
        }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMcp(baseData());
    const refreshForm = Array.from(target.querySelectorAll("form"))[2];
    const button = refreshForm.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(button.textContent).toContain("最新の状態に更新");
    expect(button.disabled).toBe(false);

    refreshForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    flushSync();
    expect(button.disabled).toBe(true);
    expect(button.textContent).toContain("更新中…");

    resolveFetch(
      new Response(
        JSON.stringify({ notice: "更新完了しました。", mcp: baseData().mcp }),
        { status: 200 },
      ),
    );
    await vi.waitFor(() => {
      expect(target.textContent).toContain("更新完了しました。");
    });
    expect(button.disabled).toBe(false);
    expect(button.textContent).toContain("最新の状態に更新");
    expect(target.textContent).toContain("直近の「最新の状態に更新」（2026-01-02 15:04:05）");
    expect(target.textContent).toContain("注意（実行権限と自動実行）");
  });

  it("更新失敗時は error Alert を出し、GET /options/mcp を再取得して同期する", async () => {
    const synced = baseData().mcp as Record<string, unknown>;
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: "接続できませんでした。" }), { status: 502 }))
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            notice: "",
            mcp: { ...synced, error: "最新の失敗理由" },
            base_path: "/base",
            csrf_token: "token-1",
          }),
          { status: 200 },
        ),
      );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMcp(baseData());
    const refreshForm = Array.from(target.querySelectorAll("form"))[2];
    refreshForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));

    await vi.waitFor(() => {
      expect(target.textContent).toContain("接続できませんでした。");
      expect(target.textContent).toContain("最新の失敗理由");
    });
    expect(fetchMock).toHaveBeenNthCalledWith(2, "/base/options/mcp", {
      method: "GET",
      cache: "no-store",
      headers: { Accept: "application/json" },
    });
    expect(refreshForm.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(false);
  });

  it("サーバが無ければ空状態を出し、件数に常時公開を含めない", () => {
    const data = baseData();
    (data.mcp as Record<string, unknown>).servers = [];
    (data.mcp as { always_public_tools: number }).always_public_tools = 0;
    (data.mcp as { counts: Record<string, number> }).counts = { published: 0, cached: 0, dropped: 0 };
    (data.mcp as Record<string, unknown>).config_changed = false;
    (data.mcp as Record<string, unknown>).error = "";
    (data.mcp as Record<string, unknown>).last_refresh = null;
    const target = renderMcp(data);

    expect(target.textContent).toContain("mcp.servers が未設定です。config.json にサーバを追加してください。");
    expect(target.querySelector("table")).toBeNull();
    expect(target.textContent).toContain("MCP検索対象 0 / キャッシュ 0");
    expect(target.textContent).not.toContain("常時公開");
    expect(target.textContent).not.toContain("直近の「最新の状態に更新」");
    expect(target.querySelector('[role="alert"]')).toBeNull();
  });

  it("MCP が null なら Panel を出さず、notice のみ出す", () => {
    const target = renderMcp({
      notice: "保存しました",
      mcp: null,
      base_path: "",
      csrf_token: "token-1",
    });

    expect(target.textContent).toContain("MCP サーバの設定");
    expect(target.textContent).toContain("保存しました");
    expect(target.querySelector("section#mcp")).toBeNull();
    expect(target.querySelector("table")).toBeNull();
  });
});
