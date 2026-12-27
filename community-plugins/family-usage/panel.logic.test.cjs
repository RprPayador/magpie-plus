// Zero-external-dependency logic & lightweight DOM regression suite for community-plugins/family-usage
// Covers panel.html, page/boot.js, and host.mjs using Node built-in modules only.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const { pathToFileURL } = require("node:url");
const vm = require("node:vm");

const pluginDir = __dirname;
const panelHtml = fs.readFileSync(path.join(pluginDir, "panel.html"), "utf8");
const bootJs = fs.readFileSync(path.join(pluginDir, "page", "boot.js"), "utf8");

function extractInlineScript(html) {
  const match = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(match, "panel.html must contain an inline <script>");
  return match[1];
}

const panelScriptSource = extractInlineScript(panelHtml);

class FakeClassList {
  constructor(el) { this.el = el; }
  _list() { return (this.el.className || "").split(/\s+/).filter(Boolean); }
  contains(cls) { return this._list().includes(cls); }
  add(...names) {
    const s = new Set(this._list());
    for (const n of names) if (n) s.add(n);
    this.el.className = [...s].join(" ");
  }
  remove(...names) {
    const s = new Set(this._list());
    for (const n of names) s.delete(n);
    this.el.className = [...s].join(" ");
  }
  toggle(name, force) {
    const has = this.contains(name);
    const next = force === undefined ? !has : !!force;
    if (next) this.add(name); else this.remove(name);
    return next;
  }
}

class FakeElement {
  constructor(tag, doc, ns = null) {
    this.tagName = String(tag || "div").toUpperCase();
    this.namespaceURI = ns;
    this.ownerDocument = doc;
    this.children = [];
    this.childNodes = this.children;
    this.parentNode = null;
    this.attributes = new Map();
    this.dataset = {};
    this.style = {
      _props: new Map(),
      setProperty(k, v) { this._props.set(k, String(v)); },
      getPropertyValue(k) { return this._props.get(k) || ""; }
    };
    this.classList = new FakeClassList(this);
    this._text = "";
    this.id = "";
    this.className = "";
    this.title = "";
    this.value = "";
    this.hidden = false;
    this.disabled = false;
    this.type = "";
    this.src = "";
    this.clientWidth = 560;
    this.clientHeight = 146;
    this.offsetWidth = 160;
    this.offsetHeight = 64;
    this.scrollHeight = 64;
    this.onclick = null;
    this.oninput = null;
    this.onload = null;
    this.onerror = null;
    this.onpointermove = null;
    this.onpointerdown = null;
    this.onpointerleave = null;
  }

  get isConnected() { return true; }
  get firstChild() { return this.children[0] || null; }

  get textContent() {
    if (!this.children.length) return this._text;
    return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join("");
  }

  set textContent(v) {
    this.children.length = 0;
    this._text = v === null || v === undefined ? "" : String(v);
  }

  _normalize(nodes) {
    const out = [];
    for (const n of nodes) {
      if (n === null || n === undefined) continue;
      if (typeof n === "string" || typeof n === "number") out.push(String(n));
      else {
        if (n.parentNode) n.remove();
        n.parentNode = this;
        out.push(n);
      }
    }
    return out;
  }

  append(...nodes) {
    if (this._text && nodes.length) { this.children.push(this._text); this._text = ""; }
    this.children.push(...this._normalize(nodes));
  }

  appendChild(node) { this.append(node); return node; }

  prepend(...nodes) {
    if (this._text && nodes.length) { this.children.push(this._text); this._text = ""; }
    this.children.unshift(...this._normalize(nodes));
  }

  replaceChildren(...nodes) {
    for (const c of this.children) if (c && typeof c === "object") c.parentNode = null;
    this.children.length = 0;
    this._text = "";
    this.children.push(...this._normalize(nodes));
  }

  remove() {
    if (!this.parentNode) return;
    const i = this.parentNode.children.indexOf(this);
    if (i >= 0) this.parentNode.children.splice(i, 1);
    this.parentNode = null;
  }

