// tone / size → 完全なクラス名の対応表（S2-1: 自前 @utility 方式）。
//
// 方針（計画書 §7.2.1 方針4）:
//   `btn-${tone}` のような文字列連結でクラスを組み立てない。
//   クラス名はすべてここにリテラルで書き、呼び出し側は対応表を引くだけにする。
//   Tailwind v4 の @utility はソース上のリテラルしか検出しないため、
//   連結で作ったクラスは生成されず消えてしまう。
//
// 未知の tone / size の扱い:
//   対応表に未知キーは含めない。呼び出し側は次のように既定へフォールバックする
//   （例: `BUTTON_TONE_CLASS[tone] ?? ""` とし、変種クラスを付けない）。
//   ここではフォールバック用の既定値を返さない。
//
// 対応する tone は実際に使われている値のみを列挙する。

/** Button / IconButton の tone。 */
export type ButtonTone = "primary" | "secondary" | "warning" | "error" | "ghost";

/** Badge の tone。`info|success|error|ghost` は McpOptions の `state_tone`（サーバ由来）も取り得る。 */
export type BadgeTone = "success" | "warning" | "ghost" | "primary" | "info" | "error";

/** Alert の tone。 */
export type AlertTone = "success" | "warning" | "error";

/** Button の size（既定 = size なし = md 相当）。 */
export type ButtonSize = "xs" | "sm";

/** Badge の size（既定 = size なし = md 相当）。 */
export type BadgeSize = "xs" | "sm";

/** Input の size（既定 = size なし = md 相当）。 */
export type InputSize = "sm";

/** Select の size（既定 = size なし = md 相当）。 */
export type SelectSize = "sm";

/** Checkbox の size（既定は呼び出し側の既定値 sm）。 */
export type CheckboxSize = "sm";

/**
 * Button の tone → クラス名。
 * `secondary` は現在の使用箇所が1つだけだが、既存の指定値として残す。
 */
export const BUTTON_TONE_CLASS: Record<ButtonTone, string> = {
  primary: "btn-primary",
  secondary: "btn-secondary",
  warning: "btn-warning",
  error: "btn-error",
  ghost: "btn-ghost",
};

/**
 * Badge の tone → クラス名（soft 版）。
 * 既定表示（soft=true）で使う完全なクラス名の並び。
 * `ghost` は従来どおり soft を付けない（Badge の既存ロジック `soft && tone !== "ghost"` 相当）。
 */
export const BADGE_TONE_CLASS: Record<BadgeTone, string> = {
  success: "badge-success badge-soft",
  warning: "badge-warning badge-soft",
  ghost: "badge-ghost",
  primary: "badge-primary badge-soft",
  info: "badge-info badge-soft",
  error: "badge-error badge-soft",
};

/**
 * Badge の tone → クラス名（soft なし版）。
 * soft=false のときはこちらを使い、`badge-soft` を付けない。
 */
export const BADGE_TONE_PLAIN_CLASS: Record<BadgeTone, string> = {
  success: "badge-success",
  warning: "badge-warning",
  ghost: "badge-ghost",
  primary: "badge-primary",
  info: "badge-info",
  error: "badge-error",
};

/** Switch（toggle）の size → クラス名。 */
export const TOGGLE_SIZE_CLASS: Record<"sm", string> = {
  sm: "toggle-sm",
};

/** Alert の tone → クラス名。Alert は常に soft 付けで表示するため soft を含める。 */
export const ALERT_TONE_CLASS: Record<AlertTone, string> = {
  success: "alert-success alert-soft",
  warning: "alert-warning alert-soft",
  error: "alert-error alert-soft",
};

/** Button の size → クラス名。 */
export const BUTTON_SIZE_CLASS: Record<ButtonSize, string> = {
  xs: "btn-xs",
  sm: "btn-sm",
};

/** Badge の size → クラス名。 */
export const BADGE_SIZE_CLASS: Record<BadgeSize, string> = {
  xs: "badge-xs",
  sm: "badge-sm",
};

/** Input の size → クラス名。 */
export const INPUT_SIZE_CLASS: Record<InputSize, string> = {
  sm: "input-sm",
};

/** Select の size → クラス名。 */
export const SELECT_SIZE_CLASS: Record<SelectSize, string> = {
  sm: "select-sm",
};

/** Checkbox の size → クラス名。 */
export const CHECKBOX_SIZE_CLASS: Record<CheckboxSize, string> = {
  sm: "checkbox-sm",
};
