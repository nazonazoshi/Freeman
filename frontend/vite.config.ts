import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));

// 各画面を Svelte アイランドとしてビルドする（フロントエンドSPA化計画 P1-0）。
// 出力は Go 埋め込み対象の web/assets/ へ。各エントリは画面名の .js に固定し、
// 分割チャンクも同じ配下へ出す（テンプレートは entry のみ参照する）。
export default defineConfig({
  plugins: [svelte()],
  build: {
    outDir: path.resolve(root, "../web/assets"),
    emptyOutDir: false,
    sourcemap: false,
    rollupOptions: {
      input: {
        chat: path.resolve(root, "src/chat/main.ts"),
        confirm: path.resolve(root, "src/confirm/main.ts"),
        top: path.resolve(root, "src/top/main.ts"),
        "options-prompt": path.resolve(root, "src/options/prompt/main.ts"),
        "options-agent": path.resolve(root, "src/options/agent/main.ts"),
        "options-providers": path.resolve(root, "src/options/providers/main.ts"),
        "options-mcp": path.resolve(root, "src/options/mcp/main.ts"),
        "options-subagent": path.resolve(root, "src/options/subagent/main.ts"),
        "options-maintenance": path.resolve(root, "src/options/maintenance/main.ts"),
        "options-config": path.resolve(root, "src/options/config/main.ts"),
        "options-api": path.resolve(root, "src/options/api/main.ts"),
      },
      output: {
        format: "es",
        entryFileNames: "[name].js",
        // 分割チャンクは HTML の ?v=<hash> を経由せず ES module import で直接読まれるため、
        // 1 年キャッシュ環境で新旧不整合（読み込み中停止）を防ぐべくファイル名にハッシュを付ける。
        chunkFileNames: "chunks/[name]-[hash].js",
        assetFileNames: "[name].[ext]",
      },
    },
  },
});
