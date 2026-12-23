import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import ProvidersOptions, {
  type ProviderProfile,
  type ProvidersOptionsInitialData,
} from "./ProvidersOptions.svelte";

const mounted: unknown[] = [];

function profile(overrides: Partial<ProviderProfile> = {}): ProviderProfile {
  return {
    name: "openrouter",
    default_profile: true,
    default_model: "alpha/model",
    api_key_configured: true,
    api_key_env: "OPENROUTER_API_KEY",
    has_models: true,
    notice: null,
    models: [
      { id: "alpha/model", name: "Alpha", disabled: false, context_tokens_label: "42.1k" },
      { id: "beta/model", name: "", disabled: true, context_tokens_label: "" },
      { id: "gamma/model", name: "Gamma Model", disabled: false, context_tokens_label: "421" },
    ],
    ...overrides,
  };
}

function renderProviders(profiles: ProviderProfile[]) {
  const target = document.createElement("div");
  document.body.append(target);
  const data: ProvidersOptionsInitialData = {
    profiles,
    base_path: "/base",
    csrf_token: "token-1",
  };
  const component = mount(ProvidersOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

function section(target: HTMLElement, name: string): HTMLElement {
  const el = target.querySelector<HTMLElement>(`section[data-provider-name="${name}"]`);
  if (!el) throw new Error(`section ${name} がありません`);
  return el;
}

function typeSearch(input: HTMLInputElement, value: string) {
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

describe("ProvidersOptions", () => {
  it("見出し・バッジ・ナビ・各操作ボタンが出る", () => {
    const target = renderProviders([
      profile(),
      profile({ name: "opencode-go", default_profile: false, api_key_configured: false }),
    ]);

    expect(target.textContent).toContain("プロバイダの設定");
    expect(target.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe(
      "/base/options/providers",
    );
    expect(target.querySelector('input[name="_csrf_token"]')).toBeNull();

    const openrouter = section(target, "openrouter");
    expect(openrouter.textContent).toContain("既定プロファイル");
    expect(openrouter.textContent).toContain("APIキー設定済み");
    expect(openrouter.querySelector('button[value="clear"]')).not.toBeNull();

    const other = section(target, "opencode-go");
    expect(other.textContent).toContain("APIキー未設定");
    expect(other.querySelector('button[value="clear"]')).toBeNull();
  });

  it("API キー保存成功で入力欄をクリアし、対象セクションに notice を出す", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          profile: profile({
            api_key_configured: true,
            notice: { kind: "notice", message: "APIキーを保存しました。" },
          }),
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile({ api_key_configured: false })]);
    const el = section(target, "openrouter");
    const input = el.querySelector<HTMLInputElement>('input[name="api_key"]')!;
    input.value = "sk-secret";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    el.querySelector<HTMLFormElement>("[data-provider-api-key-form]")!.dispatchEvent(
      new Event("submit", { cancelable: true, bubbles: true }),
    );
    await vi.waitFor(() => {
      expect(target.querySelector("[data-toast]")?.textContent).toContain("APIキーを保存しました。");
    });
    // 固定トーストは閉じるボタンで消える。
    target.querySelector<HTMLButtonElement>('[data-toast] button[aria-label="通知を閉じる"]')!.click();
    flushSync();
    expect(target.querySelector("[data-toast]")).toBeNull();
    expect(fetchMock).toHaveBeenCalledWith("/base/options/providers/openrouter/api-key", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ api_key: "sk-secret" }),
    });
    expect(input.value).toBe("");
    expect(el.textContent).toContain("APIキー設定済み");
  });

  it("モデル保存後もフィルタ語が維持される", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          profile: profile({
            models: [
              { id: "alpha/model", name: "Alpha", disabled: false, context_tokens_label: "42.1k" },
              { id: "beta/model", name: "", disabled: true, context_tokens_label: "" },
              { id: "gamma/model", name: "Gamma Model", disabled: false, context_tokens_label: "421" },
            ],
            notice: { kind: "notice", message: "モデルの利用設定を保存しました。" },
          }),
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile()]);
    const el = section(target, "openrouter");
    const filter = el.querySelector<HTMLInputElement>("[data-model-filter]")!;
    typeSearch(filter, "alpha");

    el.querySelector<HTMLFormElement>("[data-provider-models-form]")!.dispatchEvent(
      new Event("submit", { cancelable: true, bubbles: true }),
    );
    await vi.waitFor(() => {
      expect(target.querySelector("[data-toast]")?.textContent).toContain("モデルの利用設定を保存しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/providers/openrouter/models", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ models: ["alpha/model", "gamma/model"] }),
    });
    // リロード無しなのでフィルタが保持される
    expect(filter.value).toBe("alpha");
  });

  it("0 件保存は確認ダイアログを出し、実行するで削除 API を呼ぶ", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          profile: profile({
            has_models: false,
            models: [],
            notice: { kind: "notice", message: "モデルの利用設定を保存しました。" },
          }),
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile()]);
    const el = section(target, "openrouter");
    el.querySelector<HTMLButtonElement>("[data-models-none]")!.click();
    flushSync();

    el.querySelector<HTMLFormElement>("[data-provider-models-form]")!.dispatchEvent(
      new Event("submit", { cancelable: true, bubbles: true }),
    );
    flushSync();
    expect(fetchMock).not.toHaveBeenCalled();

    target.querySelector<HTMLButtonElement>("#provider-models-confirm-ok")!.click();
    await vi.waitFor(() => {
      expect(el.textContent).toContain("モデル一覧は未取得です");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/providers/openrouter/models", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ models: [] }),
    });
  });

  it("API キー未設定のプロバイダは初期状態で閉じ、トグルで開閉できる", () => {
    const target = renderProviders([
      profile({ api_key_configured: true }),
      profile({ name: "opencode-go", default_profile: false, api_key_configured: false }),
    ]);

    const configured = section(target, "openrouter");
    expect(
      configured.querySelector<HTMLInputElement>("[data-provider-toggle]")?.checked,
    ).toBe(true);

    const unconfigured = section(target, "opencode-go");
    // 自前の collapse-arrow で開閉する（シェブロンはタイトル右端）。
    expect(unconfigured.classList.contains("collapse")).toBe(true);
    expect(unconfigured.classList.contains("collapse-arrow")).toBe(true);
    const toggle = unconfigured.querySelector<HTMLInputElement>("[data-provider-toggle]")!;
    expect(toggle.checked).toBe(false);
    expect(toggle.closest(".collapse")?.querySelector(".collapse-title")).not.toBeNull();

    toggle.click();
    flushSync();
    expect(toggle.checked).toBe(true);
  });

  it("表示フィルタで使用中・未使用のモデルだけに絞り込む", () => {
    const target = renderProviders([profile()]);
    const el = section(target, "openrouter");
    const rows = () => [...el.querySelectorAll<HTMLElement>("[data-model-row]")];
    expect(rows().filter((row) => !row.hidden)).toHaveLength(3);

    const filter = el.querySelector<HTMLSelectElement>("[data-model-enabled-filter]")!;
    expect([...filter.options].map((option) => option.textContent?.trim())).toEqual([
      "すべて",
      "使用中",
      "未使用",
    ]);

    filter.value = "enabled";
    filter.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();

    // beta/model は disabled で未チェックなので消える。
    const enabled = rows().filter((row) => !row.hidden);
    expect(enabled).toHaveLength(2);
    expect(enabled.map((row) => row.textContent)).not.toContain("beta/model");
    expect(el.querySelector("[data-model-count]")?.textContent).toContain("表示中 2 件");

    filter.value = "disabled";
    filter.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();

    const disabled = rows().filter((row) => !row.hidden);
    expect(disabled).toHaveLength(1);
    expect(disabled[0].textContent).toContain("beta/model");
    expect(el.querySelector("[data-model-count]")?.textContent).toContain("表示中 1 件");
  });

  it("API キー削除ボタンで action=clear を送り、未設定バッジへ切り替える", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          profile: profile({
            api_key_configured: false,
            notice: { kind: "notice", message: "APIキーを削除しました。" },
          }),
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile({ api_key_configured: true })]);
    const el = section(target, "openrouter");
    const form = el.querySelector<HTMLFormElement>("[data-provider-api-key-form]")!;
    const clearBtn = el.querySelector<HTMLButtonElement>('button[value="clear"]')!;
    const event = new Event("submit", { cancelable: true, bubbles: true });
    Object.defineProperty(event, "submitter", { value: clearBtn });
    form.dispatchEvent(event);

    await vi.waitFor(() => {
      expect(target.querySelector("[data-toast]")?.textContent).toContain("APIキーを削除しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/providers/openrouter/api-key", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ action: "clear" }),
    });
    expect(el.textContent).toContain("APIキー未設定");
    expect(el.querySelector('button[value="clear"]')).toBeNull();
  });

  it("モデル一覧更新ボタンの成功でモデル一覧・チェック状態・notice を反映する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          profile: profile({
            has_models: true,
            models: [
              { id: "sync/model", name: "Synced Model", disabled: false, context_tokens_label: "128k" },
            ],
            notice: { kind: "notice", message: "モデル一覧を更新しました。" },
          }),
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile({ has_models: false, models: [] })]);
    const el = section(target, "openrouter");
    el.querySelector<HTMLButtonElement>("[data-provider-sync-submit]")!.click();

    await vi.waitFor(() => {
      expect(target.querySelector("[data-toast]")?.textContent).toContain("モデル一覧を更新しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/providers/openrouter/sync", {
      method: "POST",
      headers: { Accept: "application/json", "X-CSRF-Token": "token-1" },
    });
    expect(el.textContent).toContain("Synced Model");
    expect(el.querySelector<HTMLInputElement>('input[name="models"]')?.checked).toBe(true);
  });

  it("モデル一覧更新ボタンで sync API を呼び、エラーは固定トーストで表示する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ error: "取得に失敗しました。" }), { status: 502 }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderProviders([profile({ has_models: false, models: [] })]);
    const el = section(target, "openrouter");
    el.querySelector<HTMLButtonElement>("[data-provider-sync-submit]")!.click();

    await vi.waitFor(() => {
      const notice = target.querySelector("[data-toast] [role='alert']")!;
      expect(notice.className).toContain("alert-error");
      expect(notice.textContent).toContain("取得に失敗しました。");
    });
  });
});
