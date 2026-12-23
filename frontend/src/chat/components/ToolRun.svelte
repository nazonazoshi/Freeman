<script lang="ts">
  import { t } from "../../i18n";
  import type { ToolRunState } from "../reducer";
  import Icon from "./Icon.svelte";

  let { run }: { run: ToolRunState } = $props();

  // 実行中は完了後の再描画で本文（Output）が入るまで開けない（chat.js と同仕様）。
  function onSummaryClick(e: MouseEvent) {
    if (run.state === "running") e.preventDefault();
  }
</script>

<details class="collapse collapse-arrow tool mt-1 w-full rounded-box border border-surface-700 bg-surface-950">
  <summary class="collapse-title flex flex-wrap items-center gap-2 py-2 text-xs" onclick={onSummaryClick}>
    <Icon name="terminal-window" />
    <span class="tool-name font-mono font-semibold">{run.name}</span>
    <span class="tool-summary grow truncate muted">{run.summary}</span>
    {#if run.state === "running"}
      <span class="badge badge-soft badge-info badge-sm">{t("chat.tool.running")}</span>
      {#if run.started_label}<span class="tool-started tabular-nums opacity-50">{run.started_label}</span>{/if}
    {:else if run.failed}
      <span class="badge badge-soft badge-error badge-sm">{t("chat.tool.failed")}{#if run.exit_code !== 0} (exit {run.exit_code}){/if}</span>
      {#if run.ended_label}<span class="tool-ended tabular-nums opacity-50">{run.ended_label}</span>{/if}
      {#if run.duration_label}<span class="tool-duration tabular-nums opacity-50">{run.duration_label}</span>{/if}
    {:else}
      <span class="badge badge-soft badge-success badge-sm">{t("chat.tool.completed")}</span>
      {#if run.ended_label}<span class="tool-ended tabular-nums opacity-50">{run.ended_label}</span>{/if}
      {#if run.duration_label}<span class="tool-duration tabular-nums opacity-50">{run.duration_label}</span>{/if}
    {/if}
  </summary>
  <div class="collapse-content text-xs">
    {#if run.preview}<pre class="tool-preview mt-2 overflow-x-auto rounded-field bg-surface-900 p-2 whitespace-pre-wrap">{run.preview}</pre>{/if}
    <!-- ツール出力は Markdown にしない。サーバーはエスケープ済み HTML を返すため @html で出すが、
         markdown クラスは付けない（行頭 ## 等が見出し化しないようにする）。 -->
    {#if run.output}<pre class="tool-output mt-2 overflow-x-auto rounded-field bg-surface-900 p-2 whitespace-pre-wrap">{@html run.output}</pre>{/if}
  </div>
</details>
