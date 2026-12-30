# Panel

React 19, TypeScript and Vite. It is a `git subtree` of upstream's panel that TPR changes freely, and its backend is the Go server in this repository. The hard rules in the root `AGENTS.md` apply here too.

```bash
bun install --frozen-lockfile   # bun.lock only; no other lockfile
bun run dev                     # http://localhost:5173 with a mock API and fixtures from dev/
bun test tests/<name>.test.ts   # one file
bun run verify                  # tests, lint, build
```

Use the pinned `bun@1.4.3`. A test checks that this file, the READMEs and CI match `package.json`.

With `bun run dev`, `GET /__mock/scenario/<full|empty|firstrun>` switches the data set. Run `verify` before handoff and look at changed pages in a browser: the tests render static markup and do not check interaction. The `*.browser.test.ts` files are skipped unless you set their environment variables.

## Constraints

- The build is one `dist/index.html` with everything inlined, embedded in the binary by `make panel`. Keep hash routing, and add nothing that needs a separate file at runtime.
- Use only `/v8/management`, with no v0 fallbacks or legacy config adapters. The one exception is `legacyBackendProbe.ts`, which detects an outdated server to show a clearer error and must never supply data or act as a login fallback. Plugin resources keep the paths their backend declares.
- Check request and response shapes against the server code and `docs/DESIGN.md`; do not guess.
- Send requests through `apiClient` and the modules in `src/services/api/`, and convert backend field names there, not in components.
- When the user switches connection or logs out, late responses must not overwrite the new session's state. Keep the stale-request guards and cache cleanup.
- Text goes in i18n. TPR's strings go under `tpr` in `en.json` only; every other key must be in all seven locale files, which a test checks.
- Reuse `src/components/ui/`, the theme tokens, and the motion helpers in `src/hooks/motion.ts`. Keep keyboard use, focus, accessible names and reduced motion working.
- `secureStorage.ts` only obfuscates. Do not treat it as encryption.
- Do not weaken sign-in, plugin trust checks or session isolation.
- Format only the files you changed. `bun run format` rewrites all of `src/`, which makes upstream merges harder.
