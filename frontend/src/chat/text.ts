// 会話画面の表示補助（タイトルの省略・本文検索・ターン移動の計算）。

// attachmentURL は添付原本の取得 URL を作る（Composer / MessageList / ToolRun 共通）。
export function attachmentURL(basePath: string, id: string): string {
  return `${basePath}/attachments/${encodeURIComponent(id)}`;
}

// blocksMarkdown はメッセージのテキストブロック群からコピー用 Markdown を作る。
// 確定済みブロックは markdown（サーバー DTO の原文）を、ライブ中は text を使う。
export function blocksMarkdown(blocks: readonly { type: string; text?: string; markdown?: string }[]): string {
  return blocks
    .filter((b) => b.type === "text")
    .map((b) => b.markdown || b.text || "")
    .filter((t) => t.length > 0)
    .join("\n\n");
}

// streamTickerText はストリーミング中の本文を 1 行ティッカー用に整える。
// 改行や連続空白をスペースへ畳み、長文でも末尾が軽く描画されるよう後ろ側だけ残す。
// 表示側（.stream-ticker-text）の white-space: pre はこの畳み込みが前提。
export function streamTickerText(text: string, maxChars = 400): string {
  if (maxChars <= 0) return "";
  const single = text.replace(/\s+/g, " ").trimStart();
  if (!single) return "";
  const chars = [...single];
  return chars.length <= maxChars ? single : chars.slice(-maxChars).join("");
}

// latestStreamingText は liveKey に対応するメッセージから、現在ストリーミング中の
// 末尾テキストブロックの本文を返す。無ければ空文字。
export function latestStreamingText(
  messages: readonly { key: string; blocks: readonly { type: string; text?: string; streaming?: boolean }[] }[],
  liveKey: string | null,
): string {
  if (!liveKey) return "";
  const msg = messages.find((m) => m.key === liveKey);
  if (!msg) return "";
  for (let i = msg.blocks.length - 1; i >= 0; i -= 1) {
    const b = msg.blocks[i];
    if (b.type === "text" && b.streaming && b.text) return b.text;
  }
  return "";
}

// titleShort はタイトルを指定ルーン数で切り、超えたら末尾に … を付ける。
// サーバーの title_short（internal/web/render）と同仕様にする。
export function titleShort(title: string, limit = 40): string {
  if (limit <= 0) limit = 40;
  const runes = [...title];
  if (runes.length <= limit) return title;
  return `${runes.slice(0, limit).join("")}…`;
}

// decodeEscapedText はエスケープ済みの生テキスト HTML（&amp; など）を元の文字列へ戻す。
// ユーザー本文は Markdown 変換されないため、サーバー HTML はエスケープだけが掛かっている。
export function decodeEscapedText(html: string): string {
  const entities: Record<string, string> = {
    amp: "&",
    lt: "<",
    gt: ">",
    quot: '"',
    apos: "'",
    "#34": '"',
    "#39": "'",
  };
  return html.replace(/&(#x[0-9a-f]+|#\d+|[a-z]+);/gi, (match, code: string) => {
    const key = code.toLowerCase();
    if (key in entities) return entities[key];
    if (key.startsWith("#x")) {
      const point = Number.parseInt(key.slice(2), 16);
      return Number.isFinite(point) ? String.fromCodePoint(point) : match;
    }
    if (key.startsWith("#")) {
      const point = Number.parseInt(key.slice(1), 10);
      return Number.isFinite(point) ? String.fromCodePoint(point) : match;
    }
    return match;
  });
}

// userMessageText はユーザーメッセージのテキストブロックから生本文を集める。
// 送信直後は text、確定後はエスケープ済み HTML だけを持つ。
export function userMessageText(blocks: readonly { type: string; text?: string; html?: string }[]): string {
  return blocks
    .filter((b) => b.type === "text")
    .map((b) => b.text || decodeEscapedText(b.html || ""))
    .map((t) => t.trim())
    .filter((t) => t.length > 0)
    .join("\n\n");
}

// findMatches は text 内で query に一致する位置（大文字小文字を無視）を、前から順に重ならないよう返す。
export function findMatches(text: string, query: string): Array<{ start: number; end: number }> {
  if (!query) return [];
  const escaped = query.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const pattern = new RegExp(escaped, "gi");
  const matches: Array<{ start: number; end: number }> = [];
  for (;;) {
    const match = pattern.exec(text);
    if (!match) break;
    matches.push({ start: match.index, end: match.index + match[0].length });
    if (match[0].length === 0) pattern.lastIndex += 1;
  }
  return matches;
}

// 基準線ちょうどの位置へスクロールしても、小数の丸めで数 px ずれる。
// その誤差を「同じターンにいる」とみなす許容差。
export const TURN_ANCHOR_TOLERANCE = 2;

// findTurnIndex は anchorY 以上（許容差込み）で最後に始まるターンの添字を返す。無ければ -1。
// tops はターン先頭要素の viewport 上の top（描画順）。
export function findTurnIndex(tops: number[], anchorY: number, tolerance = 0): number {
  let index = -1;
  for (let i = 0; i < tops.length; i += 1) {
    if (tops[i] <= anchorY + tolerance) index = i;
  }
  return index;
}

// jumpTurnTarget は上下ボタンの移動先ターン添字を返す。範囲外は -1。
// tops はターン先頭要素の viewport 上の top（描画順）、anchor は基準線。
export function jumpTurnTarget(tops: number[], anchor: number, direction: -1 | 1): number {
  if (tops.length === 0) return -1;
  const index = findTurnIndex(tops, anchor, TURN_ANCHOR_TOLERANCE);
  if (direction < 0) {
    if (index < 0) return 0;
    // ターンの途中ならそのターンの先頭へ、先頭にいれば前のターンへ。
    const midway = tops[index] < anchor - TURN_ANCHOR_TOLERANCE;
    const target = midway ? index : index - 1;
    return target < 0 ? 0 : target;
  }
  if (index < 0) return 0;
  const target = index + 1;
  return target > tops.length - 1 ? -1 : target;
}
