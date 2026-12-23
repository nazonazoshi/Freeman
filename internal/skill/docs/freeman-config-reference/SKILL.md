---
name: freeman-config-reference
description: Freeman の設定ファイル config.json の全キーの既定値・説明と、MCP サーバの追加方法・設定の反映タイミングをまとめたリファレンス。設定の変更、追加、トラブルシュートのときに使う。
---

# Freeman 設定リファレンス（config.json）

Freeman の設定ファイルは `$FREEMAN_HOME/config.json` にある。`FREEMAN_HOME` が
未設定なら `~/.freeman` である。存在しなければ初回起動時に既定値で生成される。
API キーを含むためパーミッションは 0600 を推奨する。

## 設定の反映タイミング

- config.json を編集しただけでは、**実行中のセッションには反映されない**。
- 反映方法は 2 つ。どちらも**次に作るセッションから**新しい設定で動く
  （実行中のセッションには影響しない）。
  - Freeman を再起動する。
  - Web UI の設定再読み込み（POST /options/config）を使う。実行中の
    ターンがあると 409 で拒否されるため、ターンを終わらせてから行う。
- 設定変更後は「反映は次のセッションから」と利用者に伝えること。

## MCP サーバの追加方法

`mcp.servers` へサーバ名をキーに追加する。`transport` は `"stdio"` か `"http"`。

```json
{
  "mcp": {
    "servers": {
      "chrome-devtools": {
        "transport": "stdio",
        "command": "npx",
        "args": ["-y", "chrome-devtools-mcp@latest"]
      }
    }
  }
}
```

`http` トランスポートの例:

```json
{
  "mcp": {
    "servers": {
      "example-http": {
        "transport": "http",
        "url": "https://example.com/mcp",
        "headers": {"Authorization": "Bearer ${EXAMPLE_API_KEY}"}
      }
    }
  }
}
```

### MCP サーバ設定の全キー

| キー | 型 | 既定 | 説明 |
|---|---|---|---|
| `transport` | string | (必須) | `"stdio"` または `"http"` |
| `command` | string | - | stdio の実行コマンド |
| `args` | []string | - | stdio の引数 |
| `env` | map[string]string | - | 子プロセスの追加環境変数。値の `${VAR}` は接続時に展開 |
| `cwd` | string | 起動 cwd | stdio の作業ディレクトリ |
| `url` | string | - | http のエンドポイント |
| `headers` | map[string]string | - | http のヘッダ。値の `${VAR}` は接続時に展開 |
| `enabled` | bool | true | false なら接続しない |
| `tool_prefix` | string | サーバ名 | ツール名のプレフィックス |
| `call_timeout_ms` | int | 120000 | tools/call 1 回のタイムアウト（ミリ秒） |
| `debug_log` | bool | false | サーバの stderr を debug ログへ流す |

`mcp` 自体のキー:

| キー | 既定 | 説明 |
|---|---|---|
| `timeout_ms` | 60000 | initialize / tools/list のタイムアウト |
| `max_tools` | 128 | 全サーバ合計の公開ツール数上限 |
| `max_message_bytes` | 16MB | 受信上限 |
| `max_calls_per_turn` | 0 | 1 ターンの MCP 呼び出し上限。0 は無制限 |
| `disable_standalone_sse` | true | 単独 SSE ストリームを張らない |
| `cache_file` | `$FREEMAN_HOME/mcp/tools.json` | ツール定義キャッシュの保存先 |

### 追加時の注意

- **MCP サーバ設定は任意コマンドの実行許可に等しい**。利用者が明示的に指定した
  サーバだけを追加し、追加後に内容を確認させること。検索して見つけただけの
  サーバを勝手に追加しない。
- `npx` 初回はパッケージ取得に数十秒かかることがある（timeout_ms の既定は 60 秒）。

## プロバイダ設定

`providers` はプロバイダ名をキーにした OpenAI 互換プロファイルのマップ。
既定では `opencode-go` / `openrouter` / `commandcode-goat` の 3 つが入っている。

```json
{
  "default_provider": "openrouter",
  "providers": {
    "openrouter": {
      "protocol": "openai-chat",
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "sk-or-...",
      "default_model": "anthropic/claude-sonnet-4.5"
    }
  }
}
```

### ProviderConfig の全キー

