<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    panel = false,
    class: className = "",
    dataAttrs = undefined,
    el = $bindable(null),
    children,
  }: {
    panel?: boolean;
    class?: string;
    dataAttrs?: Record<string, string>;
    el?: HTMLUListElement | null;
    children: Snippet;
  } = $props();

  const classes = $derived(
    ["list", panel ? "panel" : "", className].filter(Boolean).join(" "),
  );
</script>

<ul class={classes} bind:this={el} {...dataAttrs}>{@render children()}</ul>
