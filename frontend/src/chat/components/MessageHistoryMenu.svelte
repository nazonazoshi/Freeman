<script lang="ts">
  import { t } from "../../i18n";
  import { tick } from "svelte";
  import type { MessageState } from "../reducer";
  import { titleShort, userMessageText } from "../text";
  import Icon from "./Icon.svelte";

  let { messages, onSelect }: {
    messages: MessageState[];
    // 選択された過去メッセージの生本文。呼び出し側が入力欄へ挿入する。
    onSelect: (text: string) => void;
  } = $props();

  const PREVIEW_RUNES = 80;
  let open = $state(false);
  let activeIndex = $state(-1);
  let wrapperEl = $state<HTMLDivElement | null>(null);
  let buttonEl = $state<HTMLButtonElement | null>(null);
  let listEl = $state<HTMLUListElement | null>(null);

  // 現在のセッションの過去の自分のメッセージ（新しい順）。長いものは 1 行に省略する。
  const entries = $derived.by(() => {
    const list: Array<{ key: string; text: string; label: string }> = [];
    for (let index = messages.length - 1; index >= 0; index -= 1) {
      const message = messages[index];
      if (message.role !== "user") continue;
      const text = userMessageText(message.blocks);
      if (!text) continue;
      const singleLine = text.replace(/\s+/g, " ").trim();
      list.push({ key: message.key, text, label: titleShort(singleLine, PREVIEW_RUNES) });
    }
    return list;
  });

  function focusItem(index: number) {
    activeIndex = index;
    const items = listEl?.querySelectorAll<HTMLButtonElement>(".history-item");
    const el = items?.[index];
    el?.focus();
    el?.scrollIntoView?.({ block: "nearest" });
  }

  function toggle() {
    if (open) {
      close();
      return;
    }
    open = true;
    activeIndex = entries.length > 0 ? entries.length - 1 : -1;
    if (activeIndex >= 0) {
      void tick().then(() => {
        if (open && activeIndex >= 0) focusItem(activeIndex);
      });
    }
  }
  function close() {
    open = false;
    activeIndex = -1;
  }

  function select(text: string) {
    close();
    onSelect(text);
  }

  // 開いている間は外側クリック、Escape、上下キー・Enter で操作する。
  $effect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (target && wrapperEl && !wrapperEl.contains(target)) close();
    };
    const onKeydown = (event: KeyboardEvent) => {
      if (event.isComposing) return;
      if (event.key === "Escape") {
        event.preventDefault();
        close();
        buttonEl?.focus();
        return;
      }
      if (event.altKey || event.ctrlKey || event.metaKey) return;
      if (entries.length === 0) return;
      if (event.key === "ArrowDown") {
        event.preventDefault();
        focusItem(activeIndex < 0 ? 0 : (activeIndex + 1) % entries.length);
        return;
      }
      if (event.key === "ArrowUp") {
        event.preventDefault();
        focusItem(activeIndex <= 0 ? entries.length - 1 : activeIndex - 1);
        return;
      }
      if (event.key === "Enter" && activeIndex >= 0 && activeIndex < entries.length) {
        event.preventDefault();
        select(entries[activeIndex].text);
      }
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("keydown", onKeydown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("keydown", onKeydown);
    };
  });
</script>

<div class="relative" bind:this={wrapperEl}>
  <button
    bind:this={buttonEl}
    type="button"
    id="history-open"
    class="btn btn-outline btn-sm btn-square size-9"
    aria-haspopup="menu"
    aria-expanded={open}
    aria-controls="history-popover"
    aria-label={t("chat.history.aria")}
    title={t("chat.history.title")}
    onclick={toggle}
  >
    <Icon name="clock-counter-clockwise" />
  </button>

  {#if open}
    <div
      id="history-popover"
      role="menu"
      aria-label={t("chat.history.aria")}
      class="panel absolute bottom-full left-0 z-30 mb-2 flex w-80 max-w-[calc(100vw-2rem)] flex-col gap-1 p-1 shadow-lg"
    >
      {#if entries.length === 0}
        <p class="px-2 py-1.5 text-xs muted">{t("chat.history.empty")}</p>
      {:else}
        <ul bind:this={listEl} id="history-list" class="flex max-h-72 flex-col overflow-y-auto overscroll-contain">
          {#each entries as entry, index (entry.key)}
            <li role="none">
              <button
                type="button"
                role="menuitem"
                class={`history-item btn btn-ghost btn-sm h-auto w-full justify-start py-1.5 text-left font-normal focus-visible:outline-none! ${
                  activeIndex === index ? "bg-surface-700!" : ""
                }`}
                title={entry.text}
                onmouseenter={() => { activeIndex = index; }}
                onfocus={() => { activeIndex = index; }}
                onclick={() => select(entry.text)}
              >
                <span class="min-w-0 truncate">{entry.label}</span>
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  {/if}
</div>
