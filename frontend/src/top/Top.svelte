<script lang="ts" module>
  import type { SessionSettingsDTO } from "../chat/types";

  /** トップ画面の初期データ（Go の topDTO に対応）。 */
  export interface TopInitialData {
    groups: TopGroup[];
    default_cwd: string;
    default_selection: TopDefaultSelection;
    settings: SessionSettingsDTO | null;
    notice: string;
    base_path: string;
    csrf_token: string;
  }

  export interface TopGroup {
    id: string;
    path: string;
    has_path: boolean;
    label: string;
    running: boolean;
    rows: TopSessionRow[];
  }

  export interface TopSessionRow {
    id: string;
    title: string;
    updated_at_label: string;
    running: boolean;
    children: TopChildRow[];
  }

  export interface TopChildRow {
    id: string;
    display_title: string;
    preset: string;
    updated_at_label: string;
    running: boolean;
  }

  export interface TopDefaultSelection {
    provider: string;
    model: string;
    options: TopDefaultOption[];
  }

  export interface TopDefaultOption {
    index: number;
    provider: string;
    id: string;
    selected: boolean;
  }
</script>

<script lang="ts">
  import { t } from "../i18n";
  import { onMount } from "svelte";
  import ActionDialog from "../chat/components/ActionDialog.svelte";
  import Alert from "../ui/Alert.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import CardTitle from "../ui/CardTitle.svelte";
  import Dialog from "../ui/Dialog.svelte";
  import Field from "../ui/Field.svelte";
  import Icon from "../ui/Icon.svelte";
  import IconButton from "../ui/IconButton.svelte";
  import Input from "../ui/Input.svelte";
  import Join from "../ui/Join.svelte";
  import JoinItem from "../ui/JoinItem.svelte";
  import List from "../ui/List.svelte";
  import ListRow from "../ui/ListRow.svelte";
  import Panel from "../ui/Panel.svelte";
  import Select from "../ui/Select.svelte";
  import Tabs from "../ui/Tabs.svelte";
  import { createFaviconController } from "./favicon";

  let { data }: { data: TopInitialData } = $props();

  const basePath = data.base_path;
  const selectedPathKey = "session-tabs:selected-path";
  let actionDialog: ActionDialog | null = $state(null);

  // ヘッダーのアクションボタンはサーバー描画の shell にあるため、ここでクリックを結線する。
  $effect(() => {
    const button = document.getElementById("top-action-open");
    if (!button) return;
    const open = () => {
      if (document.querySelector("dialog[open]")) return;
      actionDialog?.open();
    };
    button.addEventListener("click", open);
    return () => button.removeEventListener("click", open);
  });

  let groups = $state<TopGroup[]>(data.groups);
  let cwd = $state(data.default_cwd);
  // 子セッションの折りたたみ開閉状態（親 id → 開閉）。再取得後も維持する。
  const detailsOpen = $state<Record<string, boolean>>({});
  // 実行中ターン（session_id → turn_id）。初期値は DTO の running 行。
  let activeTurns = $state<Map<string, string>>(initialActiveTurns(data.groups));

  function initialActiveTurns(list: TopGroup[]): Map<string, string> {
    const map = new Map<string, string>();
    for (const group of list) {
      for (const row of group.rows) {
        if (row.running) map.set(row.id, "");
      }
    }
    return map;
  }

  function isRunning(sessionID: string): boolean {
    return activeTurns.has(sessionID);
  }

  function groupPathLabel(group: TopGroup): string {
    return group.has_path ? group.path : t("views.no_cwd");
  }

  function groupDeleteConfirm(group: TopGroup): string {
    return t("top.group_delete_confirm", { path: groupPathLabel(group) });
  }

  const tabItems = $derived(
    groups.map((group) => ({
      id: group.id,
      label: group.label,
      path: group.path,
      running: group.rows.some((row) => activeTurns.has(row.id)),
    })),
  );

  // タブ選択状態: 保存済みパス（localStorage）→ 無ければ先頭。パス文字列で判定する。
  function initialSelectedID(): string {
    if (groups.length === 0) return "";
    let saved = "";
    try {
      saved = localStorage.getItem(selectedPathKey) || "";
    } catch {
      saved = "";
    }
    const found = groups.find((group) => group.path === saved);
    return (found ?? groups[0]).id;
  }

  let selectedId = $state(initialSelectedID());

  // 再取得後も選択を維持し、存在しなければ先頭へ。選択ごとにパスを保存する。
  $effect(() => {
    const current = groups;
    const id = selectedId;
    const group = current.find((g) => g.id === id);
    if (!group) {
      if (current.length > 0) selectedId = current[0].id;
      return;
    }
    try {
      localStorage.setItem(selectedPathKey, group.path);
    } catch {
      // 保存できなくても切り替えは続ける。
    }
  });

  // 既定モデル選択肢の初期値（selected の index 文字列）。
  const defaultOptions = data.default_selection.options;
  let defaultModelIndex = $state(
    String(defaultOptions.find((opt) => opt.selected)?.index ?? defaultOptions[0]?.index ?? ""),
  );

  // --- 一覧再取得（旧 session-list.js の移植） ---
  let refreshTimer: ReturnType<typeof setTimeout> | null = null;
  let fetching = false;
  let pendingRefresh = false;
  let deferredRefresh = false;

  function confirmDialogOpen(): boolean {
    const dialog = document.getElementById("confirm-dialog") as HTMLDialogElement | null;
    return dialog?.open ?? false;
  }

  function scheduleRefresh() {
    if (refreshTimer) clearTimeout(refreshTimer);
    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      requestRefresh();
    }, 200);
  }

  function requestRefresh() {
    if (document.hidden || confirmDialogOpen()) {
      deferredRefresh = true;
      return;
    }
    if (fetching) {
      pendingRefresh = true;
      return;
    }
    void fetchAndSwap();
  }

  async function fetchAndSwap() {
    fetching = true;
    try {
      const response = await fetch(`${basePath}/session-list`, {
        cache: "no-store",
        headers: { Accept: "application/json" },
      });
      if (!response.ok) return;
      const body = (await response.json()) as { groups?: TopGroup[] };
      // 取得中に隠れた／確認ダイアログが開いた場合は差し替えず、復帰・close 後に再取得する。
      if (document.hidden || confirmDialogOpen()) {
        deferredRefresh = true;
        return;
      }
      if (Array.isArray(body.groups)) groups = body.groups;
    } catch {
      // 失敗時は触らない。
      return;
    } finally {
      fetching = false;
      if (pendingRefresh) {
        pendingRefresh = false;
        requestRefresh();
      }
    }
  }

  function onVisibilityChange() {
    if (!document.hidden) {
      favicon.clearBadgeOnFocus();
      if (deferredRefresh) {
        deferredRefresh = false;
        requestRefresh();
      }
    }
  }

  function onFocus() {
    favicon.clearBadgeOnFocus();
  }

  function onDialogClose(event: Event) {
    if ((event.target as HTMLElement | null)?.id !== "confirm-dialog") return;
    if (deferredRefresh) {
      deferredRefresh = false;
      requestRefresh();
    }
  }

  // --- 実行中表示（SSE、旧 session-running.js の移植） ---
  // 実行中はナイフ回転アニメーション、全終了時は赤丸バッジ付き通常アイコンを表示する。
  const favicon = createFaviconController();

  function updateTabIndicator() {
    favicon.update(activeTurns.size);
  }

  function parseEvent(event: MessageEvent): Record<string, unknown> | null {
    try {
      return JSON.parse(event.data) as Record<string, unknown>;
    } catch {
      return null;
    }
  }

  // --- ディレクトリ選択（旧 dir-picker.js の移植） ---
  let pickerOpen = $state(false);
  let pickerCurrent = $state("");
  let pickerParent = $state("");
  let pickerDirs = $state<string[]>([]);
  let pickerError = $state("");

  function joinPath(base: string, name: string): string {
    return base === "/" ? `/${name}` : `${base}/${name}`;
  }

  async function loadDir(path: string) {
    pickerError = "";
    pickerDirs = [];
    let response: Response;
    try {
      const query = path ? `?path=${encodeURIComponent(path)}` : "";
      response = await fetch(`${basePath}/directories${query}`, {
        headers: { Accept: "application/json" },
      });
    } catch {
      pickerError = t("top.picker_error");
      return;
    }
    if (!response.ok) {
      const body = (await response.json().catch(() => ({}))) as { error?: string };
      pickerError = body.error || t("top.picker_error");
      return;
    }
    const body = (await response.json()) as {
      path?: string;
      parent?: string;
      directories?: string[];
    };
    pickerCurrent = body.path || "";
    pickerParent = body.parent || "";
    pickerDirs = body.directories || [];
  }

  function openPicker() {
    pickerOpen = true;
    void loadDir(cwd.trim());
  }

  function upDir() {
    if (pickerParent) void loadDir(pickerParent);
  }

  function selectDir() {
    if (pickerCurrent) cwd = pickerCurrent;
    pickerOpen = false;
  }

  onMount(() => {
    document.addEventListener("visibilitychange", onVisibilityChange);
    document.addEventListener("close", onDialogClose, true);
    window.addEventListener("focus", onFocus);
    updateTabIndicator();

    let source: EventSource | null = null;
    let lastReceivedAt = Date.now();
    // 初回 snapshot は SSR が最新なので一覧取得はしない。2回目以降は再取得する。
    let snapshotCount = 0;
    const touch = () => {
      lastReceivedAt = Date.now();
    };

    function handleSnapshot(event: MessageEvent) {
      const body = parseEvent(event);
      if (!body) return;
      const sessions = (Array.isArray(body.sessions) ? body.sessions : []) as {
        session_id?: string;
        turn_id?: string;
      }[];
      const next = new Map<string, string>();
      for (const session of sessions) {
        if (session?.session_id) next.set(session.session_id, session.turn_id ?? "");
      }
      activeTurns = next;
      updateTabIndicator();
      snapshotCount += 1;
      if (snapshotCount > 1) scheduleRefresh();
    }

    function handleStarted(event: MessageEvent) {
      const body = parseEvent(event);
      if (!body?.session_id) return;
      const next = new Map(activeTurns);
      next.set(String(body.session_id), String(body.turn_id ?? ""));
      activeTurns = next;
      updateTabIndicator();
    }

    function handleFinished(event: MessageEvent) {
      const body = parseEvent(event);
      if (!body?.session_id) return;
      // 現在表示中のターンと一致する場合のみ消す（古い finished で新ターンを消さない）。
      if (body.turn_id == null || activeTurns.get(String(body.session_id)) !== body.turn_id) return;
      const next = new Map(activeTurns);
      next.delete(String(body.session_id));
      activeTurns = next;
      updateTabIndicator();
    }

    function connect() {
      if (typeof EventSource === "undefined") return;
      source?.close();
      lastReceivedAt = Date.now();
      source = new EventSource(`${basePath}/active-turns/events`);
      source.addEventListener("snapshot", (event) => {
        touch();
        handleSnapshot(event as MessageEvent);
      });
      source.addEventListener("started", (event) => {
        touch();
        handleStarted(event as MessageEvent);
      });
      source.addEventListener("finished", (event) => {
        touch();
        handleFinished(event as MessageEvent);
      });
      source.addEventListener("sessions_changed", () => {
        touch();
        scheduleRefresh();
      });
      source.addEventListener("heartbeat", touch);
    }

    function onPagehide() {
      source?.close();
      source = null;
    }
    function onPageshow() {
      if (!source) connect();
    }
    window.addEventListener("pagehide", onPagehide);
    window.addEventListener("pageshow", onPageshow);

    // 30 秒無受信で再接続する（watchdog 5 秒間隔）。
    const watchdog = setInterval(() => {
      if (source && Date.now() - lastReceivedAt > 30000) connect();
    }, 5000);

    connect();

    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      document.removeEventListener("close", onDialogClose, true);
      window.removeEventListener("focus", onFocus);
      favicon.destroy();
      window.removeEventListener("pagehide", onPagehide);
      window.removeEventListener("pageshow", onPageshow);
      clearInterval(watchdog);
      if (refreshTimer) clearTimeout(refreshTimer);
      source?.close();
      source = null;
    };
  });
