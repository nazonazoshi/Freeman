<script lang="ts">
  import { t } from "../../i18n";
  import { onMount, tick, untrack } from "svelte";
  import type { AttachmentDTO, MessageState } from "../reducer";
  import { attachmentURL } from "../text";
  import Icon from "./Icon.svelte";
  import MessageHistoryMenu from "./MessageHistoryMenu.svelte";

  let {
    running,
    phaseLabel,
    flowLabel,
    flowClass,
    sending,
    injecting,
    pendingAttachments,
    onSend,
    onInject,
    onFollowup,
    onStop,
    onUpload,
    onRemoveAttachment,
    onOpenActions,
    historyMessages,
    basePath,
    draftKey = "",
  }: {
    running: boolean;
    phaseLabel: string;
    flowLabel: string;
    flowClass: string;
    sending: boolean;
    injecting: boolean;
    pendingAttachments: AttachmentDTO[];
    // 送信ボタン / Ctrl+Enter。親が実行中かどうかで inject/followup へ振り分ける。
    onSend: (text: string) => void | Promise<void>;
    onInject: (text: string) => void | Promise<void>;
    onFollowup: (text: string) => void | Promise<void>;
    onStop: () => void;
    onUpload: (files: FileList | File[]) => void | Promise<void>;
    onRemoveAttachment: (id: string) => void;
    onOpenActions: () => void;
    historyMessages: MessageState[];
    basePath: string;
    draftKey?: string;
  } = $props();

  // 下書き保存のデバウンス間隔。キー入力ごとの同期書き込みを避ける。
  const DRAFT_SAVE_DELAY_MS = 250;

  function loadDraft(key: string): string {
    if (!key) return "";
    try {
      return localStorage.getItem(key) || "";
    } catch {
      return "";
    }
  }

  function writeDraft(key: string, value: string) {
    if (!key) return;
    try {
      if (value) localStorage.setItem(key, value);
      else localStorage.removeItem(key);
    } catch {
      // 保存できなくても入力操作は続ける。
    }
  }

  let text = $state(untrack(() => loadDraft(draftKey)));
  let textareaEl = $state<HTMLTextAreaElement | null>(null);
  let fileInputEl = $state<HTMLInputElement | null>(null);
  let dragging = $state(false);
  // Ctrl+Shift+Enter 追記用のガード（処理中の二重送信防止）。
  let busy = $state(false);
  // デバウンス中の保存タイマー。
  let saveTimer: ReturnType<typeof setTimeout> | null = null;

  function cancelPendingSave() {
    if (saveTimer === null) return;
    clearTimeout(saveTimer);
    saveTimer = null;
  }

  // 保留中の変更を即座に書き込む（blur・離脱時・アンマウント時）。
  function flushDraft() {
    cancelPendingSave();
    writeDraft(draftKey, text);
  }

  $effect(() => {
    const key = draftKey;
    const current = text;
    if (!key) return;
    if (!current) {
      // 空になったら保留中の保存を捨てて即時削除する（削除は軽い）。
      cancelPendingSave();
      writeDraft(key, "");
      return;
    }
    cancelPendingSave();
    saveTimer = setTimeout(() => {
      saveTimer = null;
      writeDraft(key, current);
    }, DRAFT_SAVE_DELAY_MS);
  });

  onMount(() => {
    // タブ非表示・ページ離脱ではデバウンスを待たずに書き込む。
    // pagehide は bfcache でも発火するため、visibilitychange と併用する。
    const onVisibilityChange = () => {
      if (document.visibilityState === "hidden") flushDraft();
    };
    const onPageHide = () => flushDraft();
    document.addEventListener("visibilitychange", onVisibilityChange);
    window.addEventListener("pagehide", onPageHide);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      window.removeEventListener("pagehide", onPageHide);
      flushDraft();
    };
  });

  const attUrl = (id: string) => attachmentURL(basePath, id);

  export function clearText() { text = ""; }
  export function getText() { return text; }
  export function focusText() { textareaEl?.focus(); }

  // 新規ターン開始は購読終了までbusyにする。差込は独立した短いガードで多重送信を防ぐ。
  async function submit() {
    if (busy) return;
    busy = true;
    try { await onSend(text); } finally { busy = false; }
  }
  async function doInject() {
    if (injecting) return;
    await onInject(text);
  }
  async function doFollowup() { await onFollowup(text); }

  function onKeydown(e: KeyboardEvent) {
    if (e.key !== "Enter" || e.isComposing) return;
    if ((e.ctrlKey || e.metaKey) && e.shiftKey) {
      e.preventDefault();
      void doFollowup();
      return;
    }
    if (e.ctrlKey || e.metaKey) {
      e.preventDefault();
      // 実行中はCtrl+Enterを差込にする。添付も差込APIで一緒に送信する。
      if (running) void doInject();
      else void submit();
    }
  }

  function onFileChange() {
    if (!fileInputEl?.files?.length) return;
    void onUpload(fileInputEl.files);
    fileInputEl.value = "";
  }

  function onPaste(e: ClipboardEvent) {
    const files = [...(e.clipboardData?.files || [])];
    if (!files.length) return;
    e.preventDefault();
    void onUpload(files);
  }

  function onDrop(e: DragEvent) {
    const files = [...(e.dataTransfer?.files || [])];
    dragging = false;
    if (!files.length) return;
    e.preventDefault();
    void onUpload(files);
  }

  // ファイルパス・履歴挿入用に textarea のカーソル位置へ文字列を差し込む。
  export function insertText(value: string) {
    if (!textareaEl) return;
    const start = textareaEl.selectionStart ?? textareaEl.value.length;
    const end = textareaEl.selectionEnd ?? start;
    const before = text.slice(0, start);
    const after = text.slice(end);
    const prefix = before === "" || /\s$/.test(before) ? "" : " ";
    text = `${before}${prefix}${value}${after}`;
    void tick().then(() => {
      const caret = start + prefix.length + value.length;
      textareaEl?.setSelectionRange(caret, caret);
      textareaEl?.focus();
    });
  }
  export function insertPath(path: string) { insertText(path); }
  export function textarea(): HTMLTextAreaElement | null { return textareaEl; }
