const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const hour = 3600e3;
const now = Date.now();
const at = (ms) => new Date(now + ms).toISOString();
const windowOf = (name, hours, used, cost) => ({ name, used, period: hours * 3600, resetsAt: at(hours * hour / 2), holds: { priced: true, cost } });

// Two ChatGPT accounts that take turns, as the owner's own pair does: each has
// used up one window and has the other to spare.
const cards = [
  { provider: "codex", name: "ChatGPT", user: "Pair A", plan: "Plus", windows: [
    windowOf("5 hours", 5, 0, 20.62), windowOf("7 days", 168, 100, 142.36),
  ] },
  { provider: "codex", name: "ChatGPT", user: "Pair B", plan: "Plus", windows: [
    windowOf("5 hours", 5, 100, 11.02), windowOf("7 days", 168, 21, 71.69),
  ] },
  { provider: "office/codex", from: "Office", name: "ChatGPT · Office", user: "Remote", windows: [
    windowOf("5 hours", 5, 0, 20), windowOf("7 days", 168, 100, 120),
  ] },
  { provider: "lab/codex", from: "Lab", name: "ChatGPT · Lab", user: "A", windows: [
    windowOf("5 hours", 5, 0, 20), windowOf("7 days", 168, 100, 120),
  ] },
  { provider: "lab/codex", from: "Lab", name: "ChatGPT · Lab", user: "B", windows: [
    windowOf("5 hours", 5, 40, 20), windowOf("7 days", 168, 20, 120),
  ] },
  { provider: "unpriced", name: "Studio", user: "C", windows: [
    { ...windowOf("7 days", 168, 35), heldBy: "limit" },
  ] },
];

function serve(theme, quotas = cards) {
  return async (route) => {
    const url = new URL(route.request().url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = ${JSON.stringify({ lang: "zh", theme, web: true })};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings: { lang: "zh", theme, currency: "usd", usageWindowsHidden: ["office/codex|7 days"] } });
    if (url.pathname === "/api/settings") return json({ lang: "zh", theme, currency: "usd" });
    if (url.pathname === "/api/usage/quotas") return json(quotas.map((q) => ({ ...q, icon: q.provider.endsWith("codex") ? "openai" : "generic" })));
    if (url.pathname === "/api/usage/checkins/off") return json([]);
    if (url.pathname === "/api/providers") return json({ providers: [{ id: "codex", name: "ChatGPT" }], presets: [], excluded: [], gateway: { running: true, window: true } });
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  };
}

async function checkBar(card, short, rest) {
  const track = card.locator(".allowance-summary .allowance-track");
  const widths = await track.evaluate((bar) => [...bar.children].map((part) =>
    [part.dataset.part, 100 * part.getBoundingClientRect().width / bar.getBoundingClientRect().width]));
  assert.deepEqual(widths.map(([part]) => part), ["burst", "week"]);
  assert.ok(Math.abs(widths[0][1] - short) < 0.02, `five-hour width ${widths[0][1]}%`);
  assert.ok(Math.abs(widths[1][1] - rest) < 0.02, `weekly remainder ${widths[1][1]}%`);
}

