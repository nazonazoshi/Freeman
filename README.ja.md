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
    <strong>インストール方法や使い方はこちら →</strong> <a href="https://nazonazoshi.github.io/Freeman/ja/">https://nazonazoshi.github.io/Freeman/ja/</a>（<a href="https://nazonazoshi.github.io/Freeman/">English</a>） ·
    <strong>リリース:</strong> <a href="https://github.com/nazonazoshi/Freeman/releases/tag/v1.0.0">v1.0.0</a>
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
| コンパクション | ターン境界で古いツール出力を省略しコンテキストを圧縮。AIモデルからの `compact_context` ツール実行（`tool_search` → `tool_invoke` 経由）にも対応 |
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

- **OS**: Linux / Windows（macOS 向けバイナリは配布されていません。macOS ではソースからのビルドまたは Docker Compose を使ってください）
- **Go** 1.27（ソースからビルドする場合のみ必要）
- **Node.js** 22（フロントエンドを再ビルドするときのみ必要。生成済みの `web/assets/` を同梱）

インストール方法・使い方（初期設定・プロバイダプリセット・キーボードショートカット・バックアップ・サブエージェント・コンパクション・実行時間上限・MCP サーバ・HTTP API など）は [ガイドサイト](https://nazonazoshi.github.io/Freeman/ja/) を参照してください。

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

## インストール・使い方・リファレンス

- [インストール方法・使い方ガイド（日本語）](https://nazonazoshi.github.io/Freeman/ja/)
- [Installation &amp; User Guide (English)](https://nazonazoshi.github.io/Freeman/)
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
