<script lang="ts" module>
  /** セッション保持設定（Go の optionsSessionRetentionDTO に対応）。 */
  export interface MaintenanceRetention {
    max_sessions_per_cwd: number;
    trash_retention_days: number;
  }

  /** ゴミ箱の一覧 1 件（Go の optionsTrashedItemDTO に対応）。 */
  export interface MaintenanceTrashItem {
    id: string;
    title: string;
    deleted_at_label: string;
    auto_delete_label: string;
    cwd: string;
  }

  export interface MaintenanceStats {
    trashed_sessions: number;
    db_file_bytes_label: string;
    retention: MaintenanceRetention;
  }

  export interface MaintenanceResultData {
    sessions: number;
    orphans: number;
    file_bytes_label: string;
  }

  /** ゴミ箱の片付け画面の初期データ（Go の optionsMaintenanceDTO に対応）。 */
  export interface MaintenanceOptionsInitialData {
    stats: MaintenanceStats;
    blocked: string;
    notice: string;
    error: string;
    result: MaintenanceResultData | null;
    warnings: number;
    trash_items: MaintenanceTrashItem[];
    trash_total: number;
    trash_offset: number;
    has_more: boolean;
    base_path: string;
    csrf_token: string;
  }
</script>

<script lang="ts">
  import { t } from "../../i18n";
  import { errorMessage, optionsGet, OptionsApiError, optionsPost } from "../api";
  import Alert from "../../ui/Alert.svelte";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Dialog from "../../ui/Dialog.svelte";
  import Icon from "../../ui/Icon.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import Table from "../../ui/Table.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface MaintenanceResponse {
    stats: MaintenanceStats;
    blocked: string;
    notice: string;
    result: MaintenanceResultData | null;
    warnings: number;
    trash_items: MaintenanceTrashItem[];
    trash_total: number;
    trash_offset: number;
    has_more: boolean;
  }

  interface RestorePreviewResponse {
    evict_count: number;
    target_cwd: string;
  }

  interface RestoreResponse {
    stats: MaintenanceStats;
    trash_items: MaintenanceTrashItem[];
    trash_total: number;
    trash_offset: number;
    has_more: boolean;
    notice: string;
  }

  interface RetentionResponse {
    stats: MaintenanceStats;
    retention: MaintenanceRetention;
    notice: string;
    trash_items?: MaintenanceTrashItem[];
    trash_total?: number;
    trash_offset?: number;
    has_more?: boolean;
  }

  /** ゴミ箱一覧の続き取得の応答（GET /options/maintenance の DTO と同じ形）。 */
  type TrashPageResponse = MaintenanceOptionsInitialData;

  let { data }: { data: MaintenanceOptionsInitialData } = $props();

  let stats = $state<MaintenanceStats>(data.stats);
  let blocked = $state(data.blocked);
  let notice = $state(data.notice);
  let error = $state(data.error);
  let result = $state(data.result);
  let warnings = $state(data.warnings);
  let trashItems = $state<MaintenanceTrashItem[]>(data.trash_items ?? []);
  let trashTotal = $state(data.trash_total ?? 0);
  let trashOffset = $state(data.trash_offset ?? 0);
  let hasMore = $state(data.has_more ?? false);
  let running = $state(false);
  let confirmOpen = $state(false);
  let loadingMore = $state(false);
  let restoringId = $state<string | null>(null);
  let retentionSaving = $state(false);
  let restoreConfirmOpen = $state(false);
  let pendingRestore = $state<{ id: string; evictCount: number; targetCwd: string } | null>(null);

  // 保持設定の編集入力（文字列で持ち、保存時に数値検証する）。
  let maxSessionsInput = $state(String(data.stats?.retention?.max_sessions_per_cwd ?? 0));
  let trashDaysInput = $state(String(data.stats?.retention?.trash_retention_days ?? 0));

  const retentionLabel = $derived.by(() => {
    const r = stats.retention ?? { max_sessions_per_cwd: 0, trash_retention_days: 0 };
    const maxLabel = r.max_sessions_per_cwd === 0 ? t("options.maintenance.unlimited") : t("options.maintenance.count_label", { count: r.max_sessions_per_cwd });
    const daysLabel = r.trash_retention_days === 0 ? t("options.maintenance.manual_only") : t("options.maintenance.days", { count: r.trash_retention_days });
    return { maxLabel, daysLabel };
  });

  const trashRangeLabel = $derived(
    trashItems.length === 0
      ? t("options.maintenance.range_empty", { total: trashTotal })
      : t("options.maintenance.range", { total: trashTotal, shown: trashItems.length }),
  );

  function syncRetentionInputs(retention: MaintenanceRetention): void {
    maxSessionsInput = String(retention.max_sessions_per_cwd);
    trashDaysInput = String(retention.trash_retention_days);
  }

  function applyTrashPage(page: {
    trash_items?: MaintenanceTrashItem[];
    trash_total?: number;
    trash_offset?: number;
    has_more?: boolean;
  }): void {
    if (page.trash_items !== undefined) trashItems = page.trash_items;
    if (page.trash_total !== undefined) trashTotal = page.trash_total;
    if (page.trash_offset !== undefined) trashOffset = page.trash_offset;
    if (page.has_more !== undefined) hasMore = page.has_more;
    else if (page.trash_items !== undefined && page.trash_total !== undefined) {
      hasMore = (page.trash_offset ?? 0) + page.trash_items.length < page.trash_total;
    }
  }

  function openConfirm(event: SubmitEvent): void {
    event.preventDefault();
    if (running || blocked) return;
    confirmOpen = true;
  }

  async function runMaintenance(): Promise<void> {
    confirmOpen = false;
    if (running || blocked) return;
    running = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<MaintenanceResponse>(
        `${data.base_path}/options/maintenance`,
        data.csrf_token,
      );
      stats = res.stats;
      if (res.stats?.retention) syncRetentionInputs(res.stats.retention);
      blocked = res.blocked;
      notice = res.notice;
      result = res.result;
      warnings = res.warnings;
      applyTrashPage(res);
    } catch (err) {
      if (err instanceof OptionsApiError && err.status === 409) {
        blocked = err.message;
      } else {
        error = errorMessage(err);
      }
    } finally {
      running = false;
    }
  }

  async function loadMoreTrash(): Promise<void> {
    if (loadingMore || !hasMore) return;
    loadingMore = true;
    error = "";
    try {
      // offset は取得済み件数から計算し、既存分に追記する。
      const offset = trashItems.length;
      const res = await optionsGet<TrashPageResponse>(
        `${data.base_path}/options/maintenance?trash_offset=${offset}`,
      );
      const items = res.trash_items ?? [];
      trashItems = [...trashItems, ...items];
      if (res.trash_total !== undefined) trashTotal = res.trash_total;
      if (res.trash_offset !== undefined) trashOffset = res.trash_offset;
      if (res.has_more !== undefined) hasMore = res.has_more;
      else hasMore = offset + items.length < trashTotal;
      if (res.stats) {
        stats = res.stats;
        if (res.stats.retention) syncRetentionInputs(res.stats.retention);
      }
    } catch (err) {
      error = errorMessage(err);
    } finally {
      loadingMore = false;
    }
  }

  async function doRestore(id: string): Promise<void> {
    if (restoringId !== null) return;
    restoringId = id;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<RestoreResponse>(
        `${data.base_path}/options/maintenance/restore`,
        data.csrf_token,
        { id },
      );
      stats = res.stats;
      if (res.stats?.retention) syncRetentionInputs(res.stats.retention);
      applyTrashPage(res);
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      restoringId = null;
    }
  }

  async function startRestore(item: MaintenanceTrashItem): Promise<void> {
    if (restoringId !== null) return;
    error = "";
    try {
      const preview = await optionsGet<RestorePreviewResponse>(
        `${data.base_path}/options/maintenance/restore-preview?id=${encodeURIComponent(item.id)}`,
      );
      if (preview.evict_count > 0) {
        pendingRestore = { id: item.id, evictCount: preview.evict_count, targetCwd: preview.target_cwd };
        restoreConfirmOpen = true;
      } else {
        await doRestore(item.id);
      }
    } catch (err) {
      error = errorMessage(err);
    }
  }

  async function confirmRestore(): Promise<void> {
    const pending = pendingRestore;
    pendingRestore = null;
    restoreConfirmOpen = false;
    if (pending) await doRestore(pending.id);
  }

  async function saveRetention(): Promise<void> {
    if (retentionSaving) return;
    const maxSessions = Number(maxSessionsInput);
    const trashDays = Number(trashDaysInput);
    if (
      String(maxSessionsInput).trim() === "" ||
      String(trashDaysInput).trim() === "" ||
      !Number.isInteger(maxSessions) ||
      !Number.isInteger(trashDays) ||
      maxSessions < 0 ||
      trashDays < 0
    ) {
      error = t("options.maintenance.error.invalid_retention");
      notice = "";
      return;
    }
    retentionSaving = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<RetentionResponse>(
        `${data.base_path}/options/maintenance/retention`,
        data.csrf_token,
        { max_sessions_per_cwd: maxSessions, trash_retention_days: trashDays },
      );
      stats = res.stats;
      if (res.retention) syncRetentionInputs(res.retention);
      else if (res.stats?.retention) syncRetentionInputs(res.stats.retention);
      // 保存後の保持設定で計算し直した予定日を一覧へ反映する（決定事項 11）。
      if (res.trash_items !== undefined) applyTrashPage(res);
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      retentionSaving = false;
    }
  }

  function handleRetentionKeydown(event: KeyboardEvent): void {
    if (event.key === "Enter") {
      event.preventDefault();
      void saveRetention();
    }
  }
