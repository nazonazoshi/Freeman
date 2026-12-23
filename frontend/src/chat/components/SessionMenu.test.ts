import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { sessionMenuState } from "../sessionMenuState.svelte";
import SessionMenu from "./SessionMenu.svelte";

const mounted: object[] = [];

function renderMenu(props = { basePath: "/base", sessionID: "cur" }) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(SessionMenu, { target, props });
  mounted.push(component);
  flushSync();
  return { target, component };
}

function jsonResponse(groups: unknown[]): Response {
  return new Response(JSON.stringify({ groups }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

async function settle() {
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

async function openMenu(target: HTMLElement) {
  target.querySelector<HTMLButtonElement>("#session-menu-open")!.click();
  flushSync();
  await settle();
  return target.querySelector<HTMLElement>("#session-menu");
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component);
  sessionMenuState.open = false;
  vi.restoreAllMocks();
  document.body.replaceChildren();
});

describe("SessionMenu", () => {
  it("フォルダ名の一覧を出し、最初のフォルダのセッションを右に展開する", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [
            { id: "s1", title: "セッション1", updated_at_label: "たった今" },
            { id: "s2", title: "セッション2", updated_at_label: "3分前" },
          ],
        },
        {
          label: "other",
          path: "/work/other",
          rows: [{ id: "s3", title: "別フォルダのセッション", updated_at_label: "1時間前" }],
        },
      ]),
    );
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;
    expect(button.getAttribute("aria-haspopup")).toBe("menu");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(fetchMock).not.toHaveBeenCalled();

    button.click();
    flushSync();
    expect(target.querySelector("#session-menu")?.textContent).toContain("読み込み中…");
    await settle();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0][0]).toBe("/base/sessions/cur/session-menu");
    expect((fetchMock.mock.calls[0][1] as RequestInit).headers).toEqual({ Accept: "application/json" });

    const menu = target.querySelector<HTMLElement>("#session-menu")!;
    expect(sessionMenuState.open).toBe(true);
    expect(menu.getAttribute("role")).toBe("menu");
    const folders = [...menu.querySelectorAll<HTMLButtonElement>(".session-menu-folder")];
    expect(folders.map((item) => item.textContent?.replace("›", "").trim())).toEqual(["proj", "other"]);
    expect(folders.map((item) => item.getAttribute("title"))).toEqual(["/home/ore/proj", "/work/other"]);
    expect(folders[0].textContent).not.toContain("/home/ore/proj");
    expect(folders[0].getAttribute("aria-expanded")).toBe("true");
    expect(folders[1].getAttribute("aria-expanded")).toBe("false");

    const items = [...menu.querySelectorAll<HTMLAnchorElement>("#session-menu-submenu .session-menu-item")];
    expect(items.map((item) => item.getAttribute("title"))).toEqual(["セッション1", "セッション2"]);
    expect(items[0].getAttribute("href")).toBe("/base/sessions/s1");
    expect(items[0].textContent).toContain("たった今");
    expect(menu.textContent).not.toContain("現在");

    // 2 つ目のフォルダを選ぶと右の一覧が切り替わる。
    folders[1].click();
    flushSync();
    expect(folders[1].getAttribute("aria-expanded")).toBe("true");
    const switched = [...menu.querySelectorAll<HTMLAnchorElement>("#session-menu-submenu .session-menu-item")];
    expect(switched.map((item) => item.getAttribute("title"))).toEqual(["別フォルダのセッション"]);

    // 1 つ目のフォルダへホバーすると、右の一覧が 1 つ目へ切り替わる。
    folders[0].dispatchEvent(new MouseEvent("mouseenter", { bubbles: false }));
    flushSync();
    expect(folders[0].getAttribute("aria-expanded")).toBe("true");
    expect(
      [...menu.querySelectorAll<HTMLAnchorElement>("#session-menu-submenu .session-menu-item")].map((item) =>
        item.getAttribute("title"),
      ),
    ).toEqual(["セッション1", "セッション2"]);

    // 2 つ目のフォルダへホバーして先頭行を選ぶとメニューが閉じる。
    folders[1].dispatchEvent(new MouseEvent("mouseenter", { bubbles: false }));
    flushSync();
    expect(folders[1].getAttribute("aria-expanded")).toBe("true");
    expect(menu.querySelector<HTMLAnchorElement>("#session-menu-submenu .session-menu-item")?.getAttribute("title")).toBe(
      "別フォルダのセッション",
    );
    const topItem = menu.querySelector<HTMLAnchorElement>("#session-menu-submenu .session-menu-item")!;
    topItem.addEventListener("click", (event) => event.preventDefault());
    topItem.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(sessionMenuState.open).toBe(false);
  });

  it("開くたびに取得し、セッションを選ぶとメニューを閉じる", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async () => jsonResponse([]));
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;

    await openMenu(target);
    button.click();
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
    await openMenu(target);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(target.querySelector("#session-menu")?.textContent).toContain("既存セッションはありません。");

    fetchMock.mockImplementationOnce(async () =>
      jsonResponse([{ label: "proj", path: "/a/proj", rows: [{ id: "s1", title: "セッション", updated_at_label: "3分前" }] }]),
    );
    button.click(); // 閉じる
    flushSync();
    await openMenu(target);
    const item = target.querySelector<HTMLAnchorElement>(".session-menu-item")!;
    item.addEventListener("click", (event) => event.preventDefault());
    item.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
  });

  it("取得に失敗するとエラーを表示する", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("", { status: 500 }));
    const { target } = renderMenu();
    const menu = await openMenu(target);
    expect(menu).not.toBeNull();
    expect(menu!.querySelector('[role="alert"]')?.textContent).toContain("取得できませんでした");
  });

  it("外側クリックと Escape で閉じる", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => jsonResponse([]));
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;
    await openMenu(target);

    document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();

    await openMenu(target);
    const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    document.dispatchEvent(escape);
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(escape.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(button);
  });

  it("Alt+O のシグナルでメニューを開閉する", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => jsonResponse([]));
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;

    button.click();
    flushSync();
    await settle();
    expect(target.querySelector("#session-menu")).not.toBeNull();
    expect(document.activeElement).toBe(button);

    button.click();
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it("Alt+O でデータありのメニューを開くと取得完了後に先頭フォルダへフォーカスし、Alt+O で閉じると開閉ボタンへ戻る", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [{ id: "s1", title: "セッション1", updated_at_label: "たった今" }],
        },
      ]),
    );
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;
    const folders = () => [...target.querySelectorAll<HTMLButtonElement>(".session-menu-folder")];

    button.click();
    flushSync();
    await settle();
    expect(document.activeElement).toBe(folders()[0]);

    button.click();
    flushSync();
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it("↑/↓ で階層を移動し、→ でセッション行へ入り、← と Escape で戻る", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [
            { id: "s1", title: "セッション1", updated_at_label: "たった今" },
            { id: "s2", title: "セッション2", updated_at_label: "3分前" },
          ],
        },
        { label: "other", path: "/work/other", rows: [{ id: "s3", title: "別フォルダ", updated_at_label: "1時間前" }] },
      ]),
    );
    const { target } = renderMenu();
    await openMenu(target);

    const folders = () => [...target.querySelectorAll<HTMLButtonElement>(".session-menu-folder")];
    const rows = () => [...target.querySelectorAll<HTMLAnchorElement>(".session-menu-item")];
    const key = (k: string) => {
      const event = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true });
      document.dispatchEvent(event);
      flushSync();
      return event;
    };

    // 開いた直後は先頭フォルダにフォーカスがある。
    expect(document.activeElement).toBe(folders()[0]);

    // ↓ で 2 つ目、さらに ↓ で循環して先頭へ戻る。↑ は逆方向。
    key("ArrowDown");
    expect(document.activeElement).toBe(folders()[1]);
    expect(folders()[1].getAttribute("aria-expanded")).toBe("true");
    key("ArrowDown");
    expect(document.activeElement).toBe(folders()[0]);
    key("ArrowUp");
    expect(document.activeElement).toBe(folders()[1]);

    // → で右列の先頭行へ（先頭フォルダ＝2 行ある方へ戻しておく）。
    key("ArrowDown");
    expect(document.activeElement).toBe(folders()[0]);
    key("ArrowRight");
    expect(document.activeElement).toBe(rows()[0]);
    key("ArrowDown");
    expect(document.activeElement).toBe(rows()[1]);
    key("ArrowDown");
    expect(document.activeElement).toBe(rows()[0]);
    key("ArrowUp");
    expect(document.activeElement).toBe(rows()[1]);

    // ← でフォルダ側へ戻る。
    key("ArrowLeft");
    expect(document.activeElement).toBe(folders()[0]);

    // Enter でも右列へ進入でき、Escape は 1 階層戻る（閉じない）。
    key("ArrowRight");
    expect(document.activeElement).toBe(rows()[0]);
    key("Escape");
    expect(document.activeElement).toBe(folders()[0]);
    expect(target.querySelector("#session-menu")).not.toBeNull();

    key("Enter");
    expect(document.activeElement).toBe(rows()[0]);
    key("Escape");
    expect(document.activeElement).toBe(folders()[0]);
    key("Escape");
    expect(target.querySelector("#session-menu")).toBeNull();
  });

  it("行にマウスが乗っていても、フォルダ側からの → / Enter で行へ進入できる", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [
            { id: "s1", title: "セッション1", updated_at_label: "たった今" },
            { id: "s2", title: "セッション2", updated_at_label: "3分前" },
          ],
        },
      ]),
    );
    const { target } = renderMenu();
    await openMenu(target);

    const folder = () => target.querySelector<HTMLButtonElement>(".session-menu-folder")!;
    const rows = () => [...target.querySelectorAll<HTMLAnchorElement>(".session-menu-item")];

    // メニューがマウス下に開いた状況（最後の行に hover 済み）を再現する。
    rows()[1].dispatchEvent(new MouseEvent("mouseenter"));
    flushSync();
    folder().focus();
    flushSync();

    const right = new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true });
    folder().dispatchEvent(right);
    flushSync();
    expect(right.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(rows()[0]);

    // フォルダ側へ戻して Enter でも進入できる。
    const left = new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true });
    rows()[0].dispatchEvent(left);
    flushSync();
    expect(document.activeElement).toBe(folder());
    const enter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    folder().dispatchEvent(enter);
    flushSync();
    expect(enter.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(rows()[0]);
  });

  it("行へ直接フォーカスしたときも Enter を奪わず、矢印で行内を移動する", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [
            { id: "s1", title: "セッション1", updated_at_label: "たった今" },
            { id: "s2", title: "セッション2", updated_at_label: "3分前" },
          ],
        },
      ]),
    );
    const { target } = renderMenu();
    await openMenu(target);
    const rows = () => [...target.querySelectorAll<HTMLAnchorElement>(".session-menu-item")];

    // Tab で行へ移った状況（focusRow を経由しない直接のフォーカス）。
    rows()[1].focus();
    flushSync();
    const enter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    rows()[1].dispatchEvent(enter);
    expect(enter.defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(rows()[1]);

    const down = new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true });
    rows()[1].dispatchEvent(down);
    flushSync();
    expect(document.activeElement).toBe(rows()[0]);
  });

  it("メニュー外にフォーカスがあるときは Enter・矢印を奪わず、Escape は従来どおり閉じる", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [{ id: "s1", title: "セッション1", updated_at_label: "たった今" }],
        },
      ]),
    );
    const { target } = renderMenu();
    const button = target.querySelector<HTMLButtonElement>("#session-menu-open")!;
    await openMenu(target);
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    flushSync();

    for (const key of ["ArrowDown", "ArrowUp", "ArrowRight", "ArrowLeft", "Enter"]) {
      const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
      outside.dispatchEvent(event);
      flushSync();
      expect(event.defaultPrevented, key).toBe(false);
      expect(document.activeElement, key).toBe(outside);
    }

    const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    outside.dispatchEvent(escape);
    flushSync();
    expect(escape.defaultPrevented).toBe(true);
    expect(target.querySelector("#session-menu")).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it("マウスを乗せてもフォーカスは移さず、選択だけ切り替える", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [
            { id: "s1", title: "セッション1", updated_at_label: "たった今" },
            { id: "s2", title: "セッション2", updated_at_label: "3分前" },
          ],
        },
        { label: "other", path: "/work/other", rows: [{ id: "s3", title: "別フォルダ", updated_at_label: "1時間前" }] },
      ]),
    );
    const { target } = renderMenu();
    await openMenu(target);
    const rows = () => [...target.querySelectorAll<HTMLAnchorElement>(".session-menu-item")];
    const folders = () => [...target.querySelectorAll<HTMLButtonElement>(".session-menu-folder")];

    // 行側にフォーカスがあるとき、別の行へカーソルを乗せてもフォーカスは動かない。
    rows()[0].focus();
    flushSync();
    rows()[1].dispatchEvent(new MouseEvent("mouseenter"));
    flushSync();
    expect(document.activeElement).toBe(rows()[0]);

    // フォルダへカーソルを乗せると右列は切り替わるが、フォーカスはメニュー内の行に残る。
    // （行側にフォーカスがある間はフォルダの選択を奪わないので、まず ↑ でフォルダ側へ戻す。）
    rows()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
    flushSync();
    folders()[1].dispatchEvent(new MouseEvent("mouseenter"));
    flushSync();
    expect(target.querySelector("#session-menu-submenu")?.textContent).toContain("別フォルダ");
    expect(document.activeElement).toBe(folders()[0]);
  });

  it("取得完了までにメニュー外へフォーカスを移した場合はフォーカスを奪わない", async () => {
    let resolveFetch!: (response: Response) => void;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      () => new Promise<Response>((resolve) => { resolveFetch = resolve; }),
    );
    const { target } = renderMenu();
    target.querySelector<HTMLButtonElement>("#session-menu-open")!.click();
    flushSync();
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    flushSync();

    resolveFetch(
      jsonResponse([
        {
          label: "proj",
          path: "/home/ore/proj",
          rows: [{ id: "s1", title: "セッション1", updated_at_label: "たった今" }],
        },
      ]),
    );
    await settle();
    expect(target.querySelectorAll(".session-menu-folder").length).toBe(1);
    expect(document.activeElement).toBe(outside);
  });
});
