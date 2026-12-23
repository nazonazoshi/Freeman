# Architecture

Freeman is a single-binary Go web application with an embedded Svelte 5 + Tailwind CSS v4 frontend. It stores operational state in SQLite while keeping conversation transcripts as editable JSON files on disk.

## High-Level Overview

```mermaid
flowchart LR
    Browser["Web Browser (Svelte 5 UI)"] -->|HTTP + SSE| Server["Echo v5 HTTP Server (internal/app)"]
    ExtClient["External Agent (/api/v1)"] -->|Bearer + SSE| Server
    Server --> RunMgr["Turn Runner (internal/run)"]
    RunMgr --> Agent["Agent Loop (internal/agent)"]
    Agent --> Provider["LLM Providers (internal/provider)"]
    Agent --> Tools["Tools: bash / edit / write / subagent / MCP"]
    Agent --> Transcript["transcript.json (internal/transcript)"]
    Server --> SQLite["SQLite WAL (internal/db, internal/repository)"]
    RunMgr --> SQLite
```

## Directory Structure

| Path | Responsibility |
|---|---|
| `cmd/freeman/` | Entry point, CLI flags (`--addr`, `--port`, `--home`), startup wiring |
| `internal/app/` | Echo v5 server, middleware stack, route registration, graceful shutdown |
| `internal/agent/` | Core agent loop, tool dispatch, compaction, retry handling |
| `internal/run/` | Turn lifecycle independent of browser connections, event broadcasting |
| `internal/provider/` | OpenAI Chat Completions, OpenAI Responses, and Gemini clients + streaming |
| `internal/tool/` | Built-in tools (`bash`, `edit`, `write`, `tool_search`, `tool_invoke`, etc.) |
| `internal/mcp/` | Lazy stdio / streamable HTTP MCP client and tool cache |
| `internal/subagent/` | Child session orchestration, parallel execution, budgets |
| `internal/skill/` | Agent Skills loader and embedded built-in skills (`internal/skill/docs/`) |
| `internal/transcript/` | `transcript.json` read/write, validation, and recovery |
| `internal/db/` | SQLite connection pragmas (WAL, `foreign_keys=ON`) and embedded migrations |
| `internal/repository/` | Typed data access layer over SQLite |
| `internal/web/` | HTTP handlers, SSE streams, middleware (Host/CSRF/API auth), Markdown sanitization |
| `internal/config/` | `config.json` loading, validation, session snapshots, DB-backed options |
| `locales/` | Embedded UI translation dictionaries (`en.json`, `ja.json`) |
| `web/templates/` | Go HTML templates (scanned by Tailwind CSS) |
| `web/assets/` | Prebuilt JS/CSS bundles, fonts, icons, and `build-manifest.json` (`go:embed`) |
| `frontend/` | Svelte 5 + TypeScript + Tailwind CSS v4 + Vite + Vitest source |
| `docker/` | Dockerfile and `config.example.json` |

## Data Model & Storage

All runtime data lives under `$FREEMAN_HOME`:

- **`freeman.sqlite`**: WAL-mode SQLite database holding `sessions`, `turns`, `messages`, `attachments`, `subagent_runs`, `action_runs`, `config`, `provider_models`, `models`, `mcp_cache_*`, and `api_idempotency`.
- **`sessions/<id>/transcript.json`**: Source of truth for conversation messages sent to the model. Before each turn, Freeman validates and syncs `transcript.json` with SQLite; if corrupted, it recovers from `transcript.last-good.json` and records a harness notice.
- **`sessions/<id>/outputs/`**: Full outputs for tool results that exceed `agent.tool_output_max_chars`.
- **`sessions/<id>/attachments/`**: Uploaded image and text attachments.
- **`sessions/<id>/trace.jsonl`**: Per-session redacted execution trace.
- **`secret.key`**: Local encryption key for API keys saved via the Options UI.

## Security Boundaries in the HTTP Stack

Requests pass through middleware in `internal/app/server.go` in order:

1. Access logging & panic recovery
2. Request ID assignment
3. Base path normalization
4. `Host` header allowlist (`server.allowed_hosts`)
5. Upload body size limit (applied before CSRF parsing for `/attachments`)
6. `Cache-Control: no-store`
7. Double Submit Cookie CSRF check (Web UI) or Bearer token auth (`/api/v1`)

Markdown rendered in the chat UI is sanitized with `bluemonday` after `goldmark` conversion.

## Frontend Build & Embedding

- Compiled JS/CSS assets under `web/assets/` are embedded into the Go binary via `go:embed`, so `go build` does not require Node.js.
- Running `cd frontend && npm run build`:
  1. Type-checks Svelte and TypeScript (`svelte-check`)
  2. Builds Svelte entry points and chunks into `web/assets/` (`vite build`)
  3. Compiles Tailwind CSS v4 (`web/assets/style.css`)
  4. Writes content hash of `frontend/src` and `locales/` into `web/assets/build-manifest.json`
- `go test ./web/` verifies that `build-manifest.json` matches the source files and that all split chunks exist with no orphans.
