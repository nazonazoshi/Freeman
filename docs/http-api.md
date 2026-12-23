# HTTP API (`/api/v1`)

Freeman provides an asynchronous HTTP API under `/api/v1` so external agents and scripts can create sessions, send messages, upload attachments, and subscribe to turn progress via Server-Sent Events (SSE).

If `server.base_path` is configured (e.g. `/freeman`), prefix all endpoints below with that base path.

## Authentication

- All `/api/v1` endpoints require `Authorization: Bearer <token>`.
- Issue or revoke tokens in **Options → API** (`/options/api`), or set `server.api_token` in `config.json`.
- The environment variable `FREEMAN_API_TOKEN` takes precedence over `config.json` / DB.
- When no token is configured, `/api/v1` returns `404`.

## Self-Describing Documentation

The running Freeman binary serves its own up-to-date API documentation:

```sh
BASE=http://127.0.0.1:8108
TOKEN=your-api-token

curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/guide.md"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/openapi.json"
```

| Endpoint | Purpose |
|---|---|
| `GET /api/v1/` | Discovery document (`features`, `links`) |
| `GET /api/v1/guide.md` | Recommended workflow, state transitions, retry & reconnect rules |
| `GET /api/v1/openapi.json` | Machine-readable OpenAPI 3.1 specification |

## Endpoints

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/models` | List available/enabled models |
| `POST` | `/api/v1/sessions` | Create a session (supports `Idempotency-Key`) |
| `GET` | `/api/v1/sessions` | List sessions |
| `GET` | `/api/v1/sessions/:id` | Get session snapshot |
| `DELETE` | `/api/v1/sessions/:id` | Move session to trash |
| `GET` | `/api/v1/sessions/:id/messages` | List messages in a session |
| `POST` | `/api/v1/sessions/:id/messages` | Send a message (`mode=start` supports `Idempotency-Key`) |
| `POST` | `/api/v1/sessions/:id/attachments` | Upload attachments |
| `GET` | `/api/v1/turns/:id` | Get turn snapshot |
| `GET` | `/api/v1/turns/:id/events` | Stream turn events over SSE |
| `POST` | `/api/v1/turns/:id/cancel` | Stop a running turn |
| `GET` | `/api/v1/maintenance` | Get retention / trash status |
| `POST` | `/api/v1/maintenance` | Run maintenance cleanup |

## SSE Streaming & Reconnection

- `GET /api/v1/turns/:id/events` streams events with an `id:` field (`event_seq`).
- Pass `Last-Event-ID` when reconnecting to replay missed events from the in-memory ring buffer.
- Because the ring buffer lives in memory, restarting Freeman clears it; recover state with `GET /api/v1/turns/:id` and `GET /api/v1/sessions/:id/messages`.

## Idempotency

- `POST /api/v1/sessions` and `POST /api/v1/sessions/:id/messages` (`mode=start`) accept an `Idempotency-Key` header.
- Keys are retained in SQLite (`api_idempotency`) for 24 hours.

## Operational Notes

- Requests whose `Host` header is not in `server.allowed_hosts` are rejected with `400`.
- Terminate TLS (e.g. via a reverse proxy or Tailscale Serve) before sending Bearer tokens over a network.
- Reverse proxies that buffer responses may delay or drop SSE streams; disable buffering for `/api/v1/turns/*/events`.
- The follow-up queue is stored in memory and cleared on server restart.
