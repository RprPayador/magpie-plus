// Run with Node's test runner and Playwright on the module path; see README.md.
// Replays the real 69-window Antigravity payload (8 Claude + 29 Gemini + 32
// non-periodic pool:"All" per-model buckets) in both Overview cards and the
// tray panel: Antigravity stays compact (<= 3 summary groups, no 32-row All
// list), while periodic Gemini (5h/7d) and Claude & GPT (5h/7d) pools remain.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const hour = 3600e3;
const now = Date.now();
const at = (ms) => new Date(now + ms).toISOString();

const CLAUDE_MODELS = [
  ["claude-opus-5-5-high", "Claude Opus 5.5 (High)"],
  ["claude-opus-5-5-low", "Claude Opus 5.5 (Low)"],
  ["claude-opus-5-5-max", "Claude Opus 5.5 (Max)"],
  ["claude-opus-5-5-medium", "Claude Opus 5.5 (Medium)"],
  ["claude-sonnet-5-5-high", "Claude Sonnet 5.5 (High)"],
  ["claude-sonnet-5-5-low", "Claude Sonnet 5.5 (Low)"],
  ["claude-sonnet-5-5-max", "Claude Sonnet 5.5 (Max)"],
  ["claude-sonnet-5-5-medium", "Claude Sonnet 5.5 (Medium)"],
];

const GEMINI_MODELS = [
  ["gemini-2.5-flash", "Gemini 2.5 Flash"],
  ["gemini-2.5-flash-lite", "Gemini 2.5 Flash-Lite"],
  ["gemini-3-pro-image", "Gemini 3 Pro Image"],
  ["gemini-3.1-flash-lite", "Gemini 3.1 Flash Lite"],
  ["gemini-3.1-pro-high", "Gemini 3.1 Pro (High)"],
  ["gemini-3.1-pro-low", "Gemini 3.1 Pro (Low)"],
  ["gemini-3.5-flash-lite", "Gemini 3.5 Flash Lite"],
  ["gemini-3.6-flash-high", "Gemini 3.6 Flash (High)"],
  ["gemini-3.6-flash-low", "Gemini 3.6 Flash (Low)"],
  ["gemini-3.6-flash-medium", "Gemini 3.6 Flash (Medium)"],
  ["gemini-3.7-flash-high", "Gemini 3.7 Flash (High)"],
  ["gemini-3.7-flash-low", "Gemini 3.7 Flash (Low)"],
  ["gemini-3.7-flash-medium", "Gemini 3.7 Flash (Medium)"],
  ["gemini-3.8-flash-high", "Gemini 3.8 Flash (High)"],
  ["gemini-3.8-flash-low", "Gemini 3.8 Flash (Low)"],
  ["gemini-3.8-flash-medium", "Gemini 3.8 Flash (Medium)"],
  ["gemini-4-argon-high", "Gemini 4 Argon (High)"],
  ["gemini-4-argon-low", "Gemini 4 Argon (Low)"],
  ["gemini-4-argon-medium", "Gemini 4 Argon (Medium)"],
  ["gemini-4-carbon-high", "Gemini 4 Carbon (High)"],
  ["gemini-4-carbon-low", "Gemini 4 Carbon (Low)"],
  ["gemini-4-carbon-medium", "Gemini 4 Carbon (Medium)"],
  ["gemini-4-hydrogen-high", "Gemini 4 Hydrogen (High)"],
  ["gemini-4-hydrogen-low", "Gemini 4 Hydrogen (Low)"],
  ["gemini-4-hydrogen-medium", "Gemini 4 Hydrogen (Medium)"],
  ["gemini-4-neon-high", "Gemini 4 Neon (High)"],
  ["gemini-4-neon-low", "Gemini 4 Neon (Low)"],
  ["gemini-4-neon-medium", "Gemini 4 Neon (Medium)"],
  ["gemini-4-neon-xhigh", "Gemini 4 Neon (XHigh)"],
];

