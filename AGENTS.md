# Token Proxy Router (TPR)

A Go fork of CLIProxyAPI, with its web panel in `panel/`, that turns Claude and ChatGPT/Codex subscriptions into one API. `docs/DESIGN.md` is the contract, including the layout and every API shape: update it in the same commit when behavior differs. Read `docs/routing.md` for routing work and `docs/upstream-sync.md` before merging upstream.

## Hard rules

1. **Never expose credentials.** OAuth tokens, API keys and management keys stay out of logs, API responses, errors, fixtures, docs and commits.
2. **This repository is public.** Never commit real account emails, auth IDs, hostnames, tailnet names, IP addresses, `config.yaml`, `tpr.db`, backups, logs, or screenshots of a live panel. Use `alice@example.com` and `<hub-url>`, and take screenshots from the dev fixtures.
3. **Production is live.** Do not stop, restart, migrate, update or reconfigure a running install, or touch its data folder, `~/.codex`, `~/.claude` or `~/.t3`, unless the user asked for that change.
4. **Isolate every test run.** Point `HOME`, `TPR_HOME` and `T3CODE_HOME` at temp directories. T3 Code exports `T3CODE_HOME` to its shells, and it overrides `HOME` for `tpr connect`.
5. **One server per set of logins.** Refresh tokens rotate, so two servers with the same login log each other out. Never start a second instance on real auth files, even for a test.
6. **Never fail a request because of TPR.** A panic, bad data or missing state falls back to upstream selection. Reject only for the user's own choices: a strict pin, every account Off or at its configured usage limit, or a pause past its limit.
7. **Respect provider limits.** Route only among credentials the host offers. Never disguise which account is used, or add retries around a usage limit.
8. **No timeouts on model traffic** once an upstream connection is established. `docs/upstream-code.md` lists the exceptions.
9. **Keep upstream merges cheap.** New code goes in `internal/tpr/**`. Upstream files get only small hooks marked `// TPR:`, each listed in `docs/upstream-sync.md`. Do not rename, move or reformat upstream code, or change the module path. Before editing an upstream file, read `docs/upstream-code.md`.
10. **One static binary** that also works on Windows: no cgo, no runtime panel downloads, no feature that needs a dynamic plugin.

## Commands

```bash
export GOTOOLCHAIN=go1.26.10
make panel && make build                 # the panel is embedded, so build it first
make check                               # gofmt, vet, tests, panel types and tests
go test -race ./internal/tpr/<pkg>       # one package
go test -race ./internal/tpr/e2e/        # a real server against a mock upstream
GOOS=windows go vet ./internal/tpr/<pkg> # check Windows code from Linux
```

Test the packages you changed. Leave `go test ./...` to CI: it is slow and mostly tests upstream code. On small machines set `GOFLAGS=-p=2`.

## Features

- Register routes under `/v8/management/tpr` with `tpr.AddRoutes` from `init()`, and answer 503 until the feature has started. Upstream retired the built-in `/v0/management` routes in v8.2.0; only plugin routes remain there.
- Keep state in the store or `home.DataDir()`, not `config.yaml`, and add it to backups with `tpr.AddSnapshot`.
- Add a fixture in `panel/dev/`, and check the page against a real test server too.
- Do not use wall-clock `time.Sleep` in expiry or ordering tests. It is flaky on Windows and in CI.

## Releasing

Update `CHANGELOG.md` and push a `vX.Y.Z` tag; `release.yml` tests, builds and publishes it. A hub gets it with `tpr update`, which restarts the service, so run that only when the user asks to deploy or update the hub.
