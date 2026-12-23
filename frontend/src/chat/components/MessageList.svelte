<script lang="ts">
  import { t } from "../../i18n";
  import { formatDuration, mergeAdjacentToolBlocks, type AttachmentDTO, type Block, type MessageState, type TextBlock, type ToolBlock } from "../reducer";
  import { attachmentURL, blocksMarkdown } from "../text";
  import Icon from "./Icon.svelte";
  import ToolGroup from "./ToolGroup.svelte";

  let {
    messages,
    basePath,
    activeTurnId = "",
    hideStreamingText = false,
    settledTurnId = "",
  }: {
    messages: MessageState[];
    basePath: string;
    activeTurnId?: string;
    hideStreamingText?: boolean;
    settledTurnId?: string;
  } = $props();

  const attUrl = (id: string) => attachmentURL(basePath, id);

  type ToolAttachment = { att: AttachmentDTO; toolName: string };

  type RenderUser = { kind: "user"; msg: MessageState };
  type RenderSummary = { kind: "summary"; msg: MessageState };
  type RenderAssistant = {
    kind: "assistant";
    key: string;
    turnId: string;
    logEntries: Block[];
    finalEntries: Block[];
    attachments: AttachmentDTO[];
    toolAttachments: ToolAttachment[];
    collapseLog: boolean;
    toolCount: number;
    failedCount: number;
    isRunning: boolean;
    startedLabel: string;
    endedLabel: string;
    durationLabel: string;
  };
  type RenderItem = RenderUser | RenderSummary | RenderAssistant;

  // 連続する assistant メッセージをターン単位でまとめ、最後のツール実行より前を
  // 「作業ログ」、その後を「最終結果」に分ける。データ層（reducer）には触らない。
  function buildRenderItems(list: readonly MessageState[], currentTurnId: string): RenderItem[] {
    const items: RenderItem[] = [];
    for (let i = 0; i < list.length; ) {
      const msg = list[i];
      if (msg.kind === "handoff_summary") {
        items.push({ kind: "summary", msg });
        i += 1;
        continue;
      }
      if (msg.role !== "assistant") {
        items.push({ kind: "user", msg });
        i += 1;
        continue;
      }
      const turnId = msg.turn_id;
      const firstKey = msg.key;
      const entries: Block[] = [];
      const attachments: AttachmentDTO[] = [];
      const raw: Block[] = [];
      while (i < list.length && list[i].role === "assistant" && (!turnId || list[i].turn_id === turnId)) {
        const cur = list[i];
        raw.push(...cur.blocks);
        attachments.push(...cur.attachments);
        i += 1;
      }
      // 本文（空でない）を挟まない連続ツールブロックは1グループにまとめる（サーバの DTO と同じ見た目）。
      // メッセージ境界で切ると、空の本文を挟んだ同じ反復が別グループのまま残る。
      entries.push(...mergeAdjacentToolBlocks(raw));
      let lastToolsIdx = -1;
      for (let j = entries.length - 1; j >= 0; j -= 1) {
        if (entries[j].type === "tools") {
          lastToolsIdx = j;
          break;
        }
      }
      const logEntries = lastToolsIdx >= 0 ? entries.slice(0, lastToolsIdx + 1) : [];
      const finalEntries = lastToolsIdx >= 0 ? entries.slice(lastToolsIdx + 1) : entries;
      const toolBlocks = logEntries.filter((b): b is ToolBlock => b.type === "tools");
      const runs = toolBlocks.flatMap((b) => b.group.runs);
      const toolCount = runs.length;
      const failedCount = runs.filter((r) => r.failed).length;
      const isRunning = Boolean(currentTurnId && turnId === currentTurnId) || runs.some((r) => r.state === "running");
      // 作業ログの所要時間はツール実行の最早開始から最遅終了までの経過時間で算出する。
      // タイムスタンプが欠落している場合のみ duration_ms の合計へフォールバックする。
      let minStart = Number.POSITIVE_INFINITY;
      let maxEnd = Number.NEGATIVE_INFINITY;
      for (const r of runs) {
        const start = r.started_at ? Date.parse(r.started_at) : Number.NaN;
        const end = r.ended_at ? Date.parse(r.ended_at) : Number.NaN;
        if (!Number.isNaN(start) && start < minStart) minStart = start;
        if (!Number.isNaN(end) && end > maxEnd) maxEnd = end;
      }
      const hasSpan = Number.isFinite(minStart) && Number.isFinite(maxEnd) && maxEnd >= minStart;
      const sumDurationMs = runs.reduce((sum, r) => sum + (typeof r.duration_ms === "number" ? r.duration_ms : 0), 0);
      const hasDuration = hasSpan || runs.some((r) => typeof r.duration_ms === "number");
      const durationMs = hasSpan ? maxEnd - minStart : sumDurationMs;
      const startedLabel = toolBlocks.find((b) => b.group.started_label)?.group.started_label || runs.find((r) => r.started_label)?.started_label || "";
      const endedLabel = [...toolBlocks].reverse().find((b) => b.group.ended_label)?.group.ended_label || [...runs].reverse().find((r) => r.ended_label)?.ended_label || "";
      const durationLabel = hasDuration ? formatDuration(durationMs) : [...toolBlocks].reverse().find((b) => b.group.duration_label)?.group.duration_label || "";
      const toolAttachments = runs.flatMap((r) => (r.attachments ?? []).map((att) => ({ att, toolName: r.name })));
      // ツール1件のみで前コメントも無い場合は余計な折りたたみを挟まずそのまま出す。
      const collapseLog = logEntries.length >= 2 || toolCount >= 2;
      items.push({
        kind: "assistant",
        key: firstKey,
        turnId,
        logEntries,
        finalEntries,
        attachments,
        toolAttachments,
        collapseLog,
        toolCount,
        failedCount,
        isRunning,
        startedLabel,
        endedLabel,
        durationLabel,
      });
    }
    return items;
  }

  const renderItems = $derived(buildRenderItems(messages, activeTurnId));

  // 作業ログの開閉状態（ユーザーの手動操作だけを記録し、未操作時は実行中または最終結果なしなら展開）。
  let logOpenState = $state<Record<string, boolean>>({});

  function isLogOpen(item: RenderAssistant): boolean {
    if (item.key in logOpenState) return logOpenState[item.key];
    return item.isRunning || item.finalEntries.length === 0;
  }

  function toggleLog(e: MouseEvent, item: RenderAssistant) {
    e.preventDefault();
    logOpenState[item.key] = !isLogOpen(item);
  }

  // 会話内検索で閉じた作業ログ内の一致へ移動したとき、Svelte の状態も展開へ同期させる。
  function onWorkLogReveal(node: HTMLDetailsElement, key: string) {
    const handler = () => {
      logOpenState[key] = true;
    };
    node.addEventListener("freeman:reveal", handler);
    return {
      update(nextKey: string) {
        key = nextKey;
      },
      destroy() {
        node.removeEventListener("freeman:reveal", handler);
      },
    };
  }

  // コピー完了表示はメッセージキー単位で持つ。
  let copiedKey = $state("");
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  async function copyText(text: string): Promise<boolean> {
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
        return true;
      }
    } catch {
      // HTTP 接続などでは Clipboard API が使えないため旧来方式へフォールバックする。
    }
    const textarea = document.createElement("textarea");
    textarea.value = text;
    textarea.setAttribute("readonly", "");
    textarea.style.position = "fixed";
    textarea.style.opacity = "0";
    document.body.appendChild(textarea);
    textarea.select();
    try {
      return document.execCommand("copy");
    } finally {
      textarea.remove();
    }
  }

  // コピーはテキストブロック単位。メッセージ末尾に置くとツール出力を飛び越えてしまうため、
  // 各テキストブロック内へ付け、そのブロックの本文だけをコピーする。
  async function copyBlock(block: { key: string; text: string; markdown?: string }) {
    const md = blocksMarkdown([{ type: "text", text: block.text, markdown: block.markdown }]);
    if (!md) return;
    if (!(await copyText(md))) return;
    copiedKey = block.key;
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      copiedKey = "";
    }, 1500);
  }
