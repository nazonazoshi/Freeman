<div align="center">
  <img src="docs/images/freeman-logo-400.png" alt="Freeman" width="240">

  <h1>Freeman</h1>

  <p><strong>An AI coding agent written in Go. Single binary, Web UI.</strong></p>

  <p>
    Point it at a working directory and start a session — the AI model investigates,<br>
    edits files, and runs tests using three core tools: <code>bash</code> / <code>edit</code> / <code>write</code>.
  </p>

  <p>
    Built with Go, it runs as a single binary (Linux / Windows). Freeman was built using Freeman itself.
  </p>

  <p>
    <strong>Try locally:</strong> <code>git clone https://github.com/nazonazoshi/Freeman.git && cd Freeman && go build -o freeman ./cmd/freeman && ./freeman</code>
  </p>

  <p>
    <strong>Installation &amp; Usage:</strong> <a href="https://nazonazoshi.github.io/Freeman/">https://nazonazoshi.github.io/Freeman/</a> (<a href="https://nazonazoshi.github.io/Freeman/ja/">日本語</a>) ·
    <strong>Releases:</strong> <a href="https://github.com/nazonazoshi/Freeman/releases/tag/v1.0.0">v1.0.0</a>
  </p>

  <p>
    <strong>English</strong> · <a href="README.ja.md">日本語</a>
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

> **Security Warning**
> Freeman has **no built-in sandbox** and **no command approval UI**. Commands executed by the model run directly with your OS user permissions without confirmation. For untrusted repositories, run Freeman inside a container or VM. See [SECURITY.md](SECURITY.md) for details.

## Why Freeman?

- **Context-lean tool loading**: MCP tools and skills are discovered on demand through `tool_search` → `tool_invoke` rather than bloating every prompt. Oversized tool outputs are truncated prioritizing tail/error lines, with full logs saved under `outputs/`.
- **Minimal system prompt & explicit `AGENTS.md` scope**: The built-in system prompt is only **390 characters (69 words)** so context stays focused on your task. Freeman only loads `AGENTS.md` from the session's working directory (`cwd`, truncated at 40,000 characters) — it does **not** load a global `$FREEMAN_HOME/AGENTS.md`. Use **Options → Prompt** (`agent.system_prompt_append`) for global instructions instead.
- **`cwd`-based management (no Git coupling)**: Freeman does not couple session management to Git; sessions are organized per working directory (`cwd`), and files and directories are recognized by full path or relative path.
- **Single binary, zero external CDN**: Go, pure-Go SQLite (`modernc.org/sqlite`), Svelte 5 bundles, localization dictionaries, and bundled fonts (IBM Plex Sans JP) are all embedded. It looks and behaves identically offline.
- **Easy-to-use Web UI**: No terminal UI — everything is managed clearly through the Web UI.
- **Connection-independent execution**: Turns run on the server independently of the browser tab. Reloading, closing the tab, or dropping the connection never aborts generation — reconnect anytime via SSE to catch up.
- **Built-in subagents**: The AI model recognizes and automatically orchestrates subagents configured with any model and role you define.
- **Self-describing async HTTP API**: The running binary serves its own `/api/v1/guide.md` and `/api/v1/openapi.json`, so external agents only need a URL and Bearer token to drive Freeman autonomously.
- **Unfiltered local execution by design**: By intentionally omitting sandboxing and approval prompts, Freeman optimizes for fast iteration on trusted machines and inside containers/VMs (with clear security boundaries documented in [SECURITY.md](SECURITY.md)).

## Key Features

