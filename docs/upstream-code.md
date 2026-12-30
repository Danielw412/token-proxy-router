# Working in upstream code

Conventions inherited from CLIProxyAPI. They apply to upstream files and to hooks in them. See [upstream-sync.md](upstream-sync.md) for merging.

- Keep comments and new Markdown in English.
- Do not use `log.Fatal`. Return errors, and log with logrus. Avoid panics in HTTP handlers.
- Shadowed variables take a method suffix (`errStart := server.Start()`). Log errors from deferred closes.
- Use `github.com/MoeForge/moego/json`, `ojson`, `base64` and `regexp`, not `gjson`, `sjson` or the standard library's versions. Make JSON edits on one `*ojson.Doc` and serialize it once at the end.
- Do not make standalone changes to `internal/translator/`.
- `internal/runtime/executor/` holds only executors and their tests. Helpers go in `helps/`.
- Payload configuration is the last step that may change a request's meaning, in every executor and in the streaming, WebSocket, retry and token-count paths. Add a regression test when you change how a request is built.
- `internal/thinking/`: `ApplyThinking()` normalizes to a canonical `ThinkingConfig`, then applies per-provider output. Keep that structure.

## Timeouts

Timeouts are allowed while acquiring credentials. After an upstream connection is established, later network behavior gets none, except:

- Codex websocket deadlines in `internal/runtime/executor/codex_websockets_executor.go` and wsrelay session deadlines in `internal/wsrelay/session.go`. These carry model traffic and have their own liveness rules.
- Calls that carry no model traffic:
  - the management APICall in `internal/api/handlers/management/api_tools.go`
  - quota polls in `internal/tpr/router/host.go`
  - banked reset reads and claims in `internal/tpr/router/resets_host.go`
  - alert deliveries in `internal/tpr/alerts/deliver.go`
  - release checks and downloads in `internal/tpr/update`
  - hub checks, health probes and diagnostics in `internal/tpr/connect`, `internal/tpr/cli` and `internal/tpr/service`
  - Tailscale commands in `internal/tpr/tailscale`
  - `cmd/fetch_antigravity_models`
  - model catalog fetches, per attempt, in `internal/registry/catalog_sources.go`

Add a new exception here in the same commit.
