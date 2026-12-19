const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const hour = 3600e3, day = 24 * hour;
const now = Date.now(), today = new Date(now + 8 * hour).toISOString().slice(0, 10);
const at = (ms) => new Date(now + ms).toISOString();
const diagnostic = "Qoder cannot start device runtime: " + "missing-runtime-component/".repeat(30) + "\nOriginal detail from the vendor.";
const balance = (n, batches, unit = "credits") => ({ name: "Total credits", unit, balance: n, used: 0, creditBatches: batches });
const windowOf = (name, hours, used, cost, limit = {}) => ({ name, used, period: hours * 3600, resetsAt: at(hours * hour / 2), holds: { priced: true, cost }, ...limit });
const checkin = (id, outcome, extra = {}) => ({ checkins: true, checkinBy: "plugin:" + id, checkinKey: id + "|account", checkin: { by: "plugin:" + id, day: today, outcome, ...extra } });
const reference = [
  { model: "reference-one", name: "Reference One", usdPerMillion: .5 },
  { model: "reference-two", name: "Reference Two", usdPerMillion: 2 },
];

function fixture() {
  const agy = { pool: "Gemini", aside: true };
  const wallet = (user, plan, n, rate = {}, unit) => ({ provider: "rates", name: "Rates", user, plan, windows: [balance(n, [{ left: n, permanent: true }], unit)], ...rate });
  return [
    { provider: "qoder-cn", name: "Qoder CN", user: "CN", balance: "$0", windows: [], checkinBy: "plugin:qoder-cn", checkinKey: "qoder-cn|account" },
    { provider: "qoder", name: "Qoder", user: "Qoder", balance: "$15", windows: [], ...checkin("qoder", "failed", { msg: diagnostic }) },
    { provider: "kiro", name: "Kiro", user: "Kiro", plan: "Free", windows: [balance(50)] },
    { provider: "codex", name: "ChatGPT", user: "Codex", plan: "Plus", windows: [
      windowOf("5 hours", 5, 100, 10), windowOf("7 days", 168, 20, 100), windowOf("Monthly", 720, 25, 200),
    ] },
    { provider: "agy-cli", name: "Antigravity", user: "AGY", plan: "Pro", windows: [
      windowOf("5 hours", 5, 50, 10, agy), windowOf("7 days", 168, 20, 100, agy),
      windowOf("7 days", 168, 50, 20, { aside: true, pool: "Claude & GPT" }),
    ] },
    { provider: "workbuddy-ai", name: "WorkBuddy AI", user: "WB", plan: "Pro", windows: [balance(30, [{ left: 30, permanent: true }])], ...checkin("workbuddy-ai", "claimed", { credit: 30 }) },
    { provider: "workbuddy-ai", name: "WorkBuddy AI", user: "WB2", plan: "Pro", windows: [balance(10, [{ left: 10, permanent: true }])], checkins: true, checkinBy: "plugin:workbuddy-ai", checkinKey: "workbuddy-ai|account2" },
    { provider: "trae-cn", name: "Trae CN", user: "Trae", windows: [balance(0)], ...checkin("trae-cn", "own-app") },
    { provider: "raccoon", name: "Raccoon", user: "Raccoon", plan: "Pro", windows: [balance(1e8 + 27.214, [
      { left: 1, expiresAt: at(hour) }, { left: 2, expiresAt: at(hour + 1000) }, { left: .2, expiresAt: at(hour + 1000) },
      { left: .01, expiresAt: at(hour + 1000).replace("Z", "1Z") },
      { left: .004, expiresAt: at(hour + 2000) }, { left: 3, expiresAt: at(2 * day) }, { left: 4, expiresAt: at(29 * day) },
      { left: 5, expiresAt: at(366 * day) }, { left: 100000002, permanent: true }, { left: 10 },
    ])] },
    { provider: "dated", name: "Dated", user: "Date", windows: [balance(5, [{ left: 5, expiresAt: at(65 * day) }])], creditExchange: { usd: 2, pricedCredits: 1 } },
    wallet("Own A", "Pro", 10, { creditExchange: { usd: 1, pricedCredits: 1 }, creditValue: { usdPerCredit: 10, baseUSDPerMillion: 1 } }),
    wallet("Own B", "Pro", 20, { creditExchange: { usd: 3, pricedCredits: 1 }, creditValue: { usdPerCredit: 10, baseUSDPerMillion: 3 } }),
    wallet("Fallback", "Pro", 30),
    wallet("Other plan", "Free", 4),
    wallet("Other unit", "Pro", 5, {}, "points"),
    wallet("Unpriced own receipt", "Pro", 2, { creditExchange: { usd: 0, pricedCredits: 0, actualCredits: 9 } }),
  ];
}