</script>

{#snippet attachment(att: AttachmentDTO)}
  {#if att.kind === "image"}
    <figure class="mt-1 flex flex-col items-start gap-1">
      <a href={attUrl(att.id)} target="_blank" rel="noopener"><img src={attUrl(att.id)} alt={att.filename} width={att.width || undefined} height={att.height || undefined} loading="lazy" class="max-h-48 max-w-full rounded-box border border-surface-700 object-contain" /></a>
      <figcaption class="text-xs muted" aria-hidden="true">{att.filename}</figcaption>
    </figure>
  {:else}
    <a class="link link-hover mt-1 text-xs" href={attUrl(att.id)} target="_blank" rel="noopener">{att.filename}</a>
  {/if}
{/snippet}

{#snippet toolAttachment(item: ToolAttachment)}
  {#if item.att.kind === "image"}
    <figure class="mt-1 flex flex-col items-center gap-1">
      <a href={attUrl(item.att.id)} target="_blank" rel="noopener"><img src={attUrl(item.att.id)} alt={item.att.filename} width={item.att.width || undefined} height={item.att.height || undefined} loading="lazy" class="tool-attachment-image max-h-48 max-w-full rounded-box border border-surface-700 object-contain" /></a>
      <figcaption class="text-xs muted" aria-hidden="true">{item.toolName}: {item.att.filename}</figcaption>
    </figure>
  {:else}
    <p class="mt-1"><span class="text-xs muted">{item.toolName}:</span> <a class="link link-hover" href={attUrl(item.att.id)} target="_blank" rel="noopener">{item.att.filename}</a></p>
  {/if}
{/snippet}

{#snippet copyButton(block: { key: string; text: string; markdown?: string })}
  <button
    type="button"
    class="msg-copy btn btn-ghost btn-xs btn-square shrink-0"
    title={copiedKey === block.key ? t("chat.message.copied") : t("chat.message.copy")}
    aria-label={copiedKey === block.key ? t("chat.message.copied") : t("chat.message.copy")}
    onclick={() => void copyBlock(block)}
  >
    <Icon name={copiedKey === block.key ? "check" : "copy"} />
  </button>
{/snippet}

{#snippet textBlock(block: TextBlock, role: "assistant" | "user", preTool = false)}
  {#if block.html && role === "assistant"}
    <div class="msg-block msg-block-assistant {preTool ? 'is-comment' : ''}">
      {#if preTool}
        <span class="msg-comment-icon" aria-hidden="true"><Icon name="chat-dots" /></span>
      {/if}
      <div class="bubble markdown min-w-0">{@html block.html}</div>
      {#if !preTool && (block.markdown || block.text)}
        {@render copyButton(block)}
      {/if}
    </div>
  {:else if block.html}
    <!-- ユーザー本文は Markdown にしない。サーバーはエスケープ済み生テキストを返すため
         @html で出すが、raw クラスで改行をそのまま見せる。 -->
    <div class="msg-block msg-block-user">
      <div class="bubble raw"><span class="msg-prompt" aria-hidden="true">&gt;</span><span class="msg-user-text">{@html block.html}</span></div>
    </div>
  {:else if block.text}
    <!-- 送信直後・ストリーミング中の生テキスト。見出し化しないよう markdown クラスは付けない。
         サイズは .bubble 側で統一する（chat.css）。 -->
    {#if role === "assistant"}
      {#if !(hideStreamingText && block.streaming)}
        <div class="msg-block msg-block-assistant {preTool ? 'is-comment' : ''}">
          {#if preTool}
            <span class="msg-comment-icon" aria-hidden="true"><Icon name="chat-dots" /></span>
          {/if}
          <div class="bubble raw min-w-0 {block.streaming ? 'streaming' : ''}">{block.text}</div>
          {#if !preTool}
            {@render copyButton(block)}
          {/if}
        </div>
      {/if}
    {:else}
      <div class="msg-block msg-block-user">
        <div class="bubble raw {block.streaming ? 'streaming' : ''}"><span class="msg-prompt" aria-hidden="true">&gt;</span><span class="msg-user-text">{block.text}</span></div>
      </div>
    {/if}
  {/if}
{/snippet}

<section class="messages flex grow flex-col px-4 py-4" role="log" aria-live="off" aria-relevant="additions">
  {#if renderItems.length === 0}
    <p class="my-auto text-center text-sm opacity-50">{t("chat.message.empty")}</p>
  {/if}
  {#each renderItems as item (item.kind === "assistant" ? `a:${item.key}` : item.msg.key)}
    {#if item.kind === "assistant"}
      <article class="message assistant flex flex-col gap-1" data-msg-key={item.key}>
        {#if item.collapseLog}
          <details class="collapse collapse-arrow work-log w-full" open={isLogOpen(item)} use:onWorkLogReveal={item.key}>
            <summary class="collapse-title flex flex-wrap items-center gap-2 text-xs" onclick={(e) => toggleLog(e, item)}>
              <Icon name="terminal-window" />
              <span class="font-semibold">{t("chat.message.worklog")}</span>
              <span class="grow truncate muted">{t("chat.message.tools_count", { toolCount: item.toolCount })}</span>
              {#if item.isRunning}
                <span class="badge badge-soft badge-info badge-sm" data-worklog-badge>{t("chat.tool.running")}</span>
                {#if item.startedLabel}<span class="tabular-nums opacity-50">{item.startedLabel}</span>{/if}
              {:else if item.failedCount > 0 && item.failedCount < item.toolCount}
                <span class="badge badge-soft badge-warning badge-sm" data-worklog-badge>{t("chat.tool.partial_failed", { failed: item.failedCount, total: item.toolCount })}</span>
                {#if item.endedLabel}<span class="tabular-nums opacity-50">{item.endedLabel}</span>{/if}
                {#if item.durationLabel}<span class="tabular-nums opacity-50">{item.durationLabel}</span>{/if}
              {:else if item.failedCount > 0}
                <span class="badge badge-soft badge-error badge-sm" data-worklog-badge>{t("chat.tool.failed")}</span>
                {#if item.endedLabel}<span class="tabular-nums opacity-50">{item.endedLabel}</span>{/if}
                {#if item.durationLabel}<span class="tabular-nums opacity-50">{item.durationLabel}</span>{/if}
              {:else}
                <span class="badge badge-soft badge-success badge-sm" data-worklog-badge>{t("chat.tool.completed")}</span>
                {#if item.endedLabel}<span class="tabular-nums opacity-50">{item.endedLabel}</span>{/if}
                {#if item.durationLabel}<span class="tabular-nums opacity-50">{item.durationLabel}</span>{/if}
              {/if}
            </summary>
            <div class="work-log-body">
              {#each item.logEntries as block (block.key)}
                {#if block.type === "text"}
                  {@render textBlock(block, "assistant", true)}
                {:else}
                  <ToolGroup group={block.group} {basePath} hideAttachments={true} />
                {/if}
              {/each}
            </div>
          </details>
          {#each item.toolAttachments as attItem (attItem.att.id)}
            {@render toolAttachment(attItem)}
          {/each}
        {:else}
          {#each item.logEntries as block (block.key)}
            {#if block.type === "text"}
              {@render textBlock(block, "assistant", true)}
            {:else}
              <ToolGroup group={block.group} {basePath} />
            {/if}
          {/each}
        {/if}

        {#if item.finalEntries.length > 0}
          <div
            class:msg-final={item.logEntries.length > 0}
            class:is-settled={Boolean(settledTurnId && item.turnId === settledTurnId)}
          >
            {#each item.finalEntries as block (block.key)}
              {#if block.type === "text"}
                {@render textBlock(block, "assistant", false)}
              {/if}
            {/each}
          </div>
        {/if}

        {#each item.attachments as att (att.id)}
          {@render attachment(att)}
        {/each}
      </article>
    {:else if item.kind === "summary"}
      <article class="message summary flex flex-col gap-1" data-msg-key={item.msg.key} data-handoff-summary>
        <details class="msg-summary" open>
          <summary class="msg-summary-title">{t("chat.message.handoff_summary")}</summary>
          <div class="msg-summary-body">
            {#each item.msg.blocks as block (block.key)}
              {#if block.type === "text"}
                {#if block.html}
                  <div class="bubble markdown">{@html block.html}</div>
                {:else if block.text}
                  <div class="bubble raw">{block.text}</div>
                {/if}
              {/if}
            {/each}
          </div>
        </details>
      </article>
    {:else}
      <!-- 追記キューの待機表示は本文列に出さず Chat.svelte 下部のリストだけに出す -->
      <article class="message user flex flex-col gap-1" data-msg-key={item.msg.key} data-turn-start>
        {#each item.msg.blocks as block (block.key)}
          {#if block.type === "text"}
            {@render textBlock(block, "user")}
          {/if}
        {/each}
        {#each item.msg.attachments as att (att.id)}
          {@render attachment(att)}
        {/each}
      </article>
    {/if}
  {/each}
</section>
