import { describe, expect, it } from "vitest";
import {
  WATCHDOG_MS,
  elapsedLabel,
  elapsedMs,
  finishChanged,
  initialChangedFollowState,
  parseJsonEvent,
  parseSseFrames,
  relativeLabel,
  requestChanged,
  shouldReconnect,
  type ChangedPayload,
} from "./subagents";
import type { SubagentRunDTO } from "./types";

function run(over: Partial<SubagentRunDTO> = {}): SubagentRunDTO {
  return {
    id: "r1",
    async: true,
    name: "child",
    task: "task",
    provider: "p",
    model: "m",
    status: "running",
    calls: 0,
    started_at: new Date(1_700_000_000_000).toISOString(),
    elapsed_ms: 42,
    child_session_id: "c1",
    ...over,
  };
}

describe("SSE フレームパース（§8.3）", () => {
  it("複数イベント一括受信を切り出す", () => {
    const { events, rest } = parseSseFrames(
      'event: snapshot\ndata: {"runs":[],"unnotified":0}\n\nevent: changed\ndata: {"run_id":"r1"}\n\n',
    );
    expect(rest).toBe("");
    expect(events).toHaveLength(2);
    expect(events[0].name).toBe("snapshot");
    expect(parseJsonEvent(events[0])).toEqual({ runs: [], unnotified: 0 });
    expect(parseJsonEvent<ChangedPayload>(events[1])).toEqual({ run_id: "r1" });
  });

  it("チャンク途中分割では完結分だけ返し残りを保持する", () => {
    const all = 'event: changed\ndata: {"run_id":"r1"}\n\nevent: heartbeat\ndata: {}\n\n';
    const cut = all.indexOf("heartbeat") + 3; // 2つ目のフレーム途中（"hea" まで受信済み）
    const first = parseSseFrames(all.slice(0, cut));
    expect(first.events).toHaveLength(1);
    expect(first.events[0].name).toBe("changed");
    expect(first.rest).toBe("event: hea");
    const second = parseSseFrames(first.rest + all.slice(cut));
    expect(second.events).toHaveLength(1);
    expect(second.events[0].name).toBe("heartbeat");
    expect(second.rest).toBe("");
  });

  it("改行を含む data を結合して切り出す", () => {
    const { events } = parseSseFrames('event: changed\ndata: {"run_id":\ndata: "r1"}\n\n');
    expect(events).toHaveLength(1);
    expect(parseJsonEvent<ChangedPayload>(events[0])).toEqual({ run_id: "r1" });
    // ": " 始まりコメント行は無視する
    const commented = parseSseFrames(": heartbeat\n\nevent: heartbeat\ndata: {}\n\n");
    expect(commented.events).toEqual([{ name: "heartbeat", data: "{}" }]);
  });

  it("JSON パース失敗は null、途中フレームは rest に残る", () => {
    const { events, rest } = parseSseFrames('event: snapshot\ndata: not-json\n\nevent: cha');
    expect(events).toHaveLength(1);
    expect(parseJsonEvent(events[0])).toBeNull();
    expect(rest).toBe("event: cha");
  });
});