  contains(target) {
    let cur = target;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  setAttribute(k, v) {
    const val = String(v);
    this.attributes.set(k, val);
    if (k === "id") this.id = val;
    if (k === "class") this.className = val;
    if (k === "title") this.title = val;
  }

  getAttribute(k) {
    if (k === "id") return this.id || null;
    if (k === "class") return this.className || null;
    return this.attributes.has(k) ? this.attributes.get(k) : null;
  }

  click() {
    if (this.disabled) return;
    if (typeof this.onclick === "function") this.onclick({ target: this });
  }

  getBoundingClientRect() {
    return { left: 0, top: 0, width: this.clientWidth, height: this.clientHeight };
  }

  querySelectorAll(sel) {
    const out = [];
    const wantClass = sel.startsWith(".") ? sel.slice(1).split(".") : null;
    const wantTag = !wantClass && !sel.startsWith("#") ? sel.toUpperCase() : null;
    const wantId = sel.startsWith("#") ? sel.slice(1) : null;
    const walk = node => {
      for (const c of node.children) {
        if (!(c instanceof FakeElement)) continue;
        const classes = (c.className || "").split(/\s+/).filter(Boolean);
        const match = wantId
          ? c.id === wantId
          : wantClass
            ? wantClass.every(x => classes.includes(x))
            : c.tagName === wantTag;
        if (match) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }

  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

function bootPanel(fetchHandler, opts = {}) {
  const byId = new Map();
  const intervals = [];
  const docListeners = new Map();
  const timers = [];
  let nextTimerId = 1;
  const doc = {
    hidden: false,
    documentElement: null,
    body: null,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, new Set());
      docListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { docListeners.get(type)?.delete(fn); },
    createElement(tag) { return new FakeElement(tag, doc); },
    createElementNS(ns, tag) { return new FakeElement(tag, doc, ns); },
    getElementById(id) { return byId.get(id) || doc.body?.querySelector(`#${id}`) || null; }
  };
  doc.documentElement = new FakeElement("html", doc);
  doc.body = new FakeElement("body", doc);
  doc.documentElement.append(doc.body);
  for (const id of [
    "syncBtn", "readFamily", "state", "setup", "invite", "server", "join",
    "familyReport", "familyName", "familyState", "familyPools", "familyPoolPick", "familyTrend", "familyMembers",
    "member", "remote", "until", "scope", "sent", "pools", "stopBox", "stop", "confirm", "cancel", "remove"
  ]) {
    const el = new FakeElement("div", doc);
    el.id = id;
    byId.set(id, el);
    doc.body.append(el);
  }
  const fetchCalls = [];
  const sandbox = {
    console,
    Math, Date, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error,
    queueMicrotask,
    performance: { now: () => Date.now() },
    navigator: { platform: "Win32", userAgent: "Windows" },
    document: doc,
    location: { hash: "#" + "a".repeat(64) },
    ResizeObserver: undefined,
    addEventListener() {},
    setInterval(fn, ms) {
      const entry = { fn, ms, cleared: false };
      intervals.push(entry);
      return intervals.length;
    },
    clearInterval(id) {
      if (intervals[id - 1]) intervals[id - 1].cleared = true;
    },
    setTimeout(fn, ms) {
      if (opts.manualTimers) {
        const id = nextTimerId++;
        timers.push({ id, fn, ms, cleared: false });
        return id;
      }
      fn();
      return 1;
    },
    clearTimeout(id) {
      const t = timers.find(x => x.id === id);
      if (t) t.cleared = true;
    },
    requestAnimationFrame() { return 1; },
    cancelAnimationFrame() {},
    async fetch(url, opts) {
      const body = JSON.parse(opts.body);
      fetchCalls.push({ url, body, auth: opts.headers?.Authorization });
      return fetchHandler(body, opts);
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  const ctx = vm.createContext(sandbox);
  const hook = `
;globalThis.__panelExports = {
  evalAt,
  continuousLine,
  preview,
  renderFamilyReport,
  renderFamilyTrend,
  renderMemberTimeline,
  positionChartTip,
  hideChartTip,
  setActiveTipCtrl,
  bindTipHoverBridge,
  render,
  readFamily,
  act,
  getFlags: () => ({ reportLoaded, hasRenderedReport, reportAllowed, sending })
};`;
  new vm.Script(panelScriptSource + hook, { filename: "community-plugins/family-usage/panel.html" }).runInContext(ctx);
  return {
    doc,
    byId,
    intervals,
    fetchCalls,
    exports: sandbox.__panelExports,
    dispatchDocEvent(type, ev = {}) {
      for (const fn of [...(docListeners.get(type) || [])]) fn({ type, ...ev });
    },
    flushTimers() {
      const pending = timers.splice(0, timers.length);
      for (const t of pending) if (!t.cleared) t.fn();
    }
  };
}

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const NOW = Date.UTC(2026, 11, 19, 10, 0, 0);
const START = NOW - 48 * HOUR;
const RESET = START + 168 * HOUR;

function okJson(obj) {
  return { ok: true, async json() { return obj; } };
}

test("panel.html estimate fallback chain and bias tags cover all priorities without NaN or 待计价估值", async () => {
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson({ state: "off", server: "" });
    return okJson({ state: "offline" });
  });
  await new Promise(r => setImmediate(r));

  const report = {
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    limits: {
      "Pool-Limit": { reset: RESET, estimate: 1500, estimateNote: "参考估值 · 沿用同档位", estimateBias: "uncertain", capacityX: 20 }
    },
    pools: [
      // 1. Direct server estimate + severe high bias (danger)
      {
        name: "Gemini", start: START, reset: RESET, read: NOW, used: 20,
        estimate: 2600, estimateBias: "high", estimateNote: "异常偏高 · 疑似含入组前旧账",
        quotaSource: "vps-gcp-agy"
      },
      // 2. Fallback to report.limits
      { name: "Pool-Limit", start: START, reset: RESET, read: NOW, used: 10 },
      // 3. Fallback to atRead / (used/100) when quotaBehindUsage
      { name: "Pool-Behind", start: START, reset: RESET, read: NOW, used: 25, quotaBehindUsage: true, quotaLagSeconds: 300, atRead: 400 },
      // 4. Fallback to groupUsd / (used/100)
      { name: "Pool-Group", start: START, reset: RESET, read: NOW, used: 50 },
      // 5. Fallback to observations when used === 0
      { name: "Pool-Obs", start: START, reset: RESET, read: NOW, used: 0, observations: [{ at: START + HOUR, used: 20, usd: 360 }] },
      // 6. All-zero no-data -> "暂无历史估值"
      { name: "Pool-Empty", start: START, reset: RESET, read: NOW, used: 0, observations: [] }
    ],
    members: [
      { name: "小林", you: true, usage: [{ pool: "Pool-Group", input: 40, output: 60, cache: 0 }] }
    ]
  };

  env.exports.renderFamilyReport(report);
  const cards = env.byId.get("familyPools").querySelectorAll(".pool-card");
  assert.equal(cards.length, 6);

  assert.match(cards[0].textContent, /≈ \$2600\.00/);
  assert.equal(cards[0].querySelectorAll(".est-bias.severe").length, 1);
  assert.match(cards[1].textContent, /≈ \$1500\.00/);
  assert.match(cards[1].textContent, /20× Ultra/);
  assert.match(cards[2].textContent, /至少 \$1600\.00/);
  assert.match(cards[2].textContent, /落后消费 5m/);
  assert.match(cards[3].textContent, /≈ \$200\.00/);
  assert.match(cards[4].textContent, /≈ \$1800\.00/);
  assert.match(cards[4].textContent, /参考估值 · 沿用历史读数/);
  assert.match(cards[5].textContent, /缺少证据/);
  assert.doesNotMatch(env.byId.get("familyPools").textContent, /待计价估值|NaN|Infinity/);
});

test("panel.html stacked trend excludes $0 members, filters 30m bucket deltas, and holds sleep gaps flat", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  // evalAt holds flat across >90m sleep gaps and >65m bucket gaps
  assert.equal(env.exports.evalAt([{ at: START, usd: 10 }, { at: START + 2 * HOUR, usd: 30 }], START + HOUR, false), 10);
  assert.equal(env.exports.evalAt([{ at: START, usd: 10 }, { at: START + 70 * MINUTE, usd: 30 }], START + 35 * MINUTE, true), 10);
  assert.equal(env.exports.evalAt([{ at: START, usd: 10 }, { at: START + 30 * MINUTE, usd: 30 }], START + 15 * MINUTE, true), 20);

  const report = {
    group: "Ultra 家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{
      name: "Gemini", start: START, reset: RESET, read: NOW, used: 30, estimate: 1000,
      observations: [
        { at: START, used: 0, usd: 0 },
        { at: START + HOUR, used: 15, usd: 150 },
        { at: START + 2 * HOUR, used: 30, usd: 300 }
      ]
    }],
    members: [
      {
        name: "林尘", you: true,
        usage: [{
          pool: "Gemini", input: 100, output: 100, cache: 0, totalTokens: 5_000_000, windowPct: 20,
          timelineSource: "buckets",
          timeline: [
            { at: START, usd: 0, deltaUsd: 0, totalTokens: 0, windowPct: 0 },
            { at: START + HOUR, usd: 100, deltaUsd: 100, totalTokens: 2_500_000, windowPct: 10 },
            { at: START + 2 * HOUR, usd: 200, deltaUsd: 100, totalTokens: 5_000_000, windowPct: 20 }
          ]
        }]
      },
      {
        name: "苏砚",
        usage: [{
          pool: "Gemini", input: 40, output: 60, cache: 0, totalTokens: 2_000_000, windowPct: 10,
          timelineSource: "buckets",
          timeline: [
            { at: START, usd: 0, deltaUsd: 0 },
            { at: START + 2 * HOUR, usd: 100, deltaUsd: 100 }
          ]
        }]
      },
      // $0 member with no timeline -> excluded from stacked count
      { name: "零消耗", usage: [{ pool: "Gemini", input: 0, output: 0, cache: 0 }] },
      { name: "仅查看", viewOnly: true, usage: [] }
    ]
  };
  env.exports.renderFamilyReport(report);
  const trendText = env.byId.get("familyTrend").textContent;
  assert.match(trendText, /2 人堆叠/);
  assert.doesNotMatch(trendText, /零消耗|仅查看/);
  assert.ok(env.byId.get("familyTrend").querySelectorAll("svg").length >= 2, "trend + heartbeat SVGs rendered");
  assert.equal(env.byId.get("familyMembers").querySelectorAll(".mem-tl").length, 2);
});

