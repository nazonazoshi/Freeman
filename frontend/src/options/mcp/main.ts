import McpOptions, { type McpOptionsInitialData } from "./McpOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// MCP サーバ設定画面（P1-5a）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<McpOptionsInitialData>();
if (data) {
  mountIsland("options-mcp-root", McpOptions, { data });
}
