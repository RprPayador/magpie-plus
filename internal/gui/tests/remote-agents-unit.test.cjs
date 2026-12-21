// Run with Node's test runner (no Playwright required):
//   node --test internal/gui/tests/remote-agents-unit.test.cjs
// Verifies remoteagents.js device grouping, bare-fwd absorption, localhost &
// Tablet-A preservation, orca_desktop canonicalization, auxiliary caller folding,
// device fold persistence, local device aliases, and aux-only fallback.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const src = fs.readFileSync(path.join(__dirname, "../assets/remoteagents.js"), "utf8");

function makeNode(tag, cls = "", text = "") {
  const node = {
    tagName: tag.toUpperCase(),
    className: cls,
    textContent: text,
    hidden: false,
    title: "",
    id: "",
    type: "",
    value: "",
    placeholder: "",
    maxLength: 0,
    focused: false,
    selected: false,
    dataset: {},
    attrs: {},
    children: [],
    parent: null,
    isConnected: true,
    focus() { node.focused = true; },
    select() { node.selected = true; },
    classList: {
      contains(c) {
        return node.className.split(/\s+/).filter(Boolean).includes(c);
      },
    },
    setAttribute(k, v) {
      node.attrs[k] = String(v);
    },
    getAttribute(k) {
      return node.attrs[k] ?? null;
    },
    append(...kids) {
      for (const k of kids) {
        k.parent = node;
        node.children.push(k);
      }
    },
    replaceChildren(...kids) {
      node.children = [];
      node.append(...kids);
    },
    after(sibling) {
      if (!node.parent) return;
      sibling.parent = node.parent;
      const idx = node.parent.children.indexOf(node);
      node.parent.children.splice(idx + 1, 0, sibling);
    },
    get nextElementSibling() {
      if (!node.parent) return null;
      const idx = node.parent.children.indexOf(node);
      return idx >= 0 ? node.parent.children[idx + 1] || null : null;
    },
  };
  return node;
}

function queryAll(root, cls) {
  const out = [];
  const walk = (n) => {
    if (n.classList?.contains(cls)) out.push(n);
    for (const c of n.children || []) walk(c);
  };
  walk(root);
  return out;
}

function directRows(deviceNode) {
  const list = queryAll(deviceNode, "list")[0];
  return (list?.children || []).filter((c) => c.classList?.contains("ra-row"));
}

function auxRows(deviceNode) {
  const auxList = queryAll(deviceNode, "ra-aux-list")[0];
  return auxList ? queryAll(auxList, "ra-row") : [];
}

function createHarness(reply, initialStorage = {}, apiHandler = null) {
  const store = new Map(Object.entries(initialStorage));
  const root = makeNode("div", "view");
  const anchor = makeNode("section", "");
  anchor.id = "gatewayKeysBlock";
  root.append(anchor);
  const apiCalls = [];

  const sandbox = {
    window: {},
    Date,
    Math,
    JSON,
    Map,
    Set,
    Array,
    String,
    Number,
    Boolean,
    Object,
    Promise,
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
    },
    document: {
      querySelectorAll: (sel) => (sel === ".remote-agents" ? queryAll(root, "remote-agents") : []),
    },
    el: (tag, cls, text) => makeNode(tag, cls, text || ""),
    icon: (name) => makeNode("span", "ic " + name),
    t: (s, vars = {}) => s.replace(/\{(\w+)\}/g, (_, k) => (k in vars ? vars[k] : `{${k}}`)),
    ago: (iso) => iso,
    stamp: (iso) => iso,
    intlLang: () => "zh",
    api: async (p, body) => {
      apiCalls.push({ path: p, body });
      if (apiHandler) return apiHandler(p, body);
      return reply;
    },
  };
  vm.runInNewContext(src, sandbox, { filename: "remoteagents.js" });
  return {
    root,
    anchor,
    store,
    apiCalls,
    async render() {
      sandbox.window.remoteAgents(anchor);
      await new Promise((r) => setImmediate(r));
      return anchor.nextElementSibling;
    },
  };
}

