<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    label,
    forId = undefined,
    hint = undefined,
    class: className = "",
    children,
  }: {
    label: string;
    forId?: string;
    hint?: string;
    class?: string;
    children: Snippet;
  } = $props();
</script>

<div class="fieldset {className}">
  {#if forId}
    <label for={forId} class="fieldset-legend">{label}</label>
  {:else}
    <p class="fieldset-legend">{label}</p>
  {/if}
  {@render children()}
  {#if hint}<p class="label whitespace-normal">{hint}</p>{/if}
</div>
