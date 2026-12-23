<script lang="ts">
  import { t } from "../../i18n";
  import type { SubagentsViewDTO, SubagentRunDTO } from "../types";
  import {
    elapsedLabel as elapsedLabelOf,
    finishChanged,
    initialChangedFollowState,
    parseJsonEvent,
    parseSseFrames,
    requestChanged,
    shouldReconnect,
    type ChangedFollowState,
  } from "../subagents";

  let { basePath, sessionID }: { basePath: string; sessionID: string } = $props();

  let view: SubagentsViewDTO | null = $state(null);
  // 経過時間のローカル再計算用クロック。2 秒タイマで進める。
  let now = $state(Date.now());

  const STATUS_LABEL_KEY: Record<string, string> = {
    running: "chat.subagents.status.running",
    completed: "chat.subagents.status.completed",
    failed: "chat.subagents.status.failed",
    interrupted: "chat.subagents.status.interrupted",
    stopped: "chat.subagents.status.stopped",
    // バッジ内表示用: 現行ラベル表に無い stopped_max_duration/stopped_max_cost/skipped の文言
    stopped_max_duration: "chat.subagents.status.limit_stopped",
    stopped_max_cost: "chat.subagents.status.limit_stopped",
    skipped: "chat.subagents.status.skipped",
  };

  function statusLabel(run: SubagentRunDTO): string {
    const key = STATUS_LABEL_KEY[run.status];
    return key ? t(key) : run.status;
  }

  // ステータス→バッジクラス（チャット本体 ToolRun/ToolGroup と同型）。
  // クラス文字列は動的連結で生成せず完全な文字列で書く（ビルド時のクラス検出のため）。
  function statusBadgeClass(run: SubagentRunDTO): string {
    switch (run.status) {
      case "running":
        return "badge badge-soft badge-info badge-xs";
      case "completed":
        return "badge badge-soft badge-success badge-xs";
      case "failed":
        return "badge badge-soft badge-error badge-xs";
      case "interrupted":
      case "stopped":
      case "stopped_max_duration":
      case "stopped_max_cost":
        return "badge badge-soft badge-warning badge-xs";
      case "skipped":
        return "badge badge-soft badge-ghost badge-xs";
      default:
        return "badge badge-soft badge-ghost badge-xs";
    }
  }

  function presetLabel(run: SubagentRunDTO): string {
    return run.preset?.trim() ?? "";
  }

  function displayName(run: SubagentRunDTO): string {
    const label = run.label?.trim() ?? "";
    if (label) return label;
    // プリセット名だけの場合は先頭カラムと重複させない。
    if (run.preset?.trim()) return "";
    return run.name || run.task;
  }

  function taskLabel(run: SubagentRunDTO): string {
    // ラベルがあれば「プリセット名 ラベル 状態」の並びにし、タスク本文は出さない。
    if (run.label?.trim()) return "";
    const name = run.name || "";
    if (run.task && run.task !== name && run.task !== run.preset?.trim()) return run.task;
    return "";
  }

  // 経過時間はローカル再計算する（subagents.ts）: running は now - started_at、
  // 終了済みは ended_at - started_at 固定。elapsed_ms は使わない。
  function elapsedLabel(run: SubagentRunDTO): string {
    return elapsedLabelOf(run, now);
  }

  let follow: ChangedFollowState = initialChangedFollowState();
  let generation = 0;
  // 非表示中に来た changed の要追従フラグ。破棄せず保持し、visible 復帰時に1回追従する。
  let pendingBehindHidden = false;

  async function loadOnce(): Promise<void> {
    const res = await fetch(`${basePath}/sessions/${encodeURIComponent(sessionID)}/subagents`, {
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return;
    view = (await res.json()) as SubagentsViewDTO;
  }

  // changed 追従用の load()。inFlight 中の後続要求は最終要求のみ pending に保持し、
  // 完了後に 1 回だけ再取得する（洪水対策、subagents.ts の純関数で判定する）。
  async function load(): Promise<void> {
    const req = requestChanged(follow);
    follow = req.state;
    if (!req.shouldLoad) return;
    const gen = generation;
    for (;;) {
      try {
        if (document.visibilityState === "visible") {
          pendingBehindHidden = false;
          await loadOnce();
        } else {
          // 非表示時は破棄せず要追従として保持し、visible 復帰時に追従する。
          pendingBehindHidden = true;
        }
      } catch {
        // 再取得失敗は画面を止めない。次のイベント／周期で追従・再試行する。
      }
      const fin = finishChanged(follow);
      follow = fin.state;
      // 保持中の要求がなければ終了。世代が変わっていたら（セッション切替等）追従しない。
      // finishChanged が inFlight を維持したまま追従取得可を返すのでそのまま繰り返す。
      if (!fin.shouldLoad || gen !== generation) return;
    }
  }

  function sleep(ms: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }

  // SSE 購読（Chat.svelte の stream() と同型: fetch + ReadableStream）。
  // ヘッダは流儀コメント: Chat.svelte stream() は X-Freeman-Turn-Token を付けるが、
  // 本エンドポイントはトークンを検証せず、パネルにもトークンは渡されていない（計画書 §5.5）。
  // よってヘッダは Accept: text/event-stream のみとし、資格検証は必須化しない。
  async function subscribe(gen: number): Promise<void> {
    let attempt = 0;
    while (gen === generation) {
      let lastReceivedAt = Date.now();
      // 1 秒ごとのウォッチドッグタイマ。30 秒無受信で現在の購読を Abort する。
      let watchdogTimer: ReturnType<typeof setInterval> | null = null;
      let controller: AbortController | null = null;
      let reader: ReadableStreamDefaultReader<Uint8Array> | null = null;
      try {
        controller = new AbortController();
        activeController = controller;
        const ctrl = controller;
        watchdogTimer = setInterval(() => {
          if (shouldReconnect(lastReceivedAt, Date.now())) ctrl.abort();
        }, 1000);
        const response = await fetch(
          `${basePath}/sessions/${encodeURIComponent(sessionID)}/subagents/events`,
          { headers: { Accept: "text/event-stream" }, signal: ctrl.signal },
        );
        if (!response.ok || !response.body) throw new Error(t("chat.subscribe_failed", { status: response.status }));
        reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";
        attempt = 0;
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          const parsed = parseSseFrames(buffer);
          buffer = parsed.rest;
          for (const event of parsed.events) {
            lastReceivedAt = Date.now();
            // now は 2 秒タイマ側だけが進める。イベント受信でも進めるとタイマと
            // 位相がずれて 0.2 秒刻みの二重ジャンプになる（1.9→2.1→2.9→3.1 等）。
            if (event.name === "snapshot") {
              const payload = parseJsonEvent<SubagentsViewDTO>(event);
              if (payload) view = payload;
            } else if (event.name === "changed") {
              void load();
            }
            // heartbeat および任意のイベントで最終受信時刻を更新済み（上記）。
          }
        }
        // ストリーム終了（正常終了）は再接続へ（stream() と同型の attempt 進行）。
        attempt += 1;
        if (attempt > 5) break;
        await sleep(500);
      } catch (error) {
        if (gen !== generation) return;
        if (error instanceof DOMException && error.name === "AbortError") {
          // ウォッチドッグ abort は貼り直し（成功接続からの切断なので attempt は進めない）。
          // 後片付け由来は gen !== generation で上で早期 return 済み。
          try { await reader?.cancel().catch(() => undefined); } catch { /* 解放のみ */ }
          await sleep(500);
          continue;
        }
        attempt += 1;
        if (attempt > 5) break;
        await sleep(1000);
      } finally {
        if (watchdogTimer) clearInterval(watchdogTimer);
        try { reader?.releaseLock(); } catch { /* 解放のみ */ }
        if (activeController === controller) activeController = null;
      }
    }
    // attempt > 5 打ち切り: 5 秒間隔フォールバックポーリングへ縮退する（安全網として残置）。
    if (gen !== generation) return;
    now = Date.now();
    const fallbackTimer = setInterval(() => {
      now = Date.now();
      void load();
    }, 5000);
    registerFallbackCleanup(() => clearInterval(fallbackTimer));
    while (gen === generation) await sleep(1000);
    clearInterval(fallbackTimer);
  }

  let activeController: AbortController | null = null;
  let fallbackCleanup: (() => void) | null = null;
  function registerFallbackCleanup(fn: () => void): void {
    fallbackCleanup = fn;
  }

  $effect(() => {
    // sessionID / basePath 変化時は前世代を畳んで貼り直す。
    const gen = ++generation;
    view = null;
    now = Date.now();
    follow = initialChangedFollowState();
    pendingBehindHidden = false;
    // 非表示中に保持した要追従は、visible 復帰時に同一の load() 経路で1回だけ追従する。
    const onVisibilityChange = () => {
      if (document.visibilityState === "visible" && pendingBehindHidden) void load();
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    // bfcache に凍結される前に購読を畳む（接続枠を占有し続けるのを防ぐ）。
    const onPageHide = () => {
      activeController?.abort();
      activeController = null;
    };
    const onPageShow = (event: PageTransitionEvent) => {
      // bfcache 復帰時は凍結前の購読が死んでいるため貼り直す。通常遷移では何もしない。
      if (event.persisted && !activeController) {
        void load().then(() => {
          if (gen === generation) void subscribe(gen);
        });
      }
    };
    window.addEventListener("pagehide", onPageHide);
    window.addEventListener("pageshow", onPageShow);
    // 起動順序: 初回 load() の後に SSE 購読（初回表示を購読確立に依存させない）。
    void load().then(() => {
      if (gen === generation) void subscribe(gen);
    });
    // 2 秒タイマは load() ではなく now 更新専用とし、経過時間をローカル再計算する。
    const tickTimer = setInterval(() => {
      now = Date.now();
    }, 2000);
    return () => {
      generation += 1;
      document.removeEventListener("visibilitychange", onVisibilityChange);
      window.removeEventListener("pagehide", onPageHide);
      window.removeEventListener("pageshow", onPageShow);
      activeController?.abort();
      activeController = null;
      fallbackCleanup?.();
      fallbackCleanup = null;
      clearInterval(tickTimer);
    };
  });
</script>

{#if view && view.runs.length}
  <section class="collapse collapse-arrow bg-surface-900 lg:collapse-open lg:[&>.collapse-title:after]:hidden">
    <input id="subagents-panel-toggle" type="checkbox" class="lg:hidden" aria-label={t("chat.subagents.toggle_aria")} />
    <h2 class="collapse-title px-2.5 py-1.5 text-xs font-semibold muted lg:cursor-auto">
      {t("chat.subagents.title")}
      {#if view.unnotified > 0}
        <span class="badge badge-primary badge-xs ml-1" data-subagents-unread>{t("chat.subagents.unread", { count: view.unnotified })}</span>
      {/if}
    </h2>
    <div class="collapse-content px-2.5 pb-2">
      <ul class="flex flex-col gap-0">
        {#each view.runs as run (run.id)}
          <li>
            <a
              class="flex items-center gap-1.5 rounded-box px-1.5 py-0.5 text-xs leading-tight hover:bg-surface-700"
              href="{basePath}/sessions/{encodeURIComponent(run.child_session_id)}"
              title="{run.id} · {run.provider}/{run.model}"
            >
              {#if presetLabel(run)}
                <span class="min-w-0 max-w-[30%] shrink-0 truncate font-medium">{presetLabel(run)}</span>
              {/if}
              {#if displayName(run)}
                <span class="min-w-0 max-w-[45%] truncate font-medium">{displayName(run)}</span>
              {/if}
              {#if taskLabel(run)}
                <span class="min-w-0 flex-1 truncate muted">{taskLabel(run)}</span>
              {/if}
              <span class="shrink-0 {statusBadgeClass(run)}">{statusLabel(run)}</span>
              <span class="shrink-0 muted">{elapsedLabel(run)}</span>
            </a>
          </li>
        {/each}
      </ul>
    </div>
  </section>
{/if}
