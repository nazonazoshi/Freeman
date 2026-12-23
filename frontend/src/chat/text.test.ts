import { describe, expect, it } from "vitest";
import { TURN_ANCHOR_TOLERANCE, attachmentURL, blocksMarkdown, decodeEscapedText, findMatches, findTurnIndex, jumpTurnTarget, latestStreamingText, streamTickerText, titleShort, userMessageText } from "./text";

describe("titleShort", () => {
  it("上限以内はそのまま", () => {
    expect(titleShort("短いタイトル", 40)).toBe("短いタイトル");
  });
  it("上限を超えたら末尾に … を付ける", () => {
    expect(titleShort("あ".repeat(45), 40)).toBe("あ".repeat(40) + "…");
  });
  it("サロゲートペアを分割しない", () => {
    expect([...titleShort("😀".repeat(3), 2)].length).toBe(3);
  });
  it("ちょうど上限は省略しない", () => {
    expect(titleShort("あ".repeat(40), 40)).toBe("あ".repeat(40));
    expect(titleShort("あ".repeat(41), 40)).toBe("あ".repeat(40) + "…");
  });
  it("limit が 0 以下なら既定の 40", () => {
    expect(titleShort("あ".repeat(45), 0)).toBe("あ".repeat(40) + "…");
  });
});

describe("findMatches", () => {
  it("大文字小文字を無視して前から順に返す", () => {
    expect(findMatches("Abc abc ABC", "abc")).toEqual([
      { start: 0, end: 3 },
      { start: 4, end: 7 },
      { start: 8, end: 11 },
    ]);
  });
  it("正規表現の記号を文字として扱う", () => {
    expect(findMatches("a.b a+b", ".")).toEqual([{ start: 1, end: 2 }]);
  });
  it("空の検索語は一致なし", () => {
    expect(findMatches("abc", "")).toEqual([]);
  });
  it("括弧入りの検索語も文字として扱う", () => {
    expect(findMatches("x(a)y", "(a)")).toEqual([{ start: 1, end: 4 }]);
  });
});

describe("findTurnIndex", () => {
  it("基準線より上で最後に始まるターンを返す", () => {
    expect(findTurnIndex([100, 300, 500], 350)).toBe(1);
  });
  it("全ターンが基準線より下なら -1", () => {
    expect(findTurnIndex([200, 300], 100)).toBe(-1);
  });
  it("許容差の内側なら基準線より下でもそのターンにいる", () => {
    expect(findTurnIndex([65, 1412], 73, TURN_ANCHOR_TOLERANCE)).toBe(0);
    expect(findTurnIndex([73.27, 1412], 73, TURN_ANCHOR_TOLERANCE)).toBe(0);
  });
});

describe("jumpTurnTarget", () => {
  it("下方向は次のターンへ", () => {
    expect(jumpTurnTarget([-200, 0, 300], 80, 1)).toBe(2);
  });
  it("下方向で最終ターンにいれば -1", () => {
    expect(jumpTurnTarget([-200, 0], 80, 1)).toBe(-1);
  });
  it("下方向で全ターンが基準線より下なら先頭へ", () => {
    expect(jumpTurnTarget([200, 300], 80, 1)).toBe(0);
  });
  it("上方向はターンの途中ならそのターンの先頭へ", () => {
    expect(jumpTurnTarget([-200, 0, 300], 80, -1)).toBe(1);
  });
  it("上方向でターンの先頭にいれば前のターンへ", () => {
    expect(jumpTurnTarget([-200, 80, 300], 80, -1)).toBe(0);
  });
  it("上方向で先頭ターンなら 0", () => {
    expect(jumpTurnTarget([80, 300], 80, -1)).toBe(0);
  });
  it("下方向は着地時の丸め誤差でも次のターンへ進める", () => {
    // 基準線 73 に合わせてスクロールした直後は 73.27 になる
    // （許容差が無いと 0 番のまま留まり、次へ進めない）。
    expect(jumpTurnTarget([-1274, 73.27, 3170], 73, 1)).toBe(2);
    // 上方向はターン先頭にいる扱いなので前のターンへ。
    expect(jumpTurnTarget([-1274, 73.27, 3170], 73, -1)).toBe(0);
  });
});

