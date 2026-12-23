<script lang="ts">
  import { t } from "../../i18n";
  import { tick, untrack } from "svelte";
  import {
    appendLocalUser,
    appendQueuedFollowup,
    initFromDTO,
    localInject,
    reduce,
    removeQueuedFollowup,
    replaceFromDTO,
    startSending,
    type AttachmentDTO,
    type ChatState,
    type ConversationDTO,
  } from "../reducer";
  import { relativeLabel } from "../subagents";
  import { latestStreamingText, streamTickerText, titleShort } from "../text";
  import type { ChatInitialData } from "../types";
  import ActionDialog from "./ActionDialog.svelte";
  import ChatTools from "./ChatTools.svelte";
  import Composer from "./Composer.svelte";
  import Footer from "./Footer.svelte";
  import Icon from "./Icon.svelte";
  import MessageList from "./MessageList.svelte";
  import RunningSessionsPanel from "./RunningSessionsPanel.svelte";
  import Settings from "./Settings.svelte";
  import SubagentsPanel from "./SubagentsPanel.svelte";

  let { initial }: { initial: ChatInitialData } = $props();

  let chatState: ChatState = $state(initFromDTO(initial.conversation, initial.session.title));
  let pendingAttachments: AttachmentDTO[] = $state([]);
  let sending = $state(false);
  let followBottom = $state(true);
  let errorMessage: string | null = $state(chatState.error);
  let composer: Composer | null = $state(null);
  let actionDialog: ActionDialog | null = $state(null);
  let scrollRaf = 0;

  const basePath = initial.base_path || "";
  const sessionID = initial.session.id;
  const csrfToken = initial.csrf_token || "";
  const maxRunes = initial.max_runes || 20000;
  const attachmentMaxBytes = initial.attachment_max_bytes || 0;

  const running = $derived(Boolean(chatState.active_turn_id || chatState.live_key));
  // 会話内容の変化（メッセージ追加・本文やツール出力の更新）を表す署名。
  // 検索の貼り直しとターン数の再計算に使う。
  const conversationRevision = $derived.by(() => {
    let length = 0;
    let nodes = 0;
    for (const m of chatState.messages) {
      nodes += 1;
      for (const b of m.blocks) {
        if (b.type === "text") length += b.text.length + (b.html?.length || 0);
        else {
          nodes += b.group.runs.length;
          for (const r of b.group.runs) length += (r.output?.length || 0) + (r.preview?.length || 0);
        }
      }
    }
    return `${nodes}:${length}`;
  });
  const PHASE_LABEL_KEY: Record<string, string> = { preparing: "action.phase.preparing", model: "action.phase.model", tool: "action.phase.tool" };
  const phaseLabel = $derived(chatState.phase && PHASE_LABEL_KEY[chatState.phase] ? t(PHASE_LABEL_KEY[chatState.phase]) : t("action.phase.running"));
  // モデル通信中の送受信の向き。送信は↑（↗表示）、受信は↓（↙表示）、それ以外は空。
  const flowLabel = $derived(chatState.phase === "model" && chatState.flow ? (chatState.flow === "sending" ? "↑" : "↓") : "");
  // 送信中（↑）は緑、受信中（↓）は琥珀、ツール実行中は青で矢印とラベルを揃える。
  const flowClass = $derived(chatState.phase === "tool" ? "text-info" : chatState.phase === "model" && chatState.flow ? (chatState.flow === "sending" ? "text-success" : "text-warning") : "");
  // ストリーミング中の最新テキストを 1 行ティッカーで表示する。
  const tickerText = $derived(streamTickerText(latestStreamingText(chatState.messages, chatState.live_key)));
  let tickerViewportEl = $state<HTMLSpanElement | null>(null);
  let tickerTextEl = $state<HTMLSpanElement | null>(null);
  let tickerOverflow = $state(false);

  // 完了直後の最終結果ブロックを一瞬だけ強調表示するためのターン ID。
  let settledTurnId = $state("");
  let settledTimer: ReturnType<typeof setTimeout> | undefined;
  // chat.css の .is-settled アニメーション（1.4s）より少し長くして、完了後にクラスを外す。
  const SETTLED_HIGHLIGHT_MS = 1600;

  function markTurnSettled(turnID: string) {
    if (!turnID) return;
    settledTurnId = turnID;
    if (settledTimer) clearTimeout(settledTimer);
    settledTimer = setTimeout(() => {
      settledTimer = undefined;
      if (settledTurnId === turnID) settledTurnId = "";
    }, SETTLED_HIGHLIGHT_MS);
  }

  $effect(() => () => {
    if (settledTimer) clearTimeout(settledTimer);
  });

  // ティッカーが横幅から溢れているときだけ左端グラデーションを掛ける。
  function updateTickerOverflow() {
    if (!tickerViewportEl || !tickerTextEl) {
      tickerOverflow = false;
      return;
    }
    tickerOverflow = tickerTextEl.scrollWidth > tickerViewportEl.clientWidth + 1;
  }

  $effect(() => {
    void tickerText;
    const viewport = tickerViewportEl;
    if (!viewport || !tickerTextEl) {
      tickerOverflow = false;
      return;
    }
    updateTickerOverflow();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(updateTickerOverflow);
    ro.observe(viewport);
    return () => ro.disconnect();
  });

  function createInjectID(): string {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
    if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
      const bytes = new Uint8Array(16);
      crypto.getRandomValues(bytes);
      bytes[6] = (bytes[6] & 0x0f) | 0x40;
      bytes[8] = (bytes[8] & 0x3f) | 0x80;
      const hex = [...bytes].map((byte) => byte.toString(16).padStart(2, "0")).join("");
      return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
    }
    return `inject-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
  }

  function setError(msg: string | null) { errorMessage = msg; }
  function showError(msg: string) { errorMessage = msg; }

  function highlightCode() {
    const hljs = (window as unknown as { hljs?: { highlightElement(el: Element): void } }).hljs;
    if (!hljs) return;
    document.querySelectorAll(".markdown pre code").forEach((el) => {
      const code = el as HTMLElement;
      if (!code.dataset.highlighted) hljs.highlightElement(code);
    });
  }

  // 自前で設定したスクロール位置（プログラムスクロール）。
  // これと一致する scroll イベントはプログラム由来とみなし、followBottom の再判定をしない。
  // プログラムで末尾を合わせた直後に本文が伸びていると、80px 判定で追従が切れてしまうため。
  let expectedScrollTop = -1;
  let expectedScrollAt = 0;
  const PROGRAM_SCROLL_MS = 300;

  function applyScrollTop(target: Element, top: number) {
    target.scrollTop = top;
    // ブラウザは scrollTop を scrollHeight - clientHeight にクランプする。
    // 保存値を top（= scrollHeight）のままにすると onScroll の一致判定が常に外れるため、
    // 代入後の実位置を保存する。
    expectedScrollTop = target.scrollTop;
    expectedScrollAt = performance.now();
  }

  // 検索・ターン移動からのプログラムスクロール。末尾追従を止めてから位置を適用する
  // （追従中・ストリーミング中でも引っ張り戻されない）。
  function jumpTo(top: number) {
    followBottom = false;
    const target = document.scrollingElement || document.documentElement;
    applyScrollTop(target, top);
  }

  function scrollToBottom(force = false) {
    if (!force && !followBottom) return;
    const target = document.scrollingElement || document.documentElement;
    applyScrollTop(target, target.scrollHeight);
  }
  function queueScroll(force = false) {
    cancelAnimationFrame(scrollRaf);
    scrollRaf = requestAnimationFrame(() => { scrollToBottom(force); });
  }
  // 描画（tick）の後に即時スクロールする。RAF だけだと1フレーム遅れて、送信直後に
  // 古い位置へ合わせた後で新しい行が増え、取り残されるため、tick 後に直接合わせる。
  async function scrollAfterRender(force = false) {
    await tick();
    if (force) followBottom = true;
    scrollToBottom(force);
    requestAnimationFrame(() => scrollToBottom(force));
  }
  function nearBottom(): boolean {
    const target = document.scrollingElement || document.documentElement;
    return target.scrollHeight - (target.scrollTop + target.clientHeight) < 80;
  }
  // ユーザー自身のスクロール操作を検出する。プログラムスクロール直後の scroll イベントを
  // 「プログラム由来」と誤認して無視したままだと、直後のユーザー操作まで飲み込んで
  // 追従状態が戻ってしまう。操作があった時点で保留中のスクロールと抑制を解除し、
  // 次の scroll イベントで nearBottom による再判定を行わせる。
  function markUserScroll() {
    expectedScrollTop = -1;
    cancelAnimationFrame(scrollRaf);
  }

  // 描画後に末尾追従とコードハイライトを行う。
  // chatState.messages の参照だけでなく、ライブ本文（delta で増える text）の長さも追跡する。
  // 参照だけだと本文が伸びても effect が発火せず、末尾に取り残される。
  // html・ツール出力・添付も同じく追跡する（ツール行の追加や完了時の置換でも追従させる）。
  $effect(() => {
    let liveLen = 0;
    for (const m of chatState.messages) {
      for (const b of m.blocks) {
        if (b.type === "text") liveLen += b.text.length + (b.html?.length || 0);
        else liveLen += b.group.runs.length + b.group.runs.reduce((n, r) => n + (r.output?.length || 0) + (r.preview?.length || 0), 0);
      }
      liveLen += m.attachments.length;
    }
    void liveLen;
    void tick().then(() => {
      queueScroll();
      highlightCode();
    });
  });

  $effect(() => {
    const onScroll = () => {
      const t = performance.now();
      const pos = (document.scrollingElement || document.documentElement).scrollTop;
      // 自分のスクロール設定由来なら再判定しない。
      if (expectedScrollTop >= 0 && t - expectedScrollAt < PROGRAM_SCROLL_MS && Math.abs(pos - expectedScrollTop) <= 1) {
        expectedScrollTop = -1; // 1回だけ消費する（ブラウザの scroll イベントは通常1回）。
        return;
      }
      followBottom = nearBottom();
    };
    window.addEventListener("scroll", onScroll, { passive: true });
    // wheel / touch / キー操作はユーザー由来なので、プログラムスクロールの抑制を解除する。
    window.addEventListener("wheel", markUserScroll, { passive: true });
    window.addEventListener("touchmove", markUserScroll, { passive: true });
    window.addEventListener("keydown", markUserScroll);
    return () => {
      window.removeEventListener("scroll", onScroll);
      window.removeEventListener("wheel", markUserScroll);
      window.removeEventListener("touchmove", markUserScroll);
      window.removeEventListener("keydown", markUserScroll);
    };
  });

  // 高さが変わるたびに末尾へ合わせ直す。本文長が変わらない伸び（ツール行の追加・完了・
  // 画像読み込み・details の開閉など）でも追従が途切れないようにする。
  // 監視対象は会話欄だけにする。作曲欄の共通の親まで監視すると、改行で textarea が
  // 伸びるたびに末尾へ引き寄せられ、ユーザーが上へスクロールできなくなる。
  // 作曲欄の伸長は textarea 自身のスクロール（カーソル追従）に任せる。
  $effect(() => {
    const conv = document.getElementById("conversation");
    if (!conv || typeof ResizeObserver === "undefined") return;
    let raf = 0;
    const ro = new ResizeObserver(() => {
      if (!followBottom) return;
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(() => scrollToBottom());
    });
    ro.observe(conv);
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
    };
  });

  const url = (path: string) => `${basePath}${path}`;
  const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));
  function runeLength(text: string) { return [...text].length; }

  // --- SSE ---
  let abortController: AbortController | null = null;
  let resuming = false;
  // session_created で新しいセッションへ遷移することが決まったら立てる。
  // 遷移完了までの間に旧セッションの再取得や再接続が走るのを防ぐ。
  let navigated = false;

  function applyEvent(name: string, payload: Record<string, unknown>): boolean {
    const before = chatState;
    chatState = reduce(chatState, { name, payload });
    if (name === "error" || name === "followup_failed" || (chatState.error && chatState.error !== before.error)) {
      // reducer が立てたエラー（followup_failed / error）を表示へ移す。
      // 同じ文言の連続失敗でも再表示できるよう、イベント名でも判定する。
      errorMessage = chatState.error;
    }
    if (name === "done" || name === "error") return true;
    if (name === "session_created") {
      if (navigated) return true;
      const newID = String(payload.session_id || "");
      // 新しいセッションへ即切り替える（session_new が作ったセッション）。
      // 自分のセッションと違う ID のときだけ遷移する。
      if (newID && newID !== sessionID) {
        // 遷移が決まったら以降のイベント処理と再読込・再接続を止める
        // （旧セッションへの refreshFromServer / resumeFollowup を防ぐ）。
        navigated = true;
        window.location.href = url(`/sessions/${encodeURIComponent(newID)}`);
      }
      return false;
    }
    if (name === "meta" && payload.title) {
      document.title = `Freeman - ${String(payload.title)}`;
      const h1 = document.getElementById("session-title");
      if (h1) {
        h1.textContent = titleShort(String(payload.title));
        h1.setAttribute("title", String(payload.title));
      }
      // 変更用の入力欄も同じ値へ揃える（開いたときに古い「(無題)」を出さない）。
      const input = document.querySelector<HTMLInputElement>('#rename-form input[name="title"]');
      if (input && document.activeElement !== input) input.value = String(payload.title);
    }
    return false;
  }

  function handleChunk(chunk: string): boolean {
    let name = "message";
    let data = "";
    for (const line of chunk.split("\n")) {
      if (line.startsWith(":")) continue;
      if (line.startsWith("event:")) name = line.slice(6).trim();
      else if (line.startsWith("data:")) data += line.slice(5).trim();
    }
    if (!data) return false;
    let payload: Record<string, unknown>;
    try { payload = JSON.parse(data) as Record<string, unknown>; } catch { return false; }
    return applyEvent(name, payload);
  }

  async function readStream(response: Response): Promise<boolean> {
    const reader = response.body!.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return false;
      buffer += decoder.decode(value, { stream: true });
      let index = buffer.indexOf("\n\n");
      while (index >= 0) {
        const chunk = buffer.slice(0, index);
        buffer = buffer.slice(index + 2);
        if (handleChunk(chunk)) {
          await reader.cancel().catch(() => undefined);
          return true;
        }
        index = buffer.indexOf("\n\n");
      }
    }
  }

  async function stream(turnID: string, token: string): Promise<void> {
    let attempt = 0;
    let tok = token;
    for (;;) {
      try {
        abortController = new AbortController();
        const headers: Record<string, string> = { Accept: "text/event-stream" };
        if (tok) headers["X-Freeman-Turn-Token"] = tok;
        const response = await fetch(url(`/turns/${encodeURIComponent(turnID)}/events`), {
          headers,
          signal: abortController.signal,
        });
        if (!response.ok || !response.body) {
          const payload = (await response.json().catch(() => ({}))) as { error?: string };
          throw new Error(payload.error || t("chat.subscribe_failed", { status: response.status }));
        }
        tok = "";
        if (await readStream(response)) {
          // 新しいセッションへ遷移することが決まっていたら、旧セッションの
          // 再取得と追記キュー継続はしない。
          if (navigated) return;
          // done のときだけ最終結果ハイライトを付ける（error では付けない）。
          await refreshFromServer(chatState.error ? "" : turnID);
          // 追記キューの引き継ぎを試みる。
          void resumeFollowup();
          return;
        }
      } catch (error) {
        if (error instanceof DOMException && error.name === "AbortError") return;
        attempt += 1;
        if (attempt > 5) {
          showError(t("chat.error.stream_connect_failed", { detail: error instanceof Error ? error.message : String(error) }));
          chatState = reduce(chatState, { name: "error", payload: { message: "" } });
          chatState = { ...chatState, error: null };
          if (navigated) return;
          // リトライ枯渇時も JSON 再取得で確定状態へ寄せる（S1-4）。
          await refreshFromServer();
          return;
        }
        await sleep(1000);
        continue;
      }
      attempt += 1;
      if (attempt > 5) {
        chatState = { ...chatState, live_key: null, active_turn_id: "" };
        return;
      }
      await sleep(500);
    }
  }

  async function refreshFromServer(settledForTurnId = "") {
    try {
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}`), {
        cache: "no-store",
        headers: { Accept: "application/json" },
      });
      if (!response.ok) return;
      const dto = (await response.json()) as ConversationDTO;
      const prevError = chatState.error;
      // 置換直後に followBottom が誤って切れている可能性があるため、
      // 置換前の追従状態を保存し、追従中だった場合だけ強制追従で末尾へ寄せる
      // （履歴を読んでいるユーザーの画面を奪わない）。
      const wasFollowing = followBottom;
      chatState = replaceFromDTO(chatState, dto);
      if (prevError && !chatState.error) chatState = { ...chatState, error: prevError };
      if (settledForTurnId && dto.messages.some((m) => m.role === "assistant" && m.turn_id === settledForTurnId && !m.empty)) {
        markTurnSettled(settledForTurnId);
      }
      if (wasFollowing) followBottom = true;
      void tick().then(() => { queueScroll(wasFollowing); highlightCode(); });
    } catch {
      // 再取得に失敗してもライブ表示は残す。
    }
  }

  // ターン終了後にサーバーが追記を開始したかをJSONで確かめて購読する（S1-4）。
  async function resumeFollowup() {
    if (resuming) return;
    resuming = true;
    try {
      for (let attempt = 0; attempt < 6; attempt += 1) {
        await sleep(250);
        if (chatState.active_turn_id && chatState.live_key) return;
        // replaceFromDTO で次ターンの active_turn_id だけ入った場合は購読してから戻る。
        if (chatState.active_turn_id && !chatState.live_key) {
          await stream(chatState.active_turn_id, "");
          return;
        }
        // 軽く再取得して active_turn を見る。
        try {
          const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}`), {
            cache: "no-store",
            headers: { Accept: "application/json" },
          });
          if (!response.ok) continue;
          const dto = (await response.json()) as ConversationDTO;
          if (dto.active_turn_id) {
            chatState = replaceFromDTO(chatState, dto);
            chatState = startSending(chatState, dto.active_turn_id);
            await stream(dto.active_turn_id, "");
            return;
          }
        } catch { /* 次回試行 */ }
      }
    } finally {
      resuming = false;
    }
  }

  // --- 送信系 ---
  function renderAttachments() { /* pendingAttachments は $state で宣言的描画する。 */ }

  async function uploadFiles(files: FileList | File[]) {
    const list = [...files];
    if (!list.length) return;
    for (const file of list) {
      if (attachmentMaxBytes > 0 && file.size > attachmentMaxBytes) {
        showError(t("chat.attachment.too_large", { size: Math.floor(attachmentMaxBytes / (1024 * 1024)), filename: file.name }));
        return;
      }
    }
    setError(null);
    try {
      for (const file of list) {
        const data = new FormData();
        data.append("attachments[]", file, file.name);
        const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/attachments`), {
          method: "POST",
          headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
          body: data,
        });
        const payload = (await response.json().catch(() => ({}))) as { error?: string; attachments?: AttachmentDTO[] };
        if (!response.ok) {
          showError(payload.error || t("chat.attachment.failed_status", { status: response.status, filename: file.name }));
          return;
        }
        for (const item of payload.attachments || []) pendingAttachments = [...pendingAttachments, item];
      }
    } catch (error) {
      showError(t("chat.attachment.failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
    }
  }

  function removeAttachment(id: string) {
    pendingAttachments = pendingAttachments.filter((a) => a.id !== id);
  }

  async function send(text: string) {
    setError(null);
    followBottom = true;
    if (!text.trim() && pendingAttachments.length === 0) return;
    if (runeLength(text) > maxRunes) {
      showError(t("chat.error.message_too_long", { max: maxRunes }));
      return;
    }
    if (chatState.active_turn_id) {
      if (pendingAttachments.length > 0) await followup(text);
      else await inject(text);
      return;
    }
    sending = true;
    let payload: { turn_id?: string; token?: string; error?: string };
    try {
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/turns`), {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken, Accept: "application/json" },
        body: JSON.stringify({ text, attachments: pendingAttachments.map((i) => i.id) }),
      });
      payload = (await response.json().catch(() => ({}))) as typeof payload;
      if (!response.ok) {
        showError(payload.error || t("chat.error.send_failed_status", { status: response.status }));
        sending = false;
        return;
      }
    } catch (error) {
      showError(t("chat.error.send_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
      sending = false;
      return;
    }
    const sent = pendingAttachments;
    pendingAttachments = [];
    composer?.clearText();
    sending = false;
    const turnID = payload.turn_id || "";
    // 描画順はユーザー発言→ライブ枠の順（旧 chat.js と同仕様。ライブ枠を先に作ると
    // 空の assistant がユーザー発言より上に出る）。追従は追加後に強制する。
    chatState = appendLocalUser(chatState, text, sent);
    if (!turnID) { void scrollAfterRender(true); return; }
    chatState = startSending(chatState, turnID);
    void scrollAfterRender(true);
    await stream(turnID, payload.token || "");
  }


  let injecting = $state(false);
  async function inject(text: string) {
    const sentText = text.trim();
    const sentAttachments = [...pendingAttachments];
    if ((!sentText && sentAttachments.length === 0) || injecting) return;
    injecting = true;
    const injectID = createInjectID();
    // 保留中表示として積み、拒否されたら除去する。
    chatState = localInject(chatState, sentText, sentAttachments, injectID);
    void scrollAfterRender();
    let requestSent = false;
    try {
      requestSent = true;
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/inject`), {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken, Accept: "application/json" },
        body: JSON.stringify({ text: sentText, attachments: sentAttachments.map((item) => item.id), inject_id: injectID }),
      });
      if (!response.ok && response.status !== 204) {
        const payload = (await response.json().catch(() => ({}))) as { error?: string };
        if (response.status < 500) {
          // 4xxは明示的な拒否なので保留中表示を取り除く。
          chatState = {
            ...chatState,
            pending_injects: chatState.pending_injects.filter((pending) => pending.id !== injectID),
          };
          showError(payload.error || t("chat.error.inject_failed_status", { status: response.status }));
        } else {
          // 5xxでは受理後に応答だけ失われた可能性があるため表示を保つ。
          showError(payload.error || t("chat.error.inject_check_failed_status", { status: response.status }));
        }
        return;
      }
      setError(null);
      pendingAttachments = pendingAttachments.filter((item) => !sentAttachments.some((sent) => sent.id === item.id));
      composer?.clearText();
    } catch (error) {
      if (!requestSent) {
        chatState = {
          ...chatState,
          pending_injects: chatState.pending_injects.filter((pending) => pending.id !== injectID),
        };
      }
      // fetch失敗後は受理済みか判別できないため、リクエスト送信後なら楽観表示を保持する。
      showError(t("chat.error.inject_check_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
    } finally {
      injecting = false;
    }
  }

  async function followup(text: string) {
    const sentText = text;
    const sentAttachments = pendingAttachments;
    if (!sentText.trim() && sentAttachments.length === 0) return;
    sending = true;
    let payload: { turn_id?: string; token?: string; followup_id?: string; started?: boolean; error?: string } = {};
    let ok = false;
    try {
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/followup`), {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken, Accept: "application/json" },
        body: JSON.stringify({ text: sentText, attachments: sentAttachments.map((i) => i.id) }),
      });
      payload = (await response.json().catch(() => ({}))) as typeof payload;
      ok = response.ok;
      if (!ok) showError(payload.error || t("chat.error.followup_failed_status", { status: response.status }));
    } catch (error) {
      showError(t("chat.error.followup_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
    }
    sending = false;
    if (!ok) return;
    setError(null);
    pendingAttachments = [];
    composer?.clearText();
    if (payload.turn_id) {
      const turnID = payload.turn_id;
      chatState = appendLocalUser(chatState, sentText, sentAttachments);
      chatState = startSending(chatState, turnID);
      void scrollAfterRender(true);
      await stream(turnID, payload.token || "");
      return;
    }
    chatState = appendQueuedFollowup(chatState, {
      id: payload.followup_id || `local-${chatState.messages.length}`,
      text: sentText || t("views.attachment_only"),
      attachment_ids: sentAttachments.map((a) => a.id),
      attachments: sentAttachments,
    });
    void scrollAfterRender();
    if (payload.started) void resumeFollowup();
  }

  // 追記キュー 1 件を取り消す。既に実行が始まった項目はサーバーが 409 を返すため、
  // その場合はリストを再取得して実行中表示へ寄せる。
  async function cancelFollowup(id: string) {
    try {
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/followup/${encodeURIComponent(id)}`), {
        method: "DELETE",
        headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
      });
      if (response.ok || response.status === 204) {
        chatState = removeQueuedFollowup(chatState, id);
        setError(null);
        return;
      }
      const payload = (await response.json().catch(() => ({}))) as { error?: string };
      showError(payload.error || t("chat.error.cancel_followup_failed_status", { status: response.status }));
      await refreshFromServer();
    } catch (error) {
      showError(t("chat.error.cancel_followup_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
    }
  }

  async function stop() {
    const turnID = chatState.active_turn_id;
    if (!turnID) return;
    try {
      const response = await fetch(url(`/turns/${encodeURIComponent(turnID)}/stop`), {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
      });
      if (!response.ok && response.status !== 204) {
        const payload = (await response.json().catch(() => ({}))) as { error?: string };
        showError(payload.error || t("chat.error.stop_failed_status", { status: response.status }));
      }
    } catch (error) {
      showError(t("chat.error.stop_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
    }
  }

  async function saveSettings(modelIndex: string, effort: string): Promise<boolean> {
    if (chatState.active_turn_id) return false;
    try {
      const data = new FormData();
      data.append("model_index", modelIndex);
      data.append("reasoning_effort", effort);
      const response = await fetch(url(`/sessions/${encodeURIComponent(sessionID)}/settings`), {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
        body: data,
      });
      if (!response.ok) {
        const payload = (await response.json().catch(() => ({}))) as { error?: string };
        showError(payload.error || t("chat.error.save_settings_failed_status", { status: response.status }));
        return false;
      }
      setError(null);
      return true;
    } catch (error) {
      showError(t("chat.error.save_settings_failed_detail", { detail: error instanceof Error ? error.message : String(error) }));
      return false;
    }
  }

  let initialSubscribed = false;
  $effect(() => {
    if (!initialSubscribed && !chatState.live_key && initial.conversation.active_turn_id) {
      initialSubscribed = true;
      // 初期表示で実行中ターンがあれば購読する（1回だけ）。
      // untrack で初期値チェックに寄せる。
      untrack(() => {
        const turnID = initial.conversation.active_turn_id;
        chatState = startSending(chatState, turnID);
        void stream(turnID, "");
      });
    }
  });

  // ヘッダーの「○○分前に開始」はサーバが描いた時点の値なので、実行中は毎秒書き換える。
  // 実行が終わったらタイマーを止め、サーバ描画の値とバッジを元に戻す。
  $effect(() => {
    if (!running) return;
    const el = document.querySelector("[data-running-since]") as HTMLElement | null;
    if (!el) return;
    const startedAt = Date.parse(el.dataset.runningSince || "");
    if (Number.isNaN(startedAt)) return;
    const initialText = el.textContent || "";
    const badge = document.querySelector("[data-subagent-running]") as HTMLElement | null;
    if (badge) badge.hidden = false;
    const render = () => {
      el.textContent = t("session.running_since", { time: relativeLabel(startedAt, Date.now()) });
    };
    render();
    const timer = setInterval(render, 1000);
    return () => {
      clearInterval(timer);
      if (el.isConnected) el.textContent = initialText;
      if (badge?.isConnected) badge.hidden = true;
    };
  });

  // bfcache に凍結される前にターン購読を閉じる（接続枠を占有し続けないため）。
  $effect(() => {
    const onPageHide = () => {
      abortController?.abort();
      abortController = null;
    };
    window.addEventListener("pagehide", onPageHide);
    return () => window.removeEventListener("pagehide", onPageHide);
  });

  // ファイルピッカー（file-picker.js と同仕様）。
  let pickPath = $state("");
  let pickParent = $state("");
  let pickError = $state("");
  let pickLoaded = $state(false);
  let pickItems: Array<{ name: string; dir: boolean }> = $state([]);

  function pickerDialog(): HTMLDialogElement | null {
    return document.getElementById("file-picker") as HTMLDialogElement | null;
  }
  function closePicker() { pickerDialog()?.close(); }

  async function loadPick(path: string) {
    pickError = "";
    pickItems = [];
    pickLoaded = false;
    let response: Response;
    try {
      const query = path ? `?path=${encodeURIComponent(path)}` : "";
      response = await fetch(`${basePath}/directories${query}`, { headers: { Accept: "application/json" } });
    } catch {
      pickError = t("top.picker_error");
      pickLoaded = true;
      return;
    }
    if (!response.ok) {
      const body = (await response.json().catch(() => ({}))) as { error?: string };
      pickError = body.error || t("top.picker_error");
      pickLoaded = true;
      return;
    }
    const data = (await response.json()) as { path?: string; parent?: string; directories?: string[]; files?: string[] };
    pickPath = data.path || "";
    pickParent = data.parent || "";
    pickItems = [
      ...(data.directories || []).map((name) => ({ name, dir: true })),
      ...(data.files || []).map((name) => ({ name, dir: false })),
    ];
    pickLoaded = true;
  }

  function pickUp() { if (pickParent) void loadPick(pickParent); }

  function pickItem(name: string, dir: boolean) {
    const path = `${pickPath.replace(/\/$/, "")}/${name}`;
    if (dir) {
      void loadPick(path);
      return;
    }
    composer?.insertPath(path);
    closePicker();
  }

  function pickSelect() {
    if (!pickPath) return;
    composer?.insertPath(pickPath);
    closePicker();
  }

  function openFilePicker() {
    if (document.querySelector("dialog[open]")) return;
    const dialog = pickerDialog();
    if (!dialog || dialog.open) return;
    dialog.showModal();
    void loadPick(pickPath || initial.session.cwd);
  }

  function openActions() {
    if (document.querySelector("dialog[open]")) return;
    actionDialog?.open();
  }

  function toggleHistory() {
    document.getElementById("history-open")?.click();
  }

  // ファイルパスボタンでダイアログを開いたら現在のディレクトリを読み直す。
  $effect(() => {
    const btn = document.getElementById("file-path-open");
    if (!btn) return;
    const onOpen = () => { void loadPick(pickPath || initial.session.cwd); };
    btn.addEventListener("click", onOpen);
    return () => btn.removeEventListener("click", onOpen);
  });

  // 実行中はタイトル変更と削除を無効化する。shell 側のボタンは DOM で結線する。
  // サーバ側も実行中はリネームも削除も 409 で拒否するため、ここは誤操作防止の
  // 二重防御。実行中に開いたタイトルフォームも閉じる。
  // ボタン自体は disabled のまま理由も title で示す。画面外の注記は置かないため、
  // 理由は aria-label へ差し替えてスクリーンリーダーにも伝わるようにする。
  $effect(() => {
    const isRunning = running;
    const buttons = document.querySelectorAll<HTMLButtonElement>("[data-disable-while-running]");
    buttons.forEach((btn) => {
      btn.disabled = isRunning;
      // 元の文言は初回だけ保存し、二重管理しない。
      btn.dataset.origTitle ??= btn.title;
      btn.dataset.origLabel ??= btn.getAttribute("aria-label") ?? "";
      if (isRunning) {
        btn.title = t("chat.control.disabled_running");
        btn.setAttribute("aria-label", t("chat.control.disabled_running"));
      } else {
        btn.title = btn.dataset.origTitle;
        btn.setAttribute("aria-label", btn.dataset.origLabel);
      }
    });
    if (isRunning) {
      const form = document.getElementById("rename-form");
      const openBtn = document.getElementById("rename-open");
      if (form) form.hidden = true;
      openBtn?.setAttribute("aria-expanded", "false");
    }
  });

  // セッションIDコピー（ヘッダーは shell 側にあるため DOM で結線する）。
  $effect(() => {
    const button = document.getElementById("session-id-copy");
    if (!button) return;
    const originalTitle = button.getAttribute("title") || t("session.copy_id");
    const originalLabel = button.getAttribute("aria-label") || originalTitle;
    let resetTimer: ReturnType<typeof setTimeout> | undefined;
    const copyWithExecCommand = () => {
      const textarea = document.createElement("textarea");
      textarea.value = sessionID;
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
    };
    const copy = async () => {
      try {
        if (navigator.clipboard?.writeText) {
          try {
            await navigator.clipboard.writeText(sessionID);
          } catch {
            // HTTP 接続など Clipboard API を使えない場合は旧来方式へフォールバック。
            if (!copyWithExecCommand()) throw new Error("clipboard copy failed");
          }
        } else if (!copyWithExecCommand()) {
          throw new Error("clipboard copy failed");
        }
        button.setAttribute("title", t("chat.message.copied"));
        button.setAttribute("aria-label", t("chat.message.copied"));
      } catch {
        button.setAttribute("title", t("chat.copy_failed"));
        button.setAttribute("aria-label", t("chat.copy_failed"));
      }
      if (resetTimer) clearTimeout(resetTimer);
      resetTimer = setTimeout(() => {
        button.setAttribute("title", originalTitle);
        button.setAttribute("aria-label", originalLabel);
      }, 1500);
    };
    button.addEventListener("click", copy);
    return () => {
      button.removeEventListener("click", copy);
      if (resetTimer) clearTimeout(resetTimer);
    };
  });

  // タイトル変更の開閉（旧 chat.js と同仕様）。ヘッダーは shell 側にあるため DOM で結線する。
  $effect(() => {
    const openBtn = document.getElementById("rename-open");
    const form = document.getElementById("rename-form") as HTMLFormElement | null;
    const closeBtn = document.getElementById("rename-close");
    if (!openBtn || !form) return;
    const setOpen = (open: boolean) => {
      form.hidden = !open;
      openBtn.setAttribute("aria-expanded", String(open));
      if (open) {
        const input = form.querySelector<HTMLInputElement>('input[name="title"]');
        input?.focus();
        input?.select();
      }
    };
    const toggle = () => setOpen(form.hidden);
    const close = () => setOpen(false);
    openBtn.addEventListener("click", toggle);
    closeBtn?.addEventListener("click", close);
    return () => {
      openBtn.removeEventListener("click", toggle);
      closeBtn?.removeEventListener("click", close);
    };
  });

  // 末尾へ合わせる（初期表示）。
  $effect(() => {
    void tick().then(() => { scrollToBottom(); requestAnimationFrame(() => scrollToBottom()); });
  });
</script>

<div class="flex min-w-0 grow flex-col">
  <ChatTools
    revision={conversationRevision}
    onJump={jumpTo}
    {basePath}
    {sessionID}
    onOpenFilePicker={openFilePicker}
    onOpenActions={openActions}
    onToggleHistory={toggleHistory}
  />
  <div id="conversation" class="flex grow flex-col" data-session={sessionID} data-active-turn={running ? chatState.active_turn_id : ""} data-active-turn-seq={chatState.active_turn_seq}>
    <MessageList
      messages={chatState.messages}
      basePath={basePath}
      activeTurnId={chatState.active_turn_id}
      hideStreamingText={Boolean(tickerText)}
      {settledTurnId}
    />
    {#if chatState.pending_injects.length}
      <div class="pending-injects mx-4 mb-2 panel px-3 py-2 text-xs opacity-70" aria-live="polite">
        <p class="mb-1 muted">{t("chat.pending_injects", { count: chatState.pending_injects.length })}</p>
        <ol class="flex flex-col gap-1">
          {#each chatState.pending_injects as pending (pending.id)}
            <li class="flex items-center gap-2">
              <span class="min-w-0 grow truncate">{t("views.group_separator")}{pending.text || t("views.attachment_only")}{#if pending.attachments.length} 📎{pending.attachments.length}{/if}</span>
            </li>
          {/each}
        </ol>
      </div>
    {/if}
    {#if chatState.discarded_injects.length}
      <div class="discarded-injects mx-4 mb-2 panel px-3 py-2 text-xs opacity-70" aria-live="polite">
        <p class="mb-1 muted">{t("chat.discarded_injects", { count: chatState.discarded_injects.length })}</p>
        <ol class="flex flex-col gap-1">
          {#each chatState.discarded_injects as pending (pending.id)}
            <li class="flex items-center gap-2">
              <span class="min-w-0 grow truncate">{t("views.group_separator")}{pending.text || t("views.attachment_only")}{#if pending.attachments.length} 📎{pending.attachments.length}{/if}</span>
            </li>
          {/each}
        </ol>
      </div>
    {/if}
    {#if chatState.followups.length}
      <div class="followups mx-4 mb-2 panel px-3 py-2 text-xs" aria-live="polite">
        <p class="mb-1 muted">{t("chat.followups", { count: chatState.followups.length })}</p>
        <ol class="flex flex-col gap-1">
          {#each chatState.followups as f (f.id)}
            <li class="flex items-center gap-2">
              <span class="min-w-0 grow truncate">{t("views.group_separator")}{f.text}</span>
              <button type="button" class="btn btn-ghost btn-xs shrink-0" title={t("chat.cancel_followup")} aria-label={t("chat.cancel_followup")} onclick={() => void cancelFollowup(f.id)}><Icon name="trash" />{t("chat.cancel_followup_button")}</button>
            </li>
          {/each}
        </ol>
      </div>
    {/if}
  </div>

  <!-- エラーは作曲欄の直上（画面下端に sticky で固定）に出す。会話の先頭に置くと、
       末尾追従中は画面外になり失敗に気づけない。 -->
  <div class="sticky bottom-3 z-10 mx-3 mt-auto mb-3 flex flex-col gap-2">
    {#if errorMessage}
      <div class="alert alert-error alert-soft" role="alert">{errorMessage}</div>
    {/if}
    {#if tickerText}
      <div class="stream-ticker" aria-live="off" data-stream-ticker>
        <span class="stream-ticker-dot" aria-hidden="true"></span>
        <span class="stream-ticker-viewport {tickerOverflow ? 'is-overflow' : ''}" bind:this={tickerViewportEl}>
          <span class="stream-ticker-text" bind:this={tickerTextEl}>{tickerText}</span>
        </span>
      </div>
    {/if}
    {#if initial.session.subagent}
      <div class="card bg-surface-900" data-subagent-readonly>
        <div class="card-body gap-2 p-3 text-sm">
          <p>{t("session.subagent_notice")}</p>
          <a class="link text-xs" href="{basePath}/sessions/{initial.session.parent_id}">{t("session.back_to_parent")}</a>
        </div>
      </div>
    {:else}
      <Composer
        bind:this={composer}
        {running}
        phaseLabel={phaseLabel}
        {flowLabel}
        {flowClass}
        {sending}
        {injecting}
        {pendingAttachments}
        onSend={send}
        onInject={inject}
        onFollowup={followup}
        onStop={stop}
        onUpload={uploadFiles}
        onRemoveAttachment={removeAttachment}
        onOpenActions={() => actionDialog?.open()}
        historyMessages={chatState.messages}
        {basePath}
        draftKey={`chat-draft:${sessionID}`}
      />
    {/if}
  </div>
</div>

<aside class="mx-3 mb-3 flex w-auto shrink-0 flex-col gap-2 lg:sticky lg:top-16 lg:my-3 lg:w-72 lg:self-start" aria-label={t("chat.sidebar.aria")}>
  <section class="collapse collapse-arrow bg-surface-900 lg:collapse-open lg:[&>.collapse-title:after]:hidden">
    <input id="session-panel-toggle" type="checkbox" class="lg:hidden" aria-label={t("chat.sidebar.toggle")} />
    <h2 class="collapse-title px-2.5 py-1.5 text-xs font-semibold muted lg:cursor-auto">{t("top.session_list_title")}</h2>
    <div class="collapse-content px-2.5 pb-2">
      <Footer footer={chatState.footer} cwd={initial.session.cwd} gitBranch={initial.session.git_branch} />
    </div>
  </section>
  <RunningSessionsPanel {basePath} {sessionID} />
  {#if !initial.session.subagent}
    <SubagentsPanel {basePath} {sessionID} />
  {/if}
  {#if !initial.session.subagent && initial.settings}
    <section class="collapse collapse-arrow settings-panel bg-surface-900 lg:collapse-open">
      <input id="settings-panel-toggle" type="checkbox" class="lg:hidden" aria-label={t("chat.settings.toggle")} />
      <h2 class="collapse-title px-2.5 py-1.5 text-xs font-semibold muted lg:cursor-auto">{t("chat.settings.title")}</h2>
      <div class="collapse-content flex flex-col gap-1 px-2.5 pb-2">
        <Settings
          settings={initial.settings}
          disabled={running}
          onSave={saveSettings}
          onFooter={(model, provider) => { chatState = { ...chatState, footer: { ...chatState.footer, model, provider } }; }}
        />
      </div>
    </section>
  {/if}
</aside>

{#if !initial.session.subagent}
  <ActionDialog bind:this={actionDialog} {sessionID} cwd={initial.session.cwd} {basePath} {csrfToken} settings={initial.settings} />
{/if}

<!-- ファイルパス選択（chat.js の file-picker と同じ dialog 構造） -->
<dialog id="file-picker" class="modal" aria-labelledby="file-picker-title">
  <div class="modal-box flex max-h-[80dvh] w-full max-w-lg flex-col gap-3">
    <h2 id="file-picker-title" class="text-base font-bold">{t("chat.file_picker.title")}</h2>
    <div class="join w-full">
      <button type="button" id="file-picker-up" class="btn join-item btn-sm" title={t("top.parent_dir")} aria-label={t("top.parent_dir")} onclick={pickUp}><Icon name="arrow-up" /></button>
      <span id="file-picker-path" class="join-item flex min-w-0 flex-1 items-center truncate bg-surface-950 px-3 font-mono text-xs">{pickPath}</span>
    </div>
    {#if pickError}<p id="file-picker-error" role="alert" class="text-sm text-error">{pickError}</p>{/if}
    <ul id="file-picker-list" class="flex min-h-24 flex-col overflow-y-auto overscroll-contain">
      {#each pickItems as item (item.name + (item.dir ? "/" : ""))}
        <li>
          <button type="button" class="btn btn-ghost btn-sm w-full justify-start" onclick={() => pickItem(item.name, item.dir)}>
            <Icon name={item.dir ? "folder-open" : "file"} /><span class="truncate">{item.name}</span>
          </button>
        </li>
      {/each}
      {#if pickItems.length === 0 && pickLoaded}
        <li class="px-3 py-2 text-sm muted">{t("chat.file_picker.empty")}</li>
      {/if}
    </ul>
    <div class="modal-action">
      <button type="button" id="file-picker-select" class="btn btn-primary btn-sm" onclick={pickSelect}><Icon name="check" />{t("top.select_dir")}</button>
      <button type="button" id="file-picker-close" class="btn btn-ghost btn-sm" onclick={() => closePicker()}>{t("ui.close")}</button>
    </div>
  </div>
  <form method="dialog" class="modal-backdrop"><button>{t("ui.close")}</button></form>
</dialog>
