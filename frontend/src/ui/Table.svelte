<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    caption = undefined,
    class: className = "",
    children,
  }: {
    caption?: string;
    class?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(
    ["table", "table-sm", className].filter(Boolean).join(" "),
  );
</script>

<table class={classes}>{#if caption}<caption class="sr-only">{caption}</caption>{/if}{@render children()}</table>
