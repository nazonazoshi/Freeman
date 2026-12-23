import SubagentOptions, { type SubagentOptionsInitialData } from "./SubagentOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// サブエージェント設定画面（P1-5b）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<SubagentOptionsInitialData>();
if (data) {
  mountIsland("options-subagent-root", SubagentOptions, { data });
}