test("real-world replay: laptop (orca merge + bare fwd + aux fold), localhost (tablet-linux), and Tablet-A (Operit)", async () => {
  const payload = {
    agents: [
      // Laptop bare fwd IP rows (no computer/via/label) -> absorbed into Dev-Laptop
      { addr: "127.0.0.1", fwd: "203.0.113.10", agent: "orca_desktop", keyId: "k1", keyName: "main-client", last: "2026-12-20T12:35:15Z", model: "gpt-6.3-astra", provider: "codex", calls: 12, device: "203.0.113.10", name: "orca_desktop", readOnly: true },
      { addr: "127.0.0.1", fwd: "203.0.113.10", agent: "main-client", keyId: "k1", keyName: "main-client", last: "2026-12-20T10:38:27Z", model: "codex-transcribe", provider: "codex", calls: 12, device: "203.0.113.10", name: "main-client", readOnly: true, kind: "utility", auxiliary: true },
      // Laptop stable computer rows
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "codex", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:40:07Z", model: "gpt-6.3-astra", provider: "codex", calls: 503, device: "Dev-Laptop", name: "Codex", icon: "codex-color", kind: "agent", auxiliary: false },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "orca", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:29:18Z", model: "gpt-6.2-sol", provider: "codex", calls: 2276, device: "Dev-Laptop", name: "Orca", icon: "orca", kind: "agent", auxiliary: false },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "claude", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:10:00Z", model: "claude-opus-4-5", provider: "anthropic", calls: 80, device: "Dev-Laptop", name: "Claude Code", icon: "claudecode-color", kind: "agent", auxiliary: false },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "memory", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:05:00Z", model: "deepseek-flash", provider: "deepseek", calls: 40, device: "Dev-Laptop", name: "Memory", icon: "memory", kind: "utility", auxiliary: true },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "curl", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:04:00Z", model: "gpt-5", provider: "openai", calls: 4, device: "Dev-Laptop", name: "curl", icon: "curl", kind: "utility", auxiliary: true },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "Mozilla", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:03:00Z", model: "deepseek-chat", provider: "deepseek", calls: 2, device: "Dev-Laptop", name: "Mozilla", readOnly: true, kind: "utility", auxiliary: true },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "Python-urllib", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:02:00Z", model: "gpt-5-mini", provider: "openai", calls: 3, device: "Dev-Laptop", name: "Python-urllib", readOnly: true, kind: "utility", auxiliary: true },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "deepseek-chat", keyId: "k1", keyName: "main-client", last: "2026-12-20T09:01:00Z", model: "deepseek-chat", provider: "deepseek", calls: 5, device: "Dev-Laptop", name: "deepseek-chat", readOnly: true, kind: "utility", auxiliary: true },
      // Legacy laptop row without computer -> merged into Dev-Laptop
      { via: "Dev-Laptop", addr: "127.0.0.1", agent: "codex", keyId: "k1", keyName: "main-client", last: "2026-12-03T11:30:42Z", model: "gpt-6.2-sol", provider: "codex", calls: 9199, device: "Dev-Laptop", name: "Codex", icon: "codex-color" },
      // Tablet-A (Operit) direct device label over loopback
      { computer: "ae88ef9be72e1923", label: "Tablet-A", addr: "127.0.0.1", agent: "Operit", keyId: "k1", keyName: "main-client", last: "2026-12-20T12:10:00Z", model: "deepseek-flash", provider: "deepseek", calls: 1669, device: "Tablet-A", name: "Operit", readOnly: true, kind: "client", auxiliary: false },
      // tablet-linux (via: "localhost", rotating public IPs including laptop's current IP)
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "pi", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:55:00Z", model: "deepseek-v4.1-flash-sg", provider: "deepseek", calls: 1500, device: "localhost", name: "Pi", icon: "pi", kind: "agent", auxiliary: false },
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.11", agent: "claude", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:50:00Z", model: "claude-sonnet-4-5", provider: "anthropic", calls: 1200, device: "localhost", name: "Claude Code", icon: "claudecode-color", kind: "agent", auxiliary: false },
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.12", agent: "codex", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:45:00Z", model: "gpt-6.3-astra", provider: "codex", calls: 1400, device: "localhost", name: "Codex", icon: "codex-color", kind: "agent", auxiliary: false },
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.13", agent: "curl", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:40:00Z", model: "gpt-5", provider: "openai", calls: 29, device: "localhost", name: "curl", icon: "curl", kind: "utility", auxiliary: true },
    ],
  };

  const h = createHarness(payload);
  const sec = await h.render();
  assert.equal(sec.hidden, false);

  const devs = queryAll(sec, "ra-device");
  assert.deepEqual(
    devs.map((d) => queryAll(d, "ra-device-name")[0].textContent),
    ["Dev-Laptop", "Tablet-A", "localhost"],
  );

  // 1. Laptop: only primary coding agents in main list; orca_desktop merged into Orca (not read-only)
  const laptopPrimary = directRows(devs[0]);
  assert.deepEqual(
    laptopPrimary.map((r) => [r.dataset.agent, "readonly" in r.dataset, queryAll(r, "sub")[0].textContent]),
    [
      ["orca", false, "main-client · gpt-6.3-astra"],
      ["codex", false, "main-client · gpt-6.3-astra"],
      ["claude", false, "main-client · claude-opus-4-5"],
    ],
  );
  // Laptop auxiliary noise callers are folded by default
  const laptopAuxBtn = queryAll(devs[0], "ra-aux-toggle")[0];
  const laptopAuxList = queryAll(devs[0], "ra-aux-list")[0];
  assert.equal(laptopAuxBtn.textContent, "Other callers · 6");
  assert.equal(laptopAuxBtn.getAttribute("aria-expanded"), "false");
  assert.equal(laptopAuxList.hidden, true);
  assert.deepEqual(
    auxRows(devs[0]).map((r) => r.dataset.agent),
    ["main-client", "memory", "curl", "Mozilla", "Python-urllib", "deepseek-chat"],
  );

  // Clicking "Other callers" expands and persists
  laptopAuxBtn.onclick();
  const laptopAfter = queryAll(sec, "ra-device")[0];
  assert.equal(queryAll(laptopAfter, "ra-aux-toggle")[0].getAttribute("aria-expanded"), "true");
  assert.equal(queryAll(laptopAfter, "ra-aux-list")[0].hidden, false);
  assert.equal(JSON.parse(h.store.get("magpie.remoteAuxOpen")).length, 1);

  // 2. Tablet-A: Operit shown in primary list, no aux toggle
  const tabPrimary = directRows(devs[1]);
  assert.deepEqual(tabPrimary.map((r) => r.dataset.agent), ["Operit"]);
  assert.equal(queryAll(devs[1], "ra-aux-toggle").length, 0);

  // 3. localhost (tablet-linux): Pi, Claude Code, Codex in primary; curl folded in aux
  const linuxPrimary = directRows(devs[2]);
  assert.deepEqual(linuxPrimary.map((r) => r.dataset.agent), ["pi", "claude", "codex"]);
  assert.equal(queryAll(devs[2], "ra-aux-toggle")[0].textContent, "Other callers · 1");
  assert.deepEqual(auxRows(devs[2]).map((r) => r.dataset.agent), ["curl"]);
  assert.equal(queryAll(devs[2], "ra-aux-list")[0].hidden, true);
});