</script>

<h1 class="sr-only">Freeman</h1>

<aside
  class="flex min-w-0 flex-col gap-3 lg:sticky lg:top-16 lg:w-[36rem] lg:shrink-0"
  aria-labelledby="session-list-title"
>
  <h2 id="session-list-title" class="text-base font-bold">{t("top.session_list_title")}</h2>
  {#if groups.length > 0}
    <div class="flex min-w-0 flex-col">
      <Tabs items={tabItems} bind:selectedId />
      {#each groups as group (group.id)}
        <div
          class="session-panel flex min-w-0 flex-col"
          role="tabpanel"
          id="cwd-panel-{group.id}"
          aria-labelledby="cwd-tab-{group.id}"
          data-cwd-id={group.id}
          tabindex="0"
          hidden={group.id !== selectedId}
        >
          <h3 class="flex items-center gap-2 border-x border-surface-700 bg-surface-950 px-2 py-1 text-xs">
            <span class="flex min-w-0 items-center gap-1.5 muted">
              <Icon name="folder-open" />
              <span class="truncate font-mono" title={group.path}>{group.path}</span>
              <span class="shrink-0">{group.rows.length}</span>
            </span>
            <span class="ms-auto flex shrink-0 items-center gap-1">
              <form
                method="post"
                action="{basePath}/sessions/delete-cwd"
                class="shrink-0"
                data-confirm={groupDeleteConfirm(group)}
              >
                <input type="hidden" name="_csrf_token" value={data.csrf_token} />
                <input type="hidden" name="cwd" value={group.has_path ? group.path : ""} />
                <IconButton
                  type="submit"
                  icon="trash"
                  tone="ghost"
                  size="xs"
                  class="text-error"
                  title={t("top.delete_all_title", { path: groupPathLabel(group) })}
                  ariaLabel={t("top.delete_all_title", { path: groupPathLabel(group) })}
                />
              </form>
              {#if group.has_path}
                <form method="post" action="{basePath}/sessions" class="shrink-0">
                  <input type="hidden" name="_csrf_token" value={data.csrf_token} />
                  <input type="hidden" name="cwd" value={group.path} />
                  <Button
                    type="submit"
                    tone="warning"
                    size="xs"
                    square
                    title={t("top.new_session_in_cwd_title", { path: group.path })}
                    ariaLabel={t("top.new_session_in_cwd_aria", { path: group.path })}
                  ><Icon name="plus" /></Button>
                </form>
              {/if}
            </span>
          </h3>
          <div class="session-panel-scroll">
            <List panel>
              {#each group.rows as row (row.id)}
                <ListRow class="session-item items-center" dataAttrs={{ "data-session-id": row.id }}>
                  <a class="flex min-w-0 flex-1 items-baseline gap-2" href="{basePath}/sessions/{row.id}">
                    <span class="session-running inline-flex items-center" hidden={!isRunning(row.id)}>
                      <span class="knife-spinner" aria-hidden="true"><Icon name="knife" /></span>
                      <span class="sr-only">{t("session.running")}</span>
                    </span>
                    <span class="session-idle inline-flex items-center" hidden={isRunning(row.id)}>
                      <span class="file-idle muted" aria-hidden="true"><Icon name="file-fill" /></span>
                      <span class="sr-only">{t("top.not_running")}</span>
                    </span>
                    <span class="title min-w-0 truncate no-underline hover:underline">{row.title}</span>
                    <span class="ms-auto shrink-0 whitespace-nowrap text-xs muted">{row.updated_at_label}</span>
                  </a>
                  <form
                    method="post"
                    action="{basePath}/sessions/{row.id}/delete"
                    class="shrink-0"
                    data-confirm={t("session.delete_confirm")}
                  >
                    <input type="hidden" name="_csrf_token" value={data.csrf_token} />
                    <IconButton
                      type="submit"
                      icon="trash"
                      tone="ghost"
                      size="xs"
                      class="text-error"
                      title={t("session.delete")}
                      ariaLabel={t("top.delete_aria", { title: row.title })}
                    />
                  </form>
                </ListRow>
                {#if row.children?.length}
                  <ListRow class="session-children" dataAttrs={{ "data-subagent-children": row.id }}>
                    <details
                      open={detailsOpen[row.id] ?? false}
                      ontoggle={(event) => {
                        detailsOpen[row.id] = (event.currentTarget as HTMLDetailsElement).open;
                      }}
                    >
                      <summary class="flex cursor-pointer flex-wrap items-center gap-1.5 text-xs muted">
                        <Badge tone="info" size="xs" dataAttrs={{ "data-subagent-badge": "" }}>subagent</Badge>
                        <span>{t("top.subagent_count", { count: row.children.length })}</span>
                      </summary>
                      <List>
                        {#each row.children as child (child.id)}
                          <ListRow class="session-item items-center" dataAttrs={{ "data-subagent-session": child.id }}>
                            <a class="flex min-w-0 flex-1 items-center gap-1.5" href="{basePath}/sessions/{child.id}">
                              <Badge tone="info" size="xs" dataAttrs={{ "data-subagent-badge": "" }}>subagent</Badge>
                              <span class="title min-w-0 truncate no-underline hover:underline">{child.display_title}</span>
                              {#if child.preset}
                                <Badge tone="ghost" size="xs" dataAttrs={{ "data-subagent-preset": "" }}>{child.preset}</Badge>
                              {/if}
                              <span class="ms-auto shrink-0 whitespace-nowrap text-xs muted">
                                {child.updated_at_label}{child.running ? t("top.running_suffix") : ""}
                              </span>
                            </a>
                          </ListRow>
                        {/each}
                      </List>
                    </details>
                  </ListRow>
                {/if}
              {/each}
            </List>
          </div>
        </div>
      {/each}
    </div>
  {:else}
    <div class="rounded-box border border-dashed border-surface-700 p-6 text-center text-sm muted">
      {t("top.empty")}
    </div>
  {/if}
</aside>

<section class="min-w-0 flex-1" aria-labelledby="new-session-title">
  <Panel labelledBy="new-session-title" bodyClass="gap-4">
    <CardTitle id="new-session-title" class="text-base">{t("top.new_session_title")}</CardTitle>
    {#if data.notice}
      <Alert tone="success" class="text-sm"><span>{data.notice}</span></Alert>
    {/if}
    <form method="post" action="{basePath}/sessions" class="flex flex-col gap-4">
      <input type="hidden" name="_csrf_token" value={data.csrf_token} />
      <Field label={t("top.cwd_label")} forId="cwd-input">
        <Join class="w-full">
          <Input id="cwd-input" name="cwd" required autocomplete="off" joinItem class="w-full" bind:value={cwd} />
          <Button
            id="cwd-browse"
            type="button"
            joinItem
            ariaHaspopup="dialog"
            ariaControls="dir-picker"
            onclick={openPicker}
          ><Icon name="folder-open" />{t("top.browse")}</Button>
        </Join>
      </Field>
      <div class="flex flex-wrap items-center justify-end gap-2">
        <Button type="submit" tone="primary" size="sm"><Icon name="plus" />{t("top.start_session")}</Button>
      </div>
    </form>

    <form method="post" action="{basePath}/default-model" class="flex flex-col gap-2 border-t border-surface-700 pt-4">
      <input type="hidden" name="_csrf_token" value={data.csrf_token} />
      <Field
        label={t("top.default_model_label")}
        forId={defaultOptions.length > 0 ? "default-model-index" : undefined}
      >
        {#if defaultOptions.length > 0}
          <Select id="default-model-index" name="default_model_index" class="w-full" bind:value={defaultModelIndex}>
            {#each defaultOptions as option (option.index)}
              <option value={String(option.index)} title="{option.id} / {option.provider}">
                {option.id} / {option.provider}
              </option>
            {/each}
          </Select>
          <div class="flex justify-end">
            <Button type="submit" tone="primary" size="sm"><Icon name="check" />{t("top.save_default_model")}</Button>
          </div>
        {:else}
          <p class="rounded-box border border-dashed border-surface-700 p-3 text-sm muted">
            {t("top.no_default_models_before")}<a class="underline" href="{basePath}/options/providers">{t("top.options_link")}</a>{t("top.no_default_models_after")}
          </p>
        {/if}
      </Field>
    </form>
  </Panel>
</section>

<Dialog
  bind:open={pickerOpen}
  id="dir-picker"
  titleId="dir-picker-title"
  title={t("top.dir_picker_title")}
  class="flex max-h-[80dvh] w-full max-w-lg flex-col gap-3"
>
  <Join class="w-full">
    <Button
      type="button"
      size="sm"
      joinItem
      title={t("top.parent_dir")}
      ariaLabel={t("top.parent_dir")}
      disabled={!pickerParent}
      onclick={upDir}
    ><Icon name="arrow-up" /></Button>
    <JoinItem
      class="flex min-w-0 flex-1 items-center truncate bg-surface-950 px-3 font-mono text-xs"
      title={pickerCurrent}
    >{pickerCurrent}</JoinItem>
  </Join>
  <p
    role="alert"
    class={pickerError ? "text-sm text-error" : "hidden text-sm text-error"}
    hidden={!pickerError}
  >
    {pickerError}
  </p>
  <ul class="flex min-h-24 flex-col overflow-y-auto overscroll-contain">
    {#if pickerDirs.length === 0}
      <li class="px-3 py-2 text-sm muted">{t("top.no_subdirs")}</li>
    {:else}
      {#each pickerDirs as dir (dir)}
        <li>
          <Button
            type="button"
            tone="ghost"
            size="sm"
            class="w-full justify-start"
            onclick={() => loadDir(joinPath(pickerCurrent, dir))}
          ><Icon name="folder-open" /><span class="truncate">{dir}</span></Button>
        </li>
      {/each}
    {/if}
  </ul>
  {#snippet footer()}
    <Button type="button" tone="primary" size="sm" onclick={selectDir}>
      <Icon name="check" />{t("top.select_dir")}
    </Button>
    <Button type="button" tone="ghost" size="sm" onclick={() => (pickerOpen = false)}>{t("ui.close")}</Button>
  {/snippet}
</Dialog>

<ActionDialog
  bind:this={actionDialog}
  {cwd}
  basePath={basePath}
  csrfToken={data.csrf_token}
  settings={data.settings}
/>
