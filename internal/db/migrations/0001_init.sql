-- 初期スキーマ。
-- SQLite は WAL・foreign_keys(1) で運用する（internal/db/db.go）。

CREATE TABLE sessions (
  id                TEXT PRIMARY KEY,          -- ses_YYYYMMDD-HHMMSS-<uuid8>
  cwd               TEXT NOT NULL,
  title             TEXT,
  provider          TEXT NOT NULL,
  model             TEXT NOT NULL,
  transcript_sha256 TEXT,                      -- 直近に同期した transcript のハッシュ
  created_at        TEXT NOT NULL,             -- UTC ミリ秒
  updated_at        TEXT NOT NULL,
  deleted_at        TEXT,
  kind              TEXT NOT NULL DEFAULT 'root', -- root / subagent
  parent_id         TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  parent_turn_id    TEXT REFERENCES turns(id) ON DELETE SET NULL,
  preset            TEXT,
  config_snapshot   TEXT,                      -- config.Snapshot の JSON（API キーは含まない）。NULL はスナップショット無し
  ephemeral         INTEGER NOT NULL DEFAULT 0 -- アクションダイアログ用の一時セッション
);

CREATE TABLE turns (
  id                 TEXT PRIMARY KEY,
  session_id         TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq                INTEGER NOT NULL,         -- セッション内のターン番号
  user_text          TEXT NOT NULL,
  status             TEXT NOT NULL,            -- running/replied/done/error/stopped_*
  error              TEXT,
  prompt_tokens      INTEGER NOT NULL DEFAULT 0,
  completion_tokens  INTEGER NOT NULL DEFAULT 0,
  cached_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL,
  cost_known         INTEGER NOT NULL DEFAULT 1,
  started_at         TEXT NOT NULL,
  ended_at           TEXT,
  context_tokens     INTEGER NOT NULL DEFAULT 0, -- フッター表示用。ターン最後のモデル呼び出しの文脈サイズ（prompt_tokens は全呼び出しの合算）
  context_window     INTEGER NOT NULL DEFAULT 0, -- ターン実行時のモデル文脈長
  last_prompt_tokens INTEGER NOT NULL DEFAULT 0, -- フッターのキャッシュ表示用。最後のモデル呼び出しの入力
  last_cached_tokens INTEGER NOT NULL DEFAULT 0, -- フッターのキャッシュ表示用。最後のモデル呼び出しのキャッシュ読取（cached_tokens はターン累計）
  UNIQUE(session_id, seq)
);

CREATE TABLE messages (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id      TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  turn_id         TEXT REFERENCES turns(id) ON DELETE SET NULL,
  seq             INTEGER NOT NULL,            -- transcript 内の順序
  role            TEXT NOT NULL,               -- user/assistant/tool
  content         TEXT NOT NULL DEFAULT '',
  parts_json      TEXT,                        -- content part 配列（画像参照を含む）
  tool_calls_json TEXT,
  tool_call_id    TEXT,
  created_at      TEXT NOT NULL,
  duration_ms     INTEGER,                     -- ツール実行の所要時間
  started_at      TEXT,                        -- ツール実行の開始時刻
  ended_at        TEXT,                        -- ツール実行の終了時刻
  UNIQUE(session_id, seq)
);

CREATE TABLE attachments (
  id          TEXT PRIMARY KEY,
  session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id  INTEGER REFERENCES messages(id) ON DELETE SET NULL,
  kind        TEXT NOT NULL,                   -- image/text
  filename    TEXT NOT NULL,
  mime        TEXT NOT NULL,
  size_bytes  INTEGER NOT NULL,
  sha256      TEXT NOT NULL,
  width       INTEGER,
  height      INTEGER,
  storage_key TEXT NOT NULL,                   -- sessions/<id>/attachments/<key>
  created_at  TEXT NOT NULL
);

CREATE TABLE subagent_runs (
  id                TEXT PRIMARY KEY,          -- sub_<uuid8>
  parent_session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  parent_turn_id    TEXT REFERENCES turns(id) ON DELETE SET NULL,
  child_session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  child_turn_id     TEXT REFERENCES turns(id) ON DELETE SET NULL,
  preset            TEXT,
  label             TEXT,
  task              TEXT NOT NULL,
  provider          TEXT NOT NULL,
  model             TEXT NOT NULL,
  status            TEXT NOT NULL,             -- running/completed/failed/interrupted/stopped/queued
  error             TEXT,
  calls             INTEGER NOT NULL DEFAULT 0,
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cached_tokens     INTEGER NOT NULL DEFAULT 0,
  cost_usd          REAL,
  started_at        TEXT NOT NULL,             -- UTC ミリ秒
  ended_at          TEXT,
  notified_at       TEXT,                      -- NULL が未通知
  async             INTEGER NOT NULL DEFAULT 0 -- async 実行の区別
);