const ALL_POOL_NAMES = [
  "Gemini 4 Carbon (Medium)", "Gemini 4 Carbon (High)", "Gemini 4 Carbon (Low)",
  "Gemini 4 Neon (High)", "Gemini 4 Neon (XHigh)", "Gemini 4 Neon (Medium)", "Gemini 4 Neon (Low)",
  "Gemini 4 Hydrogen (High)", "Gemini 4 Hydrogen (Medium)", "Gemini 4 Hydrogen (Low)",
  "Gemini 4 Argon (Medium)", "Gemini 4 Argon (High)", "Gemini 4 Argon (Low)",
  "Gemini 3.8 Flash (Medium)", "Gemini 3.8 Flash (High)", "Gemini 3.8 Flash (Low)",
  "Gemini 3.7 Flash (Medium)", "Gemini 3.7 Flash (High)", "Gemini 3.7 Flash (Low)",
  "Gemini 3.6 Flash (Medium)", "Gemini 3.6 Flash (High)", "Gemini 3.6 Flash (Low)",
  "Gemini 3.1 Pro (Low)", "Gemini 3.1 Pro (High)",
  "Claude Opus 5.5 (Max)", "Claude Opus 5.5 (High)", "Claude Opus 5.5 (Medium)", "Claude Opus 5.5 (Low)",
  "Claude Sonnet 5.5 (Max)", "Claude Sonnet 5.5 (High)", "Claude Sonnet 5.5 (Medium)", "Claude Sonnet 5.5 (Low)",
];

function real69Windows() {
  return [
    ...CLAUDE_MODELS.map(([id, name]) => ({ name, used: 0, family: "Claude", period: 18000, modelScope: `${id};;` })),
    ...GEMINI_MODELS.map(([id, name]) => ({ name, used: 0, family: "Gemini", period: 18000, modelScope: `${id};;` })),
    ...ALL_POOL_NAMES.map((name) => ({ name, used: 0, pool: "All", aside: true })),
  ];
}

function periodicPoolsWithAll() {
  const win = (name, hours, used, pool, cost) => ({
    name, used, pool, aside: true, period: hours * 3600,
    resetsAt: at(hours * hour / 2), holds: { priced: true, cost },
  });
  return [
    ...CLAUDE_MODELS.map(([id, name]) => ({ name, used: 20, family: "Claude", pool: "Claude & GPT", period: 18000, modelScope: `${id};;` })),
    ...GEMINI_MODELS.map(([id, name]) => ({ name, used: 10, family: "Gemini", pool: "Gemini", period: 18000, modelScope: `${id};;` })),
    win("5 hours", 5, 10, "Gemini", 12),
    win("7 days", 168, 25, "Gemini", 80),
    win("5 hours", 5, 20, "Claude & GPT", 15),
    win("7 days", 168, 40, "Claude & GPT", 60),
    ...ALL_POOL_NAMES.map((name) => ({ name, used: 0, pool: "All", aside: true })),
  ];
}

function cardsFixture() {
  return [
    {
      provider: "antigravity", name: "Antigravity", icon: "antigravity-color",
      user: "owner@example.com", windows: real69Windows(),
    },
    {
      provider: "antigravity", name: "Antigravity", icon: "antigravity-color",
      user: "owner-a@example.com", windows: real69Windows(),
    },
    {
      provider: "agy-pro", name: "Antigravity Pro", icon: "antigravity-color",
      user: "pro@gmail.com", plan: "Google AI Pro", windows: periodicPoolsWithAll(),
    },
    {
      provider: "agy-all-only", name: "Antigravity All Only", icon: "antigravity-color",
      user: "allonly@gmail.com",
      windows: ALL_POOL_NAMES.map((name, i) => ({
        name, used: i === 0 ? 35 : 0, pool: "All", aside: true,
        ...(i === 0 ? { holds: { priced: true, cost: 20 } } : {}),
      })),
    },
    {
      provider: "codex", name: "ChatGPT", icon: "openai",
      user: "codex@example.com", plan: "Plus",
      windows: [
        { name: "5 hours", used: 15, period: 18000, resetsAt: at(2 * hour), holds: { priced: true, cost: 10 } },
        { name: "7 days", used: 20, period: 604800, resetsAt: at(80 * hour), holds: { priced: true, cost: 100 } },
      ],
    },
  ];
}

