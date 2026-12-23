<script lang="ts">
  import { t } from "../../i18n";
  import type { RunningSessionDTO, RunningSessionsViewDTO } from "../types";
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

  let view: RunningSessionsViewDTO | null = $state(null);
  // 経過時間のローカル再計算用クロック。2 秒タイマだけが進める。
  let now = $state(Date.now());

  function elapsedLabel(session: RunningSessionDTO): string {
    return elapsedLabelOf(session, now);
  }

  function detailLabel(session: RunningSessionDTO): string {
    return `${session.session_id} · ${session.provider}/${session.model} · ${session.turn_id}`;
  }

  let follow: ChangedFollowState = initialChangedFollowState();
  let generation = 0;
  let pendingBehindHidden = false;

  async function loadOnce(gen: number): Promise<void> {
    const res = await fetch(
      `${basePath}/sessions/${encodeURIComponent(sessionID)}/running-sessions`,
      { headers: { Accept: "application/json" } },
    );
    if (!res.ok) return;
    const payload = (await res.json()) as RunningSessionsViewDTO;
    // セッション切替後に旧世代の遅い応答で新しい表示を上書きしない。
    if (gen === generation) view = payload;
  }

  // changed の洪水を1回の追従取得にまとめる。失敗時は前回表示を保持する。
  async function load(): Promise<void> {
    const req = requestChanged(follow);
    follow = req.state;
    if (!req.shouldLoad) return;
    const gen = generation;
    for (;;) {
      try {
        if (document.visibilityState === "visible") {
          pendingBehindHidden = false;
          await loadOnce(gen);
        } else {
          pendingBehindHidden = true;
        }
      } catch {
        // パネルの取得失敗でチャット本体を止めない。
      }
      if (gen !== generation) return;
      const fin = finishChanged(follow);
      follow = fin.state;
      if (!fin.shouldLoad) return;
    }
  }

  function sleep(ms: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }

  let activeController: AbortController | null = null;
  let fallbackTimer: ReturnType<typeof setInterval> | null = null;
  let subscribedGeneration = 0;

  function stopFallback(): void {
    if (fallbackTimer) clearInterval(fallbackTimer);
    fallbackTimer = null;
  }

  function startFallback(gen: number): void {
    stopFallback();
    now = Date.now();
    fallbackTimer = setInterval(() => {
      if (gen !== generation) return;
      now = Date.now();
      void load();
      // 縮退中も周期的に SSE へ復帰を試みる。
      if (!activeController) void subscribe(gen);
    }, 5000);
  }

  async function subscribe(gen: number): Promise<void> {
    // ポーリングからの復帰試行が多重購読を作らないようにする。
    if (gen !== generation || activeController || subscribedGeneration === gen) return;
    subscribedGeneration = gen;
    let attempt = 0;
    while (gen === generation && subscribedGeneration === gen) {
      let lastReceivedAt = Date.now();
      let watchdogTimer: ReturnType<typeof setInterval> | null = null;
      let controller: AbortController | null = null;
      let reader: ReadableStreamDefaultReader<Uint8Array> | null = null;
      try {
        controller = new AbortController();
        if (gen !== generation || subscribedGeneration !== gen) return;
        activeController = controller;
        const ctrl = controller;
        watchdogTimer = setInterval(() => {
          if (shouldReconnect(lastReceivedAt, Date.now())) ctrl.abort();
        }, 1000);
        const response = await fetch(
          `${basePath}/sessions/${encodeURIComponent(sessionID)}/running-sessions/events`,
          { headers: { Accept: "text/event-stream" }, signal: ctrl.signal },
        );
        if (!response.ok || !response.body) throw new Error(t("chat.subscribe_failed", { status: response.status }));
        // SSE が応答を返した時点で縮退ポーリングを止める。
        if (gen !== generation || subscribedGeneration !== gen) return;
        stopFallback();
        reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";
        // 応答とイベント受信が確立した接続は、連続失敗回数のリセットとする。
        attempt = 0;
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          const parsed = parseSseFrames(buffer);
          buffer = parsed.rest;
          for (const event of parsed.events) {
            if (gen !== generation || subscribedGeneration !== gen) return;
            lastReceivedAt = Date.now();
            if (event.name === "snapshot") {
              const payload = parseJsonEvent<RunningSessionsViewDTO>(event);
              if (payload) view = payload;
            } else if (event.name === "changed") {
              void load();
            }
          }
        }
        attempt += 1;
        if (attempt > 5) break;
        await sleep(500);
      } catch (error) {
        if (gen !== generation || subscribedGeneration !== gen) return;
        if (error instanceof DOMException && error.name === "AbortError") {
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
    if (subscribedGeneration === gen) subscribedGeneration = 0;
    if (gen === generation) startFallback(gen);
  }

  $effect(() => {
    const gen = ++generation;
    view = null;
    now = Date.now();
    follow = initialChangedFollowState();
    pendingBehindHidden = false;
    const onVisibilityChange = () => {
      if (document.visibilityState === "visible" && pendingBehindHidden) void load();
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    const onPageHide = () => {
      // bfcache 中に旧購読が再接続しないよう、この効果の世代を無効化する。
      generation += 1;
      subscribedGeneration = 0;
      activeController?.abort();
      activeController = null;
      stopFallback();
    };
    const onPageShow = (event: PageTransitionEvent) => {
      if (event.persisted) {
        // pagehide で無効化した購読を、現在の世代で貼り直す。
        const restoredGen = generation;
        follow = initialChangedFollowState();
        pendingBehindHidden = false;
        void load().then(() => {
          if (restoredGen === generation) void subscribe(restoredGen);
        });
      }
    };
    window.addEventListener("pagehide", onPageHide);
    window.addEventListener("pageshow", onPageShow);
    void load().then(() => {
      if (gen === generation) void subscribe(gen);
    });
    const tickTimer = setInterval(() => {
      now = Date.now();
    }, 2000);
    return () => {
      generation += 1;
      document.removeEventListener("visibilitychange", onVisibilityChange);
      window.removeEventListener("pagehide", onPageHide);
      window.removeEventListener("pageshow", onPageShow);
      subscribedGeneration = 0;
      activeController?.abort();
      activeController = null;
      stopFallback();
      clearInterval(tickTimer);
    };
  });
</script>

{#if view && view.sessions.length}
  <section class="collapse collapse-arrow bg-surface-900 lg:collapse-open lg:[&>.collapse-title:after]:hidden">
    <input id="running-sessions-panel-toggle" type="checkbox" class="lg:hidden" aria-label={t("chat.running.toggle_aria")} />
    <h2 class="collapse-title px-2.5 py-1.5 text-xs font-semibold muted lg:cursor-auto">
      {t("chat.running.title")}
      <span class="badge badge-primary badge-xs ml-1">{t("chat.running.count", { count: view.sessions.length })}</span>
    </h2>
    <div class="collapse-content px-2.5 pb-2">
      <ul class="flex max-h-64 flex-col gap-0 overflow-y-auto overscroll-contain">
        {#each view.sessions as session (session.session_id)}
          <li>
            <a
              class="flex items-center gap-1.5 rounded-box px-1.5 py-0.5 text-xs leading-tight hover:bg-surface-700"
              href="{basePath}/sessions/{encodeURIComponent(session.session_id)}"
              title={detailLabel(session)}
            >
              {#if session.kind === "subagent"}
                <span class="shrink-0 muted">{t("chat.running.subagent_short")}</span>
              {/if}
              <span class="min-w-0 flex-1 truncate font-medium">{session.title}</span>
              <span class="badge badge-soft badge-info badge-xs shrink-0">{t("session.running")}</span>
              <span class="shrink-0 muted">{elapsedLabel(session)}</span>
            </a>
          </li>
        {/each}
      </ul>
    </div>
  </section>
{/if}