for (const engine of process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"]) {
  for (const theme of ["dark", "light"]) {
    test(`${engine} ${theme}: a spent account does not leave its other windows' share on the card`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      t.after(() => browser.close());
      const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: "reduce", locale: "zh-CN" });
      const page = await context.newPage(), errors = [];
      page.setDefaultTimeout(7000);
      page.on("pageerror", (err) => errors.push(err.message));
      await page.route("**/*", serve(theme));
      await page.goto("http://magpie.test/?view=usage");
      const card = page.locator('#subscriptionUsage > [data-provider="codex"]');
      await card.locator(".allowance-spendable").waitFor();
      const remote = page.locator('#subscriptionUsage > [data-provider="office/codex"]');
      assert.equal(await remote.locator(".subscription-head b").innerText(), "ChatGPT");
      assert.equal(await remote.locator(".usage-source").innerText(), "← Office");
      assert.equal(await remote.locator('[data-window="7 days"]').count(), 0);
      assert.match(await remote.locator('[data-window="5 hours"]').innerText(), /0% 可用[\s\S]*已用 0% · 受限 100%/);
      await remote.locator(".allowance-details").click();
      assert.match(await remote.innerText(), /受隐藏周期限制/);
      assert.equal(await remote.locator(".allowance-account .allowance-note").innerText(), "5 小时 受限 100%");
      assert.doesNotMatch(await remote.innerText(), /7 天/);
      assert.equal(await remote.locator(".allowance-track i").count(), 0);
      const mixed = page.locator('#subscriptionUsage > [data-provider="lab/codex"]');
      await checkBar(mixed, 5, 35);
      assert.match(await mixed.locator('[data-window="5 hours"]').innerText(), /5 小时 · 占周总额 5% · ≈\$12[\s\S]*本窗 30% 可用 · 已用 20% · 受限 50%/);
      assert.match(await mixed.locator('[data-window="7 days"]').innerText(), /40% 可用 · ≈\$96/);
      assert.match(await mixed.innerText(), /全部账号 7 天总额 · ≈\$240/);
      assert.match(await mixed.innerText(), /1\/2 个账号受限/);
      await mixed.locator(".allowance-details").click();
      const active = mixed.locator(".allowance-account").last();
      assert.match(await active.locator(".allowance-account-value").innerText(), /^7 天 · 80% 可用/);
      assert.equal(await active.locator(".allowance-note").innerText(), "5 小时 剩余 60% · 7 天 剩余 80%");
      const unpriced = page.locator('#subscriptionUsage > [data-provider="unpriced"]');
      assert.match(await unpriced.innerText(), /7 天受限/);
      assert.doesNotMatch(await unpriced.innerText(), /\$/);

      // Each account's row still reads its own windows.
      await card.locator(".allowance-details").click();
      const rows = card.locator(".allowance-accounts .allowance-account");
      assert.equal(await rows.count(), 2);
      await rows.first().click({ button: "right" });
      await page.getByText("从概览中隐藏这个账号", { exact: true }).waitFor();
      await page.keyboard.press("Escape");
      assert.match(await rows.nth(0).innerText(), /Pair A[\s\S]*7 天已用尽 · 0% 可用 · \$0/);
      assert.match(await rows.nth(1).innerText(), /Pair B[\s\S]*5 小时已用尽 · 0% 可用 · \$0[\s\S]*79%/);
      assert.equal(await rows.nth(0).locator(".allowance-note").innerText(), "5 小时 受限 100% · 7 天 剩余 0%");
      assert.equal(await rows.nth(1).locator(".allowance-note").innerText(), "5 小时 剩余 0% · 7 天 受限 79%");
      assert.equal(await rows.locator(".allowance-track i").count(), 0);
      await card.locator(".allowance-details").click();

      // The card itself must not average in what neither account can serve.
      assert.equal(await card.locator(".allowance-spendable .allowance-value").innerText(), "$0");
      assert.match(await card.locator('[data-window="5 hours"]').innerText(), /^5 小时 · 占周总额 0%[\s\S]*本窗 0% 可用/);
      assert.match(await card.locator('[data-window="7 days"]').innerText(), /^7 天 · 0%/);
      assert.equal(await card.locator('.allowance-track [data-part="burst"]').evaluate((e) => e.style.width), "0%");
      assert.equal(await card.locator('.allowance-track [data-part="week"]').count(), 0, "a spent card draws no weekly bar");
      assert.deepEqual(errors, []);
    });
  }

  test(`${engine}: weekly capacity includes locked accounts and caps each five-hour balance separately`, async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    t.after(() => browser.close());
    const page = await browser.newPage({ viewport: { width: 390, height: 900 }, reducedMotion: "reduce", locale: "zh-CN" });
    page.setDefaultTimeout(7000);
    const account = (user, short, week) => ({ provider: "codex", name: "ChatGPT", user, windows: [short, week] });
    const unpriced = (provider, user, tokens) => ({
      ...account(user, { ...windowOf("5 hours", 5, 50), holds: { tokens: 20 } },
        { ...windowOf("7 days", 168, 50), holds: { tokens } }),
      provider, from: provider.split("/")[0],
    });
    await page.route("**/*", serve("light", [
      account("Locked", windowOf("5 hours", 5, 100, 30), windowOf("7 days", 168, 40, 200)),
      account("Low week", windowOf("5 hours", 5, 0, 60), windowOf("7 days", 168, 90, 100)),
      account("Open", windowOf("5 hours", 5, 0, 10), windowOf("7 days", 168, 30, 100)),
      unpriced("tokens/codex", "A", 100), unpriced("tokens/codex", "B", 300),
      unpriced("partial/codex", "A", 100), unpriced("partial/codex", "B", undefined),
      { provider: "short/codex", from: "Short", name: "ChatGPT", user: "No weekly reading", windows: [windowOf("5 hours", 5, 0, 30)] },
      { provider: "mixed/codex", from: "Mixed", name: "ChatGPT", user: "Tokens only for short period", windows: [
        { ...windowOf("5 hours", 5, 0), holds: { tokens: 10 } },
        { ...windowOf("7 days", 168, 30, 150), holds: { tokens: 100, priced: true, cost: 150 } },
      ] },
      { ...account("Hidden", windowOf("5 hours", 5, 0, 30), windowOf("7 days", 168, 90, 100)), provider: "office/codex", from: "Office" },
      { ...account("Reset", windowOf("5 hours", 5, 0, 30), { ...windowOf("7 days", 168, 0, 100), notReadSince: new Date().toISOString() }), provider: "reset/codex", from: "Reset" },
    ]));
    await page.goto("http://magpie.test/?view=usage");
    const card = page.locator('#subscriptionUsage > [data-provider="codex"]');
    await card.locator(".allowance-spendable").waitFor();
    await checkBar(card, 5, 15);
    assert.match(await card.innerText(), /全部账号 7 天总额 · ≈\$400/);
    assert.match(await card.locator('[data-window="7 days"]').innerText(), /20% 可用 · ≈\$80[\s\S]*已用 50% · 受限 30%/);
    assert.match(await card.locator('[data-window="5 hours"]').innerText(), /占周总额 5% · ≈\$20[\s\S]*本窗 20% 可用 · 已用 30% · 受限 50%/);
    await card.locator(".allowance-details").click();
    const lowWeek = card.locator(".allowance-account").filter({ hasText: "Low week" });
    assert.match(await lowWeek.locator(".allowance-note").innerText(), /5 小时 本窗 16\.67% 可用 · 7 天 剩余 10%/);
    assert.doesNotMatch(await lowWeek.innerText(), /100%/);
    await card.locator(".allowance-details").click();
    const tokens = page.locator('#subscriptionUsage > [data-provider="tokens/codex"]');
    await checkBar(tokens, 5, 45);
    assert.doesNotMatch(await tokens.innerText(), /\$/);
    const partial = page.locator('#subscriptionUsage > [data-provider="partial/codex"]');
    assert.match(await partial.innerText(), /整窗额度数据不足/);
    assert.equal(await partial.locator(".allowance-summary .allowance-track").count(), 0);
    const shortOnly = page.locator('#subscriptionUsage > [data-provider="short/codex"]');
    assert.match(await shortOnly.innerText(), /整窗额度数据不足/);
    assert.equal(await shortOnly.locator(".allowance-summary .allowance-track").count(), 0);
    const reset = page.locator('#subscriptionUsage > [data-provider="reset/codex"]');
    assert.match(await reset.innerText(), /整窗额度数据不足/);
    assert.equal(await reset.locator(".allowance-summary .allowance-track").count(), 0);
    assert.equal(await reset.locator(".allowance-spendable").count(), 0);
    const mixed = page.locator('#subscriptionUsage > [data-provider="mixed/codex"]');
    await checkBar(mixed, 10, 60);
    assert.match(await mixed.locator('[data-window="5 hours"]').innerText(), /占周总额 10%/);
    const hidden = page.locator('#subscriptionUsage > [data-provider="office/codex"]');
    assert.doesNotMatch(await hidden.innerText(), /7 天/);
    assert.equal(await hidden.locator(".allowance-track i").evaluate((part) => part.style.width), "10%");
    assert.equal(await hidden.locator(".allowance-spendable .allowance-value").innerText(), "≈$10");
    assert.match(await hidden.locator('[data-window="5 hours"]').innerText(), /占周总额 10%[\s\S]*本窗 33\.33% 可用/);
    await hidden.locator(".allowance-details").click();
    assert.match(await hidden.locator(".allowance-account-value").innerText(), /占周总额 10% · ≈\$10/);
    assert.match(await hidden.locator(".allowance-account .allowance-note").innerText(), /本窗 33\.33% 可用/);
    assert.doesNotMatch(await hidden.innerText(), /100% 可用|7 天/);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  });
}
