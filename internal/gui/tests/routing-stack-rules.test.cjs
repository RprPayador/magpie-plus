// Verifies composable stacked routing rules and new atomic routing strategies
// in both the Routing Group Editor (preset picking, stacking, reordering ↑/↓,
// removing ×, saving) and the Routing trace view.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");

const assets = path.resolve(__dirname, "../assets");
const now = new Date();
const ago = (m) => new Date(now.getTime() - m * 60e3).toISOString();

function serve(state, lang, theme) {
  return async (request) => {
    const req = request.request();
    const url = new URL(req.url());
    const json = (data) => request.fulfill({ json: data });
    if (url.pathname === "/boot.js") return request.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"${theme}",web:true};` });
    if (url.pathname === "/wails/runtime.js") return request.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [{ id: "codex", name: "Codex", path: "/test/config.toml", fields: [] }], profiles: [], settings: { lang, theme } });
    if (url.pathname === "/api/providers") return json({
      providers: [
        { id: "workbuddy-ai", name: "WorkBuddy AI", models: ["deepseek-v4.1-flash"], enabled: true },
        { id: "trae-cn", name: "Trae CN", models: ["deepseek-v4.1-flash"], enabled: true },
      ],
      excluded: [],
      gateway: { running: true, window: true },
    });
    if (url.pathname === "/api/groups") return json({
      groups: [state.group],
      pools: [],
      models: [
        { id: "workbuddy-ai/deepseek-v4.1-flash", provider: "workbuddy-ai", model: "deepseek-v4.1-flash", name: "WorkBuddy AI / deepseek-v4.1-flash", free: true },
        { id: "trae-cn/deepseek-v4.1-flash", provider: "trae-cn", model: "deepseek-v4.1-flash", name: "Trae CN / deepseek-v4.1-flash" },
      ],
    });
    if (url.pathname === "/api/groups/save") {
      const body = req.postDataJSON();
      state.saved = body;
      state.group = { ...state.group, routing: body.routing };
      return json({
        groups: [state.group],
        pools: [],
        models: [
          { id: "workbuddy-ai/deepseek-v4.1-flash", provider: "workbuddy-ai", model: "deepseek-v4.1-flash", name: "WorkBuddy AI / deepseek-v4.1-flash", free: true },
          { id: "trae-cn/deepseek-v4.1-flash", provider: "trae-cn", model: "deepseek-v4.1-flash", name: "Trae CN / deepseek-v4.1-flash" },
        ],
      });
    }
    if (url.pathname === "/api/gateway/trace") {
      if (url.searchParams.get("wait")) return new Promise(() => {});
      return json({
        mine: true,
        now: now.toISOString(),
        seq: 1,
        totals: { requests: 1 },
        routes: [{
          id: 1, seq: 1, time: ago(1), agent: "codex", model: "auto/deepseek-v4.1-flash", provider: "workbuddy-ai",
          done: true, status: 200, ms: 420, tokens: 800,
          order: [
            { id: "workbuddy-ai#wb", provider: "workbuddy-ai", name: "WorkBuddy AI", who: "wb@example.com", kind: "account", model: "deepseek-v4.1-flash", routing: "free+expiring+credit-cheap", modelFree: true, decidingRule: "free", known: false },
            { id: "trae-cn#tc", provider: "trae-cn", name: "Trae CN", who: "tc@example.com", kind: "account", model: "deepseek-v4.1-flash", routing: "free+expiring+credit-cheap", freePlan: true, known: true, used: 20 },
          ],
          tries: state.failover ? [
            { id: "workbuddy-ai#wb", model: "deepseek-v4.1-flash", start: ago(1), done: true, status: 429, fail: "quota" },
            { id: "trae-cn#tc", model: "deepseek-v4.1-flash", start: ago(1), done: true, status: 200, ms: 420 },
          ] : [{ id: "workbuddy-ai#wb", model: "deepseek-v4.1-flash", start: ago(1), done: true, status: 200, ms: 420 }],
        }],
      });
    }
    if (url.pathname === "/api/gateway/history") return json({ cut: false, days: [], routes: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    await request.fulfill({ body: await fs.readFile(file), contentType });
  };
}

const browserType = process.env.BROWSER || "chromium";
for (const [lang, theme, width] of [["en", "light", 1120], ["zh", "dark", 740], ["zh-TW", "light", 740], ["ja", "dark", 740], ["de", "light", 420]]) {
  test(`${browserType} ${lang}: stack editor, quick menu and keyboard focus`, async (t) => {
    const browser = await require("playwright")[browserType].launch(browserType === "chromium" ? { channel: "chromium" } : {});
    t.after(() => browser.close());
    const page = await browser.newPage({ viewport: { width, height: 1000 }, reducedMotion: "reduce" });
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const state = { group: { id: "auto-flash", name: "Auto Flash", ready: true, routing: "free",
      members: ["workbuddy-ai/deepseek-v4.1-flash", "trae-cn/deepseek-v4.1-flash"] } };
    await page.route("**/*", serve(state, lang, theme));
    await page.goto("http://magpie.test/?view=groups");
    const card = page.locator('.rt-group[data-id="auto-flash"]');
    await card.waitFor();
    await card.locator(".rt-groute").click();
    const quick = page.locator('[role="menuitemradio"]');
    await quick.first().waitFor();
    assert.equal(await quick.count(), 18); // Quota first, 13 strategies, Manual, three presets
    await page.keyboard.press("Escape");
    await card.click();
    const box = page.locator(".rt-stack-box");
    await box.waitFor();
    const preset = (id) => box.locator(`[data-preset="${id}"]`);
    const row = (id) => box.locator(`[data-rule="${id}"]`);
    const button = (id, op) => row(id).locator(`[data-op="${op}"]`);
    const add = (id) => box.locator(`[data-add-rule="${id}"]`);
    const chain = () => box.locator("[data-rule]").evaluateAll((els) => els.map((e) => e.dataset.rule));
    const focus = () => page.evaluate(() => [document.activeElement.closest("[data-rule]")?.dataset.rule, document.activeElement.dataset.op]);
    assert.equal(await box.locator("[data-preset]").count(), 17);
    assert.equal(await preset("").isVisible(), true);
    assert.equal(await preset("free-cheap").isVisible(), true);
    assert.equal(await preset("free").getAttribute("aria-pressed"), "true");
    await preset("").click();
    await page.locator('.rt-gedit [data-seg="manual"]').click();
    await page.locator('.rt-gedit [data-seg="stack"]').click();
    assert.equal(await preset("").getAttribute("aria-pressed"), "true");
    assert.deepEqual(await chain(), ["smart"]);

    const start = "free+expiring+credit-cheap";
    await preset(start).click();
    assert.match(await row("expiring").locator(".rt-stack-name").innerText(), /^2\. /);
    assert.equal(await preset(start).getAttribute("aria-pressed"), "true");
    await add("rotate").focus();
    await page.keyboard.press("Enter");
    assert.deepEqual(await focus(), ["rotate", "rm"]);
    assert.equal(await button("rotate", "up").isDisabled(), true);
    assert.equal(await add("fast").count(), 0);
    await page.locator(".rt-gedit .rot-wrap").waitFor({ state: "visible" });
    assert.equal(await page.locator(".rt-gedit .sink-wrap").isVisible(), false);
    await page.keyboard.press("Enter");
    assert.deepEqual(await focus(), ["credit-cheap", "rm"]);
    assert.equal(await page.locator(".rt-gedit .sink-wrap").isVisible(), true);
    await button("credit-cheap", "up").focus();
    await page.keyboard.press("Enter");
    assert.deepEqual(await focus(), ["credit-cheap", "up"]);
    await add("fast").press("Enter");
    assert.deepEqual(await chain(), ["free", "credit-cheap", "expiring", "fast"]);
    assert.equal(await box.evaluate((e) => e.scrollWidth <= e.clientWidth + 1), true);
    assert.deepEqual(await page.evaluate(() => [window.routingRules.parse("rotate+free"), window.routingRules.parse("free++fast")]), [null, null]);
    await page.locator(".rt-gedit button.primary, .view-foot button.primary").first().click();
    await page.waitForFunction(() => !document.querySelector(".rt-gedit"));
    assert.equal(state.saved?.routing, "free+credit-cheap+expiring+fast");
    assert.deepEqual(errors, []);
  });
}

test(`${browserType}: stack trace names the deciding rule and the paid fallback`, async (t) => {
  const browser = await require("playwright")[browserType].launch(browserType === "chromium" ? { channel: "chromium" } : {});
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 1120, height: 1000 } });
  const errors = [], state = { group: {}, failover: false };
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/*", serve(state, "en", "light"));
  const why = page.locator(".rt-steps li.why").first();
  for (const failover of [false, true]) {
    state.failover = failover;
    await page.goto("http://magpie.test/?view=routing");
    await page.locator(".rt-req").first().click();
    await why.waitFor();
    const text = await why.textContent();
    if (failover) {
      assert.match(text, /tc@example.com.*answered after an earlier route failed/);
      assert.doesNotMatch(text, /Free first|Free plan first/);
    } else assert.match(text, /Free first put.*wb@example.com.*first/);
  }
  const summary = await page.evaluate(() => {
    const order = ["a", "b"].map((id) => ({ id, name: "Office", kind: "provider", routing: "free+usage+order", decidingRule: "usage" }));
    const tries = [{ id: "a", status: 429, fail: "quota", done: true }, { id: "b", status: 200, done: true }];
    const describe = (extra) => window.usageRouteSummary({ order, tries, done: true, ...extra });
    return [describe({}), describe({ pinned: "a", order: order.slice(0, 1), tries: tries.slice(0, 1) }),
      describe({ group: { routing: "manual" } }), describe({ order: null, tries: null, model: "demo" }),
      describe({ tries: [{ id: "a", status: 200, done: false }] }), window.usageRouteSummary(null),
      describe({ affinity: { why: "strict", last: "b", main: order[0] } })];
  });
  assert.match(summary[0].policy, /Free first → .* put Office #1 first/);
  assert.match(summary[0].attempts, /#1.*429.*→.*#2/);
  assert.equal(summary[0].answer, "Office #2");
  assert.match(summary[1].policy, /Only the pinned account/);
  assert.equal(summary[1].answer, undefined);
  assert.equal(summary[2].policy, "Manual");
  assert.match(summary[3].policy, /Nothing could take demo/);
  assert.equal(summary[4].answer, undefined);
  assert.deepEqual(summary[5], {});
  assert.match(summary[6].policy, /Strict/);
  assert.deepEqual(errors, []);
});
