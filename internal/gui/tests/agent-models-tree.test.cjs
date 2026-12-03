// Run with Node's test runner and Playwright on the module path; see README.md.
// An agent's model list (the Agents page's "{agent}'s model list") drew every
// route to the one model as a row of its own: GLM-5.3-Flash under Remote
// Magpie four times (its automatic route, WorkBuddy AI, Qoder CN, Trae CN). Routes of
// one model (model.modelKey) now fold under one row named for the model
// with its maker's icon; a click opens the direct routes, each ticked on
// its own, and the tree's tick shows or hides every route at once. Local
// routing groups are absent. No backend: the API is faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const list = [
  { id: "remote-magpie/auto/glm-5.4", name: "GLM-5.4", group: "Remote Magpie", icon: "magpie", context: 1e6, modelKey: "glm-5-4", maker: "zai" },
  { id: "remote-magpie/auto/hy4", name: "Hy4", group: "Remote Magpie", icon: "magpie", context: 960e3, modelKey: "hy4", maker: "hunyuan-color" },
  { id: "remote-magpie/auto/glm-5.3-flash", name: "GLM-5.3-Flash", group: "Remote Magpie", icon: "magpie", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/workbuddy-ai/glm-5.3-flash", name: "GLM-5.3-Flash", group: "WorkBuddy AI", icon: "workbuddy-color", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/qoder-cn/gfmodel", name: "GLM-5.3-Flash", group: "Qoder CN", icon: "qoder", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/trae-cn/glm-5.3-flash", name: "GLM-5.3-Flash", group: "Remote Magpie", icon: "trae", logo: "zai", context: 1e6, modelKey: "glm-5-3-flash", maker: "zai" },
  { id: "remote-magpie/qoder-cn/hmodel", name: "HungerG", group: "Remote Magpie", icon: "qoder", logo: "hunyuan-color", context: 1e6, modelKey: "hunyuan-h", maker: "hunyuan-color" },
];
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
  n: r.querySelector(".n")?.textContent || "", via: r.querySelector(".am-via")?.textContent || "",
  off: r.classList.contains("off"), routes: r.querySelector(".x")?.textContent || "",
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

    await t.test("Tencent and Zhipu aliases have their maker categories", async () => {
      const makers = await page.evaluate(() => window.makerGroups([
        { name: "Hy4", maker: "hunyuan-color" },
        { name: "GLM-5.4", maker: "zai" },
      ]).map(({ key, label }) => [key, label]));
      assert.deepEqual(makers, [["zhipu-color", "Zhipu"], ["hunyuan-color", "Tencent Hunyuan"]]);
    });

    await t.test("each known model is one closed tree, without duplicate route rows", async () => {
      const rows = await drawn(page);
      const tree = rows.filter((r) => r.tree);
      assert.equal(tree.length, 4, "one tree per model");
      assert.equal(tree.find((r) => r.n === "GLM-5.3-Flash").routes, "4 routes");
      assert.ok(tree.every((r) => !r.open));
      assert.equal(rows.filter((r) => r.route).length, 0, "no route shown while folded");
    });

    await t.test("disclosure opens four routes and the parent toggles them all", async () => {
      const tree = pop.locator(".am-tree", { hasText: "GLM-5.3-Flash" });
      const disclosure = tree.locator("..").locator(".pm-tree-toggle");
      await disclosure.click();
      let rows = await drawn(page);
      const routes = rows.filter((r) => r.route);
      assert.equal(routes.length, 4);
      assert.ok(routes.every((r) => r.n.startsWith("GLM-5.3-Flash")));
      assert.ok(routes.some((r) => r.via === "Remote Magpie"), "the remote direct route named");
      assert.ok(routes.some((r) => r.via === "Qoder CN"), "the provider's route named");
      assert.equal(rows.find((r) => r.tree && r.n === "GLM-5.3-Flash").open, true);
      // the tick: every route off in one click, and on again
      await tree.click();
      rows = await drawn(page);
      assert.ok(rows.filter((r) => r.route).every((r) => r.off), "all off");
      assert.equal(list.filter((m) => m.hidden).length, 4);
      await tree.click();
      await page.waitForTimeout(100);
      assert.equal(list.filter((m) => m.hidden).length, 0, "all on again: " + JSON.stringify(await drawn(page)));
      // one route on its own
      await pop.locator(".am-mr.tree-route").nth(1).click();
      assert.equal(await tree.getAttribute("aria-checked"), "mixed");
      assert.equal(list.filter((m) => m.hidden).length, 1);
      await pop.locator(".am-mr.tree-route").nth(1).click();
      // a click on the name folds them away
      await tree.locator("..").locator(".pm-tree-toggle").click();
      assert.equal((await drawn(page)).filter((r) => r.route).length, 0);
    });

    assert.deepEqual(errors, []);
  });
}