CREATE TABLE action_runs (
  id                    TEXT PRIMARY KEY,
  parent_session_id     TEXT REFERENCES sessions(id) ON DELETE CASCADE, -- TOP ページ実行時は NULL
  ephemeral_session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  turn_id               TEXT,
  action                TEXT NOT NULL,
  title                 TEXT NOT NULL,
  status                TEXT NOT NULL,
  params_json           TEXT,
  result_text           TEXT,
  error_text            TEXT,
  prompt_tokens         INTEGER NOT NULL DEFAULT 0,
  completion_tokens     INTEGER NOT NULL DEFAULT 0,
  cost_usd              REAL,
  cost_known            INTEGER NOT NULL DEFAULT 1,
  created_at            TEXT NOT NULL,
  ended_at              TEXT
);

-- アプリ設定・モデルカタログ・MCPツール定義キャッシュ。
-- config テーブルは画面から変更する利用者設定のキーバリュー置き場。
-- provider_models/models は取得したモデルカタログの派生データ。
-- mcp_cache_servers/mcp_cache_tools は MCP の tools/list キャッシュの派生データ。
-- いずれも config.json（起動前に必要な定義）とは別に、DB を開いた後に読み込む。
CREATE TABLE config (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at TEXT NOT NULL                      -- UTC ミリ秒
);

CREATE TABLE provider_models (
  provider      TEXT PRIMARY KEY,
  models_url    TEXT,
  default_model TEXT,
  fetched_at    TEXT NOT NULL
);

CREATE TABLE models (
  provider             TEXT NOT NULL REFERENCES provider_models(provider) ON DELETE CASCADE,
  model_id             TEXT NOT NULL,
  name                 TEXT,
  protocol             TEXT,
  context_length       INTEGER,
  context_window       INTEGER,
  pricing_input        REAL,
  pricing_cached_input REAL,
  pricing_cache_write  REAL,
  pricing_output       REAL,
  reasoning_efforts    TEXT,                     -- JSON 配列。NULL は不明
  reasoning_supported  INTEGER,                  -- NULL=不明 / 0=非対応 / 1=対応
  vision_supported     INTEGER,                  -- NULL=不明 / 0=非対応 / 1=対応
  disabled             INTEGER NOT NULL DEFAULT 0,
  ordinal              INTEGER NOT NULL,
  PRIMARY KEY (provider, model_id)
);

CREATE TABLE mcp_cache_servers (
  server            TEXT PRIMARY KEY,
  fetched_at        TEXT NOT NULL,
  config_sha256     TEXT NOT NULL,
  protocol_version  TEXT,
  server_name       TEXT,
  server_version    TEXT
);

CREATE TABLE mcp_cache_tools (
  server        TEXT NOT NULL REFERENCES mcp_cache_servers(server) ON DELETE CASCADE,
  tool_name     TEXT NOT NULL,
  description   TEXT,
  input_schema  TEXT,                            -- JSON のまま保存
  PRIMARY KEY (server, tool_name)
);

-- API の冪等キー。scope は 'create_session' / 'send_message:<session_id>'。
CREATE TABLE api_idempotency (
  scope        TEXT NOT NULL,
  key          TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  session_id   TEXT,
  turn_id      TEXT,
  followup_id  TEXT,
  status       TEXT NOT NULL,
  created_at   TEXT NOT NULL,
  expires_at   TEXT NOT NULL,
  PRIMARY KEY (scope, key)
);

CREATE INDEX idx_sessions_updated ON sessions(updated_at DESC);
CREATE INDEX idx_sessions_parent ON sessions(parent_id);
CREATE INDEX idx_messages_session_seq ON messages(session_id, seq);
CREATE INDEX idx_attachments_session ON attachments(session_id);
CREATE INDEX idx_subagent_runs_parent ON subagent_runs(parent_session_id, started_at DESC);
CREATE INDEX idx_subagent_runs_child ON subagent_runs(child_session_id);
CREATE INDEX idx_subagent_runs_unnotified ON subagent_runs(parent_session_id, notified_at, ended_at);
CREATE INDEX idx_action_runs_parent ON action_runs(parent_session_id, created_at DESC);
CREATE UNIQUE INDEX idx_action_runs_session ON action_runs(ephemeral_session_id);
CREATE INDEX idx_api_idempotency_expires_at ON api_idempotency(expires_at);
