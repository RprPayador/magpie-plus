// Run with Node's test runner and Playwright on the module path; see README.md.
// An agent's model list (the Agents page's "{agent}'s model list") drew every
// route to the one model as a row of its own: GLM-5.3-Flash under Remote
// Magpie three times (its routing group, WorkBuddy AI, Qoder CN). Routes of
// one model (model.modelKey) now fold under one row named for the model
// with its maker's icon; a click opens the routes, each ticked on its own,
// including models on a single route. The API is faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const ROUTING = "Routing groups";
const list = [
  { id: "remote-magpie/auto/glm-5.4", name: "GLM-5.4", group: "Remote Magpie", icons: ["zai"], context: 1e6, modelKey: "glm-5-4", maker: "zai", group2: ROUTING },
  { id: "remote-magpie/auto/hy4", name: "Hy4", group: "Remote Magpie", icons: ["hunyuan-color"], context: 960e3, modelKey: "hy4", maker: "hunyuan-color", group2: ROUTING },
  { id: "remote-magpie/auto/glm-5.3-flash", name: "GLM-5.3-Flash · routing group", group: ROUTING, routeIcon: "magpie", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/workbuddy-ai/glm-5.3-flash", name: "GLM-5.3-Flash", group: "Remote Magpie", icon: "workbuddy-color", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/qoder-cn/gfmodel", name: "GLM-5.3-Flash", group: "Remote Magpie", icon: "qoder", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/trae-cn/glm-5.3-flash", name: "GLM-5.3-Flash", group: "Remote Magpie", icon: "trae", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/qoder-cn/hmodel", name: "HungerG", group: "Remote Magpie", icon: "qoder", logo: "hunyuan-color", context: 1e6, modelKey: "hunyuan-h", maker: "hunyuan-color" },
];
// the catalog as the API tells it: a routing group's rows sit under
// "Routing groups" with their providers' icons, the rest under the provider
for (const m of list) if (m.group2 === ROUTING) { m.group = ROUTING; delete m.group2; }
const count = () => {
  const on = list.filter((m) => !m.hidden);
  return { shown: on.length, listed: list.length, names: on.map((m) => m.name).slice(0, 3) };
};
const state = () => ({
  agents: [{
    id: "claude-desktop", name: "Claude Desktop", path: "/test/claude_desktop_config.json", icon: "claude-color", wired: true,
    fields: [{ key: "provider", label: "provider", value: "magpie", options: [{ value: "magpie", label: "magpie", icon: "magpie" }] }],
    models: count(),
  }],
  profiles: [], settings: { lang: "en", theme: "light" },
});

const serve = async (route) => {
  const req = route.request(), url = new URL(req.url());
  const json = (data) => route.fulfill({ json: data });
  if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"en",theme:"light",web:true};` });
  if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
  if (url.pathname === "/api/state") return json(state());
  if (url.pathname.startsWith("/api/agent-models/")) {
    if (req.method() === "POST") {
      const { hidden } = req.postDataJSON();
      for (const m of list) m.hidden = hidden.includes(m.id);
      return json({ models: list, count: count() });
    }
    return json({ models: list });
  }
  if (url.pathname === "/api/groups") return json({ groups: [] });
  if (url.pathname === "/api/agents/cli") return json({ agents: {}, pending: false });
  if (url.pathname === "/api/providers") return json({ providers: [], gateway: { running: true, window: true } });
  if (url.pathname === "/api/plugins") return json({ plugins: [] });
  if (url.pathname.startsWith("/api/")) return json({});
  const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
  const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
  await route.fulfill({ body: await fs.readFile(file), contentType });
};

// the list's rows as drawn: a tree's name and count, its routes' names and
// ticks, in order
const drawn = (page) => page.locator(".am-pop:not(.leaving) .am-list .am-mr").evaluateAll((rs) => rs.map((r) => ({
  tree: r.classList.contains("am-tree"), open: r.classList.contains("open"), route: r.classList.contains("tree-route"),
  n: r.querySelector(".n")?.textContent || "", icon: r.querySelector("[data-icon]")?.dataset.icon,
})));

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(`${engine}: an agent's model list folds routes of one model under its name`, async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    const page = await browser.newPage({ viewport: { width: 1100, height: 760 } });
    page.setDefaultTimeout(5000);
    page.setDefaultNavigationTimeout(60000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", serve);
    t.after(() => browser.close());
    await page.goto("http://magpie.test/");
    await page.locator('.row.agent[data-id="claude-desktop"] > .ag-menu').click();
    const pop = page.locator(".am-pop:not(.leaving)");
    await pop.waitFor();

    await t.test("each model has one closed tree, even with a single route", async () => {
      const rows = await drawn(page);
      const tree = rows.filter((r) => r.tree);
      assert.deepEqual(tree.map((r) => r.n), ["GLM-5.4", "Hy4", "GLM-5.3-Flash", "HungerG"]);
      assert.ok(tree.every((r) => !r.open));
      assert.equal(rows.filter((r) => r.route).length, 0, "no route shown while folded");
      await pop.locator('.am-tree[data-model-key="hy4"]').click();
      assert.deepEqual((await drawn(page)).filter((r) => r.route).map((r) => r.n), ["remote-magpie/auto/hy4"]);
      await pop.locator('.am-tree[data-model-key="hy4"]').click();
    });

    await t.test("the tree opens routes from different providers and saves a single route's visibility", async () => {
      const tree = pop.locator('.am-tree[data-model-key="glm-5-3-flash"]');
      await tree.click();
      const routes = (await drawn(page)).filter((r) => r.route);
      assert.deepEqual(routes.map((r) => r.n), list.filter((m) => m.modelKey === "glm-5-3-flash").map((m) => m.id));
      assert.deepEqual(routes.map((r) => r.icon), ["magpie", "workbuddy-color", "qoder", "trae"]);
      const supplierId = "remote-magpie/qoder-cn/gfmodel";
      const saved = page.waitForResponse((res) => res.url().includes("/api/agent-models/") && res.request().method() === "POST");
      const supplier = pop.getByRole("menuitemcheckbox", { name: new RegExp(supplierId) });
      await supplier.click();
      assert.deepEqual((await (await saved).json()).models.filter((m) => m.hidden).map((m) => m.id), [supplierId]);
      const restored = page.waitForResponse((res) => res.url().includes("/api/agent-models/") && res.request().method() === "POST");
      await supplier.click();
      assert.ok((await (await restored).json()).models.every((m) => !m.hidden));
      await tree.locator(".n").click();
      assert.equal((await drawn(page)).filter((r) => r.route).length, 0);
    });

    assert.deepEqual(errors, []);
  });
}
