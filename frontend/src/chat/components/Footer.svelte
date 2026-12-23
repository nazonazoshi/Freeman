<script lang="ts">
  import { t } from "../../i18n";
  import type { FooterState } from "../reducer";
  let { footer, cwd, gitBranch }: { footer: FooterState; cwd?: string; gitBranch?: string } = $props();
</script>

<dl class="flex flex-col gap-0.5 text-xs leading-snug">
  {#if cwd}
    <div class="stat-row"><dt class="shrink-0">cwd</dt><dd class="min-w-0 truncate text-end font-mono" title={cwd}>{cwd}</dd></div>
  {/if}
  {#if gitBranch}
    <div class="stat-row"><dt class="shrink-0">branch</dt><dd class="min-w-0 truncate text-end font-mono" title={gitBranch}>{gitBranch}</dd></div>
  {/if}
  <div class="stat-row"><dt class="shrink-0">{t("chat.footer.model")}</dt><dd class="min-w-0 truncate text-end font-mono" title={footer.model}>{footer.model}</dd></div>
  <div class="stat-row"><dt class="shrink-0">{t("chat.footer.provider")}</dt><dd class="min-w-0 truncate text-end font-mono" title={footer.provider}>{footer.provider}</dd></div>
  <div class="stat-row">
    <dt class="shrink-0">context</dt>
    <dd class="flex min-w-0 items-baseline justify-end gap-1"><strong class="tabular-nums">{footer.context_label}</strong>{#if footer.context_percent_label}<span class="muted">({footer.context_percent_label})</span>{/if}</dd>
  </div>
  <div class="stat-row"><dt class="shrink-0">cache</dt><dd class="tabular-nums">{footer.cached_label}</dd></div>
  <div class="stat-row"><dt class="shrink-0">cost</dt><dd class="tabular-nums">{footer.cost_label}</dd></div>
  <div class="stat-row"><dt class="shrink-0">{t("chat.footer.turn")}</dt><dd class="tabular-nums">{footer.turn_count}</dd></div>
</dl>