test("renaming localhost to tablet-linux persists in localStorage and clearing restores original name", async () => {
  const payload = {
    agents: [
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.11", agent: "pi", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:55:00Z", model: "deepseek-flash", device: "localhost", name: "Pi" },
    ],
  };
  const h = createHarness(payload);
  const sec = await h.render();

  // Open inline rename editor
  queryAll(sec, "ra-device-rename")[0].onclick();
  let inp = queryAll(sec, "ra-device-input")[0];
  assert.ok(inp, "rename input rendered");
  assert.equal(inp.focused, true);
  inp.value = "tablet-linux";
  inp.onkeydown({ key: "Enter" });

  assert.equal(queryAll(sec, "ra-device-name")[0].textContent, "tablet-linux");
  assert.equal(queryAll(sec, "ra-device-origin")[0].textContent, "localhost");
  assert.ok(queryAll(sec, "ra-device-name")[0].title.includes("localhost"));
  assert.deepEqual(JSON.parse(h.store.get("magpie.remoteDeviceAliases")), { "via:localhost": "tablet-linux" });

  // Persisted across reload
  const h2 = createHarness(payload, { "magpie.remoteDeviceAliases": h.store.get("magpie.remoteDeviceAliases") });
  const sec2 = await h2.render();
  assert.equal(queryAll(sec2, "ra-device-name")[0].textContent, "tablet-linux");
  assert.equal(queryAll(sec2, "ra-device-origin")[0].textContent, "localhost");

  // Blank value resets back to original source name
  queryAll(sec2, "ra-device-rename")[0].onclick();
  inp = queryAll(sec2, "ra-device-input")[0];
  inp.value = "   ";
  inp.onkeydown({ key: "Enter" });
  assert.equal(queryAll(sec2, "ra-device-name")[0].textContent, "localhost");
  assert.equal(queryAll(sec2, "ra-device-origin").length, 0);
  assert.deepEqual(JSON.parse(h2.store.get("magpie.remoteDeviceAliases")), {});
});

