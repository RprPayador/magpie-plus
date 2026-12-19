// Sessions keep source-qualified groups separate from actual paths used by
// actions. Preferences select only a workspace recorded by the session.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const assets = path.resolve(__dirname, "../assets");
const at = new Date(Date.now() - 3600e3).toISOString();
const session = (agent, id, extra = {}) => ({ agent, id, title: id, cwd: "/work/project", start: at, last: at,
  models: [], messages: 2, files: 1, size: 100, deletable: true, ...extra });

async function setup(t, engine, lang, agent, sessions, preferredWorkspaces = "", trash = []) {
  const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 1000, height: 750 }, reducedMotion: "reduce" });
  page.setDefaultTimeout(5000);
  const calls = [], errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.route("**/*", async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: "window.bootPrefs = " + JSON.stringify({ lang, theme: "light", web: true, pluginConfig: { sessions: { preferredWorkspaces } } }) });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings: { lang, theme: "light" } });
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/groups") return json({ groups: [] });
    if (url.pathname === "/api/providers") return json({ providers: [], presets: [], excluded: [], gateway: { running: true, window: true } });
    if (url.pathname === "/api/sessions/manage") return json({ agent, agents: [{ agent, count: sessions.length, deletable: true, name: agent, icon: "claude" }], sessions, home: "C:\\Users\\me", terminal: false, trash, trashDir: "C:\\trash" });
    if (url.pathname === "/api/sessions/relocate-claude") {
      const body = req.postDataJSON(); calls.push(body);
      return json({ ...body, sessions: 1, files: 1, bytes: 100, token: "preview" });
    }
    if (url.pathname === "/api/sessions/delete") {
      const body = req.postDataJSON(); calls.push(body);
      sessions = sessions.filter((s) => !body.ids.includes(s.id));
      return json({ deleted: body.ids, refused: [] });
    }
    if (url.pathname === "/api/sessions/purge") {
      const body = req.postDataJSON(); calls.push(body);
      const purged = body.all ? trash.map((x) => x.key) : body.keys;
      trash = trash.filter((x) => !purged.includes(x.key));
      return json({ purged, refused: [] });
    }
    if (url.pathname === "/api/sessions/search") return json({ hits: [], searched: sessions.length, total: sessions.length });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  });
  await page.goto("http://magpie.test/?view=providers");
  await page.evaluate(() => show("sessions"));
  const view = page.locator("#view-sessions");
  await view.locator(".row.sm-folder").first().waitFor();
  const tr = (key) => page.evaluate((key) => t(key), key);
  return { page, view, calls, tr };
}

test("Sessions source and workspace labels are translated in every supported locale", async () => {
  let strings;
  const script = await fs.readFile(path.join(assets, "plugins/sessions/i18n.js"), "utf8");
  require("node:vm").runInNewContext(script, { magpie: { strings: (value) => { strings = value; } } });
  const shared = await fs.readFile(path.join(assets, "i18n.js"), "utf8");
  const common = require("node:vm").runInNewContext(shared + "\nI18N");
  const keys = ["Windows", "Workspaces", "Preferred workspaces", "Workspace paths in preference order, one per line. Use the first path recorded by the session; otherwise keep its original folder."];
  for (const lang of ["zh", "zh-TW", "ja", "de"]) {
    for (const key of keys) {
      assert.ok(common[lang][key] || strings[lang][key], `${lang}: ${key}`);
      assert.ok(!(key in common[lang] && key in strings[lang]), `duplicate ${lang}: ${key}`);
    }
  }
});

