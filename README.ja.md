<div align="center">
  <img src="docs/images/freeman-logo-400.png" alt="Freeman" width="240">

  <h1>Freeman</h1>

  <p><strong>Go で作られた AI コーディングエージェント。単一バイナリ、Web UI。</strong></p>

  <p>
    作業ディレクトリを指定してセッションを開始すると、AI モデルが<br>
    <code>bash</code> / <code>edit</code> / <code>write</code> の 3 つのツールを使って調査・編集・テスト実行を進めます。
  </p>

  <p>
    Go で開発されているため、ワンバイナリで動作します（Linux / Windows 対応）。Freeman は Freeman 自身を使って開発されました。
  </p>

  <p>
    <strong>ローカルで試す:</strong> <code>git clone https://github.com/nazonazoshi/Freeman.git && cd Freeman && go build -o freeman ./cmd/freeman && ./freeman</code>
  </p>

  <p>
    <a href="README.md">English</a> · <strong>日本語</strong>
  </p>

  <p>
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-GPL--3.0--or--later-blue.svg" alt="License: GPL-3.0-or-later"></a>
    <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27"></a>
    <a href="frontend/package.json"><img src="https://img.shields.io/badge/Svelte-5-FF3E00?logo=svelte&logoColor=white" alt="Svelte 5"></a>
    <a href="frontend/package.json"><img src="https://img.shields.io/badge/Tailwind_CSS-v4-06B6D4?logo=tailwindcss&logoColor=white" alt="Tailwind CSS v4"></a>
    <a href="go.mod"><img src="https://img.shields.io/badge/SQLite-pure_Go-003B57?logo=sqlite&logoColor=white" alt="SQLite pure Go"></a>
    <a href="compose.yml"><img src="https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white" alt="Docker ready"></a>
    <a href="SECURITY.md"><img src="https://img.shields.io/badge/Security-policy-0A66C2" alt="Security policy"></a>
  </p>
</div>

> **セキュリティ注意**
> Freeman はサンドボックスも承認 UI も持ちません。モデルが実行するコマンドは利用者の OS 権限で確認なしに実行されます。信頼できないリポジトリではコンテナまたは VM 内で実行してください。詳細は [SECURITY.md](SECURITY.md) を参照してください。

## Freeman の特徴

- **コンテキストを膨らませないツール設計**: MCP ツールやスキルは `tool_search` → `tool_invoke` で必要時にだけ読み込みます。上限を超えたツール出力は末尾／エラー行を優先して切り詰め、全文を `outputs/` に保存します。
- **最小限のシステムプロンプトと `AGENTS.md` の明確な読込範囲**: 組み込みのシステムプロンプトはわずか **390 文字（69 語）** で、コンテキストをタスクに集中させます。`AGENTS.md` はセッションの作業ディレクトリ（`cwd`）直下のものだけを読み込み（40,000 文字で打ち切り）、グローバルな `$FREEMAN_HOME/AGENTS.md` は読み込みません。共通の追加指示には **オプション → プロンプト**（`agent.system_prompt_append`）を使います。
- **Git に依存しない `cwd` ごとの管理**: Freeman は Git と連携せず、`cwd`（作業ディレクトリ）ごとにセッションを管理します。そのためファイルやディレクトリはフルパスまたは相対パスで認識します。
- **単一バイナリ & 外部 CDN ゼロ**: Go・Pure Go SQLite（`modernc.org/sqlite`）・Svelte 5 バンドル・翻訳辞書・フォント（IBM Plex Sans JP）をすべて同梱しているため、オフラインでも同じ動作・表示になります。
- **使いやすいWeb UI**: Terminal UIを廃止し、Web UIですべてを分かりやすく管理します。
- **ブラウザ接続から独立した実行**: 生成処理はサーバ側で動き続けるため、タブを閉じる・再読み込みする・通信が切れるといったことが起きてもターンは止まらず、SSE で再接続して続きから表示できます。
- **組み込みサブエージェント**: ユーザー自身が登録した任意のモデルと役割のサブエージェントをAIモデルが認識して自動制御。
- **自己記述型の非同期 HTTP API**: 実行中のバイナリ自身が `/api/v1/guide.md` と `/api/v1/openapi.json` を配信するため、外部エージェントに URL と Bearer トークンを渡すだけで自律的に操作できます。
- **あえて承認 UI・サンドボックスを持たない割り切り**: 信頼済み環境やコンテナ／VM 内でのテンポを優先した設計です（セキュリティ境界の詳細は [SECURITY.md](SECURITY.md) を参照）。

