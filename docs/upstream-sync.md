# Upstream sync

Token Proxy Router keeps upstream merges cheap by touching upstream files only with small hooks. This file lists each one, so a merge conflict is easy to recognise and resolve.

## How to merge

`UPSTREAM.md` records the versions in use. The `upstream-sync.yml` workflow runs weekly. It merges the latest upstream server and panel releases into a branch and runs the tests. A clean merge opens a pull request, failing tests open a draft pull request, and conflicts open an issue listing the files.

To do the same locally:

```sh
scripts/sync-upstream.sh --dry-run   # what would change
scripts/sync-upstream.sh             # merge into upstream-sync/server-<tag>-panel-<tag>
scripts/sync-upstream.sh --server v8.1.0 --panel v1.28.0   # exact versions
```

It needs a clean working tree. It exits 0 when merged, 2 on conflicts (the merge is aborted, so nothing is half done), and 3 when the merge is clean but tests fail. To resolve conflicts, run the merge it was attempting and fix the files by hand:

```sh
git fetch --no-tags https://github.com/router-for-me/CLIProxyAPI.git refs/tags/<tag>:refs/tags/upstream-<tag>
git merge upstream-<tag>
```

### Conflicts in `panel/`

`panel/` is a `git subtree` of the upstream panel, squashed, and we change it freely. Upstream's panel changes arrive with `git subtree merge --prefix=panel --squash panel-upstream-<tag>`.

Resolve in favour of what TPR does, then take what upstream added around it:

- Keep TPR's login page, theme, "Claude and Codex first" provider order, and the wizard, router, quota and connect pages.
- Leave out sponsor and promotional providers. TPR removed them, so a new one shows up as conflicts in `panel/src/features/providers/` and the locale files: keep ours, and delete its new files and strings.
- Take upstream's fixes to the shared API client and to pages TPR has not changed.
- When upstream reworks a page TPR changed heavily, keep TPR's version and port the fix by hand.

Then run `bun run type-check && bun run test` in `panel/`.

### Conflicts in Go code

Each hook below is one to a few lines marked `// TPR:`. Take upstream's version of the file, then put the hook back. If upstream moved the code a hook attaches to, attach it at the same point in the new code. Do not reformat or rename upstream code. Keep the Go module path.

To list everything that differs from upstream:

```sh
git diff --stat upstream-<tag> HEAD -- . ':!internal/tpr' ':!panel'
```

After a merge, run `make check`, and add any new upstream file you touched to the tables here.

## Setup, panel, update and tailnet

