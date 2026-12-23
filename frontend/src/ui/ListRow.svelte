<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    class: className = "",
    dataAttrs = undefined,
    hidden = false,
    children,
  }: {
    class?: string;
    dataAttrs?: Record<string, string>;
    hidden?: boolean;
    children: Snippet;
  } = $props();

  const classes = $derived(["list-row", className].filter(Boolean).join(" "));
</script>

<li class={classes} {hidden} {...dataAttrs}>{@render children()}</li>
