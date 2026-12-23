<script lang="ts">
  import type { Snippet } from "svelte";
  import OptionsNav from "./OptionsNav.svelte";

  let {
    current,
    title,
    basePath,
    description = undefined,
    snippet,
  }: {
    current: string;
    title: string;
    basePath: string;
    description?: Snippet;
    snippet: Snippet;
  } = $props();
</script>

<aside class="shrink-0 lg:sticky lg:top-16 lg:w-56">
  <OptionsNav {current} {basePath} />
</aside>

<div class="flex min-w-0 flex-1 flex-col gap-5">
  {#if description}
    <div>
      <h1 class="text-xl font-bold">{title}</h1>
      <p class="mt-1 text-sm muted">{@render description()}</p>
    </div>
  {:else}
    <h1 class="text-xl font-bold">{title}</h1>
  {/if}
  {@render snippet()}
</div>
