<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    class: className = "",
    children,
  }: {
    class?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(["join", className].filter(Boolean).join(" "));
</script>

<div class={classes}>{@render children()}</div>
