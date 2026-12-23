<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    id = undefined,
    class: className = "",
    bodyClass = "",
    labelledBy = undefined,
    dataAttrs = undefined,
    children,
  }: {
    id?: string;
    class?: string;
    bodyClass?: string;
    labelledBy?: string;
    // 画面固有の data-* 属性（例: プロバイダ節の data-provider-section）。
    dataAttrs?: Record<string, string>;
    children: Snippet;
  } = $props();
</script>

<section {id} class="card bg-surface-900 {className}" aria-labelledby={labelledBy} {...dataAttrs}>
  <div class="card-body {bodyClass}">{@render children()}</div>
</section>
