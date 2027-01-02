# Changelog

## Unreleased

### Changed

- Synced upstream server v8.2.0. Upstream's changes include:
  - Upstream retired its built-in `/v0/management` endpoints, which now answer 404. Only
    plugin routes remain there. TPR's panel and commands already use `/v8/management`.
  - Claude conversations link each turn to the right previous one when replies repeat or a
    request is refused.
  - Codex and Gemini check a compaction summary before counting its usage.
  - Codex requests identify as Codex 0.180.0.
  - Antigravity retries brief 404s with a growing delay.

  The panel is unchanged.

## v1.0.20

### Changed

- Synced upstream server v8.1.41. Upstream's changes include:
  - Token refreshes back off when an early refresh cannot extend a login, and the time of the
    last refresh survives a restart.
  - When every account is cooling down, the reported reset time is the earliest one.
  - Codex requests stop trying other accounts after a failed compaction summary.
  - Replies that leave out private events number the remaining events without gaps.
  - Requests that TPR prepares for Claude match Claude Code 2.1.354 more closely.
  - Gemini and Antigravity get tool call and signature fixes.

  The panel is unchanged.

## v1.0.19

### Added

- **Reports → Account usage** shows how long you can keep working. For each model and
  reasoning level it predicts how long your 5-hour window or week lasts at your pace, next
  to the next reset, from how much quota your own work used before. Switch to see the same
  in money, at API prices, or in tokens. It also shows both limits of every account and your
  usage over time, back to when tracking began. Tracking begins after the update.

### Changed

- Requests need far less of the machine. In benchmarks of whole requests, Codex turns take less
  than a fifth of the CPU time they took and Claude Code turns about a quarter, with half the
  memory allocated. The first byte of a long turn arrives four times sooner, and five to six times
  sooner on an overloaded machine. While a reply trickles in token by token the saving is smaller,
  about 40%. What is sent to the providers and returned to clients is unchanged.
- Choosing an account takes a fifth of the time it took.
- Streamed text reaches the client in one step instead of passing through four stages, which
  matters most when the machine is busy.
- The Linux service has a CPU weight of 1000, ten times that of other user services, so requests
  stay fast while builds or agents use every CPU. The server applies it at the next start after an
  update, unless you set a weight yourself. On Windows the server runs at above-normal priority.
- Saving the routing state takes half as long and no longer holds up requests.
- Synced upstream server v8.1.38. Upstream's changes include an adjustable minimum version for
  native Claude clients, refusal details that stay in streamed replies, quota readings that
  survive turning an account off and on, and translator fixes. The panel is unchanged.

## v1.0.18

### Changed

- Synced upstream panel v1.29.9. Its only change updates a sponsor provider that TPR does not
  ship, so the panel is unchanged.

## v1.0.17

### Added

- Claude Opus 5.6 and Sonnet 5.6, including native web search. Both use adaptive thinking only,
  so requests that ask for a thinking budget are converted.

### Changed

- Synced upstream server v8.1.36 and panel v1.29.8. Upstream's changes include Persistent mode
  for Codex requests, lower memory use on large Codex requests, optional `account-id` for
  configured API keys, and a read-only `-check-config` command.
- GPT-6.3 Astra now comes from upstream's model catalogs instead of TPR's bundled entry.

## v1.0.16

### Changed

- Quota history and usage per client key are no longer deleted. Quota readings keep full
  detail for 30 days, then one reading per hour indefinitely (previously dropped after 180 days).
  Alert events still expire after 180 days.
- Redesigned dashboard: weekly and 5-hour balances, pace forecasts, the account each pool routes
  to and why, and aligned quota windows, with a Change route control on each pool.
- Routing keeps account roles, usage limits, scheduling, sessions and history behind menus.
- The sidebar has eight destinations. Reports groups quota history, client usage and recent
  traffic. Quick Start moved under Connect, and System under Settings. Old links still work.

## v1.0.15

### Added

- Per-account usage limits. Under Routing → More → Usage limits, set a minimum remaining
  percentage for the 5-hour window, the weekly window or both. The router moves off an account
  once either balance reaches its minimum and returns when quota recovers. Pin and Unpin moved
  into the same More menu.

### Changed

- Synced upstream server v8.1.27 and panel v1.29.7.

## v1.0.14

### Added