| Upstream file | Change |
| --- | --- |
| `cmd/server/main.go` | One import. At the top of `main`, `tprcli.Dispatch` runs `tpr` subcommands and `DefaultConfigPath` moves the default config to the data folder. `tprcli.BeforeConfigLoad` handles first run and a staged restore, in the local-config branch only, so the Postgres, Git, object store and Home modes are untouched. Since v8.0.76, `main` only runs these hooks and then `os.Exit(run())`. Three version lines say "Token Proxy Router". |
| `cmd/server/main_exit_test.go` | `TestMissingConfigExitsWithFailure` is skipped: a missing config starts first-run setup in TPR. `newServerExitCommand` points `TPR_HOME` at the test's folder, because TPR reads its default config there. |
| `internal/managementasset/updater.go` | The `tprPanelEmbedded` constant. `StartAutoUpdater` returns early, and `EnsureLatestManagementHTML` only reports whether an override file exists, so there is no runtime download and no hosted fallback. Upstream's code stays below these checks, so merges stay clean. |
| `internal/api/server_management.go` | One import. `serveManagementControlPanel` calls `webui.Serve` first. `MANAGEMENT_STATIC_PATH` still selects a local file, which never gets overwritten. |
| `internal/api/server_routes.go` | `GET /` redirects to the panel instead of answering JSON (`tpr doctor` recognises an old CLIProxyAPI by upstream's JSON, so keep the two different), and `HEAD /api/hello` answers 200 for Claude Code's connectivity probe. |
| `internal/api/tpr_hello_probe_test.go` | New file. Checks `HEAD /api/hello`. |
| `internal/api/server_management_v8.go` | Two imports. `tpr.Mount` attaches feature routes, and `GET /v8/management/tpr-public/session` is unauthenticated by design. |
| `internal/api/handlers/management/handler.go` | In `Middleware`, `h.tprIdentityAllowed` skips the key check only when every identity check passes. |
| `internal/api/handlers/management/tpr_identity.go` | New file with that one method. |
| `internal/api/handlers/management/config_basic.go` | `latest-version` looks at this repository's releases. |
| `internal/api/response_compression.go` | In `decide`, `text/event-stream` responses go out uncompressed while `tprCompressEventStreams` is false. Other responses are still compressed, and `responseCompressionMiddleware` sets `tpr_response_compression` on the Gin context so cached handlers can serve pre-compressed bytes directly. |
| `internal/api/tpr_stream_compression.go`, `tpr_stream_compression_test.go` | New files. The switch, with the reason, and a `TestMain` that turns it on so upstream's compression tests keep covering compressed streams. If upstream adds its own `TestMain` to `internal/api`, the build fails: move the one line into theirs. |
| `internal/tui/i18n.go` | The TUI status bar says "Token Proxy Router". |
| `go.mod` | `github.com/pelletier/go-toml/v2` is now a direct dependency, for merging Codex's config. |

Not hooks, but replaced outright, so take ours in a conflict: `Dockerfile`, `docker-compose.yml`, `docker-compose.cluster.yml`, and `.github/workflows/`. `.github/scripts/refresh-model-catalogs.sh` stays upstream's, and the release workflow runs it. Model catalogs still come from upstream's sources.

After a merge, check that these still hold:

- `GET /healthz` still answers 200 with no key. The supervisor's health check and rollback depend on it.
- `-config` still parses as a flag, and upstream has no flag or subcommand named like a `tpr` command. `cmd/server` passes unknown arguments through, and `internal/tpr/cli` checks its list first.
- `config.SaveConfigPreserveCommentsUpdateNestedScalar` and `config.PrepareConfigFileForUpload` still exist. Migrate and restore use them.
- The v8 config layout still has `server.host`, `server.port`, `server.server-id`, `access.api-keys`, `management.secret-key`, `oauth.auth-dir` and `observability.usage.usage-statistics-enabled`. `setup.RenderConfig` writes those, and its test loads the result through upstream's loader and checks that the load leaves the file unchanged.
- `Tailscale-User-Login` is still only trusted in `internal/tpr/tailscale`.

## Models ahead of upstream

`internal/tpr/catalog` adds models that upstream's catalogs do not list yet, such as a model
OpenAI released today. Its `additions/` files use upstream's catalog format. Every catalog the
registry loads, embedded or refreshed, passes through it, and it adds only what the catalog
lacks. Once upstream lists a model, upstream's entry wins, and the addition can be deleted.

| Upstream file | Change |
| --- | --- |
| `internal/registry/catalog_sources.go` | One import. `publishCatalogBytes` passes each catalog through `tprcatalog.WithModels`. Since v8.1.28 it also loads the embedded catalog at startup, so `model_updater.go` needs no hook. |
| `internal/registry/codex_client_models.go` | One import. `loadCodexClientModelsFromBytes` passes every Codex client catalog through `tprcatalog.WithCodexClientModels`. |
| `sdk/api/handlers/openai/codex_client_models.go` | One import. `codexClientModelsResponse` passes the models through `tprcatalog.CodexPickerModels`, which leaves out models only Claude accounts serve while `tprcatalog.HideClaudeFromCodex` is on. It is off by default, so upstream's tests that expect Claude in Codex's catalog still pass; `internal/tpr/cli` turns it on in the `tpr` binary. |
| `sdk/api/handlers/openai/openai_handlers.go` | Three lines in `OpenAIModels` call `h.writeCachedCodexClientModels` for `?client_version=` requests before falling back to upstream's uncached path. |
| `sdk/api/handlers/openai/tpr_codex_cache.go` | New file. Serves cached compact and pre-compressed Codex catalogs from `internal/tpr/catalog`. Plugin interceptors, model-detail lookups and Pi's live Decisions capability listing use the upstream path. |
| `sdk/api/handlers/openai/tpr_codex_picker_test.go` | Checks the filter with the switch on and Pi's live Decisions capability listing. |

After a merge, check that `publishCatalogBytes` and `loadCodexClientModelsFromBytes` are still
the only places that store a catalog. `TestRefreshedUpstreamCatalogKeepsBundledModels` fails if the refresh path stops
calling the hook.

## Speed

These hooks make requests cheaper without changing what is sent or returned. After a merge that
touches one of these files, check that with `TestWireDump` (`internal/tpr/e2e/wire_test.go` says how)
and compare `go test ./internal/tpr/e2e/ -run '^$' -bench Proxy` before and after.

If a conflict here is hard to resolve, drop the hook: upstream's code works without it. For the
stream hooks, drop the one in the executor (`NewReader` and `Start`) and the rest does nothing.

| Upstream file | Change |
| --- | --- |
| `sdk/cliproxy/executor/types.go` | `StreamChunk.Mark` numbers a chunk for `internal/tpr/stream`. |
| `internal/runtime/executor/codex_executor_stream.go` | One import. Request: `ExecuteStream` calls `tprDetachInput` before the compaction step, `attach` before the encrypted reasoning check, `relevant` before the request is built, and `logBody` for the request log. Reply: it reads through `tprstream.NewReader`, starts it before the stream loop when events pass through untranslated (`modelOnly`), and marks the chunks it sends. |
| `internal/runtime/executor/claude_executor_stream.go`, `claude_executor_execute.go` | Request: `reqbody.Track` after `ojson.NewDoc`; `TPRTranslateRequestPair` and `tprSignAnthropicMessagesBody` replace upstream's calls; `headerBody` from `reqbody.ForHeaders` replaces `bodyForUpstream` where settings are read (five places), never where the body is sent; `TPRShared` on the request log. Reply, only in `claude_executor_stream.go`: the same as for Codex, in the branch that forwards Claude's events to a Claude client. It does not start the reader when something there reads every delta: the thinking replay, a model normalizer, or since v8.2.0 `lineageObserver`, which hashes replies to clients without a session ID. |
| `internal/runtime/executor/claude_executor_tokens.go` | One import. `reqbody.Track` twice, `headerBody` in two places, `TPRShared`. |
| `internal/runtime/executor/claude_executor.go` | One import. `tprSignaturesSettled` guards the commentary and signature steps, `tprMessagesCheckingDuplicate` avoids a copy, `reqbody.EmptyTextMessages` replaces a `Get`. |
| `internal/runtime/executor/claude_executor_cloaking.go` | One import. `reqbody.EachCacheControl` answers `forEachClaudeCacheControlPathDoc`, `reqbody.SystemMessages` in the title helper check, `reqbody.Distinct` and an early `confirmedClaudeCode` in the cache mode checks. |
| `internal/runtime/executor/claude_executor_request.go`, `helps/claude_advisor_state.go`, `helps/claude_tool_property_names.go`, `helps/claude_web_search_results.go`, `helps/tool_call_ids.go` | One import and one line each: a `reqbody` function replaces `doc.Get("messages")` and returns nothing when no block concerns the step. |
| `internal/runtime/executor/claude_signing.go` | One import. `parseString` finds the closing quote with `reqbody.StringEnd`. |
| `internal/runtime/executor/helps/claude_credential_identity.go` | One import. `validateClaudeDocMetadataRoot` returns early when `reqbody.Sound`. |
| `internal/runtime/executor/tpr_claude_request.go`, `helps/tpr_translate.go`, `internal/logging/tpr_shared_capture.go`, `internal/thinking/tpr_summary.go` and their tests, `internal/runtime/executor/tpr_claude_lane_test.go`, `sdk/api/handlers/tpr_settings_test.go` | New files. |
| `internal/util/tpr_nocopy_reviewed_test.go` | New file. Records the in-place byte writes in `tpr_ojson_body.go` and `tpr_claude_request.go` for upstream's `TestInPlaceByteWritesAreReviewed`. Update its counts when those writes change. |
| `internal/thinking/summary.go` | `tprHasSummaryConfig` before the body is validated. |
| `sdk/cliproxy/auth/conductor_stream.go` | One import. `wrapStreamResultWithCancelAndAuthResolver` turns direct delivery off when it rewrites model names. |
| `sdk/api/handlers/handlers_execution.go`, `handlers_stream.go` | One import. The effort, tier and generate setters read `reqbody.Settings(rawJSON)`. In `handlers_stream.go`, `executeStreamWithAuthManagerFormats` also starts a lane, turns it off for stream interceptors, and tells it when a chunk is passed on and done with. |
| `sdk/api/handlers/stream_forwarder.go` | A `WriteDeltas` option. `ForwardStream` attaches the lane, holds it while it writes and releases it while it waits. |
| `sdk/api/handlers/tpr_stream_lane.go` | New file. Connects the two above to `internal/tpr/stream`. |
| `sdk/api/handlers/claude/code_handlers.go` | One `WriteDeltas` line. |
| `sdk/api/handlers/openai/openai_responses_handlers.go` | One import and one `WriteDeltas` line. `prepareCodexRequestPayload` calls `codexinput.Keep`, and `handleStreamingResponse` calls `codexinput.Drop`. |
| `sdk/api/handlers/claude/tpr_deltas.go`, `sdk/api/handlers/openai/tpr_deltas.go`, and their tests | New files. Write plain deltas without parsing them again. Once the Responses framer has dropped a numbered event, deltas take upstream's path, which renumbers them. |
| `internal/api/middleware/response_writer.go` | `captureCurrentHeaders` returns early when nothing changed since the last capture. |
| `internal/api/middleware/request_logging.go` | One line in `deferredRequestBodyCapture.Read` sizes the buffer for the request body once. |
| `internal/api/middleware/tpr_headers.go`, `tpr_headers_test.go` | New files for both. |
| `internal/runtime/executor/codex_websockets_stream.go` | `prepareCodexWebsocketStream` calls `tprDetachInput`, `attach` and `relevant` too. `baseModel` moves up one statement. |
| `internal/runtime/executor/tpr_codex_input.go`, `tpr_codex_input_test.go` | New files. Codex's request steps run without the plain items of the input. |
| `sdk/translator/tpr_hooks.go` | New file. Reports whether a plugin sees request bodies. |
| `internal/runtime/executor/helps/ojson_body.go`, `tpr_ojson_body.go`, `tpr_ojson_body_test.go` | `NewOJSONDocBody` returns TPR's reader, which needs no second goroutine. The other two files are new. |
| `internal/runtime/executor/helps/logging_helpers.go`, `tpr_request_log.go`, `tpr_request_log_test.go`, `internal/logging/tpr_request_capture.go` | `deferAPIRequestToCapture` tries `tprCaptureRequest` first, which keeps no copy of a Codex input. The `TPRShared` field, and one branch that keeps such a body without a copy. The other files are new. |
| `internal/signature/gpt_validation.go`, `tpr_gpt.go`, `tpr_gpt_test.go` | One check in `InspectGPTReasoningSignature`. The other two files are new. |

After a merge, check that these still hold:

- Every stage between the executor and `ForwardStream` still only passes on
  `content_block_delta` and the `response.*.delta` events listed in `internal/tpr/stream/frame.go`.
  A new stage that reads or changes them must call `tprstream.FromContext(ctx).Off()`.
- Nothing new in the executor's own stream loop reads every delta, or the condition before
  `direct.Start` covers it. `TestTPRClaudeLaneKeepsContinuity` checks this for `lineageObserver`.
- `TestTPRDetachedInputMatchesUpstream` passes. If a merge adds a request step that reads or
  changes Codex's `input`, add its item types to `tprItems` in that test first.
- `TestTPRClaudeRequestIsUnchanged` passes. Claude's header code reads a stand-in without the text
  of ordinary messages (`reqbody.ForHeaders`), so if upstream derives something new from the
  messages, add a case that uses it to that test first.
- `StreamChunk` values still travel from the executor to the handler as they are, so `Mark` survives.

## Router, store, quota, alerts, health, key usage

Every hook is marked `// TPR:`, and `internal/tpr/router/README.md` explains how it attaches.

| Upstream file | Change |
| --- | --- |
| `internal/cmd/run.go` | Starts the native router and its features once a service is built: one import and one `defer` in each of `StartServiceWithPluginHost` and `StartServiceBackgroundWithPluginHost`. |
| `sdk/cliproxy/tpr_hooks.go` | New file. `Service.TPRAttachment` hands that hook the auth manager and a config reader. |
| `sdk/cliproxy/auth/tpr_hooks.go`, `tpr_hooks_test.go` | New files. `Manager.SetSchedulerFront` keeps the router in front of the plugin scheduler. |
| `sdk/cliproxy/auth/conductor.go` | One `schedulerFront` field on `Manager`. |
| `sdk/cliproxy/auth/conductor_selection.go` | One line in `SetPluginScheduler` chains through the front. `pickNextLegacy` and `pickNextMixedLegacy` each call `tprPick` right after the check for no candidates, and then set `schedulerPlan.scheduler` to the scheduler it returns. The rest of the plan stays, because the router's priority scope still applies. |
| `sdk/cliproxy/auth/tpr_selection.go`, `tpr_selection_test.go` | New files. `tprPick` lets the native router decide without copying every account. |
| `internal/logging/requestmeta.go` | Stores attempt `(provider, authID)` on `responseHeadersHolder` and notifies TPR's early response-header observer in `SetResponseHeaders` and `MergeResponseHeaders`. |
| `internal/logging/tpr_header_observer.go`, `tpr_header_observer_test.go` | New files. Early quota header observer callback for TTFT routing updates. |
| `internal/runtime/executor/helps/usage_helpers.go` | One call in `NewUsageReporter` tags the attempt context with `(provider, auth.ID)` via `internallogging.SetResponseHeadersAuth`. |
| `AGENTS.md` | Rewritten for TPR. Upstream's coding conventions and the allowed timeouts, including TPR's own, are in `docs/upstream-code.md`. |
| `go.mod`, `go.sum` | `go.etcd.io/bbolt` is a direct dependency. Upstream lists it as indirect since v8.0.61, for its key-value store, so a merge can conflict on that line: keep it direct, at the newer version. |

After a merge, check that these still hold:

- `SetPluginScheduler` is still the only place that writes `Manager.pluginScheduler` outside
  `tpr_hooks.go`. A new write would bypass the front.
- The scheduler `tprPick` returns is the one asked next. Since v8.1.41 that is
  `schedulerPlan.scheduler`. `TestBorrowedPickMatchesCopies` fails if the router is asked twice.
- `tprPick` still handles availability, rejections and the selection ID like
  `availableAuthsForSelector` and `pickViaPluginScheduler`.
- `pickViaPluginScheduler` still passes the session metadata that `session.Enrich` computes,
  `canonical_session_id` and `parent_session_id`. Claude's `metadata.user_id` reaches the router
  that way, because the scheduler never sees the request body.
- `usage.Record` still carries `ResponseHeaders` and `Fail`. The router and the quota history read
  rate limits from them.
- The Codex and Claude usage endpoints in `internal/tpr/router/host.go` still match the panel's,
  in `panel/src/utils/quota/constants.ts`.
- Upstream's key-value store still lives in the auth folder as a `.db` file, or the backup rule in
  `internal/tpr/backup` that leaves open databases out of a live backup needs to follow it.
- Upstream's `session-affinity-rebind-on: never` keeps a session on an unavailable account only
  when no plugin scheduler is installed. The router always is one, so that part never applies.
  Pins on the Routing page do that job in TPR.