test("device with only auxiliary callers is never hidden and displays rows directly", async () => {
  const payload = {
    agents: [
      { addr: "198.51.100.77", device: "198.51.100.77", agent: "curl", keyId: "k1", keyName: "script", last: "2026-12-20T08:00:00Z", model: "gpt-5", name: "curl", readOnly: true, kind: "utility", auxiliary: true },
      { addr: "198.51.100.77", device: "198.51.100.77", agent: "python-httpx", keyId: "k1", keyName: "script", last: "2026-12-20T07:50:00Z", model: "gpt-5-mini", name: "python-httpx", readOnly: true, kind: "utility", auxiliary: true },
    ],
  };
  const h = createHarness(payload);
  const sec = await h.render();
  const devs = queryAll(sec, "ra-device");
  assert.equal(devs.length, 1);
  assert.equal(queryAll(devs[0], "ra-aux-toggle").length, 0);
  assert.deepEqual(directRows(devs[0]).map((r) => r.dataset.agent), ["curl", "python-httpx"]);
});

test("preserves stable device label even when all surviving rows are bare fwd calls", async () => {
  const payload = {
    agents: [
      { addr: "127.0.0.1", fwd: "203.0.113.10", agent: "orca_desktop", keyId: "k1", keyName: "main-client", last: "2026-12-20T10:37:16Z", model: "gpt-6.3-astra", device: "203.0.113.10", name: "orca_desktop", readOnly: true },
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "orca_desktop", keyId: "k1", keyName: "main-client", last: "2026-12-19T17:29:18Z", model: "gpt-6.2-sol", device: "Dev-Laptop", name: "orca_desktop", readOnly: true },
    ],
  };
  const h = createHarness(payload);
  const sec = await h.render();
  const devs = queryAll(sec, "ra-device");
  assert.equal(devs.length, 1);
  assert.equal(queryAll(devs[0], "ra-device-name")[0].textContent, "Dev-Laptop");
  assert.equal(directRows(devs[0]).length, 1);
  assert.equal(directRows(devs[0])[0].dataset.agent, "orca");
});

test("device card toggles fold immediately on click and persists in localStorage", async () => {
  const payload = {
    agents: [
      { computer: "aaaa1111bbbb2222", via: "Dev-Laptop", addr: "127.0.0.1", fwd: "203.0.113.10", agent: "codex", keyId: "k1", keyName: "main-client", last: "2026-12-19T18:40:07Z", model: "gpt-6.3-astra", device: "Dev-Laptop", name: "Codex" },
    ],
  };
  const h = createHarness(payload);
  const sec = await h.render();
  let btn = queryAll(sec, "ra-device-name")[0];
  let list = queryAll(sec, "list")[0];
  assert.equal(btn.getAttribute("aria-expanded"), "true");
  assert.equal(list.hidden, false);

  btn.onclick();
  btn = queryAll(sec, "ra-device-name")[0];
  list = queryAll(sec, "list")[0];
  assert.equal(btn.getAttribute("aria-expanded"), "false");
  assert.equal(list.hidden, true);
  const saved = JSON.parse(h.store.get("magpie.remoteAgentsFolded"));
  assert.equal(saved.length, 1);

  const h2 = createHarness(payload, { "magpie.remoteAgentsFolded": h.store.get("magpie.remoteAgentsFolded") });
  const sec2 = await h2.render();
  assert.equal(queryAll(sec2, "ra-device-name")[0].getAttribute("aria-expanded"), "false");
  assert.equal(queryAll(sec2, "list")[0].hidden, true);
});

