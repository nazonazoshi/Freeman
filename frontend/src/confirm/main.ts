import ConfirmDialog from "../ui/ConfirmDialog.svelte";
import { mountIsland } from "../ui/mount";

// form[data-confirm] の送信前確認（P1-1）。shell の #confirm-root へ mount する。
// root が無い画面では何もしない。
mountIsland("confirm-root", ConfirmDialog, {});
