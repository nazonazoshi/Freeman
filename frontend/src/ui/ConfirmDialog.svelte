<script lang="ts">
  import { onMount } from "svelte";
  import { t } from "../i18n";
  import Button from "./Button.svelte";
  import Dialog from "./Dialog.svelte";

  // ConfirmDialog は form[data-confirm] の送信前確認を document 委譲で受ける。
  // 画面には1つだけ置く前提（複数 mount されるとインスタンスごとにリスナーが付く）。
  let message = $state("");
  let open = $state(false);
  let pending: HTMLFormElement | null = null;

  function discardPending() {
    pending = null;
  }

  function handleSubmit(event: SubmitEvent) {
    const form = event.target;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-confirm")) return;
    if (form.dataset.confirmed === "1") return;
    // 既に処理中の場合は二重に開かない。
    if (pending) {
      event.preventDefault();
      return;
    }
    event.preventDefault();
    pending = form;
    message = form.dataset.confirm || "";
    open = true;
  }

  function handleOk() {
    const form = pending;
    pending = null;
    open = false;
    if (!form || !form.isConnected) return;
    form.dataset.confirmed = "1";
    form.requestSubmit();
  }

  function handleCancel() {
    pending = null;
    open = false;
  }

  onMount(() => {
    document.addEventListener("submit", handleSubmit);
    return () => {
      document.removeEventListener("submit", handleSubmit);
    };
  });
</script>

<Dialog
  bind:open
  id="confirm-dialog"
  title={t("confirm.title")}
  titleId="confirm-dialog-title"
  describedBy="confirm-dialog-message"
  onclose={discardPending}
>
  <p id="confirm-dialog-message" class="pt-2 text-sm whitespace-pre-wrap">{message}</p>
  {#snippet footer()}
    <Button id="confirm-dialog-ok" tone="error" size="sm" onclick={handleOk}>{t("confirm.run")}</Button>
    <Button id="confirm-dialog-cancel" tone="ghost" size="sm" onclick={handleCancel}>{t("confirm.cancel")}</Button>
  {/snippet}
</Dialog>
