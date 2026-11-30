// Run with Node's test runner and Playwright on the module path; see README.md.
// An agent's model picker listed every route to the one model as a row
// of its own under its provider: GLM-5.3-Flash three times (WorkBuddy AI,
// Qoder CN, Trae CN) when one Remote magpie serves all three. Routes of
// one model (option.modelKey, provider.ModelGroupKey) now fold under one
// row named for the model with its maker's icon; a click opens the routes,
// each with its supplier's icon. The tree holding the value set is open so
// its row keeps; a query shows matches directly, and Enter on a closed
// tree opens it. No backend: the API is faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const route = (id, label, by, icon, modelKey, maker) => ({ value: id, label, note: `${by} · via magpie`, icon, group: "Remote Magpie", ref: id, modelKey, maker });
const options = [
  route("remote-magpie/auto/glm-5.4", "GLM-5.4 · routing group", "routing group", "magpie", "glm-5-4", "zai"),
  route("remote-magpie/workbuddy-ai/glm-5.4", "GLM-5.4 · WorkBuddy AI", "WorkBuddy AI", "workbuddy-color", "glm-5-4", "zai"),
  route("remote-magpie/workbuddy-ai/glm-5.3-flash", "GLM-5.3-Flash · WorkBuddy AI", "WorkBuddy AI", "workbuddy-color", "glm-5-3-flash", "zai"),
  route("remote-magpie/qoder-cn/gfmodel", "GLM-5.3-Flash · Qoder CN", "Qoder CN", "qoder", "glm-5-3-flash", "zai"),
  route("remote-magpie/trae-cn/glm-5.3-flash", "GLM-5.3-Flash · Trae CN", "Trae CN", "trae", "glm-5-3-flash", "zai"),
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
    t.after(async () => { if (errors.length) console.log(errors); await browser.close(); });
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

    await t.test("three routes of GLM-5.3-Flash are one closed tree; other models stay", async () => {
      const page = await open("remote-magpie/qoder-cn/hmodel");
      let r = await rows(page);
      const trees = r.filter((x) => x.tree);
      assert.equal(trees.length, 2, JSON.stringify(r));
      const glmTree = trees.find((x) => x.v === "GLM-5.3-Flash");
      assert(glmTree, JSON.stringify(r));
      assert.equal(glmTree.icon, "zai");
      assert.equal(glmTree.n, "3 routes");
      assert.equal(await glm(page).getAttribute("aria-expanded"), "false");
      assert(!r.some((x) => x.route), "closed: no routes drawn");
      assert(trees.some((x) => x.v === "GLM-5.4" && x.icon === "zai"), "GLM-5.4's auto route and WorkBuddy's fold too");
      assert(r.some((x) => x.v === "HungerG · Qoder CN" && x.cur), "the value set is a row");
      // opened: the three routes, indented, each with its supplier's icon
      await glm(page).click();
      r = await rows(page);
      let routes = r.filter((x) => x.route);
      assert.equal(routes.length, 3, JSON.stringify(r));
      assert.deepEqual(routes.map((x) => x.icon), ["workbuddy-color", "qoder", "trae"]);
      assert.equal(await glm(page).getAttribute("aria-expanded"), "true");
      // the other tree stays closed
      assert.equal(await list(page).locator("li.tree[aria-expanded=false]").count(), 1, "the other tree stays closed");
      await list(page).getByText("GLM-5.3-Flash · Trae CN", { exact: true }).click();
      assert.equal(await page.locator(`${row} > .field.ag-start[data-key="model"]`).textContent(), "GLM-5.3-Flash · Trae CN");
    });

    await t.test("the tree holding the value set is open, and a query shows matches directly", async () => {
      const page = await open("remote-magpie/trae-cn/glm-5.3-flash");
      let r = await rows(page);
      assert.equal(r.filter((x) => x.route).length, 3, JSON.stringify(r));
      assert(r.some((x) => x.v === "GLM-5.3-Flash · Trae CN" && x.cur), "its row is kept");
      // a query bypasses the tree
      await page.locator("#q").fill("gfmodel");
      r = await rows(page);
      assert.deepEqual(r.filter((x) => !x.custom).map((x) => x.v), ["GLM-5.3-Flash · Qoder CN"]);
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