test("keeps non-stable devices and preserves hover address title", async () => {
  const payload = {
    agents: [
      { addr: "192.168.1.10", device: "studio", agent: "claude", name: "Claude Code", keyId: "k1", keyName: "team", last: "2026-12-20T10:00:00Z", model: "claude-opus-4-5" },
      { addr: "127.0.0.1", fwd: "203.0.113.9", device: "203.0.113.9", agent: "opencode", name: "OpenCode", keyId: "k4", keyName: "vps", last: "2026-12-20T09:00:00Z", model: "gpt-5.1" },
    ],
  };
  const h = createHarness(payload);
  const sec = await h.render();
  const btns = queryAll(sec, "ra-device-name");
  assert.deepEqual(btns.map((b) => b.textContent), ["studio", "203.0.113.9 via 127.0.0.1"]);
  assert.equal(btns[0].title, "192.168.1.10");
});

test("server aliases render Tablet-A-Orca and Tablet-A-Operit without localStorage or duplicate cards", async () => {
  for (const aliases of [
    { "via:localhost": "Tablet-A-Orca", "computer:f535fcf4": "Tablet-A-Operit" },
    { "via:localhost": "Tablet-A-Orca", "label:Tablet-A": "Tablet-A-Operit" },
    { "via:localhost": "Tablet-A-Orca", "Tablet-A": "Tablet-A-Operit" },
  ]) {
    const payload = {
      aliases,
      agents: [
        { computer: "f535fcf4aabbccdd", label: "Tablet-A", addr: "127.0.0.1", agent: "Operit", keyId: "k1", keyName: "main-client", last: "2026-12-20T12:10:00Z", model: "deepseek-flash", device: "Tablet-A", deviceLabel: "Tablet-A-Operit", name: "Operit", readOnly: true, kind: "client", auxiliary: false },
        { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.11", agent: "pi", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:55:00Z", model: "deepseek-v4.1-flash", device: "localhost", deviceLabel: "Tablet-A-Orca", name: "Pi", icon: "pi", kind: "agent", auxiliary: false },
        { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.12", agent: "codex", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:45:00Z", model: "gpt-6.3-astra", device: "localhost", deviceLabel: "Tablet-A-Orca", name: "Codex", icon: "codex-color", kind: "agent", auxiliary: false },
      ],
    };
    const h = createHarness(payload);
    const sec = await h.render();
    const devs = queryAll(sec, "ra-device");
    assert.equal(devs.length, 2, "must not duplicate device cards");
    assert.deepEqual(
      devs.map((d) => queryAll(d, "ra-device-name")[0].textContent),
      ["Tablet-A-Operit", "Tablet-A-Orca"],
    );
    assert.deepEqual(
      devs.map((d) => queryAll(d, "ra-device-origin")[0].textContent),
      ["Tablet-A", "localhost"],
    );
    assert.equal(h.store.has("magpie.remoteDeviceAliases"), false, "no localStorage needed");
  }
});

test("server aliases override stale localStorage and deviceLabel works on its own", async () => {
  const payload = {
    agents: [
      { computer: "f535fcf4aabbccdd", label: "Tablet-A", addr: "127.0.0.1", agent: "Operit", keyId: "k1", keyName: "main-client", last: "2026-12-20T12:10:00Z", model: "deepseek-flash", device: "Tablet-A", deviceLabel: "Tablet-A-Operit", name: "Operit", readOnly: true, kind: "client", auxiliary: false },
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.11", agent: "pi", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:55:00Z", model: "deepseek-flash", device: "localhost", deviceLabel: "Tablet-A-Orca", name: "Pi", icon: "pi", kind: "agent", auxiliary: false },
    ],
  };
  const h = createHarness(payload, {
    "magpie.remoteDeviceAliases": JSON.stringify({ "via:localhost": "old-local-name" }),
  });
  const sec = await h.render();
  assert.deepEqual(
    queryAll(sec, "ra-device-name").map((n) => n.textContent),
    ["Tablet-A-Operit", "Tablet-A-Orca"],
  );
});

