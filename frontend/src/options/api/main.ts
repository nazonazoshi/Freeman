import ApiTokenOptions, { type ApiTokenOptionsInitialData } from "./ApiTokenOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// API トークン設定画面（P1-3b）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<ApiTokenOptionsInitialData>();
if (data) {
  mountIsland("options-api-root", ApiTokenOptions, { data });
}
