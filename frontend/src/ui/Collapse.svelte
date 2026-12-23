<script lang="ts">
  import type { Snippet } from "svelte";

  let {
    class: className = "",
    summaryClass = "",
    openDesktop = false,
    label = undefined,
    title,
    children,
  }: {
    class?: string;
    summaryClass?: string;
    openDesktop?: boolean;
    label?: string;
    title: Snippet;
    children: Snippet;
  } = $props();

  const sectionClass = $derived(
    [
      "collapse",
      "collapse-arrow",
      className,
      openDesktop ? "lg:collapse-open lg:[&>.collapse-title:after]:hidden" : "",
    ]
      .filter(Boolean)
      .join(" "),
  );
</script>

<section class={sectionClass}>
  <input
    type="checkbox"
    class={openDesktop ? "lg:hidden" : ""}
    aria-label={label}
  />
  <h2 class="collapse-title {summaryClass}">{@render title()}</h2>
  <div class="collapse-content">{@render children()}</div>
</section>
