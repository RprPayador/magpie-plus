// Run with Node's test runner and Playwright on the module path; see README.md.
// An agent's model picker listed every route to the one model as a row
// of its own under its provider: GLM-5.3-Flash three times (WorkBuddy AI,
// Qoder CN, Trae CN) when one Remote magpie serves all three. Routes of
// one model (option.modelKey, provider.ModelGroupKey) now fold under one
// row named for the model with its maker's icon; a click opens the routes,
// each with its supplier's icon. A known single route is expandable too. The tree holding the value set is open so
// its row keeps; a query shows matches directly, and Enter on a closed
// tree opens it. No backend: the API is faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { fixture } = require("./fixtures/caller-keys.cjs");
const reader = require("./reader.cjs");

const assets = path.resolve(__dirname, "../assets");
const route = (id, label, by, icon, modelKey, maker) => ({ value: id, label, note: `${by} · via magpie`, icon, group: "Remote Magpie", ref: id, modelKey, maker });
const options = [
  route("remote-magpie/auto/glm-5.4", "GLM-5.4", "Remote Magpie", "magpie", "glm-5-4", "zhipu-color"),
  route("remote-magpie/workbuddy-ai/glm-5.4", "GLM-5.4 · WorkBuddy AI", "WorkBuddy AI", "workbuddy-color", "glm-5-4", "zhipu-color"),
  route("remote-magpie/workbuddy-ai/glm-5.3-flash", "GLM-5.3-Flash · WorkBuddy AI", "WorkBuddy AI", "workbuddy-color", "glm-5-3-flash", "zhipu-color"),
  route("remote-magpie/qoder-cn/gfmodel", "GLM-5.3-Flash · Qoder CN", "Qoder CN", "qoder", "glm-5-3-flash", "zhipu-color"),
  route("remote-magpie/trae-cn/glm-5.3-flash", "GLM-5.3-Flash · Trae CN", "Trae CN", "trae", "glm-5-3-flash", "zhipu-color"),
  route("remote-magpie/qoder-cn/hmodel", "HungerG · Qoder CN", "Qoder CN", "qoder", "hunyuan-h", "hunyuan-color"),
];
const state = (value) => ({
  agents: [{ id: "codex", name: "Codex", icon: "openai", path: "/test/settings.json", wired: true,
    fields: [{ key: "model", label: "model", value, options }] }],
  profiles: [],
});