- GPT-6.3 Astra for Codex Plus, Pro and Business accounts, from OpenAI's Codex model catalog
  (openai/codex#67276). It comes first in Codex's model picker. Codex needs version 0.177.0 or
  later to list it, and an open Codex session must restart to reload its picker. Upstream's
  catalogs do not list it yet; TPR's copy steps aside once they do.
- Codex's new persistent mode is not offered through the hub yet. The hub's catalog passes only
  the reasoning levels upstream supports, as it does for every model.

## v1.0.13

### Added

- Alerts report expired OAuth sign-ins so you can reconnect an account before requests fail.

### Changed

- Cached Codex model catalogs, pre-compressed panel responses, and less repeated work in
  Tailscale status checks and quota history reads speed up the panel and model picker.
- The quota router reads live rate limits as upstream headers arrive. Automatic switch-back
  based on 5-hour reset time requires at least 10 minutes left in the target window.
- Based on CLIProxyAPI v8.1.15 (was v8.1.11).

### Fixed

- Claude Code's connectivity probe succeeds without flooding the logs with 404 warnings.

## v1.0.12

### Fixed

- **Codex no longer lists Claude models.** Since `tpr connect` pointed Codex's picker at the
  hub, the hub sent it every model it serves, Claude's included. The catalog Codex loads now
  leaves out models that only Claude accounts serve.

## v1.0.11

### Added

- **Expiring banked resets are used automatically.** A Claude reset grant or Codex manual
  reset credit that is about to expire unused is spent 30 minutes before it expires, then the
  account's cooldown is cleared, as the Quota page's reset button does. Each spend shows in
  the pool's routing history. It is on by default; turn it off, or change the lead time, under
  *Expiring banked resets* on the Routing page (`auto_use_expiring_resets`,
  `expiring_reset_lead_minutes`). Claude grants that need the account to be at its limit are
  only spent if it is. See `docs/routing.md`.

### Changed

- Based on CLIProxyAPI v8.1.8 (was v8.1.0). Upstream's changes include atomic auth file
  writes, steadier config reloads after an editor replaces `config.yaml`, waiting for token
  refreshes to save before shutdown, and fixes for Codex, Gemini and Antigravity requests.

## v1.0.10

### Fixed

- A Codex or Claude account that hit its usage limit stays out of use until the reset time in the
  provider's rejection, which can be days away for a weekly limit, even after the provider resets
  it early. When a quota poll shows the account has quota again, the router now clears the
  server's usage-limit cooldown so requests can use the account.

## v1.0.9

### Changed

- Based on CLIProxyAPI v8.1.0 (was v8.0.76) and Management Center v1.28.3 (was v1.28.1).
  Upstream's changes include a persistent server ID in `config.yaml`, a GitHub Copilot
  provider, many Antigravity fixes, steadier stream failover and cancellation in the auth
  manager, and payload replace rules for more fields in the panel.
- New installs write a `server.server-id` on first run. Existing installs get one from
  upstream on their next start.
- GPT-6.2 Sol and Astra now come from upstream's model catalogs, so TPR no longer adds them.

## v1.0.8

### Fixed

- Codex's model picker lists the hub's models, including ones newer than the Codex release, such
  as GPT-6.2 Sol and Astra. `tpr connect` now sets `model_catalog_url`, so Codex loads its picker
  from the hub instead of the list built into Codex. Run `tpr connect` again to pick this up.

## v1.0.7

### Added

- GPT-6.2 Sol and GPT-6.2 Astra for Codex Plus, Pro and Business accounts, from OpenAI's
  Codex model catalog. Codex clients need version 0.166.0 or later to list them.
- TPR can now list a model before upstream's model catalogs do. The hub keeps adding it to
  every catalog it loads or refreshes until upstream lists the model itself.

### Changed

- Based on CLIProxyAPI v8.0.76 (was v8.0.61) and Management Center v1.28.1 (was v1.27.3).
  Upstream's changes include payload rules applied as the last step before every request,
  user text replacement rules, Retry-After headers kept on Codex overload errors, Claude
  expired refresh tokens treated as final, more reliable Codex websocket failover, Gemini 4
  models, and a login proxy for OAuth sign-ins.
- The panel takes upstream's plugin page, quota card layouts, Codex credit overage controls
  and model catalog refresh on the accounts page. The plugin store, the dashboard page and
  sponsor providers stay out.

## v1.0.6

### Changed

- Based on CLIProxyAPI v8.0.61 (was v8.0.52) and Management Center v1.27.3 (was v1.27.2).
  Upstream's changes include more robust Codex token refresh, a fix for disabled credentials
  that kept trying to refresh, prompt-cache fixes for Claude and Codex, and Claude errors that
  show when a cooldown ends.
- Includes upstream's fix for a Claude stream that could hang after a few idle minutes, a
  regression in v8.0.60 that v8.0.61 still has.
- The panel's quota pages name limits the same way for every provider, and plugins can offer
  more than one sign-in. Upstream's new AI Code Mirror sponsor provider is left out.

### Fixed

- Claude Fable 5.2 works from Claude Code clients that TPR does not recognize as the plain CLI,
  such as T3 Code. TPR sent those requests to Anthropic as Claude Code 2.1.280, and Anthropic
  refused Fable 5.2 from versions older than 2.1.290. TPR now presents Claude Code 2.1.321, with
  upstream's matching SDK version, Node version and beta flags.
- A backup taken while the hub runs no longer copies upstream's new key-value database,
  `auth/kv.db`, which is open at the time. A restore keeps this machine's copy.

## v1.0.5

### Added

- **Stagger** for auto-start (`stagger_windows`, off by default) spaces 5-hour window starts
  evenly across a pool's accounts: one every 5 hours divided by the number of accounts, so
  with 3 accounts a window starts every 100 minutes and one resets every 100 minutes. Turn it
  on next to *Auto-start* on the Routing page. `GET /router/state` reports it as
  `starter.stagger_accounts` and `starter.stagger_minutes`.

## v1.0.4

### Fixed

- Streamed responses (`text/event-stream`) are sent uncompressed, as the Anthropic and OpenAI
  APIs send them. Claude Code on Windows, connecting through Tailscale Serve, sometimes stopped
  partway through a reply that was writing a large tool call and waited until stopped, while the
  hub logged the request as complete. Other responses are still compressed.

## v1.0.3

### Added

- The Dashboard shows each pool's 5-hour quota next to its weekly quota, and a 5-hour and a
  weekly bar for every account.
- Quota Management shows the pool's 5-hour quota and a 5-hour bar on every account card.
- `GET /quota/pools` returns `five_hour_remaining_percent` and `five_hour_reset_at` for each
  account, and `five_hour_remaining_percent` and `five_hour_capacity_percent` for each pool,
  whichever `window` is asked for.

### Fixed

- The Routing page counted every conversation the router remembers, including ones idle for up to
  a day, so it showed more sessions than were running. It now shows conversations running now and
  idle ones with a warm cache, and counts older ones separately.

## v1.0.2

### Added

- The Routing page has a *Route all traffic through* picker: choose one account to send every
  request in the pool to, or *Automatic*. While an account is chosen, you can also choose whether
  requests route automatically or are rejected if it becomes unavailable.

### Changed

- The Routing page opens on the Codex pool instead of Claude.

## v1.0.1

### Changed

- Installs and updates download a compressed build, about a third of the size. The plain files are
  still published so that v1.0.0 can update.
- The install scripts show speed and time left, fail on a stalled connection, and no longer report
  Ctrl-C as a failed download.

### Fixed

- `tpr install` on Linux wrote a systemd unit that systemd refused to start, because
  `WorkingDirectory=` was quoted. The service never came up. Tests now check the unit with
  `systemd-analyze verify`.
- The switch-over commands in the docs and in `tpr migrate` stop at the first failure, so a failed
  step cannot stop the old server with nothing to replace it.
- `install.sh` no longer leaves its temp folder behind after a successful install.

## v1.0.0

First release of Token Proxy Router, based on CLIProxyAPI v8.0.52 and Management Center v1.27.2.

### Added

- New panel: a redesigned interface, a setup wizard, Quick Start, Connect, Usage, Alerts and System
  pages, and blurred emails by default.
- Built-in quota routing with separate Claude and Codex pools, ported from the custom-quota-router
  plugin. No plugin build or version matching is needed any more.
- Recorded quota history, burn rate and forecasts, stored in `data/tpr.db`.
- Quota alerts through ntfy, Discord, Slack and webhooks.
- Account health with one-click re-login, and usage per client key.
- `tpr` command: first-run setup, install, connect, expose, update, rollback, backup, restore,
  migrate and doctor.
- Self-update with checksum verification, a health check and automatic rollback.
- One-command client setup for Codex, Claude Code and T3 Code, with undo.
- Tailnet exposure, and optional sign-in with your tailnet identity.
- Encrypted backup and restore.
- Windows support for installation and autostart.
- Weekly automatic pull requests that merge upstream releases.

### Changed

- The panel is compiled into the binary, and upstream's runtime panel download is off.
- Everything lives in one data folder, `~/.token-proxy-router`.

### Removed

- Sponsor and promotional content.
