# Security Policy

## Important Security Notice

Freeman is a **local** coding agent designed to run on a trusted machine or inside an isolated container/VM.

- Freeman has **no built-in sandbox** and **no command approval UI**.
- Commands invoked via the `bash` tool and stdio MCP servers run directly with the permissions of the OS user running Freeman.
- Do **not** expose Freeman's HTTP server directly to untrusted networks or the public internet.
- Always keep `server.addr` bound to loopback (`127.0.0.1:8108`) unless you understand the risks and restrict access appropriately.
- Treat `config.json` and `secret.key` under `$FREEMAN_HOME` as sensitive files (recommended permission: `0600`).

## Built-in Protections

- Loopback-only default bind address (`127.0.0.1:8108`)
- `Host` header validation and CSRF protection (Double Submit Cookie)
- Bearer token authentication for `/api/v1` (disabled with `404` when no token is configured)
- Sanitized Markdown rendering in the conversation UI
- Request/attachment/message size limits and concurrency caps
- API keys stored via Option UI are encrypted using `$FREEMAN_HOME/secret.key` and redacted from logs and traces

## Reporting a Vulnerability

If you discover a security vulnerability, please **do not** open a public issue with exploit details.

Instead, report it privately via GitHub Security Advisories (**Security → Report a vulnerability**) on this repository.

Please include:
- A description of the vulnerability and its potential impact
- Steps to reproduce or a minimal proof of concept
- The affected version or commit hash and OS environment