describe("blocksMarkdown", () => {
  it("確定済みは markdown 原文を、ライブ中は text を結合する", () => {
    expect(
      blocksMarkdown([
        { type: "text", markdown: "# 見出し\n\n1. 一つ目", text: "" },
        { type: "tools" },
        { type: "text", markdown: "", text: "途中" },
        { type: "text", markdown: "", text: "" },
      ]),
    ).toBe("# 見出し\n\n1. 一つ目\n\n途中");
  });

  it("テキストがなければ空", () => {
    expect(blocksMarkdown([{ type: "tools" }])).toBe("");
    expect(blocksMarkdown([])).toBe("");
  });
});

describe("attachmentURL", () => {
  it("basePath の下に添付 URL を作る", () => {
    expect(attachmentURL("/base", "a/b c")).toBe("/base/attachments/a%2Fb%20c");
    expect(attachmentURL("", "id-1")).toBe("/attachments/id-1");
  });
});

describe("decodeEscapedText", () => {
  it("サーバーがエスケープした HTML を生テキストへ戻す", () => {
    expect(decodeEscapedText("a &amp; b &lt;tag&gt; &#34;q&#34; &#39;s&#39;")).toBe(`a & b <tag> "q" 's'`);
    expect(decodeEscapedText("&#x1f600;")).toBe("😀");
  });
  it("二重エスケープは 1 回だけ戻す", () => {
    expect(decodeEscapedText("&amp;lt;")).toBe("&lt;");
  });
});

describe("userMessageText", () => {
  it("確定済みユーザー本文はエスケープ済み HTML から生テキストを取り出す", () => {
    const blocks = [
      { type: "text", key: "u1:t", text: "", html: "1行目 &amp; 2行目&lt;", markdown: "", streaming: false },
      { type: "tools", key: "u1:g" },
    ];
    expect(userMessageText(blocks)).toBe("1行目 & 2行目<");
  });
  it("送信直後は text を優先し、複数テキストブロックを空行区切りにする", () => {
    expect(
      userMessageText([
        { type: "text", text: " 直前の本文 ", html: "" },
        { type: "text", text: "", html: "確定 &amp; 本文" },
      ]),
    ).toBe("直前の本文\n\n確定 & 本文");
  });
  it("本文が無ければ空文字", () => {
    expect(userMessageText([])).toBe("");
    expect(userMessageText([{ type: "text", text: "   ", html: "" }])).toBe("");
  });
});

describe("streamTickerText", () => {
  it("改行や連続空白を 1 つのスペースへ畳み、先頭の空白を落とす", () => {
    expect(streamTickerText("\n  確認中\n\n  次の   ファイルを見ます")).toBe("確認中 次の ファイルを見ます");
  });

  it("上限を超える場合は末尾側だけ残す（サロゲートペアを割らない）", () => {
    expect(streamTickerText("あいうえお", 3)).toBe("うえお");
    expect(streamTickerText("😀😁😂😃", 2)).toBe("😂😃");
  });

  it("空白のみ、または maxChars が 0 以下なら空文字を返す", () => {
    expect(streamTickerText(" \n\t ")).toBe("");
    expect(streamTickerText("abc", 0)).toBe("");
    expect(streamTickerText("abc", -5)).toBe("");
  });
});

describe("latestStreamingText", () => {
  it("liveKey に一致するメッセージの末尾 streaming テキストを返す", () => {
    const messages = [
      {
        key: "other",
        blocks: [{ type: "text", text: "別のメッセージ", streaming: true }],
      },
      {
        key: "live:1",
        blocks: [
          { type: "text", text: "ツール前", streaming: false },
          { type: "tools" },
          { type: "text", text: "確定済み", streaming: false },
          { type: "text", text: "最新ストリーム", streaming: true },
        ],
      },
    ];
    expect(latestStreamingText(messages, "live:1")).toBe("最新ストリーム");
  });

  it("liveKey が無い・一致しない・streaming テキストが無い場合は空文字を返す", () => {
    const messages = [
      {
        key: "live:1",
        blocks: [
          { type: "text", text: "確定済み", streaming: false },
          { type: "tools" },
        ],
      },
    ];
    expect(latestStreamingText(messages, null)).toBe("");
    expect(latestStreamingText(messages, "missing")).toBe("");
    expect(latestStreamingText(messages, "live:1")).toBe("");
  });
});
