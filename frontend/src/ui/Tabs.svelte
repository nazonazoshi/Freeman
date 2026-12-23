<script lang="ts" module>
  import { t } from "../i18n";
  export interface TabItem {
    id: string;
    label: string;
    path: string;
    running: boolean;
  }
</script>

<script lang="ts">
  import Icon from "./Icon.svelte";

  let {
    items,
    selectedId = $bindable(""),
    tabId = (id: string) => `cwd-tab-${id}`,
    panelId = (id: string) => `cwd-panel-${id}`,
  }: {
    items: TabItem[];
    selectedId?: string;
    tabId?: (id: string) => string;
    panelId?: (id: string) => string;
  } = $props();

  const tabEls = new Map<string, HTMLButtonElement>();
  let listEl = $state<HTMLDivElement | null>(null);

  function tabRef(node: HTMLButtonElement, id: string) {
    tabEls.set(id, node);
    return {
      destroy() {
        if (tabEls.get(id) === node) tabEls.delete(id);
      },
    };
  }

  function scrollTabIntoView(id: string) {
    const tab = tabEls.get(id);
    if (!tab || !listEl) return;
    const left = tab.offsetLeft - listEl.offsetLeft;
    listEl.scrollTo({ left: Math.max(0, left - 16), behavior: "auto" });
  }

  function select(id: string, focus = false) {
    selectedId = id;
    scrollTabIntoView(id);
    if (focus) tabEls.get(id)?.focus();
  }

  function onKeydown(event: KeyboardEvent) {
    if (items.length === 0) return;
    const current = items.findIndex((item) => item.id === selectedId);
    if (current < 0) return;
    let next: TabItem | null = null;
    if (event.key === "ArrowRight") next = items[(current + 1) % items.length];
    else if (event.key === "ArrowLeft") next = items[(current - 1 + items.length) % items.length];
    else if (event.key === "Home") next = items[0];
    else if (event.key === "End") next = items[items.length - 1];
    if (next) {
      event.preventDefault();
      select(next.id, true);
    }
  }
</script>

<div
  bind:this={listEl}
  class="session-tabs tabs tabs-lift"
  role="tablist"
  tabindex="-1"
  aria-label={t("ui.tabs_aria")}
  onkeydown={onKeydown}
>
  {#each items as item (item.id)}
    <button
      use:tabRef={item.id}
      type="button"
      role="tab"
      class="tab session-tab{item.id === selectedId ? ' tab-active' : ''}"
      id={tabId(item.id)}
      aria-selected={item.id === selectedId}
      aria-controls={panelId(item.id)}
      data-cwd-id={item.id}
      title={item.path}
      tabindex={item.id === selectedId ? 0 : -1}
      onclick={() => select(item.id)}
    >
      <span class="session-tab-label">{item.label}</span>
      <span class="tab-running inline-flex items-center" hidden={!item.running}>
        <span class="knife-spinner" aria-hidden="true"><Icon name="knife" /></span>
        <span class="sr-only">{t("session.running")}</span>
      </span>
    </button>
  {/each}
</div>
