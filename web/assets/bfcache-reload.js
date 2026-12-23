// bfcache（戻る/進むキャッシュ）から復元されたページは、保存時点の古い DOM と
// 古いスクリプトのまま表示される。ビルド後や新機能追加後に戻る操作をすると
// 画面が更新されないため、復元されたときは再読み込みして最新の HTML を取り直す。
//
// Chrome 116 以降は Cache-Control: no-store でも bfcache に保存されるため、
// サーバ側のヘッダー（middleware.NoStore）だけでは防げない。
window.addEventListener("pageshow", (event) => {
  if (event.persisted) location.reload();
});