function liveCards() {
  return [
    { provider: "gpt-live", name: "ChatGPT Multi", user: "Live 1", plan: "Plus", windows: [
      windowOf("5 hours", 5, 0, 12.91, { heldBy: "7 days" }), windowOf("7 days", 168, 100, 96.26),
    ] },
    { provider: "gpt-live", name: "ChatGPT Multi", user: "Live 2", plan: "Plus", windows: [
      windowOf("5 hours", 5, 0, 8.37), windowOf("7 days", 168, 57, 86),
    ] },
    { provider: "gpt-live", name: "ChatGPT Multi", user: "Live 3", plan: "Plus", windows: [
      windowOf("5 hours", 5, 0, 10.08),
      { ...windowOf("7 days", 168, 81, 0), holds: null, holdsWhy: "credits" },
    ] },
    { provider: "gpt-live", name: "ChatGPT Multi", user: "Live 4", plan: "Plus", windows: [
      windowOf("5 hours", 5, 100, 9.44), windowOf("7 days", 168, 83, 83.59),
    ] },
  ];
}

function serve(theme, requests, cards = fixture()) {
  const lang = "zh";
  let settings = { lang, theme, currency: "usd", pluginCheckins: { qoder: true, "qoder-cn": true, "workbuddy-ai": true, "trae-cn": true } };
  return async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = ${JSON.stringify({ lang, theme, web: true })};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings });
    if (url.pathname === "/api/settings") return json(settings);
    if (url.pathname === "/api/usage/quotas") return json(cards);
    if (url.pathname === "/api/usage/checkins/off") return json([]);
    if (url.pathname === "/api/settings/plugin-checkin") {
      const { provider, on } = req.postDataJSON();
      requests.push([url.pathname, provider, on]);
      settings = { ...settings, pluginCheckins: { ...settings.pluginCheckins, [provider]: on } };
      return json(settings);
    }
    if (url.pathname === "/api/usage/plugin-checkin") {
      const { provider } = req.postDataJSON();
      requests.push([url.pathname, provider]);
      return json([{ asked: true, outcome: "claimed", credit: 5 }]);
    }
    if (url.pathname === "/api/providers") return json({ providers: [
      ...[...new Map(cards.map((q) => [q.provider, { id: q.provider, name: q.name }])).values()],
      { id: "zero", name: "Enabled without credits" }, { id: "disabled", name: "Disabled provider", off: true },
    ], presets: [], excluded: [], gateway: { running: true, window: true } });
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/usage/credit-equivalence") {
      const account = url.searchParams.get("account");
      const models = account ? [{ model: "billed-model", creditMultiplier: 2, usdPerMillion: account === "Own A" ? 2 : 6 }] : [];
      return json({ references: reference, models });
    }
    if (url.pathname === "/api/usage") {
      const period = url.searchParams.get("period");
      requests.push(["spend", period]);
      return json({ providers: [{ name: "Remote relay", credits: 9999, credited: 1 }], creditSuppliers: [
        { name: "ActualUpstreamSupplier".repeat(12), credits: period === "today" ? 99 : 1234567, credited: 3 },
      ] });
    }
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  };
}

