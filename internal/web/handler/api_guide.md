# Freeman 非同期 HTTP API ガイド

外部エージェント向けのガイドです。まず `GET /api/v1/`（ディスカバリ）と
このガイドを取得してから使ってください。

## 認証

すべての API エンドポイントは Bearer 認証が必要です。

```text
Authorization: Bearer <token>
```

- トークンは Freeman のオプション画面（API トークン）で発行するか、環境変数
  `FREEMAN_API_TOKEN` で上書きできます。画面発行の値はすぐに反映されます。
- トークンが未設定の場合、API は無効で全エンドポイントが 404 を返します。
- 認証失敗（ヘッダ不一致・欠如）は 401 と `WWW-Authenticate: Bearer` を返します。
- トークンの実値は、このガイドにもディスカバリにも含まれません。ログやエラー文言にも出しません。

## 到達手段の注意

- Host 検証（`allowed_hosts`）は API にも適用されます。接続先のホスト名が
  許可一覧に無い場合は 400 になります。Tailscale のホスト名などで接続する場合は
  `allowed_hosts` への追加が必要です。
- 既定の待受アドレスは `127.0.0.1` です。別マシンから接続する場合は、到達可能な
  インターフェースへ待受アドレスを変更してください。
- 平文 HTTP で Bearer トークンを流す場合は、Tailscale Serve 等での TLS 終端を推奨します。
- プロキシ経由では SSE がバッファリングやタイムアウトで切れることがあります。
  プロキシ側でバッファリング無効化や長時間接続の許可が要る場合があります。

## 基本フロー（作成 → 送信 → 購読 → 完了確認 → スナップショット）

まず `GET /api/v1/` を取得し、対応する `features` と `links` を確認してください。
ディスカバリの `links` はベースパス付きの絶対パスです。

```bash
TOKEN="$FREEMAN_API_TOKEN"
BASE="http://127.0.0.1:8787"

# 1) ディスカバリとガイド・仕様の確認
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/models"

# 2) セッション作成（message 無しは 201、message 有りは 202 で {session, turn}）
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"cwd":"/home/ore/work"}' "$BASE/api/v1/sessions"

# 3) プロンプト送信（mode=start が既定、202 で turn_id と events_url が返る）
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"text":"最初の指示","mode":"start"}' "$BASE/api/v1/sessions/<session-id>/messages"

# 4) SSE 購読（Bearer 認証下。予約トークンは不要。切断してもターンは止まらない）
curl -N -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/turns/<turn-id>/events"
# 再接続: Last-Event-ID ヘッダ（または ?after=<event_seq>）で続きから replay する
curl -N -H "Authorization: Bearer $TOKEN" -H "Last-Event-ID: 12" \
  "$BASE/api/v1/turns/<turn-id>/events"

# 5) スナップショットで完了確認（result は完了後に最終アシスタント本文、実行中は null）
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/sessions/<session-id>"
```

- セッション ID は完全一致だけが解決します（前方一致はしません）。
- SSE の各イベントには `id:` 行（`event_seq`）が付きます。切断時は最後に受けた ID を
  `Last-Event-ID` で送れば、リングバッファに残っている範囲は取りこぼしなく replay されます。
  範囲外（古すぎる）なら `meta` + `snapshot` + `status` から再開します。
- ターン終了後も一定時間（10 分）は replay できます。過ぎると終端イベント 1 件で閉じます。
- `POST /sessions` と `POST /sessions/{id}/messages`（mode=start）は
  `Idempotency-Key` ヘッダで冪等になります。同じキー・同じ本文の再送は同じ結果を返し、
  本文が違えば 409（`code=idempotency_conflict`）です。キーは 24 時間保持します。
- `message` 付きでセッションを作成したとき、ターン開始に失敗した場合は
  エラー応答に `session_id` が含まれます。その ID で再送できます。

## 状態遷移と result

- セッションの `status` は `idle` / `running`（実行中ターンがあるか）。
- ターンの `status` は `running` / `replied` / `done`（互換）/ `error` /
  `stopped_*` です。
- `result` は直近の正常完了ターン（`replied` / 互換 `done`）の最終アシスタント本文
  だけです。実行中・`error` / `stopped_*` の部分本文は入りません（`null`）。
  途中経過は SSE の `snapshot` / `delta` か `messages` で確認してください。
- context 使用量の監視:
  - スナップショットの `latest_turn.usage` に `context_tokens`
    （直前のモデル呼び出しの `prompt_tokens + completion_tokens`）と
    `context_window`（ターン実行時のモデルの文脈長、不明・旧ターンなら 0）が入ります。
    `prompt_tokens` はターン中の合算なので context 使用量には使いません。
  - 過去ターンの `context_window` は実行時の値を保存しているため、
    後からモデルや `model_overrides` を変えても変わりません。
  - `context_window` はターンに付随します。ターンが無いセッションでは
    `latest_turn` が `null` で、API から文脈長は取得できません。
  - 使用率はクライアント側で `context_tokens / context_window` から計算してください。
  - ターン単体 API（`GET /api/v1/turns/{id}`）の `usage` にも同じフィールドがあります。
  - SSE の `status` / `usage` / `done.usage` にも数値で含まれます。
  - `GET /api/v1/sessions/{id}` は ETag と `?wait=` に対応するため、
    定期的なリモート監視にはこれを使ってください。

