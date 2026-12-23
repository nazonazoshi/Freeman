import ProvidersOptions, { type ProvidersOptionsInitialData } from "./ProvidersOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// プロバイダ設定画面（P1-4）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<ProvidersOptionsInitialData>();
if (data) {
  mountIsland("options-providers-root", ProvidersOptions, { data });
}
