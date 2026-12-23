import { describe, expect, it, vi } from "vitest";
import ja from "../../../locales/ja.json";
import en from "../../../locales/en.json";
import { t, setLocale, resolveLocale } from "./index";

function placeholders(value: string): string[] {
  return [...value.matchAll(/\{([A-Za-z0-9_]+)\}/g)].map((m) => m[1]).sort();
}

describe("i18n dictionaries", () => {
  it("ja と en のキー集合が一致し、空文字が無い", () => {
    const jaKeys = Object.keys(ja).sort();
    const enKeys = Object.keys(en).sort();
    expect(enKeys).toEqual(jaKeys);
    for (const value of [...Object.values(ja), ...Object.values(en)]) {
      expect(value.trim()).not.toBe("");
    }
  });

  it("ja と en のプレースホルダ集合が一致する", () => {
    const jaDict: Record<string, string> = ja;
    const enDict: Record<string, string> = en;
    for (const key of Object.keys(jaDict)) {
      expect(placeholders(enDict[key] ?? "")).toEqual(placeholders(jaDict[key]));
    }
  });
});

describe("t", () => {
  it("補間・引数不足・余剰引数・未知キーを扱う", () => {
    setLocale("ja");
    expect(t("timeago.minutes_ago", { n: 3 })).toBe("3分前");
    setLocale("en");
    expect(t("timeago.minutes_ago", { n: 3 })).toBe("3m ago");
    expect(t("timeago.minutes_ago")).toBe("{n}m ago");
    expect(t("timeago.just_now", { n: 3 })).toBe("just now");
    expect(t("no.such.key")).toBe("no.such.key");
    setLocale("ja");
  });

  it("document.documentElement.lang からロケールを読む", async () => {
    document.documentElement.lang = "en";
    vi.resetModules();
    const mod = await import("./index");
    expect(mod.getLocale()).toBe("en");
    expect(mod.t("timeago.just_now")).toBe("just now");

    document.documentElement.lang = "";
    vi.resetModules();
    const fallback = await import("./index");
    expect(fallback.getLocale()).toBe("ja");
  });

  it("resolveLocale は en 以外を ja にする", () => {
    expect(resolveLocale("en")).toBe("en");
    expect(resolveLocale("en-US")).toBe("ja");
    expect(resolveLocale("ja")).toBe("ja");
    expect(resolveLocale("")).toBe("ja");
    expect(resolveLocale(null)).toBe("ja");
  });
});