describe("経過時間算出（§8.3）", () => {
  const started = Date.parse(run().started_at);

  it("running は now - started_at で elapsed_ms は使わない", () => {
    expect(elapsedMs(run({ elapsed_ms: 999_999 }), started + 5000)).toBe(5000);
    expect(elapsedMs(run({ status: "running", elapsed_ms: 0 }), started + 500)).toBe(500);
  });

  it("終了済みは ended_at - started_at に固定する（now が進んでも変わらない）", () => {
    const ended = run({
      status: "completed",
      elapsed_ms: 1,
      ended_at: new Date(started + 2500).toISOString(),
    });
    expect(elapsedMs(ended, started + 99_000)).toBe(2500);
    expect(elapsedMs(ended, started)).toBe(2500);
  });

  it("RunningSessionDTO と同じ最小形でも従来値と一致する", () => {
    const minimal = { started_at: run().started_at };
    expect(elapsedMs(minimal, started + 5000)).toBe(5000);
    expect(elapsedMs({ ...minimal, ended_at: new Date(started + 2500).toISOString() }, started + 99_000)).toBe(2500);
    expect(elapsedMs({ started_at: "invalid" }, started)).toBe(0);
  });

  it("相対時刻はサーバの TimeAgo と同じ粒度で表す", () => {
    const at = Date.UTC(2026, 11, 20, 8, 0, 0);
    expect(relativeLabel(at, at + 30_000)).toBe("たった今");
    expect(relativeLabel(at, at + 3 * 60_000)).toBe("3分前");
    expect(relativeLabel(at, at + 2 * 3_600_000)).toBe("2時間前");
    expect(relativeLabel(at, at + 25 * 3_600_000)).toBe("1日前");
    // 30日以上はサーバの TimeAgo と同じ YYYY-MM-DD 形式
    expect(relativeLabel(at, at + 40 * 86_400_000)).toMatch(/^\d{4}-\d{2}-\d{2}$/);
  });

  it("境界値: 1 秒未満は ms、以上は小数 1 桁 s", () => {
    expect(elapsedLabel(run(), started + 0)).toBe("0ms");
    expect(elapsedLabel(run(), started + 999)).toBe("999ms");
    expect(elapsedLabel(run(), started + 1000)).toBe("1.0s");
    expect(elapsedLabel(run(), started + 1500)).toBe("1.5s");
    expect(elapsedLabel(run(), started + 61_234)).toBe("61.2s");
    // started_at 不正時・now が開始前のときは 0ms
    expect(elapsedLabel(run({ started_at: "invalid" }), started)).toBe("0ms");
    expect(elapsedMs(run(), started - 1000)).toBe(0);
  });
});

describe("ウォッチドッグ判定（§8.3）", () => {
  it("最終受信からの経過で貼り直し要否が切り替わる", () => {
    const last = 1_000_000;
    expect(shouldReconnect(last, last)).toBe(false);
    expect(shouldReconnect(last, last + WATCHDOG_MS - 1)).toBe(false);
    expect(shouldReconnect(last, last + WATCHDOG_MS)).toBe(true);
    expect(shouldReconnect(last, last + WATCHDOG_MS + 1)).toBe(true);
    expect(WATCHDOG_MS).toBe(30_000);
  });
});

describe("changed 追従制御（§8.3）", () => {
  it("inFlight 中は最終要求のみ保持され、完了後に 1 回だけ再取得する", () => {
    let s = initialChangedFollowState();
    let r = requestChanged(s);
    expect(r.shouldLoad).toBe(true);
    s = r.state;
    // 実行中に連打しても取得は開始せず、pending は1つにまとまる
    r = requestChanged(s);
    expect(r.shouldLoad).toBe(false);
    s = r.state;
    r = requestChanged(s);
    expect(r.shouldLoad).toBe(false);
    s = r.state;
    expect(s).toEqual({ inFlight: true, pending: true });
    // 完了で 1 回だけ追従
    r = finishChanged(s);
    expect(r.shouldLoad).toBe(true);
    s = r.state;
    expect(s).toEqual({ inFlight: true, pending: false });
    // 追従分が完了し、保持要求がなければ終了
    r = finishChanged(s);
    expect(r.shouldLoad).toBe(false);
    expect(r.state).toEqual({ inFlight: false, pending: false });
  });

  it("実行中でなければ即取得し、要求なしの完了では何もしない", () => {
    const r1 = requestChanged(initialChangedFollowState());
    expect(r1.shouldLoad).toBe(true);
    const r2 = finishChanged(r1.state);
    expect(r2.shouldLoad).toBe(false);
    expect(r2.state.inFlight).toBe(false);
  });
});