## 主な機能

| 機能 | 内容 |
|---|---|
| 会話 UI | セッション一覧、ストリーミング応答、ツール実行の 1 行要約、停止・再接続 |
| ツール | `bash` / `edit`（完全一致・一意性必須） / `write` |
| セッション | SQLite と `transcript.json` を同期。起動時に中断したターンを回復 |
| セッションID指定 | セッションIDはタイトル横からコピーでき、Freemanはユーザー指示のセッションIDを認識し、モデルが別セッションから参照することができます |
| コンテキスト編集 | `transcript.json` への編集を次ターンへ反映 |
| 添付 | 画像（PNG / JPEG / WebP / GIF）とテキスト（`.txt` / `.md` / `.csv`） |
| 実行中の操作 | 差し込み（`inject`）と、ターン終了後に実行する追記キュー（`followup`） |
| プロバイダ・モデル | OpenCode Go / OpenRouter / Command Code GOAT / Gemini に対応、モデル同期・Thinking Level 変更 |
| コスト | トークン・キャッシュ・コストの集計 |
| コンパクション | ターン境界で古いツール出力を省略しコンテキストを圧縮。AIモデルからの `clean` ツール実行にも対応 |
| スキル自動セキュリティチェック | アクションダイアログ（`Alt+/`）の **Skills** からスキルをインストールすると、自動でセキュリティチェックを実行 |
| MCP | `config.json` で追加した MCP サーバ（stdio / streamable HTTP）のツールを遅延接続で利用 |
| アクションダイアログによる自動化 | スラッシュコマンド・@ コマンドを廃止し、Git・worktree・Skills・設定に関する操作はアクションダイアログ（Alt+/）から自動化しています。 |
| HTTP API | `/api/v1` の非同期 API（Bearer 認証、SSE 再接続 replay、スナップショット、冪等キー） |
| 多言語化 | 日本語（`ja`）・英語（`en`） |

## スクリーンショット

### ホーム
![セッション一覧と新規セッション作成のホーム画面](docs/images/home.png)

### 会話画面
<table>
  <tr>
    <th align="center">デスクトップ</th>
    <th align="center">モバイル</th>
  </tr>
  <tr>
    <td align="center"><img src="docs/images/chat.png" alt="ストリーミング応答とツール実行要約を含む会話画面" width="600"></td>
    <td align="center"><img src="docs/images/chat-mobile.png" alt="モバイルでの会話画面" width="200"></td>
  </tr>
</table>

### アクションダイアログ（`Alt+/`）
![アクションダイアログ](docs/images/action-dialog.png)

### サブエージェントのセッション画面
![サブエージェントのセッション画面](docs/images/subagents-session.png)

### オプション
![オプション・プロバイダ設定画面](docs/images/options.png)

## 動作環境

- **Go** 1.27
- **OS**: macOS / Linux / Windows
- **Node.js** 22（フロントエンドを再ビルドするときのみ必要。生成済みの `web/assets/` を同梱）

## クイックスタート

### ソースからビルド

```sh
go build -o freeman ./cmd/freeman
./freeman
```

Windows 版は自動で **Git Bash** を認識します。見つからない場合は `cmd` に設定されますが、通常動作は困難です。`config.json` の `agent.shell` で別のシェルを指定することもできます。MCP サーバの `.bat` / `.cmd`（`npx` など）は自動で `cmd.exe` 経由に包み直します。

既定では `http://127.0.0.1:8108/` で待ち受けます。起動時にブラウザで開くには `config.json` の `server.open_browser` を `true` にしてください。

| フラグ | 意味 |
|---|---|
| `--addr host:port` | 待ち受けアドレスを上書き（`--port` と同時指定不可） |
| `--port ポート` | 待ち受けポートのみ上書き |
| `--home ディレクトリ` | 保存先を上書き（`FREEMAN_HOME` より優先） |
| `--help` / `-h` | 使い方を表示して終了 |

