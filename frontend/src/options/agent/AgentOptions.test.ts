import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import AgentOptions from "./AgentOptions.svelte";

const mounted: unknown[] = [];

function renderAgent(data: { max_duration_m: number; notice: string; base_path: string; csrf_token: string }) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(AgentOptions, { target, props: { data } as never });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
  vi.unstubAllGlobals();
});

describe("AgentOptions", () => {
  it("見出し・初期値・ナビ・即時反映説明が出る", () => {
    const target = renderAgent({
      max_duration_m: 15,
      notice: "",
      base_path: "/base",
      csrf_token: "token-1",
    });

    expect(target.textContent).toContain("エージェント");
    expect(target.textContent).toContain("実行時間上限（分）");
    expect(target.textContent).toContain("稼働中のターンも含め次の判定タイミングから即時反映されます");
    expect(target.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/base/options/agent");

    const input = target.querySelector<HTMLInputElement>('input[name="max_duration_m"]')!;
    expect(input.value).toBe("15");
    expect(input.getAttribute("min")).toBe("0");
  });

  it("送信時に JSON API を呼び出し、保存後の値と notice を反映する", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          max_duration_m: 0,
          notice: "エージェントの実行時間上限を保存しました。",
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    const target = renderAgent({
      max_duration_m: 15,
      notice: "",
      base_path: "/base",
      csrf_token: "token-1",
    });

    const input = target.querySelector<HTMLInputElement>('input[name="max_duration_m"]')!;
    input.value = "0";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    await vi.waitFor(() => {
      expect(target.textContent).toContain("エージェントの実行時間上限を保存しました。");
    });

    expect(fetchMock).toHaveBeenCalledWith("/base/options/agent", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "token-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ max_duration_m: 0 }),
    });
    expect(input.value).toBe("0");
  });

  it("負値入力は送信前にエラー Alert を出す", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const target = renderAgent({
      max_duration_m: 15,
      notice: "",
      base_path: "",
      csrf_token: "token-1",
    });

    const input = target.querySelector<HTMLInputElement>('input[name="max_duration_m"]')!;
    input.value = "-1";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    target.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    flushSync();
    expect(target.querySelector('[role="alert"]')?.textContent).toContain("0 以上の整数");
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
