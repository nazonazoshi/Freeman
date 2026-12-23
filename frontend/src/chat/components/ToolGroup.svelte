<script lang="ts">
  import { t } from "../../i18n";
  import type { AttachmentDTO, ToolGroupState } from "../reducer";
  import { attachmentURL } from "../text";
  import Icon from "./Icon.svelte";
  import ToolRun from "./ToolRun.svelte";

  let { group, basePath = "", hideAttachments = false }: { group: ToolGroupState; basePath?: string; hideAttachments?: boolean } = $props();

  // ツール生成画像は開閉状態によらず見えるよう、グループの外に常に表示する。
  // どのツールの生成か分かるようツール名も添える。
  const attachments = $derived(
    group.runs.flatMap((run) =>
      // 画像なしツール（通常ツール）では attachments が無い場合があるため空として扱う。
      // ここで例外になると会話一覧全体の描画が止まってしまう。
      (run.attachments ?? []).map((att: AttachmentDTO) => ({ att, toolName: run.name })),
    ),
  );
  const attUrl = (id: string) => attachmentURL(basePath, id);

  function onSummaryClick(e: MouseEvent) {
    if (group.state === "running") e.preventDefault();
  }
</script>

{#if group.runs.length === 1}
  <ToolRun run={group.runs[0]} />
{:else}
  <details class="collapse collapse-arrow tool-group mt-1 w-full rounded-box border border-surface-700 bg-surface-950">
    <summary class="collapse-title flex flex-wrap items-center gap-2 py-2 text-xs" onclick={onSummaryClick}>
      <Icon name="terminal-window" />
      <span class="tool-group-count font-semibold">{t("chat.tool.count", { n: group.runs.length })}</span>
      <span class="tool-group-label grow truncate muted">{group.label}</span>
      {#if group.state === "running"}
        <span class="badge badge-soft badge-info badge-sm" data-group-badge>{t("chat.tool.running")}</span>
        {#if group.started_label}<span class="tool-group-started tabular-nums opacity-50">{group.started_label}</span>{/if}
      {:else if group.failed_count > 0 && group.failed_count < group.runs.length}
        <span class="badge badge-soft badge-warning badge-sm" data-group-badge>{t("chat.tool.partial_failed", { failed: group.failed_count, total: group.runs.length })}</span>
        {#if group.ended_label}<span class="tool-group-ended tabular-nums opacity-50">{group.ended_label}</span>{/if}
        <span class="tool-group-duration tabular-nums opacity-50" data-group-duration>{group.duration_label}</span>
      {:else if group.failed}
        <span class="badge badge-soft badge-error badge-sm" data-group-badge>{t("chat.tool.failed")}</span>
        {#if group.ended_label}<span class="tool-group-ended tabular-nums opacity-50">{group.ended_label}</span>{/if}
        <span class="tool-group-duration tabular-nums opacity-50" data-group-duration>{group.duration_label}</span>
      {:else}
        <span class="badge badge-soft badge-success badge-sm" data-group-badge>{t("chat.tool.completed")}</span>
        {#if group.ended_label}<span class="tool-group-ended tabular-nums opacity-50">{group.ended_label}</span>{/if}
        <span class="tool-group-duration tabular-nums opacity-50" data-group-duration>{group.duration_label}</span>
      {/if}
    </summary>
    <div class="collapse-content">
      {#each group.runs as run (run.tool_call_id || run.name + ":" + run.summary)}
        <ToolRun {run} />
      {/each}
    </div>
  </details>
{/if}

{#if !hideAttachments}
  {#each attachments as item (item.att.id)}
    {#if item.att.kind === "image"}
      <figure class="mt-1 flex flex-col items-center gap-1">
        <a href={attUrl(item.att.id)} target="_blank" rel="noopener"><img src={attUrl(item.att.id)} alt={item.att.filename} width={item.att.width || undefined} height={item.att.height || undefined} loading="lazy" class="tool-attachment-image max-h-48 max-w-full rounded-box border border-surface-700 object-contain" /></a>
        <figcaption class="text-xs muted" aria-hidden="true">{item.toolName}: {item.att.filename}</figcaption>
      </figure>
    {:else}
      <p class="mt-1"><span class="text-xs muted">{item.toolName}:</span> <a class="link link-hover" href={attUrl(item.att.id)} target="_blank" rel="noopener">{item.att.filename}</a></p>
    {/if}
  {/each}
{/if}