test("panel.html surfaces unpriced model names and unnamed fallback in member cards and local pools", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  env.exports.renderFamilyReport({
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1200 }],
    members: [
      {
        name: "林尘", you: true,
        usage: [{
          pool: "Gemini", input: 10, output: 20, cache: 0, unpriced: 3,
          models: [{ model: "gemini-future-x", unpriced: 3 }]
        }]
      },
      {
        name: "旧版成员",
        usage: [{ pool: "Gemini", input: 2, output: 3, cache: 0, unpriced: 7, models: [] }]
      }
    ]
  });

  const memberCards = env.byId.get("familyMembers").querySelectorAll(".mem-card");
  assert.equal(memberCards.length, 2);
  const tag0 = memberCards[0].querySelector(".tag.warning");
  const tag1 = memberCards[1].querySelector(".tag.warning");
  assert.equal(tag0.textContent, "未定价 ×3");
  assert.equal(tag0.title, "未定价：gemini-future-x ×3");
  assert.equal(tag1.textContent, "未定价 ×7");
  assert.equal(tag1.title, "未定价 7 笔（未上报模型名）");
});

test("panel.html preserves rendered report on transient offline error and wipes immediately on denied", async () => {
  let reportResp = okJson({
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used: 40, estimate: 1000 }],
    members: [{ name: "小林", you: true, usage: [{ pool: "Gemini", input: 100, output: 300, cache: 0 }] }]
  });
  const env = bootPanel(async body => {
    if (body.op === "status") {
      return okJson({ server: "https://family.test", state: "sent", scope: { cli: true }, sent: NOW, until: RESET });
    }
    if (body.op === "report") return reportResp;
    return okJson({});
  });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1);

  // Transient offline response preserves previously rendered pools/members
  reportResp = okJson({ state: "offline" });
  await env.exports.readFamily();
  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1, "transient offline must preserve pools");
  assert.match(env.byId.get("familyState").textContent, /更新失败（暂保留上次数据）/);

  // Network exception also preserves previously rendered pools
  reportResp = Promise.reject(new Error("network down"));
  await env.exports.readFamily();
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1);
  assert.match(env.byId.get("familyState").textContent, /暂保留上次数据/);

  // Auth revocation ("denied") MUST wipe rendered report immediately
  reportResp = okJson({ state: "denied" });
  await env.exports.readFamily();
  assert.equal(env.exports.getFlags().hasRenderedReport, false);
  assert.equal(env.byId.get("familyPools").children.length, 0, "denied must wipe rendered pools");
  assert.equal(env.byId.get("familyMembers").children.length, 0, "denied must wipe rendered members");
  assert.match(env.byId.get("familyState").textContent, /授权已撤销/);
});

