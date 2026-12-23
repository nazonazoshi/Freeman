import PromptOptions, { type PromptOptionsInitialData } from "./PromptOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// プロンプト設定画面（P1-3a）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<PromptOptionsInitialData>();
if (data) {
  mountIsland("options-prompt-root", PromptOptions, { data });
}
