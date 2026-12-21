// Regression test: remote-magpie providers stay independent top-level allowance
// cards (matching the remote web UI) rather than collapsing into a legacy
// Remote magpie bound wrapper, while hiding stale remote sub-provider spend
// cards and unlimited ~keys clutter.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const H = 3600e3;
const D = 24 * H;
const iso = (ms) => new Date(ms).toISOString();

function fixtures(now) {
  const today = new Date(now).toISOString().slice(0, 10);
  const at = iso(now - 5 * 60e3);
  return {
    quotas: [
      {
        provider: "antigravity", name: "Antigravity", icon: "antigravity", kind: "subscription", user: "me@example.com", readAt: at,
        windows: [
          { name: "Gemini 3.1 Pro", used: 0, family: "Gemini", resetsAt: iso(now + 24 * H) },
          { name: "Claude Opus 5.5", used: 0, family: "Claude", resetsAt: iso(now + 24 * H) },
        ],
      },
      {
        provider: "remote-magpie/codex", from: "Remote magpie", name: "ChatGPT · Remote magpie", icon: "codex-color", plan: "plus", kind: "subscription", user: "a@example.com", readAt: at,
        windows: [
          { name: "5 hours", used: 10, resetsAt: iso(now + 4 * H), holds: { cost: 15, priced: true, tokens: 100000 } },
          { name: "7 days", used: 20, resetsAt: iso(now + 6 * D), holds: { cost: 100, priced: true, tokens: 1000000 } },
        ],
      },
      {
        provider: "remote-magpie/codex", from: "Remote magpie", name: "ChatGPT · Remote magpie", icon: "codex-color", plan: "plus", kind: "subscription", user: "b@example.com", readAt: at,
        windows: [
          { name: "5 hours", used: 0, resetsAt: iso(now + 4 * H), holds: { cost: 15, priced: true, tokens: 100000 } },
          { name: "7 days", used: 10, resetsAt: iso(now + 6 * D), holds: { cost: 100, priced: true, tokens: 1000000 } },
        ],
      },
      {
        provider: "remote-magpie/workbuddy-ai", from: "Remote magpie", name: "WorkBuddy AI · Remote magpie", icon: "workbuddy-color", plan: "Free plan", kind: "subscription", user: "u1@example.com", readAt: at,
        checkin: { user: "u1@example.com", day: today, outcome: "claimed", credit: 25, streak: 2 },
        windows: [{ name: "Total credits", used: 50, amount: 100, limit: 200, unit: "credits", resetsAt: iso(now + 10 * D) }],
      },
      {
        provider: "remote-magpie/workbuddy-ai", from: "Remote magpie", name: "WorkBuddy AI · Remote magpie", icon: "workbuddy-color", plan: "Free plan", kind: "subscription", user: "u2@example.com", readAt: at,
        checkin: { user: "u2@example.com", day: today, outcome: "claimed", credit: 25, streak: 2 },
        windows: [{ name: "Total credits", used: 40, amount: 80, limit: 200, unit: "credits", resetsAt: iso(now + 10 * D) }],
      },
      {
        provider: "remote-magpie/opencode-zen-free", from: "Remote magpie", name: "OpenCode Zen Free · Remote magpie", icon: "generic", plan: "OpenCode Zen Free", kind: "subscription", user: "Signed in",
        windows: [],
      },
      // Unlimited gateway key on a remote that already shares its provider cards: should be hidden.
      {
        provider: "remote-magpie/~keys", from: "Remote magpie", name: "Remote magpie", icon: "magpie", kind: "plan", user: "sk-m…ebf2", readAt: at,
        windows: [{ name: "Limit", used: 0, unlimited: true }],
      },
    ],
    usage: {
      calls: 100, cost: 1.5, days: [], agents: [], models: [], keys: [], creditSuppliers: [],
      providers: [
        { id: "remote-magpie/workbuddy", name: "Remote magpie › WorkBuddy", icon: "workbuddy-color", calls: 42, cost: 0.065 },
        { id: "remote-magpie", name: "Remote magpie", icon: "magpie", calls: 90, cost: 1.4 },
        { id: "local-payg", name: "Local PAYG", icon: "generic", calls: 10, cost: 0.1 },
      ],
    },
  };
}

test("chromium zh: remote-magpie providers render top-level allowance cards without stale remote spend or unlimited ~keys", async (t) => {
  const browser = await chromium.launch({ channel: "chromium" });
  t.after(() => browser.close());
  const errors = [];
  const page = await (await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: "reduce" })).newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (e) => errors.push(e.message));

  const data = fixtures(Date.now());
  const settings = { theme: "light", lang: "zh", tray: "panel", quotaLeft: false, currency: "usd" };
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    const json = (body) => route.fulfill({ json: body });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = ${JSON.stringify({ lang: "zh", theme: "light", web: false })};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings });
    if (url.pathname === "/api/settings") return json(settings);
    if (url.pathname === "/api/providers") return json({ providers: [], presets: [], excluded: [], gateway: { running: true, window: true } });
    if (url.pathname === "/api/usage/quotas") return json(data.quotas);
    if (url.pathname === "/api/usage/quotas/history") return json([]);
    if (url.pathname === "/api/usage") return json(data.usage);
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  });

  await page.goto("http://magpie.test/?view=usage");
  await page.waitForSelector('.subscription-card[data-provider="remote-magpie/codex"].allowance-card');

  const cards = await page.evaluate(() => [...document.querySelectorAll("#subscriptionUsage > .subscription-card")].map((c) => ({
    provider: c.dataset.provider,
    isAllowance: c.classList.contains("allowance-card"),
    isRemoteBox: c.classList.contains("subscription-remote"),
    head: c.querySelector(":scope > .subscription-head b")?.textContent?.trim(),
    source: c.querySelector(":scope > .subscription-head .usage-source")?.textContent?.trim(),
    lead: c.querySelector(".allowance-lead .allowance-value")?.textContent?.trim(),
    hasDecay: !!c.querySelector(".allowance-decay svg"),
    checkin: c.querySelector(".wb-checkin .ci-say")?.textContent?.trim(),
    details: c.querySelector(".allowance-details")?.textContent?.trim(),
  })));

  const ids = cards.map((c) => c.provider);
  assert.ok(!ids.includes("remote-magpie"), "must not wrap remote providers into legacy Remote magpie card");
  assert.ok(!ids.includes("remote-magpie/workbuddy"), "must not render stale remote sub-provider spend card");
  assert.ok(!ids.includes("remote-magpie/~keys"), "must not render unlimited ~keys card beside shared provider cards");
  assert.ok(ids.includes("local-payg"), "local pay-as-you-go spend card must still render");
  assert.equal(cards.some((c) => c.isRemoteBox), false);

  const codex = cards.find((c) => c.provider === "remote-magpie/codex");
  assert.equal(codex.isAllowance, true);
  assert.equal(codex.head, "ChatGPT");
  assert.equal(codex.source, "← Remote magpie");
  assert.equal(codex.lead, "≈$170");
  assert.match(codex.details, /\(2\)/);

  const wb = cards.find((c) => c.provider === "remote-magpie/workbuddy-ai");
  assert.equal(wb.isAllowance, true);
  assert.equal(wb.head, "WorkBuddy AI");
  assert.equal(wb.lead, "220 积分");
  assert.equal(wb.hasDecay, true);
  assert.match(wb.checkin, /2\/2.*\+50/);

  assert.deepEqual(errors, []);
});