test("panel.html pauses status polling while document.hidden is true and resumes when visible", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  assert.equal(env.intervals.length, 1, "panel.html registers one polling interval");
  assert.equal(env.intervals[0].ms, 1700);
  const before = env.fetchCalls.length;

  env.doc.hidden = true;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(env.fetchCalls.length, before, "polling must pause when document.hidden is true");

  env.doc.hidden = false;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(env.fetchCalls.length, before + 1, "polling must resume when document.hidden is false");
  assert.equal(env.fetchCalls.at(-1).body.op, "status");
});

test("page/boot.js enforces localhost allowlist, validates familyPanel token URL, and mounts iframe bridge or falls back after retries", async () => {
  async function runBoot({ hostname, endpointUrl }) {
    let currentEndpointUrl = endpointUrl;
    const statusBox = { hidden: false };
    const notice = { textContent: "" };
    const frame = { src: "", hidden: true, onload: null, contentWindow: { postMessage() {} } };
    const retry = { onclick: null, disabled: false, textContent: "" };
    let reloaded = false;
    let scriptLoads = 0;
    const head = {
      appendChild(script) {
        scriptLoads++;
        if (typeof currentEndpointUrl === "string") sandbox.familyPanel = currentEndpointUrl;
        queueMicrotask(() => script.onload && script.onload());
      }
    };
    const sandbox = {
      Date, RegExp, Promise, Set, URL,
      setTimeout: fn => { queueMicrotask(fn); return 1; },
      addEventListener() {},
      navigator: { platform: "Win32", userAgent: "Windows" },
      magpie: {
        ready: Promise.resolve(),
        onTheme() {},
        onVisibility() {},
        visible: true,
        service: ""
      },
      location: {
        hostname,
        href: "http://127.0.0.1/",
        reload() { reloaded = true; }
      },
      document: {
        head,
        getElementById(id) {
          if (id === "shell-status") return statusBox;
          if (id === "notice") return notice;
          if (id === "panel-frame") return frame;
          if (id === "retry") return retry;
          return null;
        },
        createElement() { return { src: "", onload: null, onerror: null, remove() {} }; }
      }
    };
    sandbox.window = sandbox;
    sandbox.globalThis = sandbox;
    new vm.Script(bootJs, { filename: "community-plugins/family-usage/page/boot.js" }).runInContext(vm.createContext(sandbox));
    async function flush() {
      for (let i = 0; i < 40; i++) await new Promise(r => setImmediate(r));
    }
    await flush();
    return {
      get notice() { return notice.textContent; },
      frame,
      statusBox,
      retry,
      get reloaded() { return reloaded; },
      get scriptLoads() { return scriptLoads; },
      setEndpointUrl(url) { currentEndpointUrl = url; },
      async triggerRetry() {
        retry.onclick();
        await flush();
      }
    };
  }

  // Non-local hostname blocked; clicking retry retries in-place without full-page reload
  const remote = await runBoot({ hostname: "evil.example", endpointUrl: `http://127.0.0.1:4321/#${"a".repeat(64)}` });
  assert.equal(remote.frame.src, "");
  assert.equal(remote.frame.hidden, true);
  assert.equal(remote.statusBox.hidden, false);
  assert.match(remote.notice, /本机 Windows 版 Magpie/);
  await remote.triggerRetry();
  assert.equal(remote.reloaded, false);
  assert.equal(remote.scriptLoads, 0);
  assert.equal(remote.retry.disabled, false);

  // Valid loopback endpoint with 64-hex token mounts iframe bridge and hides shell status
  const validUrl = `http://127.0.0.1:4321/#${"f".repeat(64)}`;
  const ok = await runBoot({ hostname: "wails.localhost", endpointUrl: validUrl });
  assert.equal(ok.frame.src, validUrl);
  assert.equal(ok.frame.hidden, false);
  assert.equal(ok.statusBox.hidden, true);

  // Malicious or invalid familyPanel URL is rejected and times out with guidance; retry reconnects in-place
  const bad = await runBoot({ hostname: "127.0.0.1", endpointUrl: "https://evil.example/#" + "f".repeat(64) });
  assert.equal(bad.frame.src, "");
  assert.equal(bad.frame.hidden, true);
  assert.equal(bad.statusBox.hidden, false);
  assert.match(bad.notice, /插件进程未就绪/);
  assert.equal(bad.scriptLoads, 12);
  bad.setEndpointUrl(validUrl);
  await bad.triggerRetry();
  assert.equal(bad.reloaded, false);
  assert.equal(bad.scriptLoads, 13);
  assert.equal(bad.frame.src, validUrl);
  assert.equal(bad.frame.hidden, false);
  assert.equal(bad.statusBox.hidden, true);
});

