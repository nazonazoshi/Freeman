import ConfigOptions, { type ConfigOptionsInitialData } from "./ConfigOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// 設定の再読み込み画面（P1-3c）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<ConfigOptionsInitialData>();
if (data) {
  mountIsland("options-config-root", ConfigOptions, { data });
}
