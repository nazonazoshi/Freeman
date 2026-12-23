import AgentOptions, { type AgentOptionsInitialData } from "./AgentOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// エージェント設定画面。初期データが無ければ shell のまま何もしない。
const data = readInitialData<AgentOptionsInitialData>();
if (data) {
  mountIsland("options-agent-root", AgentOptions, { data });
}
