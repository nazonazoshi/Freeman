<script lang="ts">
  import { t } from "../../i18n";
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import { TURN_ANCHOR_TOLERANCE, findMatches, findTurnIndex, jumpTurnTarget } from "../text";
  import { sessionMenuState } from "../sessionMenuState.svelte";
  import Icon from "./Icon.svelte";

  // revision は会話内容の変化を知らせる署名（メッセージ追加・本文更新で変わる）。
  // onJump はプログラムスクロール用（Chat.svelte が末尾追従を止めて位置を適用する）。
  // onNavigate は同じ cwd の前後のセッションへ遷移する関数（テスト差し替え用、未指定時は location.assign）。
  let {
    revision,
    onJump,
    basePath = "",
    sessionID = "",
    onOpenFilePicker,
    onOpenActions,
    onToggleHistory,
    onNavigate,
  }: {
    revision: string;
    onJump: (top: number) => void;
    basePath?: string;
    sessionID?: string;
    onOpenFilePicker?: () => void;
    onOpenActions?: () => void;
    onToggleHistory?: () => void;
    onNavigate?: (url: string) => void;
  } = $props();

  let searchOpen = $state(false);
  let query = $state("");
  let matchCount = $state(0);
  let current = $state(0);
  let canUp = $state(false);
  let canDown = $state(false);
  let inputEl = $state<HTMLInputElement | null>(null);
  let headerHeight = $state(0);

  type Hit = { range: Range };

  // CSS Custom Highlight API は非対応ブラウザでは何もしない（スクロールだけで移動する）。
  type HighlightRegistry = { set(name: string, highlight: unknown): void; delete(name: string): void };
  let hits: Hit[] = [];
  // refresh の世代。検索語の変更と会話更新が重なったとき、古い非同期結果を捨てる。
  let refreshGeneration = 0;

  // ヘッダーの実高を避けた基準線（sticky なヘッダーの下端 + 余白）。
  function turnAnchor(): number {
    const header = document.querySelector("header");
    const height = header?.getBoundingClientRect().height ?? 56;
    return height + 24;
  }

  function highlightRegistry(): HighlightRegistry | null {
    const css = (globalThis as { CSS?: { highlights?: HighlightRegistry } }).CSS;
    return css?.highlights ?? null;
  }
  function highlightCtor(): (new (...ranges: Range[]) => unknown) | null {
    return (globalThis as { Highlight?: new (...ranges: Range[]) => unknown }).Highlight ?? null;
  }

  function clearHighlights() {
    const registry = highlightRegistry();
    if (!registry) return;
    registry.delete("chat-search");
    registry.delete("chat-search-current");
  }

  function applyHighlights() {
    const registry = highlightRegistry();
    const Ctor = highlightCtor();
    if (!registry || !Ctor) return;
    if (hits.length === 0) {
      clearHighlights();
      return;
    }
    registry.set("chat-search", new Ctor(...hits.map((hit) => hit.range)));
    if (current >= 0 && current < hits.length) {
      registry.set("chat-search-current", new Ctor(hits[current].range));
    } else {
      registry.delete("chat-search-current");
    }
  }

  // 検索対象は会話本文だけ（ツールの要約や出力・装飾ラベルは含めない）。
  function searchableRoots(): Element[] {
    return [...document.querySelectorAll("#conversation .message .bubble")];
  }

  // 一致はテキストノード単位で集める（要素境界を跨ぐ語句には対応しない）。
  function collectHits(): Hit[] {
    const result: Hit[] = [];
    if (!query) return result;
    for (const root of searchableRoots()) {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const textNode = node as Text;
        for (const match of findMatches(textNode.data, query)) {
          const range = document.createRange();
          range.setStart(textNode, match.start);
          range.setEnd(textNode, match.end);
          result.push({ range });
        }
      }
    }
    return result;
  }

  function scrollToY(top: number) {
    onJump(Math.max(top, 0));
  }

  // 一致箇所が閉じた <details>（作業ログ等）の中にあれば、座標計測・スクロール前に展開する。
  // Svelte の開閉状態とも同期させるためカスタムイベントを通知する。
  function revealHit(hit: Hit) {
    const node = hit.range.startContainer;
    let el = node instanceof Element ? node : node.parentElement;
    while (el) {
      if (el instanceof HTMLDetailsElement && !el.open) {
        el.open = true;
        el.dispatchEvent(new CustomEvent("freeman:reveal", { bubbles: false }));
      }
      el = el.parentElement;
    }
  }

  function scrollToHit(index: number) {
    const hit = hits[index];
    if (!hit) return;
    revealHit(hit);
    const rect = hit.range.getBoundingClientRect();
    scrollToY(window.scrollY + rect.top - window.innerHeight * 0.4);
  }

  async function refresh(reset: boolean) {
    const generation = ++refreshGeneration;
    if (!searchOpen || !query) {
      hits = [];
      matchCount = 0;
      current = 0;
      clearHighlights();
      return;
    }
    await tick();
    if (generation !== refreshGeneration) return;
    hits = collectHits();
    matchCount = hits.length;
    if (hits.length === 0) {
      current = -1;
      clearHighlights();
      return;
    }
    if (reset || current < 0) {
      // 検索語の変更で先頭へ。0 件の間に一致が増えたときも先頭へ戻す。
      current = 0;
      applyHighlights();
      scrollToHit(current);
      return;
    }
    if (current >= hits.length) current = hits.length - 1;
    applyHighlights();
  }

  function step(delta: number) {
    if (hits.length === 0) return;
    current = (current + delta + hits.length) % hits.length;
    applyHighlights();
    scrollToHit(current);
  }

  function openSearch() {
    searchOpen = true;
    void tick().then(() => {
      inputEl?.focus();
      inputEl?.select();
    });
  }

  function closeSearch() {
    searchOpen = false;
    query = "";
    hits = [];
    matchCount = 0;
    current = 0;
    clearHighlights();
  }

  function toggleSearch() {
    if (searchOpen) closeSearch();
    else openSearch();
  }

  // 入力欄・編集可能領域では文字編集を優先し、グローバルショートカットを奪わない。
  function isEditable(target: EventTarget | null): boolean {
    const el = target as HTMLElement | null;
    if (!el) return false;
    return el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.isContentEditable;
  }

  // グローバルショートカット。
  // Ctrl/Cmd+F はブラウザのページ内検索に奪われがちなので、会話内検索にも割り当てる
  // （preventDefault でブラウザ側を止める）。`/`（非編集中）も同じ検索を開く。
  // Alt+↑/↓ は前後のターンへ移動する（入力欄のカーソル操作と衝突しないよう Alt 系にする）。
  // Alt+I は入力欄へ、Alt+M は会話欄へフォーカスを移す。
  // Alt+@ はファイルダイアログ、Alt+/ はアクションダイアログ、Alt+R は履歴を開く。
  // Alt+O は既存セッションメニューの開閉（SessionMenu は別マウントなので共有状態のシグナルで伝える）。
  // SessionMenu が無い画面（サブエージェント画面など）ではキーを消費しない。
  // macOS の Option+O は e.key が "ø" になるため、物理キー（e.code）でも判定する。
  // Alt+[ / Alt+] は同じ cwd を持つ前/次のセッションへ移動する。
  let switchingSession = false;

  async function jumpSessionByCWD(direction: -1 | 1) {
    if (!sessionID || switchingSession) return;
    switchingSession = true;
    try {
      const res = await fetch(`${basePath}/session-list`, { headers: { Accept: "application/json" } });
      if (!res.ok) return;
      const payload = (await res.json()) as { groups?: Array<{ rows?: Array<{ id?: string }> }> };
      const groups = Array.isArray(payload.groups) ? payload.groups : [];
      for (const group of groups) {
        const rows = Array.isArray(group.rows) ? group.rows : [];
        const index = rows.findIndex((row) => row.id === sessionID);
        if (index < 0) continue;
        const target = rows[index + direction];
        if (!target?.id) return;
        const url = `${basePath}/sessions/${encodeURIComponent(target.id)}`;
        if (onNavigate) onNavigate(url);
        else window.location.assign(url);
        return;
      }
    } catch {
      // 取得失敗時は移動しない。
    } finally {
      switchingSession = false;
    }
  }

  function onGlobalKeydown(e: KeyboardEvent) {
    if (e.isComposing) return;
    if (e.altKey && !e.ctrlKey && !e.metaKey) {
      // US 配列では `@` が Shift+2 で shiftKey=true になるため、shiftKey 除外より先に判定する。
      if (e.key === "@") {
        e.preventDefault();
        onOpenFilePicker?.();
        return;
      }
      if (e.shiftKey) return;
      const altKey = e.key.toLowerCase();
      if (altKey === "i") {
        e.preventDefault();
        document.getElementById("composer-text")?.focus();
        return;
      }
      if (altKey === "m") {
        const conversation = document.getElementById("conversation");
        if (!conversation) return;
        e.preventDefault();
        // 会話欄はスクロール領域。フォーカス後にページ内検索や矢印キーで読めるよう tabindex を付ける。
        if (!conversation.hasAttribute("tabindex")) conversation.setAttribute("tabindex", "-1");
        conversation.focus({ preventScroll: true });
        return;
      }
      if (altKey === "r") {
        e.preventDefault();
        onToggleHistory?.();
        return;
      }
      if (altKey === "o" || e.code === "KeyO") {
        // メニューを置かない画面（サブエージェント画面など）にはボタンが無いので、Alt+O を消費しない。
        const menuButton = document.getElementById("session-menu-open");
        if (!menuButton) return;
        e.preventDefault();
        // キーリピートで開閉を連打させない。
        if (e.repeat) return;
        menuButton.click();
        return;
      }
      if (e.key === "/") {
        e.preventDefault();
        onOpenActions?.();
        return;
      }
      if (e.key === "ArrowUp" || e.key === "ArrowDown") {
        e.preventDefault();
        jumpTurn(e.key === "ArrowUp" ? -1 : 1);
        return;
      }
      if (e.key === "[" || e.key === "]") {
        e.preventDefault();
        void jumpSessionByCWD(e.key === "[" ? -1 : 1);
        return;
      }
      return;
    }
    if (e.altKey || e.shiftKey) return;
    // `/` は修飾キーなしの単発キー。入力欄・編集可能領域では文字入力を優先する。
    if (e.key === "/" && !e.ctrlKey && !e.metaKey) {
      if (isEditable(e.target)) return;
      e.preventDefault();
      openSearch();
      return;
    }
    if (!(e.ctrlKey || e.metaKey)) return;
    const key = e.key.toLowerCase();
    if (key === "f") {
      e.preventDefault();
      openSearch();
    }
  }

  function onSearchKeydown(e: KeyboardEvent) {
    if (e.isComposing) return;
    if (e.key === "Enter") {
      e.preventDefault();
      step(e.shiftKey ? -1 : 1);
    } else if (e.key === "Escape") {
      e.preventDefault();
      closeSearch();
    }
  }

  // --- ターン移動 ---
  function turnElements(): Element[] {
    return [...document.querySelectorAll("#conversation [data-turn-start]")];
  }

  function turnTops(els: Element[]): number[] {
    return els.map((el) => el.getBoundingClientRect().top);
  }

  function updateTurns() {
    const els = turnElements();
    const tops = turnTops(els);
    const anchor = turnAnchor();
    const index = findTurnIndex(tops, anchor, TURN_ANCHOR_TOLERANCE);
    // 最上部・最下部ではスクロールがクランプされてターン先頭へ合わせられない。
    // ボタンを押しても動かないので、その方向は無効にする。
    const target = document.scrollingElement || document.documentElement;
    const atTop = target.scrollTop <= 0;
    const atBottom = target.scrollTop + target.clientHeight >= target.scrollHeight - 2;
    canUp = els.length > 0 && !atTop && (index > 0 || tops[0] < anchor - TURN_ANCHOR_TOLERANCE);
    canDown = els.length > 0 && !atBottom && index < els.length - 1;
  }

  function jumpTurn(direction: -1 | 1) {
    const els = turnElements();
    if (els.length === 0) return;
    const anchor = turnAnchor();
    const target = jumpTurnTarget(turnTops(els), anchor, direction);
    if (target < 0 || target >= els.length) return;
    const top = window.scrollY + els[target].getBoundingClientRect().top - anchor;
    scrollToY(top);
    updateTurns();
  }

  // 検索語・開閉の変更で先頭一致へ移動する。
  $effect(() => {
    void query;
    void searchOpen;
    void refresh(true);
  });

  // 会話の更新（ストリーム・ターン完了）で一致を貼り直す。
  // 検索語や開閉の変化は上の effect が扱うため、ここでは追わない。
  $effect(() => {
    void revision;
    untrack(() => {
      if (searchOpen && query) void refresh(false);
    });
  });

  // 固定ヘッダーの高さを測り、会話をスクロールしてもツールバーをヘッダー直下に残す。
  onMount(() => {
    const header = document.querySelector("header");
    if (!header) return;
    const updateHeight = () => { headerHeight = header.getBoundingClientRect().height; };
    updateHeight();
    const observer = new ResizeObserver(updateHeight);
    observer.observe(header);
    return () => observer.disconnect();
  });

  // スクロールで現在のターンと上下ボタンの有効状態を更新する。
  $effect(() => {
    const onScroll = () => updateTurns();
    updateTurns();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  });

  // グローバルショートカット（検索・ターン移動）。
  $effect(() => {
    window.addEventListener("keydown", onGlobalKeydown);
    return () => window.removeEventListener("keydown", onGlobalKeydown);
  });

  // 会話が変わったらターンの有効状態も数え直す。
  $effect(() => {
    void revision;
    void tick().then(updateTurns);
  });

  // コンポーネント破棄時にハイライトを消す。
  onDestroy(clearHighlights);

  const hitLabel = $derived(query ? `${matchCount > 0 && current >= 0 ? current + 1 : 0}/${matchCount}` : "0/0");
