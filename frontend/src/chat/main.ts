import { mount } from "svelte";
import Chat from "./components/Chat.svelte";
import SessionMenu from "./components/SessionMenu.svelte";
import type { ChatInitialData } from "./types";

// 初期データは <script type="application/json" id="initial-data"> に埋め込まれる（S1-3）。
// JSON パースに失敗したらマウントせず、サーバー描画の shell だけが残る。
const root = document.getElementById("chat-root");
const script = document.getElementById("initial-data");
if (root && script) {
  try {
    const initial = JSON.parse(script.textContent || "{}") as ChatInitialData;
    if (initial.conversation) {
      // Svelte の mount は既存の子要素を消さないため、shell のプレースホルダを先に除く。
      root.replaceChildren();
      mount(Chat, { target: root, props: { initial } });
      // ヘッダーの既存セッションメニュー（サブエージェント画面には要素が無い）。
      const menuRoot = document.getElementById("session-menu-root");
      if (menuRoot) {
        menuRoot.replaceChildren();
        mount(SessionMenu, {
          target: menuRoot,
          props: { basePath: initial.base_path || "", sessionID: initial.session.id },
        });
      }
    }
  } catch {
    // 埋め込みJSONが壊れていたら何もしない（親のshellは表示される）。
  }
}
