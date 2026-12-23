<script lang="ts">
  import { t } from "../../i18n";
  import Icon from "./Icon.svelte";
  import ActionDirectoryField from "./ActionDirectoryField.svelte";
  import type { SessionSettingsDTO } from "../types";

  let {
    sessionID = "",
    cwd,
    basePath,
    csrfToken,
    settings = null,
    navigate = (href: string) => { window.location.href = href; },
  }: {
    sessionID?: string;
    cwd: string;
    basePath: string;
    csrfToken: string;
    settings?: SessionSettingsDTO | null;
    navigate?: (href: string) => void;
  } = $props();

  type Tab = "session" | "git" | "worktree" | "freeman";
  type SessionInherit = "summary" | "none";
  type GitAction = "git.commit_push" | "git.pull";
  type FreemanAction = "config" | "skills";
  type RunStatus = "running" | "completed" | "failed" | "stopped";
  type ActionRun = {
    run_id: string;
    session_id: string;
    turn_id?: string;
    token?: string;
    seq?: number;
  };
  type ActionResult = {
    id: string;
    action: string;
    title: string;
    status: RunStatus;
    session_id: string;
    turn_id?: string;
    result_text?: string;
    result_html?: string;
    error_text?: string;
    prompt_tokens: number;
    completion_tokens: number;
    cost_usd?: number;
    cost_known: boolean;
  };
  type DirectoryItem = { path: string; parent: string; directories: string[] };

  let dialog = $state<HTMLDialogElement | null>(null);
  let pickerDialog = $state<HTMLDialogElement | null>(null);
  let tab = $state<Tab>(sessionID ? "session" : "git");
  let gitAction = $state<GitAction>("git.commit_push");
  let sessionInherit = $state<SessionInherit>("none");
  let freemanAction = $state<FreemanAction>("config");
  let selectedModelIndex = $state(0);
  let selectedEffort = $state("auto");
  // 初期値は開くときに設定する。Props の変更をフォームへ追従させない。
  let repoDir = $state("");
  let targetDir = $state("");
  let destDir = $state("");
  let worktreeDescription = $state("");
  let commitDescription = $state("");
  let configContent = $state("");
  let skillURL = $state("");
  let starting = $state(false);
  let stopping = $state(false);
  let errorMessage = $state("");
  let activeRun = $state<ActionRun | null>(null);
  let result = $state<ActionResult | null>(null);
  let phase = $state("");
  let toolName = $state("");
  let elapsedSeconds = $state(0);
  let startedAt = 0;
  let elapsedTimer: ReturnType<typeof setInterval> | undefined;
  let streamController: AbortController | null = null;
  // 実行開始の POST（要約の生成を含む）を中断するためのコントローラ。
  let executeController: AbortController | null = null;
  // モデルが返した途中の本文（画面表示用）。
  let progressText = $state("");
  // snapshot の event_seq。これ以前の delta は再接続時の重複なので無視する（仕様 §9.2）。
  let progressSeq = $state(0);
  let resultTimer: ReturnType<typeof setTimeout> | undefined;
  let resultAttempts = 0;
  let dialogOpen = $state(false);
  let generation = 0;
  // ダイアログ内の画面。フォームで実行すると結果画面へ切り替わる（ウィザード風）。
  let screen = $state<"form" | "result">("form");
  // セッション作成タブの POST が成功し、2 秒後の自動遷移を待っている状態。
  let sessionCreated = $state(false);
  let navigateTimer: ReturnType<typeof setTimeout> | undefined;

  // フォルダピッカー。
  let pickerOpen = $state(false);
  let pickerTarget = $state<"repo" | "target" | "dest">("repo");
  let pickerPath = $state("");
  let pickerParent = $state("");
  let pickerDirectories = $state<string[]>([]);
  let pickerError = $state("");
  let pickerLoaded = $state(false);

  const running = $derived(activeRun !== null && result === null);
  // 結果画面で下部に「戻る」「閉じる」を出すか。セッション作成タブは成功時と実行中は出さない。
  const showResultButtons = $derived(
    screen === "result" && (tab !== "session" || (!sessionCreated && !starting)),
  );
  const phaseLabel = $derived(
    phase === "model"
      ? t("action.phase.model")
      : phase === "tool"
        ? t("action.phase.tool")
        : phase === "preparing"
          ? t("action.phase.preparing")
          : t("action.phase.running"),
  );
  const elapsedLabel = $derived(`${Math.floor(elapsedSeconds / 60)}m${String(elapsedSeconds % 60).padStart(2, "0")}s`);
  const url = (path: string) => `${basePath}${path}`;
  const actionRunsURL = (runID?: string) => {
    const base = sessionID
      ? `/sessions/${encodeURIComponent(sessionID)}/action-runs`
      : "/action-runs";
    return url(runID ? `${base}/${encodeURIComponent(runID)}` : base);
  };
  const hasModelSettings = $derived(Boolean(settings?.model_options?.length));
  const effortLevels = $derived.by(() => {
    if (!settings) return [];
    const opt = settings.model_options.find((item) => String(item.index) === String(selectedModelIndex));
    return opt?.reasoning_levels?.length ? opt.reasoning_levels : settings.reasoning_levels;
  });
  const sessionDescription = $derived.by(() => {
    const base = sessionInherit === "summary"
      ? t("action.session_description.summary")
      : t("action.session_description.none");
    return `${base}${t("action.session_description.suffix")}`;
  });
  const executeLabel = $derived(
    starting
      ? tab === "session" && sessionInherit === "summary"
        ? t("action.execute.summarizing")
        : t("action.execute.starting")
      : tab === "session"
        ? t("action.execute.create_and_open")
        : t("action.execute.run"),
  );

  // モデルを切り替えたとき、使えない Thinking Level は auto へ寄せる（Settings.svelte と同仕様）。
  function onModelChange() {
    if (effortLevels.length && !effortLevels.includes(selectedEffort)) {
      selectedEffort = "auto";
    }
  }

  function visionLabel(opt: { vision_supported?: boolean }): string {
    return opt?.vision_supported === false ? t("chat.settings.vision_unsupported") : "";
  }

  export function open() {
    // 再オープン時は必ずフォーム画面から始め、前回の入力値と実行状態を引き継がない。
    initializeForm();
    dialogOpen = true;
    if (dialog && !dialog.open) dialog.showModal();
  }

  function close() {
    // 実行中は閉じられない（キャンセルを使う）。
    if (starting || running) return;
    // 購読と結果取得だけを止める。サーバー側の実行は継続し、終了時に自動削除される。
    dialogOpen = false;
    generation += 1;
    streamController?.abort();
    streamController = null;
    if (resultTimer) clearTimeout(resultTimer);
    resultTimer = undefined;
    cancelNavigateTimer();
    stopElapsed();
    dialog?.close();
  }

  function cancelNavigateTimer() {
    if (navigateTimer) clearTimeout(navigateTimer);
    navigateTimer = undefined;
  }

  function initializeForm() {
    generation += 1;
    streamController?.abort();
    streamController = null;
    if (resultTimer) clearTimeout(resultTimer);
    resultTimer = undefined;
    cancelNavigateTimer();
    stopElapsed();
    screen = "form";
    tab = sessionID ? "session" : "git";
    gitAction = "git.commit_push";
    sessionInherit = "none";
    freemanAction = "config";
    selectedModelIndex = settings?.current_model_index ?? 0;
    selectedEffort = settings?.reasoning_effort || "auto";
    repoDir = cwd;
    targetDir = cwd;
    destDir = "";
    worktreeDescription = "";
    commitDescription = "";
    configContent = "";
    skillURL = "";
    starting = false;
    stopping = false;
    errorMessage = "";
    activeRun = null;
    result = null;
    resultAttempts = 0;
    sessionCreated = false;
    phase = "";
    toolName = "";
    progressText = "";
    progressSeq = 0;
    elapsedSeconds = 0;
  }

  function selectTab(next: Tab, focus = false) {
    tab = next;
    errorMessage = "";
    if (focus) document.getElementById(`action-tab-${next}`)?.focus();
  }

  function availableTabs(): Tab[] {
    return sessionID ? ["session", "git", "worktree", "freeman"] : ["git", "worktree", "freeman"];
  }

  // Git・worktree・Freeman設定タブの入力欄で Ctrl/Cmd+Enter を押すと実行する。
  // セッション作成タブと、ラジオ・ボタンなどの非テキスト要素は対象外。
  function onPanelKeydown(event: KeyboardEvent) {
    if (tab === "session") return;
    if (event.key !== "Enter" || event.isComposing) return;
    if (!(event.ctrlKey || event.metaKey) || event.shiftKey || event.altKey) return;
    const target = event.target;
    const isTextEntry = target instanceof HTMLTextAreaElement
      || (target instanceof HTMLInputElement
        && !["radio", "checkbox", "button", "submit", "reset", "file", "range", "color"].includes(target.type));
    if (!isTextEntry) return;
    event.preventDefault();
    // execute() 側で starting / running 中の二重実行を防いでいる。
    void execute();
  }

  function onTabKeydown(event: KeyboardEvent) {
    if (running) return;
    const tabs = availableTabs();
    const current = tabs.indexOf(tab);
    if (current < 0) return;
    let next: Tab | undefined;
    if (event.key === "ArrowRight") next = tabs[(current + 1) % tabs.length];
    else if (event.key === "ArrowLeft") next = tabs[(current - 1 + tabs.length) % tabs.length];
    else if (event.key === "Home") next = tabs[0];
    else if (event.key === "End") next = tabs[tabs.length - 1];
    if (!next) return;
    event.preventDefault();
    selectTab(next, true);
  }

  function actionParams(): Record<string, string> {
    if (tab === "session") {
      return {
        cwd: targetDir,
        inherit: sessionInherit,
      };
    }
    if (tab === "worktree") {
      return { repo_dir: repoDir, dest_dir: destDir, description: worktreeDescription };
    }
    if (tab === "freeman") {
      return freemanAction === "config"
        ? { content: configContent, cwd: targetDir }
        : { url: skillURL, cwd: targetDir };
    }
    if (gitAction === "git.commit_push") {
      return { cwd: targetDir, description: commitDescription };
    }
    return { cwd: targetDir };
  }

  async function execute() {
    if (starting || running) return;
    starting = true;
    const requestGeneration = ++generation;
    const isSessionCreate = tab === "session";
    stopping = false;
    resultAttempts = 0;
    errorMessage = "";
    result = null;
    activeRun = null;
    sessionCreated = false;
    phase = "preparing";
    toolName = "";
    progressText = "";
    progressSeq = 0;
    // 実行ボタンを押した直後に結果画面へ切り替え、進捗と結果はそちらで表示する。
    screen = "result";
    try {
      const action = tab === "session"
        ? "session.create"
        : tab === "worktree"
          ? "git.worktree"
          : tab === "freeman"
            ? (freemanAction === "config" ? "freeman.config" : "freeman.skill_install")
            : gitAction;
      const body: Record<string, unknown> = { action, params: actionParams() };
      if (hasModelSettings) {
        body.model_index = Number(selectedModelIndex);
        body.reasoning_effort = selectedEffort;
      }
      executeController = new AbortController();
      const response = await fetch(actionRunsURL(), {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken, Accept: "application/json" },
        body: JSON.stringify(body),
        signal: executeController.signal,
      });
      const payload = (await response.json().catch(() => ({}))) as ActionRun & { error?: string };
      if (requestGeneration !== generation || !dialogOpen) return;
      if (!response.ok) {
        errorMessage = payload.error || t("action.error.start_failed_status", { status: response.status });
        return;
      }
      if (isSessionCreate && payload.session_id) {
        // POST 成功時点から 2 秒後に新セッション画面へ移動する。
        sessionCreated = true;
        const href = url(`/sessions/${encodeURIComponent(payload.session_id)}`);
        navigateTimer = setTimeout(() => {
          navigateTimer = undefined;
          if (requestGeneration === generation && dialogOpen) navigate(href);
        }, 2000);
        return;
      }
      activeRun = payload;
      result = null;
      if (payload.turn_id) {
        startedAt = Date.now();
        elapsedSeconds = 0;
        elapsedTimer = setInterval(() => { elapsedSeconds = Math.floor((Date.now() - startedAt) / 1000); }, 1000);
        void stream(payload.turn_id, payload.token || "", requestGeneration);
      } else {
        // 指示なしのセッション作成はターンを持たない。短い確定待ちの後、結果を取得する。
        scheduleResultFetch(requestGeneration);
      }
    } catch (error) {
      // キャンセルによる中断はエラーではない。
      if (error instanceof DOMException && error.name === "AbortError") return;
      if (requestGeneration === generation && dialogOpen) {
        errorMessage = t("action.error.start_failed_detail", { detail: error instanceof Error ? error.message : String(error) });
      }
    } finally {
      executeController = null;
      if (requestGeneration === generation) starting = false;
    }
  }

  function stopElapsed() {
    if (elapsedTimer) clearInterval(elapsedTimer);
    elapsedTimer = undefined;
  }

  async function stream(turnID: string, token: string, requestGeneration: number) {
    if (requestGeneration !== generation || !dialogOpen) return;
    streamController?.abort();
    const controller = new AbortController();
    streamController = controller;
    let nextToken = token;
    try {
      for (;;) {
        const headers: Record<string, string> = { Accept: "text/event-stream" };
        if (nextToken) headers["X-Freeman-Turn-Token"] = nextToken;
        const response = await fetch(url(`/turns/${encodeURIComponent(turnID)}/events`), {
          headers,
          signal: controller.signal,
        });
        if (!response.ok || !response.body) {
          const payload = (await response.json().catch(() => ({}))) as { error?: string };
          throw new Error(payload.error || t("action.error.subscribe_failed_status", { status: response.status }));
        }
        nextToken = "";
        const terminal = await readEvents(response, requestGeneration);
        if (requestGeneration !== generation || !dialogOpen) return;
        if (terminal) {
          stopElapsed();
          scheduleResultFetch(requestGeneration);
          return;
        }
        // サーバーが購読を閉じた場合は、結果取得で確定状態を確認する。
        stopElapsed();
        scheduleResultFetch(requestGeneration);
        return;
      }
    } catch (error) {
      if (error instanceof DOMException && error.name === "AbortError") return;
      if (requestGeneration !== generation || !dialogOpen) return;
      errorMessage = t("action.error.subscribe_failed_detail", { detail: error instanceof Error ? error.message : String(error) });
      stopElapsed();
      scheduleResultFetch(requestGeneration);
    } finally {
      if (streamController === controller) streamController = null;
    }
  }

  async function readEvents(response: Response, requestGeneration: number): Promise<boolean> {
    const reader = response.body!.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return false;
      buffer += decoder.decode(value, { stream: true });
      let index = buffer.indexOf("\n\n");
      while (index >= 0) {
        const chunk = buffer.slice(0, index);
        buffer = buffer.slice(index + 2);
        let name = "message";
        let data = "";
        for (const line of chunk.split("\n")) {
          if (line.startsWith("event:")) name = line.slice(6).trim();
          else if (line.startsWith("data:")) data += line.slice(5).trim();
        }
        if (data) {
          try {
            const payload = JSON.parse(data) as Record<string, unknown>;
            if (requestGeneration !== generation || !dialogOpen) return true;
            if (name === "phase") phase = String(payload.phase || "");
            if (name === "snapshot" && payload.phase) phase = String(payload.phase);
            // モデルの途中本文は差分を足し、再基準化の snapshot は表示を置き換える。
            // ツール実行に移ると前の応答は終わりなので、表示を切り替える。
            if (name === "delta" && Number(payload.event_seq || 0) > progressSeq) {
              progressText += String(payload.text || "");
            }
            if (name === "snapshot") {
              progressSeq = Number(payload.event_seq || 0);
              progressText = String(payload.text || "");
            }
            if (name === "tool") {
              toolName = String(payload.name || "");
              progressText = "";
            }
            if (name === "done" || name === "error") {
              await reader.cancel().catch(() => undefined);
              return true;
            }
          } catch { /* 不正な 1 イベントは表示へ影響させず無視する */ }
        }
        index = buffer.indexOf("\n\n");
      }
    }
  }

  function scheduleResultFetch(requestGeneration = generation) {
    if (resultTimer) clearTimeout(resultTimer);
    resultAttempts = 0;
    resultTimer = setTimeout(() => {
      resultTimer = undefined;
      void fetchResult(requestGeneration);
    }, 150);
  }

  async function fetchResult(requestGeneration: number) {
    const run = activeRun;
    if (!run || !dialogOpen || requestGeneration !== generation) return;
    resultAttempts += 1;
    try {
      const response = await fetch(actionRunsURL(run.run_id), {
        headers: { Accept: "application/json" },
      });
      const payload = (await response.json().catch(() => ({}))) as ActionResult & { error?: string };
      if (requestGeneration !== generation || !dialogOpen) return;
      if (!response.ok) throw new Error(payload.error || t("action.error.result_fetch_failed_status", { status: response.status }));
      resultAttempts = 0;
      if (payload.status === "running") {
        scheduleResultRetry(requestGeneration);
        return;
      }
      errorMessage = "";
      result = payload;
      activeRun = null;
      stopElapsed();
    } catch (error) {
      if (requestGeneration !== generation || !dialogOpen) return;
      errorMessage = t("action.error.result_fetch_failed_retry", { detail: error instanceof Error ? error.message : String(error) });
      scheduleResultRetry(requestGeneration);
    }
  }

  function scheduleResultRetry(requestGeneration: number) {
    if (requestGeneration !== generation || !dialogOpen || resultTimer) return;
    // SSE が切れた長時間実行でも結果を取りこぼさない。上限は設けず、最大 30 秒間隔で再試行する。
    const delay = Math.min(30_000, 250 * 2 ** Math.min(resultAttempts, 7));
    resultAttempts += 1;
    resultTimer = setTimeout(() => {
      resultTimer = undefined;
      void fetchResult(requestGeneration);
    }, delay);
  }

  // 実行中のキャンセル。開始中は開始の POST を中断し、ターン開始後は停止 API を呼ぶ。
  async function cancel() {
    if (stopping) return;
    if (activeRun?.turn_id) {
      await stop();
      return;
    }
    if (!starting || !executeController) {
      // ターン ID が未設定のまま実行中になった場合など、止める手段がない。
      errorMessage = t("action.error.cannot_stop");
      return;
    }
    // 世代を進めて、中断後に届く応答を無視する。
    generation += 1;
    executeController.abort();
    executeController = null;
    starting = false;
    errorMessage = "";
    // 空の結果画面を残さずフォームへ戻る（入力値は残す）。
    screen = "form";
    activeRun = null;
    result = null;
    phase = "";
    toolName = "";
    progressText = "";
    progressSeq = 0;
    elapsedSeconds = 0;
    if (resultTimer) clearTimeout(resultTimer);
    resultTimer = undefined;
    stopElapsed();
    cancelNavigateTimer();
  }

  async function stop() {
    const turnID = activeRun?.turn_id;
    if (!turnID || stopping) return;
    const requestGeneration = generation;
    stopping = true;
    errorMessage = "";
    try {
      const response = await fetch(url(`/turns/${encodeURIComponent(turnID)}/stop`), {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
      });
      if (requestGeneration !== generation || !dialogOpen) return;
      if (!response.ok && response.status !== 204) {
        const payload = (await response.json().catch(() => ({}))) as { error?: string };
        errorMessage = payload.error || t("action.error.cancel_failed_status", { status: response.status });
      }
    } catch (error) {
      if (requestGeneration === generation && dialogOpen) {
        errorMessage = t("action.error.cancel_failed_detail", { detail: error instanceof Error ? error.message : String(error) });
      }
    } finally {
      if (requestGeneration === generation) stopping = false;
    }
  }

  function openPicker(target: "repo" | "target" | "dest") {
    pickerTarget = target;
    pickerError = "";
    pickerLoaded = false;
    pickerOpen = true;
    const initial = target === "repo" ? repoDir : target === "target" ? targetDir : destDir;
    void loadDirectories(initial || cwd);
  }

  async function loadDirectories(path: string) {
    pickerLoaded = false;
    pickerError = "";
    try {
      const response = await fetch(url(`/directories?path=${encodeURIComponent(path)}`), {
        headers: { Accept: "application/json" },
      });
      const payload = (await response.json().catch(() => ({}))) as Partial<DirectoryItem> & { error?: string };
      if (!response.ok) throw new Error(payload.error || t("action.picker.read_failed"));
      pickerPath = payload.path || "";
      pickerParent = payload.parent || "";
      pickerDirectories = payload.directories || [];
    } catch (error) {
      pickerError = error instanceof Error ? error.message : String(error);
      pickerDirectories = [];
    } finally {
      pickerLoaded = true;
    }
  }

  function pickerUp() {
    if (pickerParent) void loadDirectories(pickerParent);
  }

  function pickerJoin(name: string) {
    const separator = pickerPath.endsWith("/") ? "" : "/";
    void loadDirectories(`${pickerPath}${separator}${name}`);
  }

  function closePicker() {
    if (pickerDialog?.open) pickerDialog.close();
    pickerOpen = false;
  }

  $effect(() => {
    const el = pickerDialog;
    if (pickerOpen && el && !el.open) {
      el.showModal();
    }
  });

  function selectDirectory() {
    if (!pickerPath) return;
    if (pickerTarget === "repo") repoDir = pickerPath;
    else if (pickerTarget === "target") targetDir = pickerPath;
    else destDir = pickerPath;
    closePicker();
  }

  function backToForm() {
    if (starting || running) return;
    // 結果を破棄してフォーム画面へ戻す。タブ選択と入力値はそのまま残す。
    generation += 1;
    streamController?.abort();
    streamController = null;
    stopping = false;
    screen = "form";
    activeRun = null;
    result = null;
    resultAttempts = 0;
    sessionCreated = false;
    errorMessage = "";
    phase = "";
    toolName = "";
    progressText = "";
    progressSeq = 0;
    elapsedSeconds = 0;
    if (resultTimer) clearTimeout(resultTimer);
    resultTimer = undefined;
    stopElapsed();
    cancelNavigateTimer();
  }
