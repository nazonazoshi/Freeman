// 既存セッションメニューが開いている間、右上の会話内検索・ターン移動ツールバーを
// 隠すための共有状態。ツールバーは z-20 で、メニュー（ヘッダーは z-10）の上に重なる。
//
// Alt+O は ChatTools が #session-menu-open（開閉ボタン）へ click を送り、
// SessionMenu がそのボタンの onclick で開閉する。両者は別マウントだが、
// ボタンの有無がそのまま「この画面にメニューがあるか」を表すので、
// ページをまたいで残るモジュール状態を持たなくて済む。
export const sessionMenuState = $state({ open: false });