test("host.mjs exports default async function and safely returns {} when magpie is absent or non-win32", async () => {
  const mod = await import(pathToFileURL(path.join(pluginDir, "host.mjs")).href);
  assert.equal(typeof mod.default, "function");
  assert.deepEqual(await mod.default({ directory: pluginDir, magpie: null }), {});
  if (process.platform !== "win32") {
    assert.deepEqual(await mod.default({ directory: pluginDir, magpie: {} }), {});
  }
});

test("panel.html toggles .is-scrollable on overflowing .chart-tip, preserves internal pointerdown, and bridges pointerleave", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }), { manualTimers: true });
  await new Promise(r => setImmediate(r));
  const { positionChartTip, hideChartTip, setActiveTipCtrl, bindTipHoverBridge } = env.exports;

  const stage = env.doc.createElement("div");
  env.doc.body.append(stage);
  const tip = env.doc.createElement("div");
  tip.className = "chart-tip";
  const tipRow = env.doc.createElement("div");
  tip.append(tipRow);

  let dismissed = 0;
  const dismiss = () => {
    dismissed++;
    hideChartTip(tip);
  };
  setActiveTipCtrl({ stage, tip, reposition: () => {}, dismiss });

  // Non-overflowing tip stays non-scrollable
  tip.clientHeight = 100;
  tip.scrollHeight = 100;
  positionChartTip(stage, tip, 80, 30);
  assert.equal(tip.classList.contains("is-scrollable"), false);

  // Overflowing tip enables .is-scrollable
  tip.clientHeight = 100;
  tip.scrollHeight = 260;
  positionChartTip(stage, tip, 80, 30);
  assert.equal(tip.classList.contains("is-scrollable"), true);

  // pointerdown inside tip does not dismiss
  env.dispatchDocEvent("pointerdown", { target: tipRow });
  assert.equal(dismissed, 0);
  assert.equal(tip.hidden, false);

  // pointerleave from stage into tip or across gap into tip keeps tip open
  stage.onpointerleave = bindTipHoverBridge(stage, tip, dismiss);
  stage.onpointerleave({ pointerType: "mouse", relatedTarget: tipRow });
  assert.equal(dismissed, 0);
  stage.onpointerleave({ pointerType: "mouse", relatedTarget: null });
  assert.equal(dismissed, 0);
  tip.onpointerenter({});
  env.flushTimers();
  assert.equal(dismissed, 0);

  // Leaving tip to outside dismisses and removes .is-scrollable
  const outside = env.doc.createElement("div");
  env.doc.body.append(outside);
  tip.onpointerleave({ pointerType: "mouse", relatedTarget: outside });
  assert.equal(dismissed, 1);
  assert.equal(tip.hidden, true);
  assert.equal(tip.classList.contains("is-scrollable"), false);

  // Re-open and verify external pointerdown dismisses immediately
  setActiveTipCtrl({ stage, tip, reposition: () => {}, dismiss });
  positionChartTip(stage, tip, 80, 30);
  env.dispatchDocEvent("pointerdown", { target: outside });
  assert.equal(dismissed, 2);
  assert.equal(tip.hidden, true);
});