</script>

<form
  id="composer"
  class="composer card bg-surface-900 {dragging ? 'dragging' : ''}"
  onsubmit={(e) => { e.preventDefault(); void submit(); }}
  ondragover={(e) => { if (e.dataTransfer) { e.preventDefault(); dragging = true; } }}
  ondragleave={() => { dragging = false; }}
  ondrop={onDrop}
>
  <div class="card-body gap-2 p-3">
    <label class="sr-only" for="composer-text">{t("chat.composer.message_label")}</label>
    <div class="flex items-center gap-2">
      <MessageHistoryMenu messages={historyMessages} onSelect={(text) => insertText(text)} />
      <textarea
        id="composer-text"
        rows="1"
        class="textarea field-sizing-content max-h-48 min-h-0 min-w-0 flex-1 resize-none scrollbar-gutter-stable overflow-y-auto bg-surface-950"
        placeholder={running ? t("chat.composer.placeholder_running") : t("chat.composer.placeholder_idle")}
        autocomplete="off"
        bind:this={textareaEl}
        bind:value={text}
        onkeydown={onKeydown}
        onpaste={onPaste}
        onblur={flushDraft}
      ></textarea>
    </div>

    {#if pendingAttachments.length}
      <div class="composer-attachments flex flex-wrap gap-2" aria-live="polite">
        {#each pendingAttachments as item (item.id)}
          <figure class="relative flex max-w-40 flex-col items-center gap-1 panel p-1 text-xs">
            <button type="button" class="btn btn-circle btn-xs absolute -top-2 -right-2" aria-label={t("chat.composer.remove_attachment", { filename: item.filename })} onclick={() => onRemoveAttachment(item.id)}>×</button>
            {#if item.kind === "image"}
              <img class="max-h-32 max-w-full rounded-field object-contain" src={attUrl(item.id)} alt={item.filename} width={item.width || undefined} height={item.height || undefined} loading="lazy" />
            {/if}
            <figcaption class="max-w-full truncate muted" aria-hidden={item.kind === "image" ? "true" : undefined}>{item.filename}</figcaption>
          </figure>
        {/each}
      </div>
    {/if}

    <div class="flex flex-wrap items-center gap-2">
      <button type="button" id="action-open" class="btn btn-ghost btn-sm btn-square" aria-haspopup="dialog" aria-controls="action-dialog" aria-label={t("header.action")} title={t("chat.composer.actions_title")} onclick={onOpenActions}><Icon name="lightning" /></button>
      <button type="button" id="file-path-open" class="btn btn-ghost btn-sm" aria-haspopup="dialog" aria-controls="file-picker" title={t("chat.composer.file_title")} onclick={() => (document.getElementById("file-picker") as HTMLDialogElement | null)?.showModal()}><Icon name="file" />{t("chat.composer.file_button")}</button>
      <label class="btn btn-ghost btn-sm" title={t("chat.composer.attach_title")}><Icon name="paperclip" />{t("chat.composer.attach")}<input type="file" id="attachment-input" class="hidden" accept=".txt,.md,.csv,.jpg,.jpeg,.png,.webp,.gif" multiple onchange={onFileChange} bind:this={fileInputEl} /></label>
      {#if running}
        <span class="inline-flex items-center gap-1.5 text-xs"><span class="knife-spinner"><Icon name="knife" /></span>{#if flowLabel}<span class="inline-block rotate-45 {flowClass}" title={flowLabel === "↑" ? t("chat.composer.sending_request") : t("chat.composer.receiving_response")}>{flowLabel}</span>{/if}<span class={flowClass}>{phaseLabel || t("chat.composer.running_fallback")}</span></span>
      {/if}
      <div class="ms-auto flex items-center gap-2">
        {#if running}
          <button type="button" class="btn btn-primary btn-sm" id="inject-button" disabled={injecting} title={t("chat.composer.inject_title")} onclick={doInject}><Icon name="plus" />{t("chat.composer.inject")}</button>
          <button type="button" class="btn btn-outline btn-sm" id="followup-button" title={t("chat.composer.followup_title")} onclick={doFollowup}><Icon name="list-bullets" />{t("chat.composer.followup")}</button>
          <button type="button" id="stop-button" class="btn btn-outline btn-error btn-sm" onclick={onStop}><Icon name="stop" />{t("chat.composer.stop")}</button>
        {:else}
          <button type="submit" id="send-button" class="btn btn-primary btn-sm" disabled={sending}><Icon name="paper-plane-right" />{t("chat.composer.send")}</button>
        {/if}
      </div>
    </div>
  </div>
</form>
