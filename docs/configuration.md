# Configuration

Freeman stores its configuration in `$FREEMAN_HOME/config.json` (default: `~/.freeman/config.json`, or overridden with `--home`). If the file does not exist on first startup, Freeman generates it with default values and `0600` permissions.

You only need to specify the keys you want to override; missing keys fall back to defaults. Invalid JSON returns a line/column error and is never silently overwritten.

## Reloading Configuration

- Editing `config.json` does **not** affect running sessions.
- Settings are snapshotted per session into SQLite (`sessions.config_snapshot`) when a session starts.
- To apply changes to **new sessions**:
  - Restart Freeman, **or**
  - Click **Reload config** in **Options → Config** (`/options/config`, `POST /options/config`). Returns `409` while a turn is running.
- The following keys are **fixed at startup** and require a restart to take effect:
  - `server.*`
  - `db.path`
  - `log.dir`
  - `mcp.cache_file`
  - `subagent.max_concurrent`, `subagent.max_tasks`, `subagent.task_max_chars`
- User options stored in SQLite take precedence over `config.json` once configured from the UI. In the `config` table these are `ui.locale`, `agent.max_duration_m`, `subagent.max_duration_m`, `system_prompt_append`, `subagent.presets`, `default_provider`, `mcp.server.enabled.*`, provider API keys, and `server.api_token`. Enabled models live in the `models` table.

## Minimal Example

```json
{
  "server": {
    "addr": "127.0.0.1:8108",
    "open_browser": false
  },
  "default_provider": "opencode-go",
  "providers": {
    "opencode-go": {
      "api_key_env": "OPENCODE_API_KEY"
    }
  },
  "agent": {
    "bash_timeout_s": 120
  }
}
```

See [`../docker/config.example.json`](../docker/config.example.json) for a full example configuration.

## Server (`server`)

| Key | Default | Description |
|---|---|---|
| `addr` | `"127.0.0.1:8108"` | HTTP listen address. Keep loopback-only unless properly restricted. |
| `base_path` | `""` | Optional subpath prefix (e.g. `"/freeman"`). |
| `allowed_hosts` | `["localhost", "127.0.0.1"]` | Allowed `Host` header values. Update when accessing via another hostname/IP. |
| `open_browser` | `false` | Open the default browser automatically on startup. |
| `shutdown_timeout_sec` | `10` | Graceful shutdown timeout in seconds. |
| `max_concurrent_runs` | `4` | Maximum concurrent active turns. |
| `api_token` | `""` | Bearer token for `/api/v1`. `FREEMAN_API_TOKEN` takes precedence. |

## UI & Storage (`ui`, `db`, `log`)

| Key | Default | Description |
|---|---|---|
| `ui.locale` | `"ja"` | UI language (`"ja"` or `"en"`). Initialized from OS locale on first run; later managed in `/options/config`. |
| `db.path` | `$FREEMAN_HOME/freeman.sqlite` | Path to the SQLite database file. |
| `log.dir` | `""` | When set, writes daily log files in addition to stderr. |

## Providers (`default_provider`, `providers`)

`default_provider` selects the default profile name from the `providers` map (default: `"opencode-go"`).

Built-in presets written to `config.json` on initial creation:

| Profile | Base URL | API Key Env |
|---|---|---|
| `opencode-go` | `https://opencode.ai/inference/go/openai/v1` | `OPENCODE_API_KEY` |
| `openrouter` | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` |
| `commandcode-goat` | `https://api.commandcode.ai/provider/v1` | `CMD_API_KEY` |
| `gemini` | `https://generativelanguage.googleapis.com/v1beta` | `GEMINI_API_KEY` |

### Provider Profile Keys

