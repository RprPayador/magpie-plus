# Magpie Plus

Magpie Plus is maintained at [`RprPayador/magpie-plus`](https://github.com/RprPayador/magpie-plus). It is based on [`yetone/magpie`](https://github.com/yetone/magpie), with shared history beginning at Plus's original base commit `d47046bc`.

`magpie-plus` adds enhanced model grouping, composable routing rule stacks, unified credit and allowance analytics, multi-machine synchronization, desktop and WSL workflow upgrades, and family usage reporting.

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

### 3. Composable Routing Rule Stacks & Anti-Waste Safeguards
- Composable multi-tier routing rule stacks (`internal/routes/stack.go`) combining upstream atomic strategies with per-tier tie tolerance and terminal `rotate` validation.
- Strict separation between truly zero-cost models (`ModelFree`) and credit-backed free/trial plans (`FreePlan`).
- Durable-only 12h cooldown on persistent `402`/`403` exhaustion with check-in balance auto-lift, WorkBuddy active-credit gating, and uniform `>=2` multi-account folding.

### 4. Multi-Machine Local ↔ Remote Magpie Sync
- Per-device `X-Magpie-Computer` WebDAV usage shards scoped to the writing gateway.
- Remote `/v1/magpie/usage` aggregation with `StateLocal` recursion guard, timezone parity, and upstream `CreditSuppliers` merge.
- Held-key vs owner-key quota/check-in/exchange boundaries, remote CLIProxyAPI Antigravity proxy toggle, and 2-minute encrypted `.magpie-routing` WebDAV sync.

### 5. Overview Allowance Cards, Stacked Decay Curves & Check-ins
- Top toolbar `Credits | Tokens | USD` unit switcher synced across all cards and the normalized comparison table.
- One compact total bar per provider card:
  - Credit wallets: 6-tier expiry-colored segmented bar (`24h` / `7d` / `30d` / `1y` / `Permanent` / `Expiry unknown`), exact stepped expiry decay curve with a dashed line for unknown-expiry balances.
  - Subscriptions: proportional `5h` + `7d` color-matched bar with binding-window spendable valuation (`$0` when 5h is exhausted).
- Expanding account details switches the expiry curve into **multi-account stacked area curves** (color-matched to each account dot) and shows one expiry-segmented bar per account.
- Multi-account check-in progress counts (`done/total`, remaining count on button), per-account check-in actions, and collapsible check-in diagnostics.

### 6. Antigravity 2.x, Local Context & WSL Sessions
- Antigravity 2.x live OS keyring sign-in tracking.
- Local non-gateway & Antigravity prompt context reconstruction wired into cross-machine routing sync.
- Source-qualified Windows vs WSL session grouping, multi-origin disclosure, preferred workspaces setting, CLI `queued` provider test status, and `cmd/direct-install`.

### 7. Family Usage

- Administrators manage families, customer orders, usage and member plugin updates from Magpie Plus. Members can use the [Magpie plugin](community-plugins/family-usage/INSTALL.md) or the [Antigravity plugin](community-plugins/agy-usage/INSTALL.md) with the same family service. See the [reporting and authorization guide](docs/subsystems/family-usage.md).
- Plus builds default to their own distribution channel. They can be updated with a separately built Plus binary.

## Syncing with Upstream

```bash
git fetch upstream
```

Use the `upstream` remote to review and integrate changes from the original Magpie source.

## Local Workspace & Archives

- Main checkout: `D:\magpie-plus`
- Windows/Linux build and deployment: `D:\magpie-plus\scripts\deploy-magpie.ps1`
- Community plugins: `D:\magpie-plus\plugins-local`
- Build products: `D:\magpie-plus\release` (not committed)
- The former linked worktrees are retained as `archive/sessionfix-v2`,
  `archive/agy-domestic-models`, and `archive/magpie-model-groups`.
- Their uncommitted working trees were archived separately in the matching
  `archive/*-worktree` branches. These branches are historical snapshots,
  not current development branches.

All original design, core gateway, UI, and license belong to [`yetone/magpie`](https://github.com/yetone/magpie).