</script>

<dialog
  id="action-dialog"
  class="modal"
  aria-labelledby="action-dialog-title"
  bind:this={dialog}
  oncancel={(event) => {
    // 実行中は Esc で閉じない（キャンセルボタンを使う）。
    if (starting || running) event.preventDefault();
  }}
  onclose={() => {
    dialogOpen = false;
    generation += 1;
    streamController?.abort();
    streamController = null;
    if (resultTimer) clearTimeout(resultTimer);
    resultTimer = undefined;
    cancelNavigateTimer();
    stopElapsed();
  }}
>
  <div class="modal-box flex max-h-[88dvh] w-full max-w-2xl flex-col gap-4">
    <div class="flex items-center gap-2">
      <h2 id="action-dialog-title" class="grow text-base font-bold">{t("action.title")}</h2>
      {#if !starting && !running}
        <button type="button" class="btn btn-ghost btn-sm btn-square" aria-label={t("ui.close")} onclick={close}>×</button>
      {/if}
    </div>

    {#if screen === "form"}
    <div class="tabs tabs-border" role="tablist" tabindex="-1" aria-label={t("action.tabs_aria")} onkeydown={onTabKeydown}>
      {#if sessionID}
        <button type="button" role="tab" id="action-tab-session" aria-controls="action-tabpanel" class="tab {tab === 'session' ? 'tab-active' : ''}" aria-selected={tab === 'session'} tabindex={tab === 'session' ? 0 : -1} disabled={running} onclick={() => selectTab("session")}>{t("action.tab.session")}</button>
      {/if}
      <button type="button" role="tab" id="action-tab-git" aria-controls="action-tabpanel" class="tab {tab === 'git' ? 'tab-active' : ''}" aria-selected={tab === 'git'} tabindex={tab === 'git' ? 0 : -1} disabled={running} onclick={() => selectTab("git")}>Git</button>
      <button type="button" role="tab" id="action-tab-worktree" aria-controls="action-tabpanel" class="tab {tab === 'worktree' ? 'tab-active' : ''}" aria-selected={tab === 'worktree'} tabindex={tab === 'worktree' ? 0 : -1} disabled={running} onclick={() => selectTab("worktree")}>worktree</button>
      <button type="button" role="tab" id="action-tab-freeman" aria-controls="action-tabpanel" class="tab {tab === 'freeman' ? 'tab-active' : ''}" aria-selected={tab === 'freeman'} tabindex={tab === 'freeman' ? 0 : -1} disabled={running} onclick={() => selectTab("freeman")}>{t("action.tab.freeman")}</button>
    </div>

    {#if hasModelSettings && settings}
      <div class="grid grid-cols-1 gap-2 rounded-box border border-surface-700 bg-surface-950 p-2.5 sm:grid-cols-2">
        <label class="flex flex-col gap-1 text-xs">
          <span class="font-semibold muted">{t("chat.footer.model")}</span>
          <select
            id="action-model"
            class="select select-sm w-full text-xs"
            value={selectedModelIndex}
            disabled={starting || running}
            onchange={(event) => {
              selectedModelIndex = Number(event.currentTarget.value);
              onModelChange();
            }}
          >
            <button><selectedcontent></selectedcontent></button>
            {#each settings.model_options as opt (opt.index)}
              <option value={opt.index} title="{opt.model_id} / {opt.provider}">{opt.model_id} / {opt.provider}{visionLabel(opt)}</option>
            {/each}
          </select>
        </label>
        <label class="flex flex-col gap-1 text-xs">
          <span class="font-semibold muted">Thinking Level</span>
          <select
            id="action-effort"
            class="select select-sm w-full text-xs"
            value={selectedEffort}
            disabled={starting || running}
            onchange={(event) => {
              selectedEffort = event.currentTarget.value;
            }}
          >
            <button><selectedcontent></selectedcontent></button>
            {#each effortLevels as lvl (lvl)}
              <option value={lvl}>{lvl}</option>
            {/each}
          </select>
        </label>
      </div>
    {/if}

    <div id="action-tabpanel" role="tabpanel" aria-labelledby="action-tab-{tab}" tabindex="-1" class="min-h-0 grow overflow-y-auto pr-1" onkeydown={onPanelKeydown}>
      {#if tab === "session"}
        <div class="flex flex-col gap-3">
          <fieldset class="flex flex-wrap gap-x-4 gap-y-2 text-sm" disabled={running}>
            <legend class="mb-1 text-xs font-semibold muted">{t("action.inherit_legend")}</legend>
            <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="session-inherit" value="none" bind:group={sessionInherit} />{t("action.inherit_none")}</label>
            <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="session-inherit" value="summary" bind:group={sessionInherit} />{t("action.inherit_summary")}</label>
          </fieldset>
          <div class="flex flex-col gap-1 text-sm">{t("action.workdir")}
            <div class="join w-full">
              <input id="action-target-dir" class="input join-item min-w-0 grow font-mono text-xs" bind:value={targetDir} disabled={running} />
              <button type="button" class="btn join-item" onclick={() => openPicker("target")} disabled={running}><Icon name="folder-open" />{t("common.browse")}</button>
            </div>
          </div>
          <p class="text-xs muted">{sessionDescription}</p>
        </div>
      {:else if tab === "freeman"}
        <div class="flex flex-col gap-3">
          <fieldset class="grid grid-cols-2 gap-2 text-sm" disabled={running}>
            <legend class="sr-only">{t("action.content_legend")}</legend>
            <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="freeman-action" value="config" bind:group={freemanAction} />config.json</label>
            <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="freeman-action" value="skills" bind:group={freemanAction} />Skills</label>
          </fieldset>
          {#if freemanAction === "config"}
            <label class="flex flex-col gap-1 text-sm">{t("action.config_content_label")}
              <textarea id="action-config-content" class="textarea min-h-24 w-full" bind:value={configContent} placeholder={t("action.config_content_placeholder")} disabled={running}></textarea>
            </label>
            <p class="text-xs muted">{t("action.config_note")}</p>
          {:else}
            <label class="flex flex-col gap-1 text-sm">URL
              <input id="action-skill-url" class="input w-full font-mono text-xs" bind:value={skillURL} placeholder="https://github.com/..." disabled={running} />
            </label>
            <p class="text-xs muted">{t("action.skill_note")}</p>
          {/if}
          <p class="text-xs muted">{sessionID ? t("action.temp_with_parent") : t("action.temp_without_parent")}</p>
        </div>
      {:else}
        <div class="flex flex-col gap-3">
          {#if tab === "worktree"}
            <ActionDirectoryField label={t("action.repo")} bind:value={repoDir} disabled={running} onBrowse={() => openPicker("repo")} />
            <ActionDirectoryField label={t("action.dest")} bind:value={destDir} disabled={running} onBrowse={() => openPicker("dest")} />
            <label class="flex flex-col gap-1 text-sm">{t("action.short_description")}
              <textarea id="action-worktree-description" class="textarea min-h-20 w-full" bind:value={worktreeDescription} placeholder={t("action.worktree_placeholder")} disabled={running}></textarea>
            </label>
          {:else}
            <fieldset class="grid grid-cols-2 gap-2 text-sm" disabled={running}>
              <legend class="sr-only">{t("action.content_legend")}</legend>
              <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="git-action" value="git.commit_push" bind:group={gitAction} />commit + push</label>
              <label class="flex items-center gap-2"><input type="radio" class="radio radio-sm" name="git-action" value="git.pull" bind:group={gitAction} />pull（fast-forward）</label>
            </fieldset>
            <ActionDirectoryField label={t("action.target_folder")} bind:value={targetDir} disabled={running} onBrowse={() => openPicker("target")} />
            {#if gitAction === "git.commit_push"}
              <label class="flex flex-col gap-1 text-sm">{t("action.short_description_optional")}
                <textarea id="action-commit-description" class="textarea min-h-20 w-full" bind:value={commitDescription} disabled={running}></textarea>
              </label>
            {/if}
          {/if}
          <p class="text-xs muted">{sessionID ? t("action.temp_with_parent") : t("action.temp_without_parent")}</p>
        </div>
      {/if}

      {#if errorMessage}<div class="alert alert-error alert-soft mt-3 text-sm" role="alert">{errorMessage}</div>{/if}
    </div>
    {:else}
    <div class="min-h-0 grow overflow-y-auto pr-1">
      {#if errorMessage}<div class="alert alert-error alert-soft mt-4 text-sm" role="alert">{errorMessage}</div>{/if}
      {#if sessionCreated}
        <p class="mt-4 text-sm" aria-live="polite">{t("action.created_notice")}</p>
      {/if}
      {#if starting || activeRun}
        <section class="mt-4 flex flex-col gap-2 rounded-box border border-surface-700 p-3" aria-live="polite">
          <div class="flex items-center gap-2 text-sm">
            {#if starting || running}<span class="loading loading-sm"></span>{/if}
            <span class="grow">{starting ? phaseLabel : running ? `${phaseLabel} ${elapsedLabel}` : t("action.finalizing")}</span>
            <button type="button" class="btn btn-outline btn-error btn-sm" disabled={stopping} onclick={cancel}><Icon name="stop" />{t("confirm.cancel")}</button>
          </div>
          {#if progressText}<div class="max-h-40 overflow-y-auto rounded-box bg-surface-950 p-2 text-xs whitespace-pre-wrap" aria-live="polite">{progressText}</div>{/if}
          {#if toolName}<p class="text-xs muted">{t("action.tool_running", { toolName })}</p>{/if}
          {#if starting && !activeRun}
            {#if tab === "session" && sessionInherit === "summary"}
              <p class="text-xs muted">{t("action.progress.summarizing")}</p>
            {:else}
              <p class="text-xs muted">{t("action.progress.starting")}</p>
            {/if}
          {:else if activeRun?.turn_id}
            <p class="text-xs muted">{t("action.progress.cancel_hint")}</p>
          {:else}
            <p class="text-xs muted">{t("action.progress.finalizing")}</p>
          {/if}
        </section>
      {/if}
      {#if result}
        <section class="mt-4 flex flex-col gap-2 rounded-box border border-surface-700 p-3" aria-live="polite">
          <h3 class="text-sm font-semibold">{t("action.result_heading", { status: result.status })}</h3>
          {#if result.error_text}<p class="text-sm text-error">{result.error_text}</p>{/if}
          {#if result.result_html}<div class="markdown max-h-72 overflow-y-auto text-sm">{@html result.result_html}</div>
          {:else if result.result_text}<p class="text-sm whitespace-pre-wrap">{result.result_text}</p>{/if}
          <p class="text-xs muted">{t("action.token_usage", { input: result.prompt_tokens, output: result.completion_tokens })}{#if result.cost_usd !== undefined}{t("action.cost", { cost: result.cost_usd.toFixed(6) })}{:else if !result.cost_known}{t("action.cost_unknown")}{/if}</p>
          {#if result.action === "session.create"}
            <a class="btn btn-primary btn-sm self-start" href={url(`/sessions/${encodeURIComponent(result.session_id)}`)}>{t("action.open")}</a>
          {/if}
        </section>
      {/if}
    </div>
    {/if}

    {#if screen === "form" || showResultButtons}
      <div class="modal-action mt-0">
        {#if screen === "form"}
          <button type="button" class="btn btn-primary btn-sm" disabled={starting || running} onclick={() => void execute()}><Icon name="lightning" />{executeLabel}</button>
          <button type="button" class="btn btn-ghost btn-sm" onclick={close}>{t("ui.close")}</button>
        {:else}
          <button type="button" class="btn btn-ghost btn-sm" disabled={starting || running} onclick={backToForm}>{t("action.back")}</button>
          <button type="button" class="btn btn-ghost btn-sm" disabled={starting || running} onclick={close}>{t("ui.close")}</button>
        {/if}
      </div>
    {/if}
  </div>
  <form method="dialog" class="modal-backdrop"><button aria-label={t("ui.close")} disabled={starting || running}>{t("ui.close")}</button></form>
</dialog>

{#if pickerOpen}
  <dialog
    bind:this={pickerDialog}
    class="modal"
    aria-labelledby="action-directory-title"
    onclose={() => { pickerOpen = false; }}
  >
    <div class="modal-box flex max-h-[75dvh] w-full max-w-lg flex-col gap-3">
      <h2 id="action-directory-title" class="text-base font-bold">{t("action.picker.title")}</h2>
      <div class="join w-full">
        <button type="button" class="btn join-item btn-sm" aria-label={t("top.parent_dir")} onclick={pickerUp} disabled={!pickerParent}><Icon name="arrow-up" /></button>
        <span class="join-item flex min-w-0 flex-1 items-center truncate bg-surface-950 px-3 font-mono text-xs">{pickerPath}</span>
      </div>
      {#if pickerError}<p class="text-sm text-error" role="alert">{pickerError}</p>{/if}
      <ul class="min-h-24 overflow-y-auto overscroll-contain">
        {#each pickerDirectories as name (name)}
          <li><button type="button" class="btn btn-ghost btn-sm w-full justify-start" onclick={() => pickerJoin(name)}><Icon name="folder-open" /><span class="truncate">{name}</span></button></li>
        {/each}
        {#if pickerLoaded && pickerDirectories.length === 0}<li class="px-3 py-2 text-sm muted">{t("top.no_subdirs")}</li>{/if}
      </ul>
      <div class="modal-action">
        <button type="button" class="btn btn-primary btn-sm" onclick={selectDirectory} disabled={!pickerPath}><Icon name="check" />{t("action.picker.select")}</button>
        <button type="button" class="btn btn-ghost btn-sm" onclick={closePicker}>{t("confirm.cancel")}</button>
      </div>
    </div>
    <form method="dialog" class="modal-backdrop"><button aria-label={t("ui.close")}>{t("ui.close")}</button></form>
  </dialog>
{/if}