| Key | Type | Default | Description |
|---|---|---|---|
| `protocol` | string | required | `"openai-chat"`, `"openai-responses"`, or `"gemini"`. Synced model metadata overrides this per model when available. |
| `base_url` | string | required | Provider API base URL. |
| `models_url` | string | — | Optional model catalog endpoint (derived from `base_url` if omitted). |
| `api_key` | string | — | API key (takes precedence over `api_key_env`). |
| `api_key_env` | string | — | Environment variable name holding the API key. |
| `default_model` | string | — | Default model ID for this profile. |
| `session_header` | string | — | Header name for sending the Freeman session ID. |
| `user_agent` | string | `"freeman/0.1"` | Custom `User-Agent` header. |
| `headers` | map | — | Additional HTTP headers. |
| `request_extra` | object | — | Extra JSON fields merged into requests (e.g. `stream_options`). |
| `debug_log` | bool | `false` | Emit request/response debug logs (secrets redacted). |
| `timeout_seconds` | int | `300` | HTTP request timeout in seconds. |

## Agent (`agent`)

| Key | Default | Description |
|---|---|---|
| `reasoning_effort` | `"high"` | Default thinking/reasoning level (`auto` / `off` / `none` / `minimal` / `low` / `medium` / `high` / `xhigh` / `max`; `auto` and `off` send no reasoning setting). |
| `bash_timeout_s` | `120` | Default timeout for the `bash` tool (seconds). |
| `tool_output_max_chars` | `4000` | Maximum characters returned inline per tool call (full output saved to `outputs/`). |
| `max_duration_m` | `0` | Soft turn duration limit in minutes (`0` = unlimited, up to `10080`). Applied live from Options. |
| `max_cost_usd` | `0` | Per-turn cost limit in USD (`0` = disabled). |
| `progress_updates` | `true` | Inject progress updates into conversation history. |
| `shell` | OS default | Override shell (`bash`, `cmd`, `powershell`, `pwsh`, or full path). |
| `system_prompt_append` | `""` | Extra text appended to the system prompt for new sessions. |
| `compaction.enabled` | `true` | Enable context compaction at turn boundaries. |
| `compaction.reserve_tokens` | `16384` | Tokens reserved during compaction. |
| `compaction.keep_recent_tokens` | `20000` | Recent tokens preserved verbatim during compaction. |
| `request_max_retries` | `4` | Max retries on HTTP request failures. |
| `stream_max_retries` | `5` | Max retries on interrupted streams / invalid tool call responses. |
| `stream_idle_timeout_ms` | `300000` | Stream idle timeout in milliseconds. |

## Limits, Tool Search & Subagents

| Key | Default | Description |
|---|---|---|
| `limits.message_max_runes` | `20000` | Maximum input message length in runes. |
| `limits.attachment_max_bytes` | `2097152` | Maximum size per attachment (2 MiB). |
| `limits.attachment_request_bytes` | `4194304` | Maximum total upload size per request (4 MiB). |
| `tools.search.max_results` | `8` | Default result count for `tool_search`. |
| `tools.search.detail_schema_max_chars` | `4000` | Schema size cap when returning full tool details. |
| `tools.search.always_public` | `[]` | Tool names always included in the model's `tools` array. |
| `subagent.enabled` | `true` | Expose the `subagent` tool. |
| `subagent.max_duration_m` | `30` | Soft duration limit per child turn (`0` = unlimited). |
| `subagent.max_cost_usd` | `0` | Per-child cost cap (`0` = disabled). |
| `subagent.call_max_cost_usd` | `5.0` | Combined cost cap per `subagent` invocation. |
| `subagent.max_calls_per_call` | `200` | Model call cap when cost is unknown. |
| `subagent.max_tasks` | `8` | Max tasks in a single `tasks` array. |
| `subagent.max_parallel` | `4` | Max parallel children per invocation. |
| `subagent.max_concurrent` | `4` | Global max concurrent child runs (startup-fixed). |
| `subagent.task_max_chars` | `20000` | Max characters per child task description. |
| `subagent.presets` | `[]` | Named model presets (`name`, `provider`, `model`, `description`, and optional `reasoning_effort`). |
| `session_retention.max_sessions_per_cwd` | `50` | Default retention limit per working directory. |
| `session_retention.trash_retention_days` | `30` | Days before trashed sessions are pruned. |
| `session_menu.max_per_cwd` | `10` | Max sessions shown per cwd in the session menu. |
| `model_overrides` | `{}` | Optional per-model context length / pricing overrides. |