test("pencil rename calls POST agents/remote/rename to persist and clear on server", async () => {
  let serverAliases = { "via:localhost": "Tablet-A-Orca", "label:Tablet-A": "Tablet-A-Operit" };
  const payload = {
    aliases: { ...serverAliases },
    agents: [
      { computer: "f535fcf4aabbccdd", label: "Tablet-A", addr: "127.0.0.1", agent: "Operit", keyId: "k1", keyName: "main-client", last: "2026-12-20T12:10:00Z", model: "deepseek-flash", device: "Tablet-A", deviceLabel: "Tablet-A-Operit", name: "Operit", readOnly: true, kind: "client", auxiliary: false },
      { via: "localhost", addr: "127.0.0.1", fwd: "203.0.113.11", agent: "pi", keyId: "k1", keyName: "main-client", last: "2026-12-20T11:55:00Z", model: "deepseek-flash", device: "localhost", deviceLabel: "Tablet-A-Orca", name: "Pi", icon: "pi", kind: "agent", auxiliary: false },
    ],
  };
  const h = createHarness(payload, {}, async (p, body) => {
    if (p === "agents/remote") return { ...payload, aliases: { ...serverAliases } };
    if (p === "agents/remote/rename") {
      const next = { ...serverAliases };
      for (const ck of body.clearKeys || []) delete next[ck];
      if (!body.name) delete next[body.key];
      else next[body.key] = body.name;
      serverAliases = next;
      return { ok: true, key: body.key, name: body.name, aliases: { ...serverAliases } };
    }
    throw new Error("unexpected api call: " + p);
  });

  const sec = await h.render();
  assert.deepEqual(
    queryAll(sec, "ra-device-name").map((n) => n.textContent),
    ["Tablet-A-Operit", "Tablet-A-Orca"],
  );

  // Rename Tablet-A-Operit (stored under label:Tablet-A) -> Tablet-A-Android
  queryAll(sec, "ra-device-rename")[0].onclick();
  let inp = queryAll(sec, "ra-device-input")[0];
  assert.equal(inp.value, "Tablet-A-Operit");
  inp.value = "Tablet-A-Android";
  inp.onkeydown({ key: "Enter" });
  await new Promise((r) => setImmediate(r));

  const renameCalls = h.apiCalls.filter((c) => c.path === "agents/remote/rename");
  assert.equal(renameCalls.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(renameCalls[0].body)), { key: "label:Tablet-A", name: "Tablet-A-Android" });
  assert.deepEqual(
    queryAll(sec, "ra-device-name").map((n) => n.textContent),
    ["Tablet-A-Android", "Tablet-A-Orca"],
  );
  assert.deepEqual(serverAliases, { "via:localhost": "Tablet-A-Orca", "label:Tablet-A": "Tablet-A-Android" });

  // Clearing Tablet-A-Android sends empty name and restores default "Tablet-A"
  queryAll(sec, "ra-device-rename")[0].onclick();
  inp = queryAll(sec, "ra-device-input")[0];
  inp.value = "  ";
  inp.onkeydown({ key: "Enter" });
  await new Promise((r) => setImmediate(r));

  const clearCall = h.apiCalls.filter((c) => c.path === "agents/remote/rename")[1];
  assert.deepEqual(JSON.parse(JSON.stringify(clearCall.body)), { key: "label:Tablet-A", name: "" });
  assert.deepEqual(
    queryAll(sec, "ra-device-name").map((n) => n.textContent),
    ["Tablet-A", "Tablet-A-Orca"],
  );
  assert.deepEqual(serverAliases, { "via:localhost": "Tablet-A-Orca" });
});
