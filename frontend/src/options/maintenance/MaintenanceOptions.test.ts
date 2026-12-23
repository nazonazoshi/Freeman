import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import MaintenanceOptions from "./MaintenanceOptions.svelte";

const mounted: unknown[] = [];

function renderMaintenance(data: Record<string, unknown>) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(MaintenanceOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

function trashItem(n: number, overrides: Record<string, unknown> = {}) {
  return {
    id: `id-${n}`,
    title: `セッション ${n}`,
    deleted_at_label: "2026-01-02 15:04",
    auto_delete_label: "2026-02-01 15:04",
    cwd: `/work/${n}`,
    ...overrides,
  };
}

function statsWith(overrides: Record<string, unknown> = {}) {
  return {
    trashed_sessions: 2,
    db_file_bytes_label: "1.5 KiB",
    retention: { max_sessions_per_cwd: 50, trash_retention_days: 30 },
    ...overrides,
  };
}

function baseData(overrides: Record<string, unknown> = {}) {
  return {
    stats: statsWith(),
    blocked: "",
    notice: "",
    error: "",
    result: null,
    warnings: 0,
    trash_items: [trashItem(1), trashItem(2)],
    trash_total: 2,
    trash_offset: 0,
    has_more: false,
    base_path: "/base",
    csrf_token: "token-1",
    ...overrides,
  };
}

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status });
}

function findButton(target: HTMLElement, text: string): HTMLButtonElement {
  const btn = Array.from(target.querySelectorAll<HTMLButtonElement>("button")).find(
    (b) => b.textContent?.trim() === text,
  );
  if (!btn) throw new Error(`ボタンが見つかりません: ${text}`);
  return btn;
}