async function assertFits(page, ids) {
  const overflow = await page.evaluate((ids) => {
    const problems = [];
    const check = (tag, e) => {
      if (e.scrollWidth > e.clientWidth + 1) problems.push(`${tag} scroll width ${e.scrollWidth}/${e.clientWidth}`);
    };
    check("page", document.documentElement);
    check("body", document.body);
    check("usage pane", document.querySelector("#usagePane"));
    check("usage view", document.querySelector("#view-usage"));
    for (const id of ids) {
      const card = document.querySelector(`#subscriptionUsage > [data-provider="${id}"]`);
      check(id, card);
      const bound = card.getBoundingClientRect();
      const parts = card.querySelectorAll(".allowance-value, .quota-n span, .quota-balance b, .quota-reset span, button, .wb-checkin, .wb-checkin *");
      for (const part of parts) {
        if (part.getClientRects().length && getComputedStyle(part).visibility !== "hidden") {
          const rect = part.getBoundingClientRect();
          if (rect.right > bound.right + 1 || rect.left < bound.left - 1) problems.push(`${id} ${part.className}: ${rect.left}..${rect.right} outside ${bound.left}..${bound.right}`);
        }
      }
    }
    for (const id of ["#quotaComparison", "#quotaSpend", ".credit-consumption-row"]) check(id, document.querySelector(id));
    return problems;
  }, ids);
  assert.deepEqual(overflow, []);
}

