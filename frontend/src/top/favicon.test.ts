import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createFaviconController } from "./favicon";

class MockImage {
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  private _src = "";
  get src() {
    return this._src;
  }
  set src(value: string) {
    this._src = value;
    queueMicrotask(() => this.onload?.());
  }
}

describe("createFaviconController", () => {
  const defaultHref = "http://localhost/assets/favicon.ico";
  let link: HTMLLinkElement;
  let frameCounter = 0;
  let drawArcCalled = false;

  beforeEach(() => {
    vi.useFakeTimers();
    frameCounter = 0;
    drawArcCalled = false;

    link = document.createElement("link");
    link.rel = "icon";
    link.href = defaultHref;

    vi.stubGlobal("Image", MockImage);

    vi.spyOn(document, "createElement").mockImplementation((tag: string) => {
      if (tag === "canvas") {
        const ctx = {
          translate: vi.fn(),
          rotate: vi.fn(),
          drawImage: vi.fn(),
          beginPath: vi.fn(),
          arc: vi.fn(() => {
            drawArcCalled = true;
          }),
          fill: vi.fn(),
          stroke: vi.fn(),
          fillStyle: "",
          strokeStyle: "",
          lineWidth: 0,
        };
        return {
          width: 0,
          height: 0,
          getContext: () => ctx,
          toDataURL: () => `data:image/png;base64,frame-${frameCounter++}`,
        } as unknown as HTMLCanvasElement;
      }
      return Document.prototype.createElement.call(document, tag);
    });

    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    vi.stubGlobal(
      "matchMedia",
      vi.fn().mockReturnValue({ matches: false }),
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  async function flushMicrotasks() {
    await Promise.resolve();
    await Promise.resolve();
  }

  it("実行中はナイフフレームを順次アニメーション表示する", async () => {
    const controller = createFaviconController(link);
    controller.update(1);
    await flushMicrotasks();

    const first = link.href;
    expect(first).toContain("data:image/png;base64,frame-");

    vi.advanceTimersByTime(100);
    expect(link.href).not.toBe(first);
    expect(link.href).toContain("data:image/png;base64,frame-");

    controller.destroy();
  });

  it("prefers-reduced-motion: reduce では回転タイマーを動かさない", async () => {
    vi.stubGlobal(
      "matchMedia",
      vi.fn().mockReturnValue({ matches: true }),
    );
    const controller = createFaviconController(link);
    controller.update(1);
    await flushMicrotasks();

    const first = link.href;
    expect(first).toContain("data:image/png;base64,frame-0");

    vi.advanceTimersByTime(500);
    expect(link.href).toBe(first);

    controller.destroy();
  });

  it("非フォーカス時に全セッション終了すると赤丸バッジを表示し、フォーカス復帰で消す", async () => {
    const controller = createFaviconController(link);
    controller.update(1);
    await flushMicrotasks();

    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    controller.update(0);
    await flushMicrotasks();

    expect(drawArcCalled).toBe(true);
    expect(link.href).toContain("data:image/png;base64,frame-");

    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    controller.clearBadgeOnFocus();
    expect(link.href).toBe(defaultHref);

    controller.destroy();
  });

  it("非表示時に全セッション終了しても赤丸バッジを表示し、表示復帰で消す", async () => {
    const controller = createFaviconController(link);
    controller.update(2);
    await flushMicrotasks();

    Object.defineProperty(document, "hidden", { configurable: true, value: true });
    controller.update(0);
    await flushMicrotasks();

    expect(drawArcCalled).toBe(true);

    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    controller.clearBadgeOnFocus();
    expect(link.href).toBe(defaultHref);

    controller.destroy();
  });

  it("フォーカス中・表示中に全終了した場合はバッジを出さず通常アイコンに戻す", async () => {
    const controller = createFaviconController(link);
    controller.update(1);
    await flushMicrotasks();

    controller.update(0);
    await flushMicrotasks();

    expect(drawArcCalled).toBe(false);
    expect(link.href).toBe(defaultHref);

    controller.destroy();
  });

  it("初回から 0 件のときはバッジを出さない", async () => {
    const controller = createFaviconController(link);
    controller.update(0);
    await flushMicrotasks();

    expect(drawArcCalled).toBe(false);
    expect(link.href).toBe(defaultHref);

    controller.destroy();
  });

  it("destroy 後はタイマーが止まりファビコンを更新しない", async () => {
    const controller = createFaviconController(link);
    controller.update(1);
    await flushMicrotasks();

    const beforeDestroy = link.href;
    controller.destroy();
    vi.advanceTimersByTime(500);
    expect(link.href).toBe(beforeDestroy);
  });
});
