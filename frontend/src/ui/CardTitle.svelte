<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    id = undefined,
    class: className = "",
    children,
  }: {
    id?: string;
    class?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(["card-title", className].filter(Boolean).join(" "));
</script>

<h2 {id} class={classes}>{@render children()}</h2>
