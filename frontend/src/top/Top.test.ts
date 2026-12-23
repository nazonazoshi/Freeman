import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import ConfirmDialog from "../ui/ConfirmDialog.svelte";
import Top, { type TopGroup, type TopInitialData } from "./Top.svelte";

const mounted: unknown[] = [];
// トップ画面にはアクションダイアログの [role="tab"] も乗るため、作業ディレクトリのタブだけを ID で絞る。
const cwdTabSelector = '[id^="cwd-tab-"]';

function group(overrides: Partial<TopGroup> = {}): TopGroup {
  return {
    id: "0",
    path: "/tmp/proj-a",
    has_path: true,
    label: "proj-a",
    running: true,
    rows: [
      {
        id: "s1",
        title: "実行中セッション",
        updated_at_label: "3分前",
        running: true,
        children: [
          {
            id: "c1",
            display_title: "調査",
            preset: "上位サブ",
            updated_at_label: "5分前",
            running: true,
          },
        ],
      },
      {
        id: "s2",
        title: "待機中セッション",
        updated_at_label: "1時間前",
        running: false,
        children: [],
      },
    ],
    ...overrides,
  };
}

function renderTop(overrides: Partial<TopInitialData> = {}) {
  const target = document.createElement("div");
  document.body.append(target);
  const data: TopInitialData = {
    groups: [
      group(),
      group({
        id: "1",
        path: "/tmp/proj-b",
        label: "proj-b",
        running: false,
        rows: [
          {
            id: "s3",
            title: "別プロジェクトのセッション",
            updated_at_label: "たった今",
            running: false,
            children: [],
          },
        ],
      }),
    ],
    default_cwd: "/tmp/proj-a",
    default_selection: {
      provider: "openrouter",
      model: "beta/model",
      options: [
        { index: 0, provider: "opencode-go", id: "alpha/model", selected: false },
        { index: 1, provider: "openrouter", id: "beta/model", selected: true },
      ],
    },
    settings: null,
    notice: "",
    base_path: "/base",
    csrf_token: "token-1",
    ...overrides,
  };
  const component = mount(Top, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

beforeEach(() => {
  localStorage.clear();
  // EventSource 未定義環境でも落ちないことを固定する (SSE ガード)。
  vi.stubGlobal("EventSource", undefined);
});

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("Top", () => {
  it("グループ/タブ/パネル・現在タブの aria-selected・フォーム契約が出る", () => {
    const target = renderTop();

    // h1 は 1 つだけ (Svelte 側で描く)。
    expect(target.querySelectorAll("h1").length).toBe(1);
    expect(target.querySelector("h1")?.textContent).toContain("Freeman");

    const tabs = target.querySelectorAll(cwdTabSelector);
    expect(tabs.length).toBe(2);
    expect(tabs[0].getAttribute("aria-selected")).toBe("true");
    expect(tabs[0].getAttribute("id")).toBe("cwd-tab-0");
    expect(tabs[0].getAttribute("aria-controls")).toBe("cwd-panel-0");
    expect(tabs[1].getAttribute("aria-selected")).toBe("false");
    expect(tabs[0].textContent).toContain("proj-a");

    const panel0 = target.querySelector<HTMLElement>("#cwd-panel-0")!;
    const panel1 = target.querySelector<HTMLElement>("#cwd-panel-1")!;
    expect(panel0.getAttribute("role")).toBe("tabpanel");
    expect(panel0.hasAttribute("hidden")).toBe(false);
    expect(panel1.hasAttribute("hidden")).toBe(true);
    expect(panel0.textContent).toContain("/tmp/proj-a");
    expect(panel0.textContent).toContain("実行中セッション");
    expect(panel0.textContent).toContain("3分前");

    // cwd フォーム (POST /sessions) と初期値。パネル内の新規ボタン用フォームと区別するため #cwd-input を含むフォームを見る。
    const cwdInput = target.querySelector<HTMLInputElement>("#cwd-input")!;
    const cwdForm = cwdInput.closest("form")!;
    expect(cwdForm.getAttribute("action")).toBe("/base/sessions");
    expect(cwdForm.method.toLowerCase()).toBe("post");
    expect(cwdInput.value).toBe("/tmp/proj-a");
    expect(cwdInput.id).toBe("cwd-input");
    expect(cwdForm.querySelector<HTMLInputElement>('input[name="_csrf_token"]')?.value).toBe("token-1");
    expect(cwdForm.textContent).toContain("セッションを開始");
    expect(target.querySelector("#cwd-browse")?.textContent).toContain("参照");
    expect(target.querySelector("#cwd-browse")?.getAttribute("aria-haspopup")).toBe("dialog");
    expect(target.querySelector("#cwd-browse")?.getAttribute("aria-controls")).toBe("dir-picker");

    // 既定モデルフォーム。
    const modelForm = target.querySelector<HTMLFormElement>('form[action="/base/default-model"]')!;
    const select = modelForm.querySelector<HTMLSelectElement>('select[name="default_model_index"]')!;
    expect(select).not.toBeNull();
    expect(select.value).toBe("1");
    const option = select.querySelector('option[value="1"]')!;
    expect(option.getAttribute("title")).toBe("beta/model / openrouter");
    expect(option.textContent).toContain("beta/model / openrouter");
    expect(modelForm.querySelector<HTMLInputElement>('input[name="_csrf_token"]')?.value).toBe("token-1");
    expect(modelForm.textContent).toContain("既定モデルを保存");
  });

  it("実行中行のスピナー表示 (DTO running) とタブの tab-running", () => {
    const target = renderTop();
    const running = target.querySelector<HTMLElement>('[data-session-id="s1"]')!;
    expect(running.querySelector<HTMLElement>(".session-running")?.hasAttribute("hidden")).toBe(false);
    expect(running.querySelector<HTMLElement>(".session-idle")?.hasAttribute("hidden")).toBe(true);

    const idle = target.querySelector<HTMLElement>('[data-session-id="s2"]')!;
    expect(idle.querySelector<HTMLElement>(".session-running")?.hasAttribute("hidden")).toBe(true);
    expect(idle.querySelector<HTMLElement>(".session-idle")?.hasAttribute("hidden")).toBe(false);

    const tabs = target.querySelectorAll(cwdTabSelector);
    expect(tabs[0].querySelector<HTMLElement>(".tab-running")?.hasAttribute("hidden")).toBe(false);
    expect(tabs[1].querySelector<HTMLElement>(".tab-running")?.hasAttribute("hidden")).toBe(true);
  });

  it("削除フォームの action/data-confirm・子の折りたたみと preset バッジ", () => {
    const target = renderTop();
    const form = target.querySelector<HTMLFormElement>('form[action="/base/sessions/s1/delete"]')!;
    expect(form).not.toBeNull();
    expect(form.method.toLowerCase()).toBe("post");
    expect(form.getAttribute("data-confirm")).toBe(
      "このセッションを削除して trash へ移します。よろしいですか？",
    );
    expect(form.querySelector<HTMLInputElement>('input[name="_csrf_token"]')?.value).toBe("token-1");

    const children = target.querySelector<HTMLElement>('[data-subagent-children="s1"]')!;
    expect(children.querySelector("details")).not.toBeNull();
    expect(children.textContent).toContain("サブエージェント 1 件");
    const childLink = children.querySelector('a[href="/base/sessions/c1"]')!;
    expect(childLink.textContent).toContain("調査");
    expect(childLink.textContent).toContain("上位サブ");
    expect(childLink.textContent).toContain("5分前 · 実行中");
    expect(children.querySelector('[data-subagent-badge]')).not.toBeNull();
    expect(children.querySelector('[data-subagent-preset]')?.textContent).toContain("上位サブ");
  });

  it("cwd グループの一括削除フォームと確認文言", () => {
    const target = renderTop();
    const form = target.querySelector<HTMLFormElement>('form[action="/base/sessions/delete-cwd"]')!;
    expect(form).not.toBeNull();
    expect(form.method.toLowerCase()).toBe("post");
    expect(form.getAttribute("data-confirm")).toBe(
      "「/tmp/proj-a」のセッションをすべて削除して trash へ移します。よろしいですか？",
    );
    expect(form.querySelector<HTMLInputElement>('input[name="_csrf_token"]')?.value).toBe("token-1");
    expect(form.querySelector<HTMLInputElement>('input[name="cwd"]')?.value).toBe("/tmp/proj-a");
    const button = form.querySelector("button")!;
    expect(button.getAttribute("title")).toBe("/tmp/proj-a のセッションをすべて削除");
    expect(button.textContent).toContain("/tmp/proj-a のセッションをすべて削除");

    // cwd が空のまとまりは空文字を送る（見出しは「(作業ディレクトリなし)」）。
    const noPath = renderTop({
      groups: [
        group({
          id: "0",
          path: "(作業ディレクトリなし)",
          has_path: false,
          label: "(作業ディレクトリなし)",
        }),
      ],
    });
    const noPathForm = noPath.querySelector<HTMLFormElement>('form[action="/base/sessions/delete-cwd"]')!;
    expect(noPathForm.querySelector<HTMLInputElement>('input[name="cwd"]')?.value).toBe("");
    expect(noPathForm.getAttribute("data-confirm")).toBe(
      "「(作業ディレクトリなし)」のセッションをすべて削除して trash へ移します。よろしいですか？",
    );
    expect(noPathForm.querySelector("button")?.getAttribute("title")).toBe(
      "(作業ディレクトリなし) のセッションをすべて削除",
    );
  });

  it("cwd グループ削除は確認ダイアログ経由で二段送信する", () => {
    const confirmTarget = document.createElement("div");
    document.body.append(confirmTarget);
    const confirm = mount(ConfirmDialog, { target: confirmTarget });
    mounted.push(confirm);
    flushSync();

    const target = renderTop();
    const form = target.querySelector<HTMLFormElement>('form[action="/base/sessions/delete-cwd"]')!;
    const submits: boolean[] = [];
    const onSubmit = (event: Event) => {
      const submit = event as SubmitEvent;
      submits.push(submit.defaultPrevented);
      submit.preventDefault();
    };
    document.addEventListener("submit", onSubmit);
    try {
      // 1 回目は確認ダイアログが止め、ダイアログに文言を出す。
      form.requestSubmit();
      flushSync();
      expect(submits).toEqual([true]);
      const dialog = document.getElementById("confirm-dialog") as HTMLDialogElement;
      expect(dialog.open).toBe(true);
      expect(document.getElementById("confirm-dialog-message")?.textContent).toBe(
        "「/tmp/proj-a」のセッションをすべて削除して trash へ移します。よろしいですか？",
      );

      // 「実行する」で confirmed を付けて再送信する。
      document.querySelector<HTMLButtonElement>("#confirm-dialog-ok")?.click();
      flushSync();
      expect(submits).toEqual([true, false]);
      expect(form.dataset.confirmed).toBe("1");
    } finally {
      document.removeEventListener("submit", onSubmit);
    }
  });

  it("タブ切替で localStorage 保存と選択パネル表示", () => {
    const target = renderTop();
    const tab1 = target.querySelectorAll(cwdTabSelector)[1] as HTMLButtonElement;
    tab1.click();
    flushSync();

    expect(target.querySelectorAll(cwdTabSelector)[1].getAttribute("aria-selected")).toBe("true");
    expect(target.querySelectorAll(cwdTabSelector)[0].getAttribute("aria-selected")).toBe("false");
    expect(target.querySelector<HTMLElement>("#cwd-panel-1")?.hasAttribute("hidden")).toBe(false);
    expect(target.querySelector<HTMLElement>("#cwd-panel-0")?.hasAttribute("hidden")).toBe(true);
    expect(localStorage.getItem("session-tabs:selected-path")).toBe("/tmp/proj-b");
  });

  it("空状態・notice・既定モデル選択肢なし", () => {
    const target = renderTop({
      groups: [],
      notice: "既定モデルを保存しました。",
      default_selection: { provider: "", model: "", options: [] },
    });
    expect(target.textContent).toContain("まだセッションがありません。新しいセッションから開始してください。");
    expect(target.textContent).toContain("既定モデルを保存しました。");
    expect(target.querySelector(cwdTabSelector)).toBeNull();
    expect(target.querySelector('select[name="default_model_index"]')).toBeNull();
    expect(target.textContent).toContain("既定にできるモデルがありません。");
    const link = target.querySelector('a[href="/base/options/providers"]')!;
    expect(link.textContent).toContain("オプション");
  });

  it("dir-picker の開閉と項目選択 (fetch モック)", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ path: "/tmp/proj-a", parent: "/tmp", directories: ["alpha", "beta"] }),
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ path: "/tmp/proj-a/alpha", parent: "/tmp/proj-a", directories: [] }),
      });
    vi.stubGlobal("fetch", fetchMock);

    const target = renderTop();
    const browse = target.querySelector<HTMLButtonElement>("#cwd-browse")!;
    browse.click();
    flushSync();
    await vi.waitFor(() => {
      expect(target.querySelector("#dir-picker")?.textContent).toContain("alpha");
    });
    flushSync();

    expect(String(fetchMock.mock.calls[0][0])).toContain("/base/directories");
    const dialog = target.querySelector<HTMLDialogElement>("#dir-picker")!;
    expect(dialog).not.toBeNull();
    expect(dialog.textContent).toContain("作業ディレクトリを選ぶ");
    expect(dialog.textContent).toContain("/tmp/proj-a");
    expect(dialog.textContent).toContain("alpha");

    // サブディレクトリをクリックするとその配下を読み直す。
    const alphaButton = [...dialog.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("alpha"),
    )!;
    alphaButton.click();
    flushSync();
    await vi.waitFor(() => {
      expect(String(fetchMock.mock.calls[1]?.[0] ?? "")).toContain(
        encodeURIComponent("/tmp/proj-a/alpha"),
      );
      expect(target.querySelector("#dir-picker")?.textContent).toContain("/tmp/proj-a/alpha");
    });
    flushSync();

    // 「このディレクトリを選ぶ」で cwd へ書き戻して閉じる。
    const selectButton = [...dialog.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("このディレクトリを選ぶ"),
    )!;
    selectButton.click();
    flushSync();
    const cwdInput = target.querySelector<HTMLInputElement>("#cwd-input")!;
    expect(cwdInput.value).toBe("/tmp/proj-a/alpha");
  });

  it("EventSource 未定義環境でも落ちない (SSE ガード)", () => {
    expect(typeof EventSource).toBe("undefined");
    expect(() => renderTop()).not.toThrow();
  });

  it("ヘッダーのアクションボタンでアクションダイアログを開き、セッション作成タブを出さない", () => {
    const button = document.createElement("button");
    button.id = "top-action-open";
    document.body.append(button);
    const target = renderTop();

    button.click();
    flushSync();

    const dialog = target.querySelector<HTMLDialogElement>("#action-dialog")!;
    expect(dialog.open).toBe(true);
    const tabs = Array.from(dialog.querySelectorAll('[role="tab"]')).map((tab) => tab.textContent?.trim());
    expect(tabs).toEqual(["Git", "worktree", "Freeman設定"]);
    expect(dialog.querySelector('[role="tab"][aria-selected="true"]')?.textContent?.trim()).toBe("Git");
  });
});