</script>

<OptionsPage current="maintenance" title={t("options.page.maintenance")} basePath={data.base_path}>
  {#snippet description()}{t("options.maintenance.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem
    message={error || notice}
    tone={error ? "error" : "success"}
    onclose={() => {
      if (error) error = "";
      else notice = "";
    }}
  />

  {#if blocked}
    <Alert tone="warning"><span>{blocked}</span></Alert>
  {/if}

  <Panel id="maintenance-stats" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.config.status_title")}</CardTitle>
    <dl class="grid grid-cols-1 gap-3 text-sm sm:grid-cols-2">
      <div>
        <dt class="muted">{t("options.maintenance.stat_trashed")}</dt>
        <dd class="text-sm font-semibold">{t("options.maintenance.count_label", { count: stats.trashed_sessions })}</dd>
      </div>
      <div>
        <dt class="muted">{t("options.maintenance.stat_db")}</dt>
        <dd class="text-sm font-semibold">{stats.db_file_bytes_label}</dd>
      </div>
      <div>
        <dt class="muted">{t("options.maintenance.stat_sessions_retention")}</dt>
        <dd class="text-sm font-semibold">{t("options.maintenance.per_cwd_label", { value: retentionLabel.maxLabel })}</dd>
      </div>
      <div>
        <dt class="muted">{t("options.maintenance.stat_trash_retention")}</dt>
        <dd class="text-sm font-semibold">{t("options.maintenance.trash_retained_label", { value: retentionLabel.daysLabel })}</dd>
      </div>
    </dl>

    <div class="flex flex-col gap-3 border-t border-base-content/10 pt-4">
      <p class="text-sm font-semibold">{t("options.maintenance.retention_title")}</p>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <label class="flex flex-col gap-1 text-xs">
          <span class="muted">{t("options.maintenance.max_sessions_label")}</span>
          <input
            id="maintenance-retention-max"
            name="max_sessions_per_cwd"
            type="number"
            min="0"
            step="1"
            class="input input-sm w-full"
            bind:value={maxSessionsInput}
            onkeydown={handleRetentionKeydown}
          />
        </label>
        <label class="flex flex-col gap-1 text-xs">
          <span class="muted">{t("options.maintenance.trash_days_label")}</span>
          <input
            id="maintenance-retention-days"
            name="trash_retention_days"
            type="number"
            min="0"
            step="1"
            class="input input-sm w-full"
            bind:value={trashDaysInput}
            onkeydown={handleRetentionKeydown}
          />
        </label>
      </div>
      <p class="text-xs muted">{t("options.maintenance.retention_hint")}</p>
      <div class="flex justify-end">
        <Button tone="primary" size="sm" disabled={retentionSaving} onclick={() => void saveRetention()}>
          <Icon name="floppy-disk" />{retentionSaving ? t("common.saving") : t("options.maintenance.save")}
        </Button>
      </div>
    </div>
  </Panel>

  <Panel id="maintenance-run" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.maintenance.run_title")}</CardTitle>
    <div class="text-sm">
      <ul class="list-disc space-y-1 pl-5">
        <li>{t("options.maintenance.run_item1_before")}<code>trash/</code>{t("options.maintenance.run_item1_after")}</li>
        <li>{t("options.maintenance.run_item2_before")}<code>VACUUM</code>{t("options.maintenance.run_item2_after")}</li>
        <li>{t("options.config.note_busy")}</li>
      </ul>
    </div>
    <form class="flex flex-col gap-3" onsubmit={openConfirm}>
      <div class="flex justify-end">
        <Button type="submit" tone="error" size="sm" disabled={!!blocked || running}>
          <Icon name="trash" />{running ? t("options.maintenance.deleting") : t("options.maintenance.run_button")}
        </Button>
      </div>
    </form>
  </Panel>

  <Panel id="maintenance-trash" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.maintenance.trash_title")}</CardTitle>
    <p class="text-sm muted">{trashRangeLabel}</p>
    <p class="text-xs muted">
      {t("options.maintenance.trash_note")}
    </p>
    {#if trashItems.length === 0}
      <p class="text-sm">{t("options.maintenance.trash_empty")}</p>
    {:else}
      <div class="overflow-x-auto">
        <Table class="w-full" caption={t("options.maintenance.trash_title")}>
          <thead>
            <tr>
              <th scope="col">{t("options.maintenance.col_title")}</th>
              <th scope="col">{t("options.maintenance.col_deleted_at")}</th>
              <th scope="col">{t("options.maintenance.col_auto_delete")}</th>
              <th scope="col">cwd</th>
              <th scope="col"><span class="sr-only">{t("options.maintenance.col_actions")}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each trashItems as item (item.id)}
              <tr>
                <td>{item.title || item.id}</td>
                <td>{item.deleted_at_label}</td>
                <td>{item.auto_delete_label || t("options.maintenance.auto_delete_none")}</td>
                <td class="break-all">{item.cwd}</td>
                <td>
                  <Button
                    size="sm"
                    disabled={restoringId === item.id}
                    onclick={() => void startRestore(item)}
                  >
                    <Icon name="arrows-clockwise" />{restoringId === item.id ? t("options.maintenance.restoring") : t("options.maintenance.restore")}
                  </Button>
                </td>
              </tr>
            {/each}
          </tbody>
        </Table>
      </div>
    {/if}
    {#if hasMore}
      <div class="flex justify-center">
        <Button id="maintenance-trash-more" size="sm" disabled={loadingMore} onclick={() => void loadMoreTrash()}>
          {loadingMore ? t("common.loading") : t("options.maintenance.load_more")}
        </Button>
      </div>
    {/if}
  </Panel>

  {#if result}
    <Panel id="maintenance-result" bodyClass="gap-3">
      <CardTitle class="text-base">{t("options.maintenance.result_title")}</CardTitle>
      <dl class="grid grid-cols-1 gap-3 text-sm sm:grid-cols-3">
        <div>
          <dt class="muted">{t("options.maintenance.stat_deleted_sessions")}</dt>
          <dd class="text-sm font-semibold">{t("options.maintenance.count_label", { count: result.sessions })}</dd>
        </div>
        <div>
          <dt class="muted">{t("options.maintenance.stat_orphans")}</dt>
          <dd class="text-sm font-semibold">{t("options.maintenance.count_label", { count: result.orphans })}</dd>
        </div>
        <div>
          <dt class="muted">{t("options.maintenance.stat_db")}</dt>
          <dd class="text-sm font-semibold">{result.file_bytes_label}</dd>
        </div>
      </dl>
      {#if warnings > 0}
        <Alert tone="warning"><span>{t("options.maintenance.warnings", { count: warnings })}</span></Alert>
      {/if}
    </Panel>
  {/if}
  {/snippet}
</OptionsPage>

<Dialog
  bind:open={confirmOpen}
  id="maintenance-confirm-dialog"
  title={t("confirm.title")}
  titleId="maintenance-confirm-title"
  describedBy="maintenance-confirm-message"
>
  <p id="maintenance-confirm-message" class="pt-2 text-sm whitespace-pre-wrap">
    {t("options.maintenance.confirm_body")}
  </p>
  {#snippet footer()}
    <Button id="maintenance-confirm-ok" tone="error" size="sm" onclick={() => void runMaintenance()}>{t("confirm.run")}</Button>
    <Button id="maintenance-confirm-cancel" tone="ghost" size="sm" onclick={() => (confirmOpen = false)}>{t("confirm.cancel")}</Button>
  {/snippet}
</Dialog>

<Dialog
  bind:open={restoreConfirmOpen}
  id="maintenance-restore-dialog"
  title={t("options.maintenance.restore_confirm_title")}
  titleId="maintenance-restore-title"
  describedBy="maintenance-restore-message"
>
  <p id="maintenance-restore-message" class="pt-2 text-sm whitespace-pre-wrap">
    {#if pendingRestore}
      {t("options.maintenance.restore_confirm_body", { evict: pendingRestore.evictCount, cwd: pendingRestore.targetCwd })}
    {/if}
  </p>
  {#snippet footer()}
    <Button id="maintenance-restore-confirm-ok" tone="primary" size="sm" onclick={() => void confirmRestore()}>{t("options.maintenance.restore_confirm_button")}</Button>
    <Button id="maintenance-restore-confirm-cancel" tone="ghost" size="sm" onclick={() => { restoreConfirmOpen = false; pendingRestore = null; }}>{t("confirm.cancel")}</Button>
  {/snippet}
</Dialog>