function setInputValue(target: HTMLElement, selector: string, value: string): void {
  const input = target.querySelector<HTMLInputElement>(selector)!;
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

describe("MaintenanceOptions", () => {
  it("stats 表示・見出し・確認ダイアログ付きフォームが出る", () => {
    const target = renderMaintenance(baseData());

    expect(target.textContent).toContain("ゴミ箱の片付け");
    expect(target.textContent).toContain("2 件");
    expect(target.textContent).toContain("1.5 KiB");
    expect(target.textContent).toContain("cwdごとに50 件");
    expect(target.textContent).toContain("ゴミ箱は30 日保持");
    expect(target.textContent).toContain("件数と一覧の行数が合わない場合があります");
    expect(target.textContent).toContain("一時セッション（アクション実行用）は一覧には出ませんが");
    expect(target.textContent).toContain("アクション実行結果もゴミ箱の保持期間（既定 30 日）で完全に削除されます");
    expect(target.querySelector("#maintenance-result")).toBeNull();
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();
    expect(target.querySelector("form")?.hasAttribute("data-confirm")).toBe(false);
    expect(target.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe(
      "/base/options/maintenance",
    );
  });

  it("保持設定 0 のとき無制限/手動のみと表示する", () => {
    const target = renderMaintenance(
      baseData({
        stats: statsWith({
          retention: { max_sessions_per_cwd: 0, trash_retention_days: 0 },
        }),
      }),
    );
    expect(target.textContent).toContain("cwdごとに無制限");
    expect(target.textContent).toContain("ゴミ箱は手動のみ保持");
    expect(target.textContent).toContain("0 は無制限");
  });

  it("送信で確認ダイアログを開き、実行するで JSON API を呼んで結果を反映する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      jsonResponse({
        stats: statsWith({ trashed_sessions: 0, db_file_bytes_label: "512 B" }),
        blocked: "",
        notice: "ゴミ箱を片付けました。",
        result: { sessions: 2, orphans: 1, file_bytes_label: "512 B" },
        warnings: 1,
        trash_items: [],
        trash_total: 0,
        trash_offset: 0,
        has_more: false,
      }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    flushSync();

    // 確認前は fetch されない
    expect(fetchMock).not.toHaveBeenCalled();
    const okBtn = target.querySelector<HTMLButtonElement>("#maintenance-confirm-ok")!;
    okBtn.click();

    await vi.waitFor(() => {
      expect(target.querySelector("#maintenance-result")).not.toBeNull();
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/maintenance", {
      method: "POST",
      headers: { Accept: "application/json", "X-CSRF-Token": "token-1" },
    });
    expect(target.textContent).toContain("0 件");
    expect(target.textContent).toContain("ゴミ箱を片付けました。");
    expect(target.textContent).toContain("1 件を処理できませんでした");
  });

  it("409 応答は warning Alert と disabled ボタンにする", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "ターンを実行中は片付けられません。" }), { status: 409 }),
      ),
    );

    const target = renderMaintenance(baseData());
    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    flushSync();
    target.querySelector<HTMLButtonElement>("#maintenance-confirm-ok")!.click();

    await vi.waitFor(() => {
      const alert = target.querySelector('[role="alert"]');
      expect(alert?.className).toContain("alert-warning");
      expect(alert?.textContent).toContain("ターンを実行中は片付けられません。");
    });
    expect(target.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true);
  });

  it("blocked 時は warning Alert と disabled ボタン", () => {
    const target = renderMaintenance(baseData({ blocked: "ターンを実行中のため実行できません。" }));
    const alert = target.querySelector('[role="alert"]');
    expect(alert?.className).toContain("alert-warning");
    expect(target.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true);
    // blocked でも復元ボタンは無効化しない
    expect(findButton(target, "復元").disabled).toBe(false);
  });

  it("パネル順序が stats→run→trash→result である", () => {
    const target = renderMaintenance(
      baseData({
        result: { sessions: 1, orphans: 0, file_bytes_label: "512 B" },
      }),
    );
    const html = target.innerHTML;
    const idx = (id: string) => html.indexOf(`id="${id}"`);
    expect(idx("maintenance-stats")).toBeGreaterThan(-1);
    expect(idx("maintenance-stats")).toBeLessThan(idx("maintenance-run"));
    expect(idx("maintenance-run")).toBeLessThan(idx("maintenance-trash"));
    expect(idx("maintenance-trash")).toBeLessThan(idx("maintenance-result"));
  });

  it("ゴミ箱一覧が初期20件表示され、もっと見るで追記される", async () => {
    const first = Array.from({ length: 20 }, (_, i) => trashItem(i + 1));
    const second = Array.from({ length: 5 }, (_, i) => trashItem(i + 21));
    const fetchMock = vi.fn(async (url: string) => {
      if (url === "/base/options/maintenance?trash_offset=20") {
        return jsonResponse({
          ...baseData(),
          trash_items: second,
          trash_total: 25,
          trash_offset: 20,
          has_more: false,
        });
      }
      throw new Error(`想定外の URL: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(
      baseData({ trash_items: first, trash_total: 25, trash_offset: 0, has_more: true }),
    );
    expect(target.querySelectorAll("#maintenance-trash tbody tr").length).toBe(20);
    expect(target.textContent).toContain("全25件中 1〜20件");
    // タイトルが空の行は ID を出す
    expect(target.textContent).toContain("セッション 1");

    findButton(target, "もっと見る").click();

    await vi.waitFor(() => {
      expect(target.querySelectorAll("#maintenance-trash tbody tr").length).toBe(25);
    });
    expect(fetchMock).toHaveBeenCalledWith(
      "/base/options/maintenance?trash_offset=20",
      expect.objectContaining({ method: "GET" }),
    );
    expect(target.textContent).toContain("全25件中 1〜25件");
    expect(target.textContent).toContain("セッション 25");
    // 追記後は has_more=false でもっと見るボタンが消える
    expect(Array.from(target.querySelectorAll("button")).some((b) => b.textContent?.includes("もっと見る"))).toBe(
      false,
    );
  });

  it("タイトルが空のゴミ箱行は ID を表示する", () => {
    const target = renderMaintenance(
      baseData({ trash_items: [trashItem(9, { title: "" })], trash_total: 1 }),
    );
    expect(target.textContent).toContain("id-9");
  });

  it("自動削除予定日の列を表示し、未設定の行は手動のみと表示する", () => {
    const target = renderMaintenance(
      baseData({
        trash_items: [
          trashItem(1, { auto_delete_label: "2026-02-01 15:04" }),
          trashItem(2, { auto_delete_label: "" }),
        ],
        trash_total: 2,
      }),
    );
    const headers = Array.from(target.querySelectorAll("#maintenance-trash thead th")).map(
      (th) => th.textContent?.trim(),
    );
    expect(headers).toContain("自動削除予定日");
    const rows = Array.from(target.querySelectorAll("#maintenance-trash tbody tr")).map(
      (tr) => tr.textContent ?? "",
    );
    expect(rows[0]).toContain("2026-02-01 15:04");
    expect(rows[1]).toContain("なし（手動のみ）");
  });

  it("復元: preview で evict_count>0 のとき確認ダイアログを経て POST restore し一覧を更新する", async () => {
    const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
      if (url === "/base/options/maintenance/restore-preview?id=id-1") {
        return jsonResponse({ evict_count: 3, target_cwd: "/work/1" });
      }
      if (url === "/base/options/maintenance/restore" && init?.method === "POST") {
        return jsonResponse({
          stats: statsWith({ trashed_sessions: 1 }),
          trash_items: [trashItem(2)],
          trash_total: 1,
          trash_offset: 0,
          has_more: false,
          notice: "セッションを復元しました。",
        });
      }
      throw new Error(`想定外の URL: ${url} ${init?.method}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    findButton(target, "復元").click();

    await vi.waitFor(() => {
      const dialog = target.querySelector<HTMLDialogElement>("#maintenance-restore-dialog");
      expect(dialog?.hasAttribute("open") || dialog?.open).toBe(true);
    });
    expect(target.textContent).toContain("同じ作業フォルダの古いセッション 3 件がゴミ箱へ移ります");
    // 確認前は POST restore されない
    expect(fetchMock.mock.calls.some((c) => String(c[0]).endsWith("/restore"))).toBe(false);

    target.querySelector<HTMLButtonElement>("#maintenance-restore-confirm-ok")!.click();

    await vi.waitFor(() => {
      expect(target.textContent).toContain("セッションを復元しました。");
    });
    const restoreCall = fetchMock.mock.calls.find((c) => String(c[0]).endsWith("/restore"));
    expect(restoreCall?.[1]).toEqual(
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ id: "id-1" }),
      }),
    );
    // 一覧は応答の先頭20件で再描画される（件数表示の「セッション 1 件」と区切るため行単位で見る）
    const rowTexts = Array.from(target.querySelectorAll("#maintenance-trash tbody tr")).map(
      (tr) => tr.textContent ?? "",
    );
    expect(rowTexts.some((t) => t.includes("セッション 1"))).toBe(false);
    expect(rowTexts.some((t) => t.includes("セッション 2"))).toBe(true);
  });

  it("復元: preview で evict_count=0 のとき確認なしで即 POST restore される", async () => {
    const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
      if (url.startsWith("/base/options/maintenance/restore-preview")) {
        return jsonResponse({ evict_count: 0, target_cwd: "/work/1" });
      }
      if (url === "/base/options/maintenance/restore" && init?.method === "POST") {
        return jsonResponse({
          stats: statsWith({ trashed_sessions: 1 }),
          trash_items: [trashItem(2)],
          trash_total: 1,
          trash_offset: 0,
          has_more: false,
          notice: "セッションを復元しました。",
        });
      }
      throw new Error(`想定外の URL: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    findButton(target, "復元").click();

    await vi.waitFor(() => {
      expect(target.textContent).toContain("セッションを復元しました。");
    });
    expect(fetchMock.mock.calls.some((c) => String(c[0]).endsWith("/restore"))).toBe(true);
    const dialog = target.querySelector<HTMLDialogElement>("#maintenance-restore-dialog");
    expect(dialog?.hasAttribute("open") || dialog?.open).toBeFalsy();
  });

  it("保持設定を保存すると POST retention が正しい body で呼ばれ stats が更新される", async () => {
    const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
      if (url === "/base/options/maintenance/retention" && init?.method === "POST") {
        return jsonResponse({
          stats: statsWith({
            trashed_sessions: 3,
            retention: { max_sessions_per_cwd: 10, trash_retention_days: 7 },
          }),
          retention: { max_sessions_per_cwd: 10, trash_retention_days: 7 },
          notice: "保持設定を保存しました。",
          trash_items: [trashItem(1, { auto_delete_label: "2026-01-09 15:04" })],
          trash_total: 1,
          trash_offset: 0,
          has_more: false,
        });
      }
      throw new Error(`想定外の URL: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    setInputValue(target, "#maintenance-retention-max", "10");
    setInputValue(target, "#maintenance-retention-days", "7");
    expect(findButton(target, "保存する").className).toContain("btn-primary");
    findButton(target, "保存する").click();

    await vi.waitFor(() => {
      expect(target.textContent).toContain("保持設定を保存しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/maintenance/retention", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ max_sessions_per_cwd: 10, trash_retention_days: 7 }),
    });
    expect(target.textContent).toContain("cwdごとに10 件");
    expect(target.textContent).toContain("ゴミ箱は7 日保持");
    expect(target.textContent).toContain("3 件");
    // 保存で予定日表示も応答の一覧へ差し替わる（決定事項 11）。
    const rowTexts = Array.from(target.querySelectorAll("#maintenance-trash tbody tr")).map(
      (tr) => tr.textContent ?? "",
    );
    expect(rowTexts.length).toBe(1);
    expect(rowTexts[0]).toContain("2026-01-09 15:04");
  });

  it("保持設定の負値は送信されずエラー表示する", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    setInputValue(target, "#maintenance-retention-max", "-1");
    setInputValue(target, "#maintenance-retention-days", "7");
    findButton(target, "保存する").click();
    flushSync();

    expect(fetchMock).not.toHaveBeenCalled();
    const alert = target.querySelector('[data-toast] [role="alert"]');
    expect(alert?.className).toContain("alert-error");
    expect(alert?.textContent).toContain("0以上の整数");
  });

  it("保持設定のサーバエラー（422）はエラー領域に表示する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      jsonResponse({ error: "保持設定が不正です。" }, 422),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderMaintenance(baseData());
    setInputValue(target, "#maintenance-retention-max", "10");
    setInputValue(target, "#maintenance-retention-days", "7");
    findButton(target, "保存する").click();

    await vi.waitFor(() => {
      const alert = target.querySelector('[data-toast] [role="alert"]');
      expect(alert?.className).toContain("alert-error");
      expect(alert?.textContent).toContain("保持設定が不正です。");
    });
  });
});
