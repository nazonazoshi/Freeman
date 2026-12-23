<script lang="ts">
  import { t } from "../../i18n";
  import { tick, untrack } from "svelte";
  import type { SessionMenuGroupDTO, SessionMenuViewDTO } from "../types";
  import { sessionMenuState } from "../sessionMenuState.svelte";
  import Icon from "./Icon.svelte";

  let { basePath, sessionID }: { basePath: string; sessionID: string } = $props();

  let open = $state(false);
  let loading = $state(false);
  let errorMessage = $state<string | null>(null);
  let groups = $state<SessionMenuGroupDTO[]>([]);
  let activeIndex = $state(-1);
  // キーボードフォーカスがどちらの列にあるか。マウスホバーでは変えない（→/Enter の判定に使う）。
  let inRows = $state(false);
  // 右列（セッション行）の選択位置。
  let activeRowIndex = $state(-1);
  let wrapperEl = $state<HTMLDivElement | null>(null);
  let buttonEl = $state<HTMLButtonElement | null>(null);
  let foldersEl = $state<HTMLUListElement | null>(null);
  let submenuEl = $state<HTMLDivElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);
  let activeGroup = $derived(groups[activeIndex] ?? null);

  // 開くたびに取得する。古い応答が新しい表示を上書きしないよう世代で判定する。
  let generation = 0;
  let controller: AbortController | null = null;

  async function load(): Promise<void> {
    generation += 1;
    const current = generation;
    controller?.abort();
    controller = new AbortController();
    loading = true;
    errorMessage = null;
    groups = [];
    activeIndex = -1;
    try {
      const res = await fetch(`${basePath}/sessions/${encodeURIComponent(sessionID)}/session-menu`, {
        headers: { Accept: "application/json" },
        signal: controller.signal,
      });
      if (!res.ok) throw new Error(`session menu fetch failed: ${res.status}`);
      const payload = (await res.json()) as SessionMenuViewDTO;
      if (current !== generation) return;
      groups = Array.isArray(payload.groups) ? payload.groups : [];
      activeIndex = groups.length > 0 ? 0 : -1;
      activeRowIndex = -1;
      // キーボードで開いた直後も矢印キーで動かせるよう、描画後に先頭フォルダへフォーカスする。
      // ただし取得完了までにメニュー外へフォーカスが移っている場合は奪わない。
      if (open) {
        void tick().then(() => {
          if (!open || activeIndex < 0) return;
          const active = document.activeElement;
          const focusInWrapper = !active || active === document.body || (wrapperEl?.contains(active) ?? false);
          if (focusInWrapper) focusFolder(activeIndex);
        });
      }
    } catch (error) {
      if (current !== generation) return;
      if ((error as { name?: string }).name === "AbortError") return;
      errorMessage = t("chat.session_menu.error");
    } finally {
      if (current === generation) loading = false;
    }
  }

  function close(): void {
    if (!open) return;
    open = false;
    inRows = false;
    activeRowIndex = -1;
    generation += 1;
    controller?.abort();
    controller = null;
    loading = false;
  }

  // フォルダ・行のどちらにフォーカスがあるかを inRows で表す。
  // フォルダを選ぶだけ（フォーカスは移さない）。マウス操作で使う。
  function selectFolder(index: number): void {
    inRows = false;
    activeRowIndex = -1;
    activeIndex = index;
  }

  // フォーカスとスクロールを選択位置に合わせる。
  function focusFolder(index: number): void {
    inRows = false;
    activeRowIndex = -1;
    activeIndex = index;
    const items = foldersEl?.querySelectorAll<HTMLButtonElement>(".session-menu-folder");
    const el = items?.[index];
    el?.focus();
    el?.scrollIntoView?.({ block: "nearest" });
  }

  function focusRow(index: number): void {
    const rows = activeGroup?.rows ?? [];
    if (rows.length === 0) return;
    inRows = true;
    activeRowIndex = (index + rows.length) % rows.length;
    const items = submenuEl?.querySelectorAll<HTMLAnchorElement>(".session-menu-item");
    const el = items?.[activeRowIndex];
    el?.focus();
    el?.scrollIntoView?.({ block: "nearest" });
  }

  function toggle(): void {
    if (open) {
      close();
      buttonEl?.focus();
      return;
    }
    open = true;
    // 開いた直後のフォーカスは開閉ボタンに合わせ、Escape で戻れる位置を保つ
    // （Alt+O はボタンの click 経由なので、マウス押下と違ってフォーカスは動かない）。
    buttonEl?.focus();
    void load();
  }

  // メニューが開いている間は右上のツールバーを隠す（重なって先頭行をクリックできないため）。
  $effect(() => {
    sessionMenuState.open = open;
    return () => {
      sessionMenuState.open = false;
    };
  });

  // Alt+O は ChatTools が #session-menu-open を click するので、ここで開閉する。
  // 開いた直後のフォーカスは開閉ボタンに合わせ、Escape で戻れる位置を保つ。

  // 開いている間は外側クリックで閉じ、キーボードで 2 階層を移動する。
  // フォルダ側: ↑/↓ で移動、→ または Enter で右列へ進入、Escape で閉じる。
  // 行側: ↑/↓ で移動、← でフォルダ側へ戻る、Enter はリンクの既定動作で遷移、Escape は 1 階層戻る。
  // メニュー操作キーはメニュー内にフォーカスがあるときだけ扱い、メニュー外の要素のキー操作は奪わない。
  // 開閉ボタン上の Enter も通常どおり押下（開閉）させる。
  $effect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (target && wrapperEl && !wrapperEl.contains(target)) close();
    };
    const onKeydown = (event: KeyboardEvent) => {
      if (event.isComposing) return;
      if (event.altKey || event.ctrlKey || event.metaKey) return;
      const target = event.target as Node | null;
      const active = document.activeElement;
      const inMenu =
        !!menuEl &&
        ((target !== null && menuEl.contains(target)) ||
          (active !== null && (menuEl.contains(active) || active === document.body)));
      if (event.key === "Escape") {
        event.preventDefault();
        if (inRows && inMenu) focusFolder(activeIndex);
        else {
          close();
          buttonEl?.focus();
        }
        return;
      }
      if (!inMenu || groups.length === 0) return;
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const delta = event.key === "ArrowDown" ? 1 : -1;
        if (inRows) focusRow(activeRowIndex + delta);
        else focusFolder((activeIndex + delta + groups.length) % groups.length);
        return;
      }
      if (event.key === "ArrowRight") {
        if (inRows) return;
        event.preventDefault();
        focusRow(0);
        return;
      }
      if (event.key === "ArrowLeft") {
        event.preventDefault();
        if (inRows) focusFolder(activeIndex);
        return;
      }
      if (event.key === "Enter" && !inRows) {
        // 開閉ボタン自身の Enter は、ボタンの既定の押下（開閉）に任せる。
        if (event.target === buttonEl) return;
        event.preventDefault();
        focusRow(0);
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
    id="session-menu-open"
    class="btn btn-ghost btn-sm btn-square"
    aria-haspopup="menu"
    aria-expanded={open}
    aria-controls="session-menu"
    aria-label={t("chat.session_menu.aria")}
    title={t("chat.session_menu.title")}
    onclick={toggle}
  >
    <Icon name="list-bullets" />
  </button>

  {#if open}
    <div
      bind:this={menuEl}
      id="session-menu"
      role="menu"
      aria-label={t("chat.session_menu.aria")}
      class="panel absolute top-full left-0 z-30 mt-2 flex max-h-[70dvh] w-[28rem] max-w-[calc(100dvw-2rem)] flex-col overflow-hidden p-1 shadow-lg"
    >
      {#if loading}
        <p class="px-2 py-1.5 text-xs muted">{t("common.loading")}</p>
      {:else if errorMessage}
        <p class="px-2 py-1.5 text-xs text-error" role="alert">{errorMessage}</p>
      {:else if groups.length === 0}
        <p class="px-2 py-1.5 text-xs muted">{t("chat.session_menu.empty")}</p>
      {:else}
        <div class="flex min-h-0 min-w-0">
          <ul bind:this={foldersEl} class="session-menu-folders flex w-40 shrink-0 flex-col gap-0.5 overflow-y-auto overscroll-contain" role="none">
            {#each groups as group, groupIndex (groupIndex)}
              <li role="none">
                <button
                  type="button"
                  role="menuitem"
                  class={`session-menu-folder btn btn-ghost btn-sm h-auto w-full justify-start gap-2 py-1.5 text-left font-normal focus-visible:outline-none! ${
                    activeIndex === groupIndex ? "bg-surface-700!" : ""
                  }`}
                  aria-haspopup="menu"
                  aria-expanded={activeIndex === groupIndex}
                  aria-controls="session-menu-submenu"
                  title={group.path}
                  onclick={() => {
                    selectFolder(groupIndex);
                  }}
                  onmouseenter={() => {
                    // マウスで選択だけ切り替える（フォーカスは移さない）。
                    if (!inRows) selectFolder(groupIndex);
                  }}
                  onfocus={() => {
                    selectFolder(groupIndex);
                  }}
                >
                  <Icon name="folder-open" />
                  <span class="min-w-0 grow truncate">{group.label}</span>
                  <span class="shrink-0 text-xs muted" aria-hidden="true">›</span>
                </button>
              </li>
            {/each}
          </ul>

          {#if activeGroup}
            <div
              bind:this={submenuEl}
              id="session-menu-submenu"
              role="menu"
              aria-label={activeGroup.label}
              class="session-menu-submenu flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto overscroll-contain border-l border-base-content/10 pl-1"
            >
              <ul class="flex flex-col">
                {#each activeGroup.rows as row, rowIndex (row.id)}
                  <li role="none">
                    <a
                      role="menuitem"
                      href={`${basePath}/sessions/${encodeURIComponent(row.id)}`}
                      class={`session-menu-item btn btn-ghost btn-sm h-auto w-full justify-start gap-2 py-1.5 text-left font-normal focus-visible:outline-none! ${
                        inRows && activeRowIndex === rowIndex ? "bg-surface-700!" : ""
                      }`}
                      title={row.title}
                      onfocus={() => {
                        inRows = true;
                        activeRowIndex = rowIndex;
                      }}
                      onmouseenter={() => {
                        // マウスで選択だけ切り替える（フォーカスは移さない。行側にフォーカスがある
                        // ときにフォーカスまで動くと、キーボード操作の位置がカーソルに奪われるため）。
                        if (!inRows) activeRowIndex = rowIndex;
                      }}
                      onclick={() => close()}
                    >
                      <span class="min-w-0 grow truncate">{row.title}</span>
                      <span class="shrink-0 text-xs muted">{row.updated_at_label}</span>
                    </a>
                  </li>
                {/each}
              </ul>
            </div>
          {/if}
        </div>
      {/if}
    </div>
  {/if}
</div>