`Ctrl+C`（SIGINT）または `SIGTERM` で安全に終了します。

### Docker Compose で起動

```sh
export WORKSPACE_DIR=/path/to/your/repo
export OPENCODE_API_KEY=...   # または OPENROUTER_API_KEY / CMD_API_KEY / GEMINI_API_KEY
docker compose up --build
```

起動後、`http://127.0.0.1:8108/` を開きます。

## 最初の設定

1. **API キーを設定する**
   - 「オプション → プロバイダ」（`/options/providers`）で API キーを保存するか、環境変数（`OPENCODE_API_KEY` / `OPENROUTER_API_KEY` / `CMD_API_KEY` / `GEMINI_API_KEY` など）を設定します。
   - 画面から保存したキーは `$FREEMAN_HOME/secret.key` で暗号化され、`config.json` には平文で残りません。
2. **モデル一覧を取得する**
   - オプション画面で「モデル一覧を更新」を押し、使うモデルを有効にして保存します。
3. **システムプロンプトへの追記（任意）**
   - 「オプション → プロンプト」（`/options/prompt`）で追加指示を保存できます（新規セッションから反映）。
4. **既定のモデルを選択する**
   - トップページで既定のモデルを選択します。
5. **セッションを開始する**
   - 作業ディレクトリを選択し、「セッションを開始」でセッションを開始します。

## プロバイダプリセット

`config.json` 初回生成時の既定プリセット:

| プロファイル | 接続先 | API キーの環境変数 |
|---|---|---|
| `opencode-go` | `https://opencode.ai/inference/go/openai/v1` | `OPENCODE_API_KEY` |
| `openrouter` | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` |
| `commandcode-goat` | `https://api.commandcode.ai/provider/v1` | `CMD_API_KEY` |
| `gemini` | `https://generativelanguage.googleapis.com/v1beta` | `GEMINI_API_KEY` |

OpenAI Responses API 専用モデルは、モデル一覧の同期後に自動でルーティングされます。`chrome-devtools` MCP を含む完全な設定例は `docker/config.example.json` を参照してください。

## キーボードショートカット

- `Ctrl+Enter`（macOS は `Cmd+Enter`）: 送信（ターン実行中は実行中のターンへ差込）
- `Ctrl+Shift+Enter`（macOS は `Cmd+Shift+Enter`）: 実行中に追記キューへ追加
- `Ctrl+F`（macOS は `Cmd+F`）または `/`（入力欄以外）: 会話内検索
- `Alt+I` / `Alt+M`: 入力欄 / 会話欄へフォーカス
- `Alt+@` / `Alt+/` / `Alt+R` / `Alt+O`: ファイルダイアログ / アクションダイアログ / メッセージ履歴 / セッションメニュー
- `Alt+↑` / `Alt+↓`: 前後のユーザーターンへ移動
- `Alt+[` / `Alt+]`: 同じ作業ディレクトリの前後セッションへ移動

## 保存先とバックアップ

```text
$FREEMAN_HOME/
├── config.json
├── secret.key
├── freeman.sqlite
├── sessions/<session-id>/
│   ├── transcript.json
│   ├── transcript.last-good.json
│   ├── trace.jsonl
│   ├── attachments/
│   └── outputs/
└── trash/
```

バックアップは `freeman.sqlite` と `sessions/` を同じ世代で取得してください。起動中に取得する場合は先に `PRAGMA wal_checkpoint(TRUNCATE);` を実行してください。

## サブエージェント

**オプション → サブエージェント**で、好きな名前・AI モデル・「コーディング用」「レビュー用」などの役割を設定できます。メッセージで「サブエージェントを使ってください。」とプロンプトに記述すると、AI モデルが役割をもとに作業をサブエージェントへ分担します。

- サブエージェントの**名前**は人間用の愛称であり、AI モデルは認識しません。
- **名前と役割の説明からハッシュを作成している**ため、セッション途中でどちらかを変更すると、親エージェントの AI モデルから認識できなくなる可能性があります。

## AI モデルからのコンパクション

