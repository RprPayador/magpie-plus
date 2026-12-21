# Magpie Plus

> Source baseline: [`yetone/magpie` v0.1.6651](https://github.com/yetone/magpie/tree/2cf5f35ef09add4d86eb5d5bdf613897b12688be). The original fork point was `d47046bc` (v0.1.5457).

[`RprPayador/magpie-plus`](https://github.com/RprPayador/magpie-plus) maintains model grouping, composable routing rules, credit and allowance analytics, multi-machine synchronization, family usage reporting and desktop/WSL workflows on top of Magpie.

## Key Enhancements

### 1. Unified Model Identity, Icons & Model Tree
- Canonical provider path parsing (`<provider>`, `auto:<provider>`, `<relay>:auto:<provider>`, `<relay>/<provider>`) shared across filtering, billing, exchange rates, and remote aggregation.
- Cross-provider model alias normalization (e.g., `deepseek-v4.1-flash`, `-1017` snapshots, `sn-*`, Qoder internal IDs, QwenWork aliases, and catalog-verified `-free` routes) with maker & route icons.
- Unified expandable model tree across Gateway, Gateway Keys, Agents, and Requests (including grouped "By Model" rankings, charts, and click-to-filter).

### 2. Unified Pricing, Credit Calibration & Forwarded Deduplication
- Persisted `CreditLimit` and batch snapshots in `quota-history.json` across restarts.
- Whole-prompt cache accounting invariant (`CacheWrite + CacheRead <= PromptTokens`) and unified pricing with smooth `CacheUnknown` estimation.
- Account-scoped `CreditExchange` calibration with receipt coverage & `SampledAt` freshness gating.
- Post-filter forwarded-row deduplication preserving full gateway metadata alongside upstream `shared_settle`.
- GPT overview bars use the sum of all accounts' full weekly capacities. Each account contributes at most its remaining weekly capacity to the five-hour segment. An unread reset does not supply a fresh balance.

### 3. Composable Routing Rule Stacks & Anti-Waste Safeguards
- Composable multi-tier routing rule stacks (`internal/routes/stack.go`) combining upstream atomic strategies with per-tier tie tolerance and terminal `rotate` validation.
- Strict separation between truly zero-cost models (`ModelFree`) and credit-backed free/trial plans (`FreePlan`).
- Durable-only 12h cooldown on persistent `402`/`403` exhaustion with check-in balance auto-lift, WorkBuddy active-credit gating, and multi-account folding from two accounts by default. The upstream fold threshold remains configurable.
- The upstream routing preview uses the same ordering rules as live requests, including Plus rule stacks, without consuming the next turn.

### 4. Multi-Machine Local ↔ Remote Magpie Sync
- Per-device `X-Magpie-Computer` WebDAV usage shards scoped to the writing gateway.
- The other-computers view uses stable device IDs when recorded, with the original gateway and address fallback for older calls. Orca calls with client evidence retain their underlying agent.
- Remote `/v1/magpie/usage` aggregation with `StateLocal` recursion guard, timezone parity, and upstream `CreditSuppliers` merge.
- Held-key vs owner-key quota/check-in/exchange boundaries, remote CLIProxyAPI Antigravity proxy toggle, and 2-minute encrypted `.magpie-routing` WebDAV sync.

### 5. Overview Allowance Cards, Stacked Decay Curves & Check-ins
- Top toolbar `Credits | Tokens | USD` unit switcher synced across all cards and the normalized comparison table.
- One compact total bar per provider card:
  - Credit wallets: 6-tier expiry-colored segmented bar (`24h` / `7d` / `30d` / `1y` / `Permanent` / `Expiry unknown`), exact stepped expiry decay curve with a dashed line for unknown-expiry balances.
  - Subscriptions: the five-hour and weekly segments share the full seven-day capacity across accounts as their denominator. Each account's five-hour contribution is capped by its remaining weekly balance.
- Expanding account details switches the expiry curve into **multi-account stacked area curves** (color-matched to each account dot) and shows one expiry-segmented bar per account.
- Multi-account check-in progress counts (`done/total`, remaining count on button), per-account check-in actions, and collapsible check-in diagnostics.

### 6. Antigravity 2.x, Local Context & WSL Sessions
- Antigravity 2.x live OS keyring sign-in tracking.
- Local non-gateway & Antigravity prompt context reconstruction wired into cross-machine routing sync.
- Source-qualified Windows vs WSL session grouping, multi-origin disclosure, preferred workspaces setting, CLI `queued` provider test status, and `cmd/direct-install`.

### 7. Family usage and build updates
- Members use the standalone [AGY plugin (`RprPayador/agy-family-usage`)](https://github.com/RprPayador/agy-family-usage) (see [community-plugins/agy-usage/README.md](community-plugins/agy-usage/README.md)) or the [original Magpie plugin](community-plugins/family-usage/INSTALL.md). Both share the signed updater protocol and send usage summaries to the [family service](cmd/family-usage/). See [permissions and reporting](docs/subsystems/family-usage.md).
- The Plus entry point defaults to `main.pinned=true`. A release-style version still supports process handover. The updater skips the upstream feed, staged installs and requests to update other computers. A Plus update requires a separately built Plus binary. This does not change binaries already installed.

Run these checks from the repository root on Windows. Each plugin has its own Go module.

```powershell
go test ./internal/family/...
go test ./internal/gui -run '^TestFamily'
go -C community-plugins/family-usage test ./...
go -C community-plugins/family-update test ./...
```

For browser coverage, set `MAGPIE_FAMILY_TEST_NODE` to the Node.js executable with Playwright available. Set `PLAYWRIGHT_BROWSERS_PATH` to the absolute path of the installed browser cache before running the GUI tests with `-count=1`, since Go tests use an isolated home directory. Run `node --test internal/gui/tests/usage-allowances.test.cjs` to check the allowance bars.

## Syncing with Upstream

Use `origin` for Magpie Plus and an optional `upstream` remote for reviewing changes from `yetone/magpie`. Fetch upstream with `git fetch --no-tags upstream` to keep release tags separate. Check the provider, request cache, routing, update and plugin contracts in an isolated copy before replacing any installed build.

The v0.1.6651 integration changes the packed request format to retain device identity, forwarding IDs and credit details. On first use after the upgrade, Magpie rereads the call shards and rebuilds its request cache. The original usage logs remain intact.

## Local Workspace & Archives

- The Go entry point and `go.mod` are at the repository root.
- Tracked plugins live under `community-plugins/`. Local plugins, deployment scripts and build outputs stay in the ignored `plugins-local/`, `scripts/` and `release/` directories.
- The former linked worktrees are retained as `archive/sessionfix-v2`,
  `archive/agy-domestic-models`, and `archive/magpie-model-groups`.
- Their uncommitted working trees were archived separately in the matching
  `archive/*-worktree` branches. These branches are historical snapshots,
  not current development branches.

All original design, core gateway, UI, and license belong to [`yetone/magpie`](https://github.com/yetone/magpie).
