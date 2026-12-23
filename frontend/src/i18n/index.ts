// UI 文言の翻訳。辞書の正本はリポジトリ直下の locales/ja.json と locales/en.json。
// 起動時に <html lang="..."> を読んでロケールを確定する（切り替え時はリロードされる）。
import ja from "../../../locales/ja.json";
import en from "../../../locales/en.json";

export type Locale = "ja" | "en";

export const dictionaries: Record<Locale, Record<string, string>> = { ja, en };

/** lang 属性の値から対応ロケールを確定する。未指定・未知値は ja。 */
export function resolveLocale(lang: string | null | undefined): Locale {
  return (lang ?? "").trim().toLowerCase() === "en" ? "en" : "ja";
}

function initialLocale(): Locale {
  if (typeof document === "undefined") return "ja";
  return resolveLocale(document.documentElement?.lang);
}

let activeLocale: Locale = initialLocale();

/** 現在のロケールを返す。 */
export function getLocale(): Locale {
  return activeLocale;
}

/** 現在のロケールを切り替える（画面の再描画用。通常はリロードで確定する）。 */
export function setLocale(next: Locale): void {
  activeLocale = next;
}

/**
 * 辞書から key の文言を返し、{name} を params で置換する。
 * 未知キーは key をそのまま返し、引数不足のプレースホルダは残し、余剰引数は無視する。
 */
export function t(key: string, params?: Record<string, string | number>): string {
  const template = dictionaries[activeLocale][key];
  if (template === undefined) return key;
  if (!params) return template;
  return template.replace(/\{([A-Za-z0-9_]+)\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : match,
  );
}
