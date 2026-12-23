<script lang="ts">
  import { t } from "../i18n";
  import Icon from "./Icon.svelte";
  import Toast, { type ToastKind } from "./Toast.svelte";

  // 画面共通の固定トースト。長い設定画面でもスクロール位置に関係なく見えるよう、
  // ビューポート上端（サイトヘッダーの直下）に固定して重ねる。
  // message が空なら何も出さない。
  let {
    message,
    tone = "success" as ToastKind,
    onclose = undefined,
    class: className = "max-w-xl",
  }: {
    message: string;
    tone?: ToastKind;
    onclose?: () => void;
    class?: string;
  } = $props();
</script>

{#if message}
  <div
    class={["pointer-events-none fixed inset-x-0 top-16 z-30 mx-auto flex w-full justify-center px-4", className]
      .filter(Boolean)
      .join(" ")}
    data-toast=""
  >
    <Toast {tone} class="pointer-events-auto w-full text-sm">
      <span class="min-w-0 break-words" data-toast-message="">{message}</span>
      {#if onclose}
        <button
          type="button"
          class="btn btn-ghost btn-xs btn-square shrink-0 ms-auto"
          aria-label={t("ui.toast_close")}
          onclick={onclose}
        >
          <Icon name="x" />
        </button>
      {/if}
    </Toast>
  </div>
{/if}