for (const engine of [process.env.BROWSER || "chromium"]) {
  for (const theme of ["dark", "light"]) {
    for (const width of [1280, 390]) {
      test(`${engine} ${theme} ${width}: allowance values, windows, check-ins, comparison and spend`, async (t) => {
        const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
        t.after(() => browser.close());
        const context = await browser.newContext({ viewport: { width, height: 900 }, reducedMotion: "reduce", locale: "zh-CN" });
        const page = await context.newPage(), requests = [], errors = [];
        page.setDefaultTimeout(7000);
        page.on("pageerror", (err) => errors.push(err.message));
        await page.route("**/*", serve(theme, requests));
        await page.goto("http://magpie.test/?view=usage");
        const card = (id) => page.locator(`#subscriptionUsage > [data-provider="${id}"]`);
        const ids = ["qoder-cn", "qoder", "kiro", "codex", "agy-cli", "workbuddy-ai", "trae-cn", "raccoon"];
        await card("raccoon").waitFor();
        await page.locator(".credit-consumption-row").waitFor();
        await page.waitForFunction(() => document.querySelector("#quotaComparison .allowance-model-pick")?.textContent.includes("Reference One"));
        const columns = await page.locator("#subscriptionUsage").evaluate((e) => getComputedStyle(e).gridTemplateColumns.split(" ").length);
        assert.equal(columns, width === 1280 ? 3 : 1, "layout must exercise the intended column count");
        assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
        await assertFits(page, ids);

        assert.equal(await card("qoder-cn").locator(".allowance-lead .allowance-value").innerText(), "$0");
        assert.equal(await card("qoder-cn").locator(".wb-checkin .ci-auto").count(), 1);
        assert.equal(await card("qoder-cn").locator(".wb-checkin .ci-now").count(), 1, "check-in now button stays visible");
        assert.match(await card("kiro").locator(".allowance-lead").innerText(), /^剩余积分\s+50 积分$/);
        const error = card("qoder").locator(".wb-checkin");
        const summary = error.locator(".ci-say > span");
        assert.match(await summary.innerText(), /设备运行环境不可用/);
        assert.ok(await summary.evaluate((e) => {
          const css = getComputedStyle(e);
          return css.webkitLineClamp === "2" && e.getBoundingClientRect().height <= 2 * (parseFloat(css.lineHeight) || 1.5 * parseFloat(css.fontSize)) + 1;
        }), "the check-in status fits two lines");
        const details = error.locator("details");
        await details.locator("summary").click();
        assert.equal(await details.locator(".ci-raw").textContent(), diagnostic);
        await assertFits(page, ids);
        if (width === 1280 && theme === "light") {
          await error.locator(".ci-auto").click();
          await page.waitForFunction(() => document.querySelector('[data-provider="qoder"] .ci-auto')?.getAttribute("aria-pressed") === "false");
          assert.deepEqual(requests.find(([name]) => name === "/api/settings/plugin-checkin"), ["/api/settings/plugin-checkin", "qoder", false]);
          await error.locator(".ci-now").click();
          assert.deepEqual(requests.find(([name]) => name === "/api/usage/plugin-checkin"), ["/api/usage/plugin-checkin", "qoder"]);
        }
        assert.equal(await card("workbuddy-ai").locator(".wb-checkin[data-state=wait]").count(), 1);
        assert.match(await card("workbuddy-ai").locator(".wb-checkin .ci-say").innerText(), /1\/2/);
        assert.match(await card("workbuddy-ai").locator(".wb-checkin .ci-now").innerText(), /立即签到 \(1\)/);
        await card("workbuddy-ai").locator(".allowance-details").click();
        assert.equal(await card("workbuddy-ai").locator(".allowance-accounts .allowance-checkin-status").count(), 1);
        assert.equal(await card("workbuddy-ai").locator(".allowance-accounts .allowance-checkin").count(), 1);
        await card("workbuddy-ai").locator(".allowance-details").click();
        assert.equal(await card("workbuddy-ai").locator(".allowance-decay-line").count(), 1);
        assert.equal(await card("workbuddy-ai").locator(".allowance-decay-area").count(), 0);
        assert.equal(await card("workbuddy-ai").locator(".allowance-summary > .allowance-track.allowance-segmented").count(), 1);
        assert.equal(await card("trae-cn").locator(".allowance-decay").count(), 0);
        assert.equal(await card("codex").locator(".allowance-spendable .allowance-value").innerText(), "≈$80");
        assert.equal(await card("codex").locator(".allowance-summary .allowance-track").count(), 1);
        assert.deepEqual(await card("codex").locator(".allowance-track-short").evaluate((e) => e.style.width), "0%");
        assert.match(await card("codex").locator('[data-window="7 days"]').innerText(), /≈\$80/);
        assert.ok(await card("codex").locator('[data-window="7 days"] time').getAttribute("datetime"));
        assert.equal(await card("codex").locator(".allowance-legend-item").count(), 3, "the monthly limit must not replace the weekly limit");
        assert.equal(await card("codex").locator(".allowance-accounts").count(), 0, "collapsed card hides per-account rows");
        assert.equal(await card("agy-cli").locator('[data-window="7 days"]').count(), 2, "distinct pools retain their own weekly limits");
        assert.equal(await card("agy-cli").locator(".allowance-spendable .allowance-value").innerText(), "≈$90");
        assert.equal(await card("agy-cli").locator('.allowance-track [data-part="burst"]').first().evaluate((e) => e.style.width), "5%");
        assert.equal(await card("agy-cli").locator('.allowance-track [data-part="week"]').first().evaluate((e) => e.style.width), "75%");

        // Expanding a card shows 1 bar per account and stacks multi-account decay curves
        await card("codex").locator(".allowance-details").click();
        assert.equal(await card("codex").locator(".allowance-accounts .allowance-account").count(), 1);
        assert.equal(await card("codex").locator(".allowance-accounts .allowance-account .allowance-track").count(), 1);
        await card("codex").locator(".allowance-details").click();
        assert.equal(await card("codex").locator(".allowance-accounts").count(), 0);

        const raccoon = card("raccoon");
        assert.equal(await raccoon.locator(".allowance-summary > .allowance-track.allowance-segmented i").count(), 6);
        assert.match(await raccoon.locator('.allowance-legend [data-band="4"]').innerText(), /无期限/);
        assert.match(await raccoon.locator('.allowance-legend [data-band="5"]').innerText(), /到期时间未知/);
        assert.equal(await raccoon.locator(".allowance-legend .allowance-legend-item").count(), 6);
        assert.equal(await raccoon.locator(".allowance-decay-unknown").count(), 1);
        assert.equal(await raccoon.locator(".allowance-decay-unknown-line").count(), 1, "unknown expiry renders dashed line");
        assert.equal(await raccoon.locator(".allowance-decay-layer").count(), 0, "collapsed curve is single-line");
        const curve = await raccoon.locator(".allowance-decay-line").getAttribute("d");
        const drops = [...curve.matchAll(/H([\d.]+)V/g)].map((m) => Number(m[1]));
        assert.equal(drops.length, 7, "merge only simultaneous expiry timestamps, including sub-cent grants in the curve");
        for (let i = 1; i < drops.length; i++) assert.ok(drops[i] > drops[i - 1], "every later expiry keeps its own x-coordinate");
        assert.ok(drops[3] - drops[0] < .01, "close expiries stay close to their actual timestamps");
        assert.ok(drops[2] - drops[1] < 1e-6, "sub-millisecond expiries retain their separate coordinates");
        await raccoon.locator(".allowance-details").click();
        assert.equal(await raccoon.locator(".allowance-decay-layer").count(), 1, "expanded curve draws stacked account layer");
        assert.equal(await raccoon.locator(".allowance-accounts .allowance-account").count(), 1);
        assert.equal(await raccoon.locator(".allowance-accounts .allowance-account .allowance-track.allowance-segmented").count(), 1);
        await raccoon.locator(".allowance-expiry summary").click();
        assert.equal(await raccoon.locator(`[data-expiry="${BigInt(now + hour + 2000) * 1000000n}"]`).count(), 0, "rounding dust omitted from text");
        assert.equal(await raccoon.locator(`[data-expiry="${BigInt(now + hour + 1000) * 1000000n}"] .allowance-value`).textContent(), "2.2 积分");
        await card("dated").locator(".allowance-details").click();
        await card("dated").locator(".allowance-expiry summary").click();
        assert.equal(await card("dated").locator(`[data-expiry="${BigInt(now + 65 * day) * 1000000n}"] .allowance-value`).textContent(), "5 积分");
        // Top-bar unit toggle switches cards and comparison in sync between Credits, Tokens, and USD
        assert.equal(await page.locator("#quotaUnit button").count(), 3);
        await page.locator("#quotaUnit button").nth(2).click();
        assert.equal(await card("dated").locator(".allowance-lead .allowance-value").innerText(), "≈$10");
        assert.equal(await page.locator("#quotaRef").isVisible(), false, "reference picker hidden outside Tokens mode");
        await page.locator("#quotaUnit button").nth(1).click();
        assert.equal(await page.locator("#quotaRef").isVisible(), true, "reference picker visible in Tokens mode");
        assert.match(await page.locator("#quotaRef").innerText(), /按 Reference One/);
        await page.locator("#quotaUnit button").nth(0).click();
        assert.equal(await card("dated").locator(".allowance-lead .allowance-value").innerText(), "5 积分");
        // Multi-account provider expands into stacked layers + 1 segmented bar per account
        await card("rates").locator(".allowance-details").click();
        assert.equal(await card("rates").locator(".allowance-accounts .allowance-account").count(), 6);
        assert.equal(await card("rates").locator(".allowance-accounts .allowance-account .allowance-track").count(), 6);
        assert.equal(await card("rates").locator(".allowance-decay-layer").count(), 6, "multi-account expand stacks every account curve");
        await assertFits(page, [...ids, "rates"]);

        const compare = page.locator("#quotaComparison");
        const row = (id) => compare.locator(`tr[data-provider="${id}"]`);
        assert.equal(await row("zero").count(), 1);
        assert.equal(await row("disabled").count(), 0);
        assert.equal(await row("rates").count(), 1);
        assert.match(await compare.locator(".allowance-model-pick").innerText(), /Reference One · \$0\.5/);
        await compare.locator(".allowance-units button").nth(2).click();
        assert.match(await row("rates").locator("td").first().innerText(), /\$130.*部分/);
        assert.equal(await row("rates").locator("td").nth(1).innerText(), "$2.1666667");
        const openVisibleMenu = async (button) => {
          const bounds = await button.boundingBox();
          if (bounds.y < 80 || bounds.y > 760) {
            await page.keyboard.press("Tab");
            await button.scrollIntoViewIfNeeded();
          }
          await button.click();
        };
        await openVisibleMenu(compare.locator(".allowance-model-pick"));
        await page.getByRole("menuitemradio", { name: /Reference Two/ }).click();
        await compare.locator(".allowance-units button").nth(1).click();
        assert.match(await row("rates").locator("td").first().innerText(), /65M.*部分/);
        await row("rates").locator("summary").click();
        await row("rates").getByText("billed-model").first().waitFor();
        assert.equal(await row("rates").getByText("billed-model").count(), 2);
        assert.match(await row("rates").innerText(), /\$2.*\u767e\u4e07.*1\u00d7/);
        assert.match(await row("rates").innerText(), /\$6.*\u767e\u4e07.*3\u00d7/);
        await assertFits(page, ids);

        const spend = page.locator("#quotaSpend");
        assert.match(await spend.innerText(), /ActualUpstreamSupplier.*\n.*\n1\.23M 积分/);
        assert.doesNotMatch(await spend.innerText(), /Remote relay/);
        for (const [index, period] of [[1, "today"], [2, "7d"], [3, "30d"], [4, "all"], [0, "last:24h"]]) {
          const before = requests.length;
          await spend.locator("button").nth(index).click();
          await spend.locator(".credit-consumption-row").waitFor();
          assert.ok(requests.slice(before).some(([kind, value]) => kind === "spend" && value === period));
        }
        const beforeCustom = requests.length;
        await openVisibleMenu(spend.locator("button").nth(5));
        await page.locator(".range-menu .rm-span").first().click();
        await spend.locator(".credit-consumption-row").waitFor();
        assert.ok(requests.slice(beforeCustom).some(([kind, value]) => kind === "spend" && /^\d{4}-\d\d-\d\d\.\.\d{4}-\d\d-\d\d$/.test(value)));
        await assertFits(page, ids);
        await page.locator("#quotaView button").nth(1).click();
        await page.locator("#subscriptionUsage .qt").waitFor();
        assert.equal(await page.locator("#subscriptionUsage .qt .wb-checkin").count() > 0, true);
        assert.deepEqual(errors, [], "no browser page errors");
      });
    }
  }
}