| Feature | Description |
|---|---|
| Web Chat UI | Session list, streaming responses, single-line tool summaries, stop/reconnect |
| Core Tools | `bash`, `edit` (exact unique match required), and `write` |
| Sessions | Synced between SQLite and `transcript.json`; recovers interrupted turns on startup |
| Session ID Reference | Copy a session ID from next to the title; Freeman recognizes session IDs in user instructions so the model can reference other sessions |
| Context Editing | Edits to `transcript.json` take effect on the next turn |
| Attachments | Images (PNG / JPEG / WebP / GIF) and text files (`.txt` / `.md` / `.csv`) |
| Live Turn Control | Mid-turn **inject** messages and post-turn **follow-up** queue |
| Providers & Models | Presets for OpenCode Go, OpenRouter, Command Code GOAT, and Gemini; model sync & thinking level control |
| Usage & Cost | Token, cache, and cost tracking |
| Compaction | Compresses older tool outputs at turn boundaries, plus model-initiated compaction via the `compact_context` tool (`tool_search` → `tool_invoke`) |
| Skills Security Check | Installing a skill from **Skills** in the Action Dialog (`Alt+/`) automatically runs a security check |
| MCP Support | Extends tools via stdio / streamable HTTP MCP servers (lazy connection) |
| Action Dialog Automation | Traditional slash commands and `@` commands are removed; Git, worktree, Skills, and settings workflows are automated via the Action Dialog (`Alt+/`) |
| HTTP API | Async `/api/v1` API with Bearer auth, SSE replay (`Last-Event-ID`), snapshots, and idempotency keys |
| Internationalization | English (`en`) and Japanese (`ja`) UI |

## Screenshots

### Home
![Home page with session list and new session form](docs/images/home.png)

### Chat
<table>
  <tr>
    <th align="center">Desktop</th>
    <th align="center">Mobile</th>
  </tr>
  <tr>
    <td align="center"><img src="docs/images/chat.png" alt="Active chat session with streaming response and tool summary" width="600"></td>
    <td align="center"><img src="docs/images/chat-mobile.png" alt="Active chat session on mobile" width="200"></td>
  </tr>
</table>

### Action Dialog (`Alt+/`)
![Action dialog](docs/images/action-dialog.png)

### Subagent Session
![Subagent session view](docs/images/subagents-session.png)

### Options
![Options and provider configuration screen](docs/images/options.png)

## Requirements

- **OS**: Linux / Windows (no macOS binary is published; on macOS, build from source or use Docker Compose)
- **Go** 1.27 (only required when building from source)
- **Node.js** 22 (only required when rebuilding frontend assets; prebuilt assets are embedded in the repository under `web/assets/`)

See the [full documentation](https://nazonazoshi.github.io/Freeman/) for installation, initial setup, provider presets, keyboard shortcuts, backup, subagents, compaction, limits, MCP servers, and HTTP API details.

## Development

```sh
go test -race -count=1 ./...
go vet ./...
go build ./...
```

Frontend assets (Svelte 5 + Tailwind CSS v4) are prebuilt and embedded from `web/assets/`. Node.js is only needed when modifying `frontend/`, `locales/`, or `web/templates/`:

```sh
cd frontend
npm ci
npm run build   # checks types, builds Svelte + Tailwind, updates web/assets/build-manifest.json
npm test        # runs vitest unit tests
```

After `npm run build`, rebuild the Go binary so the updated frontend assets and locale dictionaries are embedded, then restart the running process:

```sh
go build -o freeman ./cmd/freeman
./freeman
```

Rebuilding only one of the frontend or Go binary does not update the running UI.

## Documentation

- [Installation &amp; User Guide (English)](https://nazonazoshi.github.io/Freeman/)
- [インストール方法・使い方ガイド（日本語）](https://nazonazoshi.github.io/Freeman/ja/)
- [Configuration (including MCP & Skills)](docs/configuration.md)
- [HTTP API (`/api/v1`)](docs/http-api.md)
- [Architecture](docs/architecture.md)

## Contributing

Bug reports and feature ideas are welcome via Issues. Please note that Pull Requests are not accepted at this time.

## License

Copyright (C) 2026 MAXDIGITAL CO., LTD.

<p>
  <img src="docs/images/maxdigital-logo.png" alt="MAXDIGITAL CO., LTD." width="120">
</p>

This project is licensed under the **GNU General Public License v3.0 or later** — see [LICENSE](LICENSE) for the full text.

This program is distributed in the hope that it will be useful, but WITHOUT ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. In no event shall the copyright holder be liable for any damages (including data loss or unintended command execution) arising from the use of this program. See Sections 15–17 of [LICENSE](LICENSE) for the exact terms.

Bundled third-party assets are documented in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