function serve(theme, panel, cards = cardsFixture()) {
  const settings = { lang: "zh", theme, tray: "panel", quotaLeft: false, currency: "usd" };
  return async (route) => {
    const url = new URL(route.request().url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = ${JSON.stringify({ lang: "zh", theme, web: !panel })};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings });
    if (url.pathname === "/api/settings") return json(settings);
    if (url.pathname === "/api/usage/quotas") return json(cards);
    if (url.pathname === "/api/usage/checkins/off") return json([]);
    if (url.pathname === "/api/providers") return json({
      providers: [...new Map(cards.map((q) => [q.provider, { id: q.provider, name: q.name }])).values()],
      presets: [], excluded: [], gateway: { running: true, window: true },
    });
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  };
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  for (const theme of ["light", "dark"]) {
    test(`${engine} ${theme}: Antigravity 69-window All pool stays compact and preserves periodic Gemini/Claude pools`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      t.after(() => browser.close());
      const errors = [];
      const open = async (url, viewport) => {
        const context = await browser.newContext({ viewport, reducedMotion: "reduce", locale: "zh-CN" });
        const page = await context.newPage();
        page.setDefaultTimeout(7000);
        page.setDefaultNavigationTimeout(60000);
        page.on("pageerror", (err) => errors.push(err.message));
        await page.route("**/*", serve(theme, url.includes("mode=panel")));
        await page.goto(url);
        return page;
      };

      const page = await open("http://magpie.test/?view=usage", { width: 1280, height: 900 });
      const agy = page.locator('#subscriptionUsage > [data-provider="antigravity"]');
      await agy.waitFor();

      // 1. Real 69-window Antigravity card: compact <= 3 groups, zero "All" 32-row list.
      assert.equal(real69Windows().length, 69);
      const agyLimits = agy.locator(".allowance-limit");
      assert.ok(await agyLimits.count() <= 3 && await agyLimits.count() >= 2, `expected 2..3 summary groups, got ${await agyLimits.count()}`);
      assert.equal(await agy.locator(".allowance-legend-item").count(), 2, "only Claude and Gemini 5h rows, no 32 All model rows");
      const agyText = await agy.innerText();
      assert.doesNotMatch(agyText, /Gemini 4 Carbon|Gemini 4 Neon|Claude Opus 5\.5/);
      assert.match(agyText, /Claude/);
      assert.match(agyText, /Gemini/);
      const [agyBox, codexBox] = await Promise.all([
        agy.boundingBox(),
        page.locator('#subscriptionUsage > [data-provider="codex"]').boundingBox(),
      ]);
      assert.ok(agyBox.height < codexBox.height * 2, `Antigravity card height ${agyBox.height}px should stay compact beside Codex ${codexBox.height}px`);

      // Expanding account details also stays compact (no 32-model wall of text).
      await agy.locator(".allowance-details").click();
      assert.equal(await agy.locator(".allowance-accounts .allowance-account").count(), 2);
      const expandedText = await agy.locator(".allowance-accounts").innerText();
      assert.doesNotMatch(expandedText, /Gemini 4 Carbon|Gemini 4 Neon|Claude Opus 5\.5/);
      await agy.locator(".allowance-details").click();

      // 2. Periodic Gemini (5h/7d) + Claude & GPT (5h/7d) stay complete even with 32 All mirrors attached.
      const pro = page.locator('#subscriptionUsage > [data-provider="agy-pro"]');
      assert.equal(await pro.locator(".allowance-limit").count(), 2, "Gemini + Claude & GPT only, no All group");
      assert.equal(await pro.locator('[data-window="5 hours"]').count(), 2);
      assert.equal(await pro.locator('[data-window="7 days"]').count(), 2);
      const proText = await pro.innerText();
      assert.match(proText, /Gemini/);
      assert.match(proText, /Claude & GPT/);
      assert.doesNotMatch(proText, /Gemini 4 Carbon|Gemini 4 Neon/);

      // 3. Fallback when only non-periodic pool:"All" rows exist (no family rows): collapses to 1 summary row.
      const allOnly = page.locator('#subscriptionUsage > [data-provider="agy-all-only"]');
      assert.equal(await allOnly.locator(".allowance-limit").count(), 1);
      assert.equal(await allOnly.locator(".allowance-legend-item").count(), 1);
      assert.match(await allOnly.innerText(), /65% 可用/);

      // 4. Tray panel: 69-window Antigravity shows 2 family rings, never 32 rings.
      const panel = await open("http://magpie.test/?mode=panel", { width: 440, height: 640 });
      await panel.locator('#ptabs [data-ptab="usage"]').click();
      const pCard = panel.locator(".pq-group", { hasText: "Antigravity" }).first().locator(".pq-card").first();
      await pCard.locator(".pq-ring").first().waitFor();
      assert.equal(await pCard.locator(".pq-ring").count(), 2, "tray panel renders Gemini and Claude rings, not 32 All rings");
      assert.deepEqual(await pCard.locator(".pq-rn").allTextContents(), ["Gemini", "Claude"]);

      assert.deepEqual(errors, [], "no browser page errors");
    });
  }
}