test("chromium zh: subscription card measures against whole 7-day capacity and estimates missing weekly valuations", async (t) => {
  const browser = await chromium.launch({ channel: "chromium" });
  t.after(() => browser.close());
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: "reduce", locale: "zh-CN" });
  const page = await context.newPage(), requests = [], errors = [];
  page.setDefaultTimeout(7000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.route("**/*", serve("light", requests, [...fixture(), ...liveCards()]));
  await page.goto("http://magpie.test/?view=usage");
  const live = page.locator('#subscriptionUsage > [data-provider="gpt-live"]');
  await live.waitFor();
  assert.equal(await live.locator(".allowance-spendable .allowance-value").innerText(), "≈$68.15");
  const legend = await live.locator(".allowance-legend").innerText();
  assert.match(legend, /5 小时 · 5\.2% · ≈\$18\.45/);
  assert.match(legend, /7 天 · 19\.19% · ≈\$68\.15/);
  const burst = parseFloat(await live.locator('.allowance-summary .allowance-track [data-part="burst"]').evaluate((e) => e.style.width));
  const week = parseFloat(await live.locator('.allowance-summary .allowance-track [data-part="week"]').evaluate((e) => e.style.width));
  assert.ok(Math.abs(burst - 5.2) < 0.05, "5-hour segment is relative to the sum of every account's full 7-day window");
  assert.ok(Math.abs(week - 14) < 0.05, "7-day reserve is the remaining whole window beyond the 5-hour part");
  await live.locator(".allowance-details").click();
  assert.deepEqual(
    await live.locator(".allowance-accounts .allowance-account-value").allInnerTexts(),
    ["0% · $0", "43% · ≈$36.98", "19% · ≈$16.96", "17% · ≈$14.21"],
    "each account shows remaining whole-window value, estimating a missing weekly valuation from its plan peers",
  );
  assert.deepEqual(errors, [], "no browser page errors");
});