## MCP Servers (`mcp`)

Freeman supports MCP **tools** over `stdio` and streamable `http` (resources, prompts, sampling, and elicitation are not supported). Connections are lazy — Freeman never connects to MCP servers at startup.

> **Security Warning**
> A `stdio` MCP server runs with the same OS permissions as Freeman. Only add servers you trust.

### `mcp` Global Keys

| Key | Default | Description |
|---|---|---|
| `timeout_ms` | `60000` | Timeout for `initialize` and `tools/list`. |
| `max_tools` | `128` | Max total tools exposed across all MCP servers. |
| `max_message_bytes` | `16777216` | Max response payload size (16 MiB, minimum 64 KiB). |
| `max_calls_per_turn` | `0` | Max MCP tool calls per turn (`0` = unlimited). |
| `disable_standalone_sse` | `true` | Skip standalone SSE streams for server-initiated events. |
| `cache_file` | `$FREEMAN_HOME/mcp/tools.json` | Tool catalog cache path. |

### `mcp.servers.<name>` Keys

| Key | Type | Default | Description |
|---|---|---|---|
| `transport` | string | required | `"stdio"` or `"http"`. |
| `command` / `args` | string / `[]string` | — | Executable and arguments for `stdio`. |
| `env` | map | `{}` | Extra environment variables (`${VAR}` expanded on connect; redacted from logs/UI). |
| `cwd` | string | Freeman cwd | Working directory for `stdio`. |
| `url` | string | — | Endpoint URL for `http`. |
| `headers` | map | `{}` | Request headers (`${VAR}` expanded on connect; redacted from logs/UI). |
| `enabled` | bool | `true` | Disable without deleting the definition. |
| `tool_prefix` | string | server name | Tools are named `mcp__<prefix>__<tool>`. |
| `call_timeout_ms` | int | `120000` | Timeout for each `tools/call`. |
| `debug_log` | bool | `false` | Forward server stderr to debug logs. |

### Example

```json
{
  "mcp": {
    "timeout_ms": 60000,
    "max_tools": 64,
    "servers": {
      "chrome-devtools": {
        "transport": "stdio",
        "command": "npx",
        "args": [
          "-y",
          "chrome-devtools-mcp@latest",
          "--headless",
          "--isolated",
          "--viewport=1280x900"
        ],
        "tool_prefix": "chrome",
        "call_timeout_ms": 60000
      },
      "docs": {
        "transport": "http",
        "url": "https://example.com/mcp",
        "headers": {
          "Authorization": "Bearer ${DOCS_TOKEN}"
        }
      }
    }
  }
}
```

After adding, editing, disabling, or removing a server in `config.json`, click **Refresh** in **Options → MCP** (`/options/mcp`). No restart is required (returns `409` while a turn is running).

## Skills (`$FREEMAN_HOME/skills/`)

Freeman supports the Agent Skills format (`1 skill = 1 directory` containing a `SKILL.md` with YAML frontmatter). Skills are discovered on the next turn as `skill_<name>` tools via `tool_search` → `tool_invoke` without restarting Freeman.

### Directory Layout

```text
$FREEMAN_HOME/skills/
└── my-skill/
    ├── SKILL.md
    └── scripts/        # optional helper files
```

### Frontmatter Rules

- `name` (required): must exactly match the directory name; lowercase alphanumeric and single hyphens only, up to 64 characters.
- `description` (required): up to 1024 characters; used for search discovery.
- Additional optional fields (`license`, `compatibility`, `metadata`, `allowed-tools`, etc.) are ignored.

### Reserved Namespace

Directories matching `$FREEMAN_HOME/skills/freeman-*` are reserved for built-in skills embedded in the Freeman binary (`freeman-api`, `freeman-config-reference`, `freeman-install-skill`). On every startup, `freeman-*` entries are deleted and re-extracted from the binary. Do not store custom skills under the `freeman-` prefix.