長いタスクを実行させるときに、「適度な区分でコミットし、クリーンツールを使ってください」のようにプロンプトへ記述すると、AI モデルがクリーンツール（`clean`）によるコンパクションを実行します。

## 実行時間の上限

- **親エージェント（`agent.max_duration_m`、既定値 `0` = 無制限）**: 上限到達時にまとめ呼び出しを行わず、そのまま `stopped_max_duration` で停止します。
- **サブエージェント（`subagent.max_duration_m`、既定値 `30` 分、`0` = 無制限）**: 上限到達時に **1 回だけ** ツールを実行しないまとめ呼び出しを行い、調査・作業結果や変更ファイル・残作業を最終報告してから `stopped_max_duration` で終了します。

## MCP サーバ

> **ヒント**: MCP サーバを追加したいとき、`config.json` の値を変更したいとき、skill を追加したいときは、アクションダイアログ（`Alt+/`）の **Freeman 設定** を使ってください。AI が自動で設定してくれます。

`config.json` の `mcp.servers` に `stdio` または streamable `http` サーバを追記し、`/options/mcp` で「最新の状態に更新」を押すと再起動なしで反映されます。

- 対応するのは **tools のみ**（resources / prompts / sampling / elicitation は非対応）。
- ツール名は `mcp__<prefix>__<tool>` の形式で公開されます。
- `env` / `headers` は `${VAR}` 展開に対応し、ログ・トレース・画面レスポンスには出しません。
- **注意**: `stdio` サーバは Freeman と同じ OS ユーザー権限で実行されます。信頼できるサーバのみ追加してください。

## HTTP API

外部エージェント向けに、Bearer 認証の非同期 HTTP API を `/api/v1` で提供します。

- トークンは「オプション → API」（`/options/api`）または環境変数 `FREEMAN_API_TOKEN` で設定します。未設定時は `404` を返します。
- ディスカバリ・仕様: `GET /api/v1/`、`GET /api/v1/guide.md`、`GET /api/v1/openapi.json`
- イベント購読: `GET /api/v1/turns/:id/events`（SSE、`Last-Event-ID` による replay 対応）
- HTTP API を通じて **Muse** 連携に対応しています。

## 開発

```sh
go test -race -count=1 ./...
go vet ./...
go build ./...
```

フロントエンド資産（Svelte 5 + Tailwind CSS v4）は `web/assets/` に生成済みのものを同梱しています。`frontend/`・`locales/`・`web/templates/` を変更した場合のみ Node.js が必要です。

```sh
cd frontend
npm ci
npm run build   # 型チェック、Svelte + Tailwind ビルド、build-manifest.json 更新
npm test        # vitest ユニットテスト
```

`npm run build` の後は、更新したフロントエンド資産と locale 辞書を埋め込むために Go バイナリも再ビルドし、起動中のプロセスを再起動してください。

```sh
go build -o freeman ./cmd/freeman
./freeman
```

フロントエンドだけ、または Go バイナリだけを再ビルドしても、実行中の UI には反映されません。

## ドキュメント

- [設定（MCP・スキル含む / 英語）](docs/configuration.md)
- [HTTP API（`/api/v1` / 英語）](docs/http-api.md)
- [アーキテクチャ（英語）](docs/architecture.md)

## コントリビュート

バグ報告や機能アイデアは Issue で歓迎しています。なお、現在 Pull Request は受け付けていません。

## ライセンス

Copyright (C) 2026 MAXDIGITAL CO., LTD.

<p>
  <img src="docs/images/maxdigital-logo.png" alt="MAXDIGITAL CO., LTD." width="120">
</p>

**GNU General Public License v3.0 or later** のもとで公開されています。全文は [LICENSE](LICENSE) を参照してください。

本ソフトウェアは有用であることを期待して配布されていますが、無保証で提供されます（商品性および特定目的への適合性についての黙示の保証を含みません）。本ソフトウェアの利用により生じた損害（データ損失・意図しないコマンド実行等を含む）について、著作権者は一切の責任を負いません。詳細は [LICENSE](LICENSE) の第15〜17条を参照してください。

同梱サードパーティ資産のライセンス表記は [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) を参照してください。
