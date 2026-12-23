<script lang="ts">
  import { t } from "../../i18n";
  import Icon from "./Icon.svelte";

  let {
    label,
    value = $bindable(""),
    disabled = false,
    onBrowse,
  }: {
    label: string;
    value?: string;
    disabled?: boolean;
    onBrowse: () => void;
  } = $props();
</script>

<div class="flex flex-col gap-1 text-sm">
  <label for="action-directory-{label}">{label}</label>
  <div class="join w-full">
    <input
      id="action-directory-{label}"
      class="input join-item min-w-0 grow font-mono text-xs"
      bind:value
      {disabled}
    />
    <button type="button" class="btn join-item" {disabled} onclick={onBrowse}><Icon name="folder-open" />{t("common.browse")}</button>
  </div>
</div>
