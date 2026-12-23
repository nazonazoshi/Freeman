import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import SubagentOptions, {
  type SubagentOptionsInitialData,
  type SubagentPreset,
} from "./SubagentOptions.svelte";

const mounted: unknown[] = [];

function preset(overrides: Partial<SubagentPreset> = {}): SubagentPreset {
  return {
    name: "上位サブ",
    description: "高性能。難しい実装判断用。",
    provider: "openrouter",
    model: "alpha/model",
    reasoning_effort: "low",
    reasoning_levels: ["low"],
    invalid_selection: false,
    stale_reasoning_effort: false,
    ...overrides,
  };
}

function baseData(overrides: Partial<SubagentOptionsInitialData> = {}): SubagentOptionsInitialData {
  return {
    max_duration_m: 30,
    presets: [preset()],
    groups: [
      {
        provider: "openrouter",
        options: [
          { index: 0, provider: "openrouter", model: "alpha/model", reasoning_levels: ["low"] },
          { index: 1, provider: "openrouter", model: "beta/model", reasoning_levels: ["low", "high"] },
        ],
      },
    ],
    notice: "",
    error: "",
    base_path: "/base",
    csrf_token: "token-1",
    ...overrides,
  };
}

function renderSubagent(data: SubagentOptionsInitialData) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(SubagentOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

function rows(target: HTMLElement): HTMLElement[] {
  return Array.from(target.querySelectorAll<HTMLElement>("[data-preset-row]"));
}

function changeSelect(select: HTMLSelectElement, value: string) {
  select.value = value;
  select.dispatchEvent(new Event("change", { bubbles: true }));
  flushSync();
}

describe("SubagentOptions", () => {
  it("初期行の描画と form の POST 契約が出る", () => {
    const target = renderSubagent(baseData());

    expect(target.textContent).toContain("サブエージェント");
    expect(target.textContent).toContain("モデルプリセット");
    const navLink = target.querySelector('a[aria-current="page"]');
    expect(navLink?.getAttribute("href")).toBe("/base/options/subagent");

    expect(rows(target)).toHaveLength(1);
    const row = rows(target)[0];
    const name = row.querySelector<HTMLInputElement>('input[name="name"]')!;
    expect(name.value).toBe("上位サブ");
    expect(name.getAttribute("maxlength")).toBe("40");
    expect(name.placeholder).toBe("上位サブ");

    const model = row.querySelector<HTMLSelectElement>('select[name="model_index"]')!;
    expect(model.value).toBe("0");
    const firstOption = model.querySelector<HTMLOptionElement>('option[value=""]');
    expect(firstOption?.textContent).toContain("選択してください");
    const group = model.querySelector("optgroup");
    expect(group?.getAttribute("label")).toBe("openrouter");
    expect(model.querySelector<HTMLOptionElement>('option[value="0"]')?.dataset.reasoningLevels).toBe("low");
    expect(model.querySelector('option[value="1"]')?.textContent).toContain("beta/model");

    const effort = row.querySelector<HTMLSelectElement>('select[name="reasoning_effort"]')!;
    expect(effort.value).toBe("low");
    expect(effort.getAttribute("aria-label")).toBe("Thinking Level");
    expect(effort.querySelector('option[value=""]')?.textContent).toContain("親を引き継ぐ");
    expect(effort.querySelector('option[value="low"]')).not.toBeNull();

    const description = row.querySelector<HTMLInputElement>('input[name="description"]')!;
    expect(description.value).toBe("高性能。難しい実装判断用。");
    expect(description.getAttribute("maxlength")).toBe("200");

    const form = target.querySelector<HTMLFormElement>("[data-preset-form]")!;
    expect(form.querySelector('input[name="_csrf_token"]')).toBeNull();

    // 行削除・追加・保存ボタン
    const remove = row.querySelector<HTMLButtonElement>("[data-preset-remove]")!;
    expect(remove.getAttribute("type")).toBe("button");
    expect(remove.className).toContain("text-error");
    expect(remove.textContent).toContain("この行を削除");

    const add = target.querySelector<HTMLButtonElement>("[data-preset-add]")!;
    expect(add.getAttribute("type")).toBe("button");
    expect(add.textContent).toContain("行を追加");

    const save = Array.from(target.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
      b.textContent?.includes("プリセットを保存"),
    )!;
    expect(save.getAttribute("type")).toBe("submit");
    expect(save.className).toContain("btn-primary");
  });

  it("InvalidSelection と Stale の警告文が出る", () => {
    const target = renderSubagent(
      baseData({
        presets: [
          preset({
            name: "旧サブ",
            provider: "gone",
            model: "old/model",
            reasoning_effort: "high",
            reasoning_levels: ["low"],
            invalid_selection: true,
            stale_reasoning_effort: true,
          }),
        ],
      }),
    );
    const row = rows(target)[0];
    const model = row.querySelector<HTMLSelectElement>('select[name="model_index"]')!;
    expect(model.value).toBe("");
    expect(model.querySelector('option[value=""]')?.textContent).toContain(
      "gone / old/model（有効なモデルではありません）",
    );
    expect(target.textContent).toContain(
      "現在のモデルは有効一覧にありません。保存する場合は有効なモデルを選び直してください。",
    );
    expect(target.textContent).toContain(
      "現在の Thinking Level はこのモデルで選べません。保存する場合は選び直してください（触らず保存すると「親を引き継ぐ」になります）。",
    );
  });

  it("行追加で空行が増え、行削除で行が減る", async () => {
    const target = renderSubagent(baseData());
    const add = target.querySelector<HTMLButtonElement>("[data-preset-add]")!;
    add.click();
    flushSync();
    // tick 後のフォーカスまで待つ。
    await Promise.resolve();
    expect(rows(target)).toHaveLength(2);
    const addedRow = rows(target)[1];
    expect(addedRow.querySelector<HTMLInputElement>('input[name="name"]')?.value).toBe("");
    expect(addedRow.querySelector<HTMLInputElement>('input[name="description"]')?.value).toBe("");
    expect(
      addedRow.querySelector<HTMLSelectElement>('select[name="model_index"]')?.value,
    ).toBe("");
    expect(
      addedRow.querySelector<HTMLSelectElement>('select[name="reasoning_effort"]')?.value,
    ).toBe("");
    // happy-dom では focus が効く場合がある。効かなくても次行の存在で代用する。
    const active = document.activeElement;
    if (active && active !== document.body) {
      expect(active).toBe(addedRow.querySelector('input[name="name"]'));
    }

    const remove = rows(target)[0].querySelector<HTMLButtonElement>("[data-preset-remove]")!;
    remove.click();
    flushSync();
    expect(rows(target)).toHaveLength(1);
  });

  it("モデル変更で Thinking Level 選択肢が差し替わり、無効な現在の選択は親引き継ぎへ戻る", () => {
    const target = renderSubagent(
      baseData({
        presets: [preset({ reasoning_effort: "low", reasoning_levels: ["low"] })],
        groups: [
          {
            provider: "openrouter",
            options: [
              { index: 0, provider: "openrouter", model: "alpha/model", reasoning_levels: ["low"] },
              { index: 1, provider: "openrouter", model: "beta/model", reasoning_levels: ["high"] },
            ],
          },
        ],
      }),
    );
    const row = rows(target)[0];
    const model = row.querySelector<HTMLSelectElement>('select[name="model_index"]')!;
    const effort = row.querySelector<HTMLSelectElement>('select[name="reasoning_effort"]')!;
    expect(effort.value).toBe("low");

    // beta/model へ変えると選択肢は high のみになり、low は無効なため空（親引き継ぎ）へ戻る。
    changeSelect(model, "1");
    expect(effort.value).toBe("");
    expect(effort.querySelector('option[value="high"]')).not.toBeNull();
    expect(effort.querySelector('option[value="low"]')).toBeNull();

    // high を選んでから alpha/model へ戻すと、high は無効なため再び空へ戻る。
    effort.value = "high";
    effort.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();
    changeSelect(model, "0");
    expect(effort.value).toBe("");
    expect(effort.querySelector('option[value="low"]')).not.toBeNull();
    expect(effort.querySelector('option[value="high"]')).toBeNull();
  });

  it("Groups が空のとき dashed 枠が出る", () => {
    const target = renderSubagent(baseData({ groups: [] }));
    const empty = target.querySelector("[data-preset-empty]")!;
    expect(empty).not.toBeNull();
    expect(empty.textContent).toContain("選択できるモデルがありません。");
    expect(empty.textContent).toContain(
      "既存のプリセットは削除できますが、保存し直すときは有効なモデルを選び直す必要があります。",
    );
  });

  it("保存時に provider/model を直接 JSON で送り、成功応答で更新する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          max_duration_m: 30,
          presets: [preset({ model: "beta/model", reasoning_effort: "", reasoning_levels: ["low", "high"] })],
          groups: baseData().groups,
          notice: "サブエージェントのプリセットを保存しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderSubagent(baseData());
    const model = rows(target)[0].querySelector<HTMLSelectElement>('select[name="model_index"]')!;
    changeSelect(model, "1");

    target.querySelector("[data-preset-form]")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("サブエージェントのプリセットを保存しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/subagent", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({
        presets: [
          {
            name: "上位サブ",
            provider: "openrouter",
            model: "beta/model",
            reasoning_effort: "low",
            description: "高性能。難しい実装判断用。",
          },
        ],
      }),
    });
  });

  it("422 検証エラー時は編集中の行を保持したまま error Alert を出す", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "description が空です。" }), { status: 422 }),
      ),
    );

    const target = renderSubagent(baseData());
    const desc = rows(target)[0].querySelector<HTMLInputElement>('input[name="description"]')!;
    desc.value = "編集中の説明";
    desc.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    target.querySelector("[data-preset-form]")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.querySelector('[role="alert"]')?.textContent).toContain("description が空です。");
    });
    expect(rows(target)[0].querySelector<HTMLInputElement>('input[name="description"]')?.value).toBe("編集中の説明");
  });

  it("stale な Thinking Level を触らず保存すると空（親を引き継ぐ）を送る", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          max_duration_m: 30,
          presets: [preset({ reasoning_effort: "", stale_reasoning_effort: false })],
          groups: baseData().groups,
          notice: "サブエージェントのプリセットを保存しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderSubagent(
      baseData({
        presets: [
          preset({
            reasoning_effort: "high",
            reasoning_levels: ["low"],
            stale_reasoning_effort: true,
          }),
        ],
      }),
    );

    target.querySelector("[data-preset-form]")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/subagent", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({
        presets: [
          {
            name: "上位サブ",
            provider: "openrouter",
            model: "alpha/model",
            reasoning_effort: "",
            description: "高性能。難しい実装判断用。",
          },
        ],
      }),
    });
  });

  it("notice と error がトーストとして表示される", () => {
    const target = renderSubagent(
      baseData({
        notice: "サブエージェントのプリセットを保存しました。",
        error: "テストエラー",
      }),
    );
    // 固定トーストは 1 つだけ出し、error を notice より優先する。
    const alerts = Array.from(target.querySelectorAll('[data-toast] [role="alert"]'));
    expect(alerts).toHaveLength(1);
    expect(alerts[0].className).toContain("alert-error");
    expect(alerts[0].textContent).toContain("テストエラー");
    expect(alerts[0].textContent).not.toContain("サブエージェントのプリセットを保存しました。");
  });

  it("実行時間上限を単独で POST 保存できる", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          max_duration_m: 60,
          notice: "サブエージェントの実行時間上限を保存しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderSubagent(baseData({ max_duration_m: 30 }));
    const input = target.querySelector<HTMLInputElement>('input[name="max_duration_m"]')!;
    expect(input.value).toBe("30");

    input.value = "60";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    target.querySelector("[data-duration-form]")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("サブエージェントの実行時間上限を保存しました。");
    });
    expect(fetchMock).toHaveBeenCalledWith("/base/options/subagent/max-duration", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ max_duration_m: 60 }),
    });
    expect(input.value).toBe("60");
  });
});
