<script lang="ts">
  import { t } from "../i18n";
  import type { Snippet } from "svelte";

  let {
    open = $bindable(false),
    id = undefined,
    title = undefined,
    titleId = undefined,
    describedBy = undefined,
    class: className = "",
    onclose = undefined,
    children,
    footer = undefined,
  }: {
    open?: boolean;
    id?: string;
    title?: string;
    titleId?: string;
    describedBy?: string;
    class?: string;
    onclose?: () => void;
    children: Snippet;
    footer?: Snippet;
  } = $props();

  let dialogEl = $state<HTMLDialogElement | null>(null);

  // native <dialog> のモーダル表示（背景 inert・Esc 閉じ・フォーカストラップ）をブラウザ標準へ委ねる。
  // happy-dom など showModal/close 未実装環境でも単体テストが動くよう属性フォールバックを持つ。
  $effect(() => {
    const el = dialogEl;
    if (!el) return;
    if (open) {
      if (!el.open) {
        if (typeof el.showModal === "function") el.showModal();
        else el.setAttribute("open", "");
      }
    } else if (el.open) {
      if (typeof el.close === "function") el.close();
      else {
        el.removeAttribute("open");
        onclose?.();
      }
    }
  });

  function handleClose() {
    if (open) open = false;
    onclose?.();
  }
</script>

<dialog
  bind:this={dialogEl}
  {id}
  class="modal"
  aria-labelledby={title ? titleId : undefined}
  aria-describedby={describedBy}
  onclose={handleClose}
>
  <div class="modal-box {className}">
    {#if title}
      <h2 id={titleId} class="text-base font-bold">{title}</h2>
    {/if}
    {@render children()}
    {#if footer}
      <div class="modal-action">{@render footer()}</div>
    {/if}
  </div>
  <form method="dialog" class="modal-backdrop"><button aria-label={t("ui.close")}>{t("ui.close")}</button></form>
</dialog>
