import Top, { type TopInitialData } from "./Top.svelte";
import { mountIsland, readInitialData } from "../ui/mount";

// トップ画面（P1-2）。初期データが無ければ shell のまま何もしない。
const data = readInitialData<TopInitialData>();
if (data) {
  mountIsland("top-root", Top, { data });
}