function server(lang, value) {
  let cur = state(value);
  return async (r) => {
    const req = r.request(), url = new URL(req.url());
    if (url.pathname === "/boot.js") return r.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:true};` });
    if (url.pathname === "/wails/runtime.js") return r.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return r.fulfill({ json: { ...cur, settings: { lang, theme: "light" } } });
    if (url.pathname === "/api/set") {
      cur = state(req.postDataJSON().value);
      return r.fulfill({ json: { ...cur, settings: { lang, theme: "light" } } });
    }
    if (url.pathname === "/api/usage/quotas") return r.fulfill({ json: [] });
    if (url.pathname === "/api/groups") return r.fulfill({ json: { groups: [] } });
    if (url.pathname === "/api/agents/cli") return r.fulfill({ json: { agents: {}, pending: false } });
    if (url.pathname === "/api/providers") return r.fulfill({ json: { providers: [], gateway: { running: true } } });
    if (url.pathname.startsWith("/api/")) return r.fulfill({ json: {} });
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    await r.fulfill({ body: await fs.readFile(file), contentType });
  };
}

const row = '.row.agent[data-id="codex"]';
const rows = (page) => page.locator("#list li:not(.group)").evaluateAll((ls) => ls.map((l) => ({
  v: l.querySelector(".v")?.textContent, n: l.querySelector(".n")?.textContent || "", icon: l.querySelector("[data-icon]")?.dataset.icon,
  tree: l.classList.contains("tree"), route: l.classList.contains("tree-route"), cur: l.classList.contains("cur"), custom: l.classList.contains("custom"),
})));

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(engine + ": an agent's picker folds routes of one model under its name", async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    const errors = [];
    t.after(async () => { await browser.close(); assert.deepEqual(errors, []); });
    const open = async (value) => {
      const page = await browser.newPage({ viewport: { width: 980, height: 640 } });
      page.setDefaultTimeout(5000);
      page.setDefaultNavigationTimeout(60000);
      page.on("pageerror", (e) => errors.push(e.message));
      await page.route("**/*", server("en", value));
      await page.goto("http://magpie.test/");
      await page.locator(row).waitFor();
      await page.locator(`${row} > .field.ag-start[data-key="model"]`).click();
      await page.locator("#pop:not([hidden]) #list li").first().waitFor();
      await page.waitForTimeout(400);
      return page;
    };
    const list = (page) => page.locator("#list");
    const glm = (page) => list(page).locator("li.tree").filter({ hasText: "GLM-5.3-Flash" });

    await t.test("three routes of GLM-5.3-Flash are one closed tree; every known model is a tree", async () => {
      const page = await open("");
      let r = await rows(page);
      assert(!r.some((x) => x.v.includes("Routing groups")), "remote routes stay behind the remote provider");
      const trees = r.filter((x) => x.tree);
      assert.equal(trees.length, 3, JSON.stringify(r));
      const glmTree = trees.find((x) => x.v === "GLM-5.3-Flash");
      assert(glmTree, JSON.stringify(r));
      assert.equal(glmTree.icon, "zhipu-color");
      assert.equal(glmTree.n, "3 routes");
      assert.equal(await glm(page).getAttribute("aria-expanded"), "false");
      assert(!r.some((x) => x.route), "closed: no routes drawn");
      assert(trees.some((x) => x.v === "GLM-5.4" && x.icon === "zhipu-color"), "GLM-5.4's auto route and WorkBuddy's fold too");
      assert(r.some((x) => x.v === "HungerG" && x.tree), "the one known route is a tree");
      // opened: the three routes, indented, each with its supplier's icon
      await glm(page).click();
      r = await rows(page);
      let routes = r.filter((x) => x.route);
      assert.equal(routes.length, 3, JSON.stringify(r));
      assert.deepEqual(routes.map((x) => x.icon), ["workbuddy-color", "qoder", "trae"]);
      assert.equal(await glm(page).getAttribute("aria-expanded"), "true");
      // the other tree stays closed
      assert.equal(await list(page).locator("li.tree[aria-expanded=false]").count(), 2, "the other trees stay closed");
      await list(page).getByText("GLM-5.3-Flash · Trae CN", { exact: true }).click();
      assert.equal(await page.locator(`${row} > .field.ag-start[data-key="model"]`).textContent(), "GLM-5.3-Flash · Trae CN");
    });

    await t.test("the selected tree opens, and search keeps matching routes under the model", async () => {
      const page = await open("remote-magpie/trae-cn/glm-5.3-flash");
      let r = await rows(page);
      assert.equal(r.filter((x) => x.route).length, 3, JSON.stringify(r));
      assert(r.some((x) => x.v === "GLM-5.3-Flash · Trae CN" && x.cur), "its row is kept");
      await page.locator("#q").fill("gfmodel");
      r = await rows(page);
      assert.deepEqual(r.filter((x) => !x.custom).map((x) => x.v), ["GLM-5.3-Flash", "GLM-5.3-Flash · Qoder CN"]);
      await page.locator("#q").fill("");
      r = await rows(page);
      assert.equal(r.filter((x) => x.route).length, 3, "open state kept through a query");
      // closed, then Enter on it opens
      await glm(page).click();
      assert.equal((await rows(page)).filter((x) => x.route).length, 0);
      await page.locator("#q").press("ArrowDown");
      await page.locator("#q").press("ArrowUp");
      await glm(page).hover();
      await page.keyboard.press("Enter");
      assert.equal((await rows(page)).filter((x) => x.route).length, 3);
    });
  });
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(engine + ": gateway-key permissions and limits share model trees", async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    t.after(() => browser.close());
    const page = await browser.newPage({ viewport: { width: 760, height: 900 }, reducedMotion: "reduce" });
    const errors = [], events = [];
    page.on("pageerror", (e) => errors.push(e.message));
    t.after(() => assert.deepEqual(errors, []));
    page.setDefaultTimeout(10000);
    const key = "laptop", a = "qoder-cn/gfmodel", b = "zhipu/glm-5.3-flash";
    const base = fixture("en", "dark", events, { lan: true, limits: {
      [key]: { models: [a], limit: { period: "month", cost: 20, models: [a] },
        used: { period: "month", start: new Date(Date.now() - 864e5).toISOString(), reset: new Date(Date.now() + 864e5).toISOString(), calls: 8, tokens: 300000, cost: 4, costLimit: 20, tokensLeft: 0, costLeft: 16, spent: false, models: [a] } },
    } });
    const models = [
      { id: a, name: "GLM-5.3-Flash", provider: "qoder-cn", providerName: "Qoder CN", icon: "qoder" },
      { id: b, name: "GLM-5.3-Flash", provider: "zhipu", providerName: "Zhipu", icon: "zhipu-color" },
    ].map((m) => ({ ...m, modelKey: "glm-5-3-flash", modelName: m.name, maker: "zhipu-color" }));
    await page.route("**/*", (r) => new URL(r.request().url()).pathname === "/api/caller-keys/models"
      ? r.fulfill({ json: { models, accounts: [], groups: [] } }) : base(r));
    await page.goto("http://magpie.test/?view=gateway");
    const row = page.locator('#gatewayKeys .acc[data-key="laptop"]');
    const menu = page.locator(".proto-menu");
    const parent = menu.locator(".pm-model-tree");
    await reader.click(page, row.getByRole("button", { name: "Models this key may use", exact: true }));
    await parent.waitFor();
    assert.equal(await parent.getAttribute("aria-checked"), "mixed");
    const changed = page.waitForRequest((r) => r.url().endsWith("/caller-keys/models-key"));
    await reader.click(page, parent);
    assert.equal(await parent.getAttribute("aria-checked"), "true");
    await page.keyboard.press("Escape");
    assert.deepEqual((await changed).postDataJSON().models, [a, b]);
    await reader.click(page, row.locator(".amodels.limit"));
    const editor = row.locator(".key-limit-ed");
    await reader.click(page, editor.getByRole("button", { name: "Models this limit counts", exact: true }));
    assert.equal(await parent.getAttribute("aria-checked"), "mixed");
    await menu.locator(".sc-q").fill("gfmodel");
    assert.equal(await menu.locator(".pm-model-route:visible").count(), 1);
    await reader.click(page, parent);
    assert.equal(await parent.getAttribute("aria-checked"), "true");
    await page.keyboard.press("Escape");
    assert.match(await editor.getByRole("button", { name: "Models this limit counts", exact: true }).textContent(), /2 models/);
    assert.equal(await page.evaluate(() => document.scrollingElement.scrollWidth <= innerWidth), true);
    assert.deepEqual(errors, []);
  });
}