</script>

<!-- ヘッダー直下に固定し、会話のスクロールに影響されず常時操作できるツールバー。
     既存セッションメニューが開いている間は隠す（メニューに重なってクリックを奪うため）。 -->
{#if !sessionMenuState.open}
<div class="sticky z-20 mx-3 mt-3 flex flex-col items-end gap-1" style={`top: ${headerHeight}px;`}>
  {#if searchOpen}
    <search class="pointer-events-auto flex max-w-[calc(100dvw-1.5rem)] select-none flex-wrap items-center gap-1 rounded-box border border-surface-700 bg-surface-900 p-1">
      <input
        bind:this={inputEl}
        bind:value={query}
        type="search"
        class="input input-sm min-w-0 w-40 sm:w-56"
        placeholder={t("chat.tools.search_placeholder")}
        aria-label={t("chat.tools.search_aria")}
        autocomplete="off"
        onkeydown={onSearchKeydown}
      />
      <span class="min-w-10 text-center text-xs tabular-nums muted" aria-live="polite">{hitLabel}</span>
      <button type="button" class="btn btn-ghost btn-sm btn-square" title={t("chat.tools.prev_match")} aria-label={t("chat.tools.prev_match")} disabled={matchCount === 0} onclick={() => step(-1)}><Icon name="arrow-up" /></button>
      <button type="button" class="btn btn-ghost btn-sm btn-square" title={t("chat.tools.next_match")} aria-label={t("chat.tools.next_match")} disabled={matchCount === 0} onclick={() => step(1)}><span class="inline-flex rotate-180"><Icon name="arrow-up" /></span></button>
      <button type="button" class="btn btn-ghost btn-sm btn-square" title={t("chat.tools.close_search")} aria-label={t("chat.tools.close_search")} onclick={closeSearch}>×</button>
    </search>
  {/if}
  <div class="pointer-events-auto flex select-none items-center gap-1">
    <button type="button" class="btn btn-ghost btn-sm btn-square bg-surface-900/95" title={t("chat.tools.search_title")} aria-label={t("chat.tools.search_aria")} aria-expanded={searchOpen} onclick={toggleSearch}><Icon name="magnifying-glass" /></button>
    <button type="button" class="btn btn-ghost btn-sm btn-square bg-surface-900/95" title={t("chat.tools.prev_turn_title")} aria-label={t("chat.tools.prev_turn_aria")} disabled={!canUp} onmousedown={(event) => event.preventDefault()} onclick={() => jumpTurn(-1)}><Icon name="arrow-up" /></button>
    <button type="button" class="btn btn-ghost btn-sm btn-square bg-surface-900/95" title={t("chat.tools.next_turn_title")} aria-label={t("chat.tools.next_turn_aria")} disabled={!canDown} onmousedown={(event) => event.preventDefault()} onclick={() => jumpTurn(1)}><span class="inline-flex rotate-180"><Icon name="arrow-up" /></span></button>
  </div>
</div>
{/if}
