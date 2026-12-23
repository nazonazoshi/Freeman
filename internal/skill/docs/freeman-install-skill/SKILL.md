---
name: freeman-install-skill
description: Install, add, locate, or manage Freeman skills (SKILL.md) - find $FREEMAN_HOME and the skills directory, install a skill from a GitHub URL, verify it, and troubleshoot. スキルをインストール・追加・配置するとき最初に読む。
---

# Freeman スキルのインストール

Freeman のスキルは Agent Skills 規格（1 スキル = 1 ディレクトリ、直下の `SKILL.md` が必須）に従う。
このファイルは埋め込みスキルとして起動時に `$FREEMAN_HOME/skills/freeman-install-skill/SKILL.md` へ展開される。

## 1. まず environment_info でホームを特定する

配置先を推測で決めないこと。`tool_search` で `environment_info` を探して `tool_invoke` で呼ぶと、
解決済みのパスが一式返る。

```text
FREEMAN_HOME: C:\Users\<user>\.freeman
skills_dir: C:\Users\<user>\.freeman\skills
config_path: C:\Users\<user>\.freeman\config.json
sessions_dir: C:\Users\<user>\.freeman\sessions
...
```

`skills_dir` へ `<スキル名>/SKILL.md` を置くのが配置先になる。
`environment_info` が検索で見つからない（古いバイナリ等）場合は、transcript パス
(`<home>/sessions/<セッションID>/transcript.json`) の 2 階層上を候補とし、
`config.json`・`sessions/`・`skills/` が揃っているか `ls` で検証してから使うこと。
いずれも適当に直接決め打ちしない。

ホーム直下の構成（既定。`db.path` と `mcp.cache_file` は `config.json` で変更可能）:

| パス | 内容 |
|---|---|
| `config.json` | 設定ファイル |
| `sessions/<セッションID>/` | セッション（transcript.json 等） |
| `trash/` | 削除済みセッションの移動先 |
| `skills/<スキル名>/SKILL.md` | スキル定義（配置はこの形のみ有効） |
| `freeman.sqlite` | SQLite（既定パス） |
| `mcp/tools.json` | MCP ツール定義キャッシュ（既定パス） |

## 2. スキルの取得と配置

URL が GitHub のスキルディレクトリ（例: `https://github.com/anthropics/skills/tree/main/skills/pdf`）の場合:

1. ディレクトリ内の全ファイルを一時領域へ取得する（例: `git clone --depth 1` して該当ディレクトリだけコピーする、または raw URL から curl で取得する）。
2. 一時領域側で frontmatter を検証してから `skills_dir/<スキル名>/` へコピーする（第 3 節）。
3. `.git` ディレクトリは含めない。`SKILL.md` だけを置くより、ディレクトリ一式（補助ファイル・`scripts/` 等）をそろえること。本文が `REFERENCE.md` 等を参照しているスキルがあるため。

配置後はスキルディレクトリの実ファイルを bash 等で読める。スクリプトは設置時に実行せず、
スキル本文の手順で使うときに実行する。依存ライブラリ（`pypdf` 等）はスキルに含まれない。

既存スキルが同名で存在する場合は上書きせず、利用者に確認してから差し替えること。
なお `freeman-` で始まるスキル名前空間は Freeman 組み込みスキルの予約領域である。
起動時に `skills/freeman-*` は埋め込み側に無いディレクトリ・ファイルを含めて削除されたうえで再展開されるため、独自スキルに `freeman-` 接頭辞を使わないこと。

## 3. frontmatter の検証ルール

配置前に以下を満たすことを確認する。満たさなければスキルの取得元を直すか、
利用者に報告し、勝手に名前を書き換えて配置しないこと。

- `name` はディレクトリ名と完全一致する
- `name` は英小文字・数字・ハイフンだけ、64 文字以内、ハイフンで始まる・終わることは不可、連続するハイフン（`--`）は不可
- `description` は必須で 1024 文字以内（何をするか・いつ使うかを書く。検索の合言葉になる）
- `license`・`compatibility`・`metadata`・`allowed-tools` 等の任意項目はあっても読み捨てられる

## 4. 反映タイミング

インストールしたターンの検索索引には新しいスキルは載らないため、そのターンのうちに
`tool_search` で探しても見つからない。同じセッションで次のメッセージ（次のターン）から
`skill_<スキル名>` として検索・呼び出しできる。再起動は不要。

## 5. 動作確認

次のターンで `tool_search` にスキル名のキーワードを渡し、ヒットすること。
次に `tool_invoke` で呼び、frontmatter が除かれた本文が返ることを確認する。
ヒットしない場合は第 6 節の表で原因を切り分ける。

## 6. トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| 検索でヒットしない | 配置先が `skills/<スキル名>/SKILL.md` になっていない。直下の `.md` や二重ネスト（`pdf/pdf/SKILL.md`）は対象外。`ls` で実パスを確認する |
| サーバログに「スキルをスキップしました」 | frontmatter が不正（`name` とディレクトリ名の不一致、`description` 欠落、使えない文字など）。ログの詳細文言で指摘箇所を確認する |
| ヒットするが本文が返らない／失敗になる | 実行時に再解析されるため、frontmatter を書き換えた場合は再検証される。ファイルの権限と内容を確認する |
| 更新が反映されない | `freeman-` 名前空間の埋め込みスキルは起動時に削除・再展開（常に上書き）されるため、再起動で反映される。利用者が追加した `freeman-` 以外のスキルはファイルの差し替え・削除で反映される（次のターンから） |

削除はスキルディレクトリごと削除すればよい。次のターンから検索索引に載らなくなる。