| キー | 型 | 既定 | 説明 |
|---|---|---|---|
| `protocol` | string | (必須) | 現在は `"openai-chat"` |
| `base_url` | string | (必須) | OpenAI 互換 API のベース URL |
| `models_url` | string | - | モデル一覧取得 URL（省略時は base_url から導く） |
| `api_key` | string | - | API キー |
| `api_key_env` | string | - | API キーを参照する環境変数名 |
| `default_model` | string | - | 未指定時に使うモデル ID |
| `session_header` | string | - | セッション ID を送るヘッダー名 |
| `user_agent` | string | `freeman/0.1` | User-Agent |
| `headers` | map[string]string | - | 追加ヘッダー |
| `request_extra` | object | - | リクエスト本文へ差し込む追加キー |
| `debug_log` | bool | false | リクエスト・応答を debug ログへ |
| `timeout_seconds` | int | 300 | HTTP タイムアウト（秒） |

`api_key` と `api_key_env` を両方指定した場合は `api_key` が優先される。

## エージェント設定（agent）

| キー | 既定 | 説明 |
|---|---|---|
| `reasoning_effort` | "high" | 推論の強さ (low/medium/high) |
| `bash_timeout_s` | 120 | bash ツールの既定タイムアウト（秒） |
| `tool_output_max_chars` | 4000 | 1 ツールあたりの返却上限（文字数） |
| `max_duration_m` | 0 | エージェントの実行時間上限（分）。0 は無制限。オプション画面から即時反映 |
| `max_cost_usd` | 0 | 1 セッションのコスト上限。0 は無効 |
| `progress_updates` | true | 進捗メッ�ージを履歴へ注入するか |
| `shell` | OS 既定 | bash / cmd / powershell / pwsh かフルパス |
| `system_prompt_append` | "" | システムプロンプト末尾への追記 |
| `compaction.enabled` | true | コンテキスト圧縮を有効にするか |
| `compaction.reserve_tokens` | 16384 | 圧縮で確保するトークン |
| `compaction.keep_recent_tokens` | 20000 | 直近で残すトークン |
| `request_max_retries` | 4 | リクエスト失敗時の再試行 |
| `stream_max_retries` | 5 | ストリーム失敗時の再試行 |
| `stream_idle_timeout_ms` | 300000 | ストリーム無通信タイムアウト |

## サーバ設定（server）

| キー | 既定 | 説明 |
|---|---|---|
| `addr` | "127.0.0.1:8108" | HTTP 待受アドレス |
| `base_path` | "" | サブディレクトリ設置（"/sub" 形式） |
| `allowed_hosts` | ["localhost","127.0.0.1"] | Host ヘッダー許可一覧 |
| `open_browser` | false | 起動時にブラウザを開くか |
| `shutdown_timeout_sec` | 10 | シャットダウンタイムアウト |
| `max_concurrent_runs` | 4 | 同時実行ターン数 |
| `api_token` | - | 非同期 HTTP API の Bearer トークン |

## ツール検索設定（tools.search）

| キー | 既定 | 説明 |
|---|---|---|
| `max_results` | 8 | tool_search の既定返却件数 |
| `detail_schema_max_chars` | 4000 | detail: full のスキーマ上限 |
| `always_public` | [] | tools 配列へ常駐させるツール名 |

## サブエージェント設定（subagent）

| キー | 既定 | 説明 |
|---|---|---|
| `enabled` | true | サブエージェント機能の有効化 |
| `max_duration_m` | 30 | 子の実行時間上限（分）。0 は無制限。到達時はまとめ報告を 1 回行って停止。オプション画面から即時反映 |
| `max_cost_usd` | 0 | 子 1 つのコスト上限 |
| `call_max_cost_usd` | 5.0 | 1 呼び出しの合算コスト上限 |
| `max_calls_per_call` | 200 | 1 呼び出しのモデル呼び出し上限 |
| `max_tasks` | 8 | 1 呼び出しの並列タスク上限 |
| `max_parallel` | 4 | 同時実行数 |
| `max_concurrent` | 4 | プロセス全体の同時子実行数 |
| `task_max_chars` | 20000 | タスク指示の上限文字数 |
| `presets` | [] | 名前付きモデルプリセット |

## その他のトップレベルキー

| キー | 既定 | 説明 |
|---|---|---|
| `default_provider` | "opencode-go" | 既定プロバイダ名 |
| `db.path` | `$FREEMAN_HOME/freeman.sqlite` | SQLite の保存先 |
| `log.dir` | "" | ログディレクトリ。空なら home 配下 |
| `model_overrides` | {} | モデル別の文脈長・単価 |
| `limits.attachment_max_bytes` | 2097152 | 添付 1 件の上限 |
| `limits.attachment_request_bytes` | 4194304 | リクエスト全体の添付上限 |
| `limits.message_max_runes` | 20000 | 1 メッセージの上限文字数 |
