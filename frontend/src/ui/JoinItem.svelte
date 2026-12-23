<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    class: className = "",
    title = undefined,
    children,
  }: {
    class?: string;
    // dir-picker のパス表示用（完全なパスをツールチップで見る）。
    title?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(["join-item", className].filter(Boolean).join(" "));
</script>

<span class={classes} {title}>{@render children()}</span>
