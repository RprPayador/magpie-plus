const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const hour = 3600e3;
const day = 24 * hour;

function localAgyCard(now) {
  const at = (ms) => new Date(now + ms).toISOString();
  return [
    {
      provider: "antigravity",
      name: "Antigravity",
      icon: "antigravity-color",
      user: "owner@example.com",
      windows: [
        { name: "5 hours", used: 2, period: 18000, resetsAt: at(4 * hour + 30 * 60e3), pool: "Gemini", aside: true },
        { name: "7 days", used: 3, period: 604800, resetsAt: at(6 * day + 18 * hour), pool: "Gemini", aside: true },
        { name: "5 hours", used: 0, period: 18000, pool: "Claude & GPT", aside: true },
        { name: "7 days", used: 0, period: 604800, pool: "Claude & GPT", aside: true },
      ],
      readAt: new Date(now).toISOString(),
    },
  ];
}

function serve(theme, cards, quotaHits) {
  const lang = "zh";
  const settings = { lang, theme, currency: "usd", quotaLeft: true };
  return async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = ${JSON.stringify({ lang, theme, web: true })};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings });
    if (url.pathname === "/api/settings") return json(settings);
    if (url.pathname === "/api/settings/quota-left") {
      settings.quotaLeft = !!req.postDataJSON().on;
      return json(settings);
    }
    if (url.pathname === "/api/usage/quotas") {
      quotaHits.push(url.search);
      return json(cards);
    }
    if (url.pathname === "/api/usage/checkins/off") return json([]);
    if (url.pathname === "/api/providers") return json({
      providers: [{ id: "antigravity", name: "Antigravity", icon: "antigravity-color" }],
      presets: [],
      excluded: [],
      gateway: { running: true, window: true },
    });
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/usage/credit-equivalence") return json({ references: [], models: [] });
    if (url.pathname === "/api/usage") return json({ providers: [], creditSuppliers: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = {
      ".html": "text/html",
      ".js": "text/javascript",
      ".css": "text/css",
      ".svg": "image/svg+xml",
      ".png": "image/png",
    }[path.extname(file)];
    try {
      await route.fulfill({ body: await fs.readFile(file), contentType });
    } catch {
      await route.fulfill({ status: 404, body: "" });
    }
  };
}

for (const engine of [process.env.BROWSER || "chromium"]) {
  for (const theme of ["light", "dark"]) {
    test(`${engine} ${theme}: local agy usage pure pool windows show 5h and 7d with resets and account details`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      t.after(() => browser.close());
      const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: "reduce", locale: "zh-CN" });
      const page = await context.newPage();
      const errors = [];
      const quotaHits = [];
      page.setDefaultTimeout(7000);
      page.setDefaultNavigationTimeout(60000);
      page.on("pageerror", (err) => errors.push(err.message));

      const cards = localAgyCard(Date.now());
      await page.route("**/*", serve(theme, cards, quotaHits));
      await page.goto("http://magpie.test/?view=usage");

      const card = page.locator('#subscriptionUsage > [data-provider="antigravity"]');
      await card.waitFor();
      assert.equal(await page.locator("html").getAttribute("data-theme"), theme);

      // Collapsed summary shows both Gemini and Claude & GPT pools with 5h + 7d.
      const limits = card.locator(".allowance-limit");
      assert.equal(await limits.count(), 2, "shows Gemini and Claude & GPT pool sections");

      const gemini = limits.nth(0);
      const geminiText = await gemini.innerText();
      assert.match(geminiText, /Gemini/);
      assert.match(geminiText, /5 小时.*98%/);
      assert.match(geminiText, /已用 2%/);
      assert.match(geminiText, /7 天.*97%/);
      assert.match(geminiText, /已用 3%/);
      assert.equal(await gemini.locator("time").count(), 2, "Gemini 5h and 7d both render reset times");
      assert.equal(await gemini.locator('.allowance-track [data-part="week"]').evaluate((e) => e.style.width), "97%");

      const claude = limits.nth(1);
      const claudeText = await claude.innerText();
      assert.match(claudeText, /Claude & GPT/);
      assert.match(claudeText, /5 小时.*100%/);
      assert.match(claudeText, /7 天.*100%/);
      assert.equal(await claude.locator('.allowance-track [data-part="week"]').evaluate((e) => e.style.width), "100%");

      // Expand account details and verify per-pool bars without duplicates or overflow.
      await card.locator(".allowance-details").click();
      await card.locator(".allowance-accounts").waitFor();
      assert.equal(await card.locator(".allowance-accounts .allowance-account").count(), 1);
      const detailText = await card.locator(".allowance-accounts").innerText();
      assert.match(detailText, /owner@example\.com/);
      assert.match(detailText, /5 小时 剩余 98% · 7 天 剩余 97%/);
      assert.match(detailText, /5 小时 剩余 100% · 7 天 剩余 100%/);

      const overflow = await card.evaluate((e) => e.scrollWidth - e.clientWidth);
      assert.ok(overflow <= 1, `card must not overflow horizontally (overflow=${overflow})`);

      // Toggle between Left and Used modes in table view as well as cards view.
      await page.locator("#quotaMode button").nth(0).click(); // Used
      await page.locator("#quotaView button").nth(1).click(); // Table
      const table = page.locator("#subscriptionUsage .qt");
      await table.waitFor();
      const tableUsed = await table.innerText();
      assert.match(tableUsed, /2%/);
      assert.match(tableUsed, /3%/);
      await page.locator("#quotaMode button").nth(1).click(); // Left
      const tableLeft = await table.innerText();
      assert.match(tableLeft, /98%/);
      assert.match(tableLeft, /97%/);

      // Switch back to cards and click card refresh -> forces ?asked=1 request.
      await page.locator("#quotaView button").nth(0).click();
      await card.waitFor();
      const before = quotaHits.length;
      await card.locator(".allowance-refresh").click();
      await page.waitForFunction(() => document.querySelector('[data-provider="antigravity"] .allowance-refresh')?.getAttribute("aria-busy") !== "true");
      assert.ok(quotaHits.slice(before).some((q) => q.includes("asked=1")), `refresh button must request asked=1, got ${JSON.stringify(quotaHits.slice(before))}`);

      assert.deepEqual(errors, [], "no browser page errors");
    });
  }
}
