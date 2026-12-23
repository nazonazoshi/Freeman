import { afterEach, describe, expect, it, vi } from "vitest";
import { errorMessage, OptionsApiError, optionsGet, optionsPost } from "./api";

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("options api helper", () => {
  it("optionsGet は Accept: application/json と no-store で JSON を返す", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const result = await optionsGet<{ ok: boolean }>("/options/config");
    expect(result).toEqual({ ok: true });
    expect(fetchMock).toHaveBeenCalledWith("/options/config", {
      method: "GET",
      cache: "no-store",
      headers: { Accept: "application/json" },
    });
  });

  it("optionsPost は CSRF ヘッダと JSON 本文を送る", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ notice: "保存しました。" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const result = await optionsPost<{ notice: string }>("/base/options/prompt", "csrf-1", {
      system_prompt_append: "hello",
    });
    expect(result.notice).toBe("保存しました。");
    expect(fetchMock).toHaveBeenCalledWith("/base/options/prompt", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "csrf-1",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ system_prompt_append: "hello" }),
    });
  });

  it("body 省略時は Content-Type を付けない", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), { status: 200 }),
    );
    vi.stubGlobal("fetch", fetchMock);

    await optionsPost("/options/config", "csrf-1");
    expect(fetchMock).toHaveBeenCalledWith("/options/config", {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-CSRF-Token": "csrf-1",
      },
    });
  });

  it("エラー応答の error/code を OptionsApiError に変換する", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: "実行中です。", code: "session_busy" }), {
          status: 409,
        }),
      ),
    );

    await expect(optionsPost("/options/config", "csrf-1")).rejects.toMatchObject({
      name: "OptionsApiError",
      status: 409,
      message: "実行中です。",
      code: "session_busy",
    });
  });

  it("403 で JSON 本文がない場合は CSRF 向けメッセージを返す", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response("forbidden", { status: 403 })),
    );

    await expect(optionsPost("/options/prompt", "bad")).rejects.toMatchObject({
      status: 403,
      message: "CSRFトークンが無効です。ページを再読み込みしてください。",
    });
  });

  it("200 でも JSON パース失敗時は OptionsApiError を投げる", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response("<html>bad</html>", { status: 200 })),
    );

    await expect(optionsGet("/options/prompt")).rejects.toMatchObject({
      status: 200,
      message: "応答を読み取れませんでした。",
    });
  });

  it("ネットワーク失敗時は status 0 の OptionsApiError を投げる", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));

    await expect(optionsGet("/options/prompt")).rejects.toMatchObject({
      status: 0,
      message: "通信に失敗しました。接続を確認して再試行してください。",
    });
  });

  it("errorMessage は OptionsApiError / Error / unknown を整形する", () => {
    expect(errorMessage(new OptionsApiError(422, "入力不正"))).toBe("入力不正");
    expect(errorMessage(new Error("boom"))).toBe("boom");
    expect(errorMessage("other")).toBe("リクエストに失敗しました。");
  });
});
