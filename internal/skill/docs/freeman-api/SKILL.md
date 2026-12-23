---
name: freeman-api
description: Freeman の非同期 HTTP API の使い方への入口。セッションの作成・指示・進捗購読・結果取得を行うときにまず読む。詳細は実行中の Freeman が配信するガイドと OpenAPI 仕様に従う。
---

# Freeman HTTP API スキル（スタブ）

Freeman はローカルで動くコーディングエージェントで、非同期 HTTP API から
セッションの作成・指示・進捗購読・結果取得ができます。
このスキルは入口だけで、API の詳細は実行中の Freeman が配信するガイドにあります。

## 接続先

- ベース URL: 接続先の Freeman（例: `http://127.0.0.1:8787`）。
  Tailscale / SSH 経由で別マシンに届く場合は、そのホスト名・ポートを使います。
  ベースパス設定がある場合は URL に含めます（例: `http://host:8787/freeman`）。
- API のベースは `<ベース URL>/api/v1`。
- 接続時の注意:
  - Host が許可一覧（`allowed_hosts`）に無いと 400 になります。Tailscale のホスト名などで
    接続する場合は、利用者側で許可一覧への追加と、待受アドレスの変更が必要です
    （既定は `127.0.0.1` のみで、別マシンからは届きません）。
  - 平文 HTTP でトークンを送る場合は、Tailscale Serve 等で TLS 終端することを推奨します。
  - プロキシ経由では SSE がバッファリング・タイムアウトで切れることがあります。
    その場合は直接接続してください。
  - `followup` キューはサーバー再起動で消えます。

## トークン

- API トークンは利用者から受け取ります。利用者が環境変数 `FREEMAN_API_TOKEN` や
  任意のファイル（例: `~/.config/freeman/api-token`）に置いている場合はそこから読みます
  （Freeman 自身はそのパスに保存しません）。
- すべての API リクエストに `Authorization: Bearer <トークン>` を付けます。
- トークンはログ・出力・会話に書かず、401 が返っても推測・総当たりはしません。

## 最初にやること

仕様はサーバー自身が配信しています。まず次を取得してください。

```sh
BASE=http://127.0.0.1:8787       # 接続先に合わせる
TOKEN=...                       # 利用者から受け取ったトークン

curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/guide.md"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/openapi.json"
```

- `/api/v1/` はディスカバリです。`features` に今使える機能、`links` に各仕様の場所が出ます。
- `/api/v1/guide.md` が基本フロー（作成→送信→購読→完了確認）、状態遷移、
  冪等キーと再接続の作法をまとめたガイドです。まずこれを読みます。
- `/api/v1/openapi.json` は機械可読な仕様（OpenAPI 3.1）です。

ガイドと仕様は常に実行中のバイナリと一致するので、このスタブには API の詳細を
書き写していません。手順はガイドに従ってください。