for (const engine of process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"]) {
  test(`${engine}: Sessions confirms single and bulk permanent deletion`, async (t) => {
    const trash = Array.from({ length: 7 }, (_, i) => ({
      id: `session-${i}`, title: `Trashed session ${i}`, key: `key-${i}`, deleted: at, size: 100, icon: "claude",
    }));
    const { page, view, calls } = await setup(t, engine, "en", "claude", [session("claude", "kept")], "", trash);
    await view.locator(".sm-trash-btn").click();
    const modal = page.locator("#modal .sm-ask-purge");
    await view.locator(".sm-trash .row").filter({ hasText: "Trashed session 0" })
      .getByRole("button", { name: "Delete forever", exact: true }).click();
    await modal.getByText("Delete this session forever?", { exact: true }).waitFor();
    assert.deepEqual(await modal.locator("li").allTextContents(), ["Trashed session 0"]);
    assert.deepEqual(calls, []);
    await modal.getByRole("button", { name: "Delete forever", exact: true }).click();
    await view.getByText("Trashed session 0", { exact: true }).waitFor({ state: "detached" });

    await view.getByRole("button", { name: "Empty trash", exact: true }).click();
    await modal.getByText("Empty magpie's trash?", { exact: true }).waitFor();
    assert.equal(await modal.locator("li.more").textContent(), "+1 more");
    assert.deepEqual(calls, [{ keys: ["key-0"] }]);
    await modal.getByRole("button", { name: "Empty trash", exact: true }).click();
    await view.getByText("Trash is empty", { exact: true }).waitFor();
    assert.deepEqual(calls, [{ keys: ["key-0"] }, { all: true }]);
  });

  for (const lang of ["en", "zh"]) {
    for (const agent of ["pi", "claude"]) {
      test(`${engine} ${lang} ${agent}: Windows and WSL groups, badges, search and actual action paths`, async (t) => {
        const sessions = [session(agent, "local"), session(agent, "ubuntu", { wsl: "Ubuntu" }), session(agent, "debian", { wsl: "Debian" })];
        const { page, view, calls, tr } = await setup(t, engine, lang, agent, sessions);
        const groups = view.locator(".sm-group");
        assert.deepEqual(await groups.locator(".fold .name").allTextContents(), ["project · Windows", "project · WSL Ubuntu", "project · WSL Debian"]);
        for (const group of await groups.all()) {
          assert.equal(await group.locator(".sm-folder").getAttribute("title"), "/work/project");
          const fold = group.locator(".sm-folder .fold");
          if (await fold.getAttribute("aria-expanded") === "false") await fold.click();
        }
        assert.equal(await view.locator('[data-id="local"] .badge.sm-source').textContent(), "Windows");
        assert.equal(await view.locator('[data-id="ubuntu"] .badge.wsl').textContent(), "WSL Ubuntu");
        assert.equal(await view.locator('[data-id="debian"] .badge.wsl').textContent(), "WSL Debian");
        if (agent === "claude") {
          await groups.nth(1).locator(".sm-folder-more").click();
          await page.getByRole("menuitem", { name: await tr("Relocate project"), exact: true }).click();
          const modal = page.locator("#modal");
          await modal.locator("input").fill("/work/new-project");
          await modal.getByRole("button", { name: await tr("Preview relocation"), exact: true }).click();
          await page.waitForFunction(() => document.querySelector("#modal")?.textContent.includes("100"));
          assert.deepEqual(calls[0], { from: "/work/project", to: "/work/new-project", wsl: "Ubuntu", token: "" });
          await page.keyboard.press("Escape");
        }
        const search = view.locator('input[type="search"]');
        await search.fill("WSL Debian");
        await search.press("Enter");
        await view.locator('[data-id="debian"]').waitFor();
        assert.equal(await view.locator(".row.sm-sess").count(), 1);
        await search.fill("Windows");
        await search.press("Enter");
        await view.locator('[data-id="local"]').waitFor();
        assert.equal(await view.locator(".row.sm-sess").count(), 1);
      });
    }

    test(`${engine} ${lang}: a parent from another source cannot capture a child`, async (t) => {
      const { view } = await setup(t, engine, lang, "agy", [session("agy", "parent"), session("agy", "child", { wsl: "Ubuntu", role: "subagent", parent_session: "parent" })]);
      assert.deepEqual(await view.locator(".sm-folder .fold .name").allTextContents(), ["project · Windows", "project · WSL Ubuntu"]);
      await view.locator(".sm-folder .fold").nth(1).click();
      assert.equal(await view.locator('.sm-group > .sm-item > .row.sm-sess[data-id="child"]').count(), 1);
    });

    test(`${engine} ${lang}: copied native IDs name every source without duplicate rows`, async (t) => {
      const { view } = await setup(t, engine, lang, "claude", [session("claude", "copied", { sources: ["", "Ubuntu"] })]);
      assert.deepEqual(await view.locator(".sm-folder .fold .name").allTextContents(), ["project · Windows + WSL Ubuntu"]);
      assert.equal(await view.locator(".row.sm-sess").count(), 1);
      assert.equal(await view.locator(".row.sm-sess .badge.sm-source").textContent(), "Windows + WSL Ubuntu");
      await view.locator('input[type="search"]').fill("Ubuntu");
      assert.equal(await view.locator(".row.sm-sess").count(), 1);
    });

    test(`${engine} ${lang}: workspace preferences match membership, preserve cwd, nest children and fall back`, async (t) => {
      const sessions = [session("agy", "main", { cwd: "D:\\temp", workspaces: ["D:\\temp", "D:\\album share"], resume: "cd D:\\temp && agy resume main" }),
        session("agy", "child", { cwd: "D:\\temp", workspaces: ["D:\\temp", "D:\\album share"], title: "Researcher", role: "subagent", parent_session: "main" })];
      const { page, view, tr } = await setup(t, engine, lang, "agy", sessions, "D:\\missing\nd:/ALBUM SHARE\nD:\\temp");
      const names = () => view.locator(".sm-folder .fold .name").allTextContents();
      assert.deepEqual(await names(), ["album share · Windows"]);
      assert.equal(await view.locator(".row.sm-folder").getAttribute("title"), "D:\\album share");
      assert.equal(await view.locator('.row.sm-sess[data-id="main"]').count(), 1);
      assert.equal(await view.locator('.row.sm-sess[data-id="child"]').isVisible(), false, "child starts folded under parent");
      await view.locator('.row.sm-sess[data-id="main"] .who').click();
      const details = view.locator(".sess-detail");
      assert.match(await details.textContent(), /D:\\temp/);
      assert.match(await details.textContent(), /D:\\album share/);
      const workspaceLine = details.locator(".sess-line", { has: page.locator(".k", { hasText: await tr("Workspaces") }) });
      assert.equal(await workspaceLine.locator(".v").textContent(), "D:\\temp\nD:\\album share");
      await view.locator('input[type="search"]').fill("album share");
      assert.equal(await view.locator('.row.sm-sess[data-id="main"]').count(), 1);
      await view.locator('input[type="search"]').fill("");
      for (const [preferred, expected] of [["D:\\temp\nD:\\album share", "temp"], ["D:\\album", "temp"], ["", "temp"]]) {
        await page.evaluate((preferredWorkspaces) => magpie.configure("sessions", { preferredWorkspaces }), preferred);
        assert.deepEqual(await names(), [expected + " · Windows"]);
      }
      await view.locator('input[type="search"]').fill("album share");
      assert.equal(await view.locator('.row.sm-sess[data-id="main"]').count(), 1, "secondary workspace stays searchable with default grouping");
      assert.deepEqual(await names(), ["temp · Windows"]);
    });
  }
}
