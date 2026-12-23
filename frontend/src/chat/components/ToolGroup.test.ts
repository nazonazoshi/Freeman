import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it } from "vitest";
import ToolGroup from "./ToolGroup.svelte";

// attachments を持たない通常ツールでも描画が落ちないこと（回帰防止）。
// スクリーンショット（画像あり）だけが正常で、画像なしツールで
// 会話一覧全体が壊れる問題を再現する。
const mounted: unknown[] = [];

function makeRun(overrides: Record<string, unknown>) {
  return {
    tool_call_id: "call-1",
    name: "bash",
    summary: "ls",
    kind: "実行",
    state: "completed",
    exit_code: 0,
    duration_ms: 10,
    duration_label: "10ms",
    started_label: "",
    ended_label: "",
    failed: false,
    truncated: false,
    output: "ok",
    preview: "",
    // attachments は付けない（画像なしツール）
    ...overrides,
  };
}

function renderGroup(runs: unknown[]) {
  const target = document.createElement("div");
  document.body.append(target);
  const component = mount(ToolGroup, {
    target,
    props: {
      group: {
        id: "g1",
        runs,
        label: "実行1",
        state: "completed",
        failed: false,
        failed_count: 0,
        duration_label: "10ms",
        started_label: "",
        ended_label: "",
      },
      basePath: "",
    } as never,
  });
  mounted.push(component);
  flushSync();
  return target;
}

afterEach(async () => {
  for (const component of mounted.splice(0)) await unmount(component as never);
  document.body.replaceChildren();
});

describe("ToolGroup の画像なしツール", () => {
  it("attachments が無い単一ツールでも描画が落ちずツール名が出る", () => {
    const target = renderGroup([makeRun({})]);
    expect(target.textContent).toContain("bash");
    expect(target.querySelector("img")).toBeNull();
  });

  it("複数ツールで画像ありと画像なしが混ざっても画像だけが出る", () => {
    const target = renderGroup([
      makeRun({
        tool_call_id: "call-shot",
        name: "mcp__chrome__take_screenshot",
        attachments: [{ id: "att-1", kind: "image", filename: "shot.png", width: 3, height: 2 }],
      }),
      makeRun({ tool_call_id: "call-2", name: "bash" }),
    ]);
    expect(target.textContent).toContain("2件");
    const img = target.querySelector("img");
    expect(img?.getAttribute("src")).toContain("/attachments/att-1");
  });
});