## 送信モード（POST /sessions/{id}/messages）

- `mode=start`（既定）: 新しいターンを開始します。実行中なら 409
  （`code=session_busy`）。
- `mode=followup`: 追記キューへ積みます。すぐ開始できればターン情報が返り、
  積んだだけなら `{session_id, followup_id, status:"queued", events_url:null}` です。
  followup はメモリ上のキューなので、**サーバー再起動で消えます**。
- `mode=inject`: 実行中ターンへ差し込みます。`text` と、同じセッションへ事前アップロードした
  `attachments`（添付 ID 配列）を指定できます。`inject_id` は任意の1〜128 Unicode 文字の
  クライアント側識別子です。同一ターン内で再利用すると 409 になり、SSE の `inject` イベントにも含まれます。
  実行中でなければ 409（`code=turn_not_running`）。新しいターンは作りません。

## cancel と切断

- SSE を切断してもターンは止まりません（購読解除だけです）。
- 生成を止めたいときは明示的に `POST /api/v1/turns/{id}/cancel` を呼んでください。
  cancel は冪等で、終了済みターンでも 200 で現在のターン DTO を返します。

## 削除とゴミ箱の片付け

- `DELETE /api/v1/sessions/{id}` はセッションをゴミ箱（`trash/`）へ移し、204 を返します。
  実行中のターンや子セッションがある間は 409（`code=session_busy`）です。
  `POST /api/v1/turns/{id}/cancel` で停止してから再試行してください。復元の API はありません。
- `GET /api/v1/maintenance` はゴミ箱の統計（`stats`）と先頭 20 件の一覧（`trash`、
  総数 `trash_total`）を返します。
- `POST /api/v1/maintenance` はゴミ箱を物理削除して DB をコンパクションします。
  実行中のターンが 1 つでもあれば 409（`code=session_busy`）。**取り消せません**。

## ETag と wait

- `GET /api/v1/sessions/{id}` は `ETag` を付けます。`If-None-Match` が一致すれば 304。
- `?wait=<秒>`（上限 55 秒）でロングポーリングできます。状態が変わるまで待ってから返します。
  `wait` と ETag を両方使う場合は `wait` が優先され、タイムアウト時に限り
  `If-None-Match` で 304 になるか判定します。

## 一覧とメッセージ

```bash
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/sessions?limit=50"
# next_cursor が null でなければ、その値を cursor に付けて次ページを取得します
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/sessions/<session-id>/messages?limit=100"
# after_seq を付けると、その seq より後のメッセージだけを取得します（seq は 0 始まり）。
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/sessions/<session-id>/messages?after_seq=10&limit=100"
```

- 一覧は更新日時降順で、各行に `status` と `active_turn_id` を含みます。
- `messages` は生テキストだけを返します（表示用 HTML やツール呼び出し詳細は含みません）。

## 添付

```bash
curl -s -X POST -H "Authorization: Bearer $TOKEN" -F "attachments[]=@/path/to/file.png" \
  "$BASE/api/v1/sessions/<session-id>/attachments"
# 返った添付 ID を送信時の attachments に渡します
```

形式・上限は Web UI 経路と同じです。

## エラー形式

```json
{"error": "文言", "code": "session_busy"}
```

主なコード:

- `unauthorized`（401）: Bearer 不一致・欠如
- `not_found`（404）: セッション/ターンが無い、または API 無効
- `session_busy`（409）: 実行中セッションへの二重送信、同じ冪等キーの処理中など
- `idempotency_conflict`（409）: 同じ `Idempotency-Key` で異なる内容を送信
- `turn_not_running`（409）: inject 時に対象ターンが無いなど
- `validation`（422）: 入力不正

文言は日本語です。API パスのエラーは常に JSON で返ります。

## 現在の制限

- SSE の replay バッファはメモリ上にあり、サーバー再起動で消えます。
  再接続後に続きが無い場合は `meta` + `snapshot` + `status` から復旧し、
  最終本文はスナップショットの `result` か `messages` で取得してください。
- 冪等キーは `POST /sessions` と `POST /sessions/{id}/messages` の `mode=start` だけに
  有効です（24 時間保持）。
- followup キューは再起動で消えます。
- トークンの発行・無効化はオプション画面（CSRF 保護下の Web UI 経路）でのみ行えます。
  API 経由では発行できません。
- オプション画面で発行・無効化した値は、すぐに反映されます。
  設定の再読み込み（config.json の再読み込み）では反映されません。
- 環境変数 `FREEMAN_API_TOKEN` を設定している場合は、画面の値より環境変数が優先されます。
  画面で発行・無効化しても、環境変数を外して再起動するまで環境変数の値が使われます。
- `config.json` へ `api_token` を平文で直接書いた場合は、起動時に DB へ暗号化して移行されますが、
  元の `config.json` の平文は残ります（プロバイダ API キーと同じ互換挙動です）。
  平文が残るため `config.json` の直接編集は推奨しません。画面発行を用いてください。
