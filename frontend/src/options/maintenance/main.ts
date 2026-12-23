import MaintenanceOptions, { type MaintenanceOptionsInitialData } from "./MaintenanceOptions.svelte";
import { mountIsland, readInitialData } from "../../ui/mount";

// ゴミ箱の片付け画面（P1-5c）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<MaintenanceOptionsInitialData>();
if (data) {
  mountIsland("options-maintenance-root", MaintenanceOptions, { data });
}
