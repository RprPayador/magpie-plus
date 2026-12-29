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
  constructor(tag, doc, ns = null, opts = null) {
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
      getPropertyValue(k) { return this._props.get(k) || ""; },
      removeProperty(k) { this._props.delete(k); }
    };
    this.classList = new FakeClassList(this);
    this._text = "";
    this.id = "";
    this.className = "";
    this.title = "";
    this.value = "";
    this.hidden = false;
    this.disabled = false;
    this.checked = false;
    this.type = "";
    this.src = "";
    this._clientWidth = opts?.defaultClientWidth ?? 560;
    this._clientHeight = 146;
    this.offsetWidth = opts?.defaultClientWidth ?? 160;
    this.offsetHeight = 146;
    this.scrollHeight = 146;
    this.onclick = null;
    this.onchange = null;
    this.oninput = null;
    this.onload = null;
    this.onerror = null;
    this.onpointermove = null;
    this.onpointerdown = null;
    this.onpointerup = null;
    this.onpointercancel = null;
    this.onpointerleave = null;
    this.onkeydown = null;
    this.onblur = null;
  }

  get clientWidth() {
    const ov = this.ownerDocument && this.ownerDocument._sizeOverride;
    return ov ? ov.width : this._clientWidth;
  }
  set clientWidth(v) { this._clientWidth = v; }
  get clientHeight() {
    const ov = this.ownerDocument && this.ownerDocument._sizeOverride;
    return ov ? ov.height : this._clientHeight;
  }
  set clientHeight(v) { this._clientHeight = v; }

  get isConnected() {
    if (!this.ownerDocument || !this.ownerDocument._trackConnected) return true;
    let cur = this;
    while (cur) {
      if (cur === this.ownerDocument.body) return true;
      cur = cur.parentNode;
    }
    return false;
  }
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

  toggleAttribute(k, force) {
    const has = this.attributes.has(k);
    const next = force === undefined ? !has : Boolean(force);
    if (next) this.attributes.set(k, "");
    else this.attributes.delete(k);
    return next;
  }

  click() {
    if (this.disabled) return;
    if (typeof this.onclick === "function") this.onclick({ target: this });
  }

  getBoundingClientRect() {
    const ov = this.ownerDocument && this.ownerDocument._sizeOverride;
    const w = ov ? ov.width : this.clientWidth;
    const h = ov ? ov.height : this.clientHeight;
    return { left: 0, top: 0, right: w, bottom: h, width: w, height: h };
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
  const winListeners = new Map();
  const docListeners = new Map();
  const rafQueue = [];
  const scrollCalls = [];
  const timers = [];
  let nextTimerId = 1;
  const doc = {
    hidden: false,
    _trackConnected: !!opts.trackConnected,
    _sizeOverride: opts.sizeOverride || null,
    documentElement: null,
    body: null,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, new Set());
      docListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      docListeners.get(type)?.delete(fn);
    },
    createElement(tag) { return new FakeElement(tag, doc, null, opts); },
    createElementNS(ns, tag) { return new FakeElement(tag, doc, ns, opts); },
    getElementById(id) { return byId.get(id) || doc.body?.querySelector(`#${id}`) || null; },
    querySelector(sel) {
      if (sel === "main") return mainEl;
      return doc.body.querySelector(sel);
    }
  };
  doc.documentElement = new FakeElement("html", doc, null, opts);
  doc.body = new FakeElement("body", doc, null, opts);
  doc.documentElement.append(doc.body);
  const mainEl = new FakeElement("main", doc, null, opts);
  mainEl.offsetHeight = opts.mainHeight || 920;
  doc.body.append(mainEl);
  for (const id of [
    "syncBtn", "readFamily", "state", "setup", "invite", "server", "join",
    "familyReport", "familyName", "familyState", "familyPools", "familyPoolPick", "familyTrend", "familyMembers",
    "member", "remote", "until", "scope", "sent", "updateControls", "autoUpgradeToggle", "autoUpgradeBadge", "checkUpgrade", "localDiag", "pools", "stopBox", "stop", "confirm", "cancel", "remove"
  ]) {
    const el = new FakeElement("div", doc, null, opts);
    el.id = id;
    byId.set(id, el);
    mainEl.append(el);
  }
  const fetchCalls = [];
  const parentWin = opts.parentWindow || null;
  const FakeDate = typeof opts.now === "function"
    ? class extends Date {
        constructor(...args) {
          if (args.length === 0) super(opts.now());
          else super(...args);
        }
        static now() { return opts.now(); }
      }
    : Date;
  let rafId = 0;
  const sandbox = {
    console,
    Math, Date: FakeDate, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error, Intl,
    queueMicrotask,
    performance: { now: () => FakeDate.now() },
    navigator: { platform: "Win32", userAgent: "Windows" },
    document: doc,
    location: { hash: "#" + "a".repeat(64), origin: "http://127.0.0.1:4321" },
    scrollX: 0,
    scrollY: 0,
    scrollTo(arg1, arg2) {
      const left = typeof arg1 === "object" && arg1 !== null ? (arg1.left || 0) : (arg1 || 0);
      const top = typeof arg1 === "object" && arg1 !== null ? (arg1.top || 0) : (arg2 || 0);
      const behavior = typeof arg1 === "object" && arg1 !== null ? arg1.behavior : undefined;
      sandbox.scrollX = left;
      sandbox.scrollY = top;
      scrollCalls.push({ left, top, behavior });
    },
    ResizeObserver: opts.ResizeObserver,
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      winListeners.get(type)?.delete(fn);
    },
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
    requestAnimationFrame(fn) {
      const id = ++rafId;
      rafQueue.push({ id, fn, cancelled: false });
      return id;
    },
    cancelAnimationFrame(id) {
      const item = rafQueue.find(x => x.id === id);
      if (item) item.cancelled = true;
    },
    async fetch(url, optsArg) {
      const body = JSON.parse(optsArg.body);
      fetchCalls.push({ url, body, auth: optsArg.headers?.Authorization });
      return fetchHandler(body, optsArg);
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.parent = parentWin || sandbox;
  const ctx = vm.createContext(sandbox);
  const hook = `
;globalThis.__panelExports = {
  evalAt,
  continuousLine,
  preview,
  resolveStateMessage,
  renderLocalDiagnostics,
  auditSummary,
  isErrorState,
  markSessionExpired,
  flushPendingChartDraws,
  date,
  shortDate,
  moneyAxis,
  formatMoneyAxisTicks,
  poolEarlyResetMarkers,
  renderFamilyReport,
  renderFamilyTrend,
  renderMemberTimeline,
  positionChartTip,
  hideChartTip,
  setActiveTipCtrl,
  bindTipHoverBridge,
  render,
  renderUpdateControls,
  readFamily,
  maybeRefreshFamilyReport,
  act,
  getActiveTipCtrl: () => activeTipCtrl,
  getFlags: () => ({ reportLoaded, hasRenderedReport, reportAllowed, polling, writing, readingFamily, reportSeq, activeServer, sessionExpired, reconnectRequested, consecutiveNetworkErrors, pendingJoin, pinnedErrorUntil, actionSeq, lastSeenSent, lastReportFetchAt })
};`;
  new vm.Script(panelScriptSource + hook, { filename: "community-plugins/family-usage/panel.html" }).runInContext(ctx);
  return {
    doc,
    mainEl,
    byId,
    intervals,
    fetchCalls,
    scrollCalls,
    sandbox,
    exports: sandbox.__panelExports,
    emitWindow(type, ev = {}) {
      for (const fn of [...(winListeners.get(type) || [])]) fn(ev);
    },
    emitDocument(type, ev = {}) {
      for (const fn of [...(docListeners.get(type) || [])]) fn(ev);
    },
    dispatchDocEvent(type, ev = {}) {
      for (const fn of [...(docListeners.get(type) || [])]) fn({ type, ...ev });
    },
    flushRaf() {
      const pending = rafQueue.splice(0, rafQueue.length);
      for (const item of pending) {
        if (!item.cancelled) item.fn();
      }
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

test("panel.html heartbeat enforces minW=180 alignment, syncs main crosshair on handoff, and supports touch & keyboard a11y", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }), { defaultClientWidth: 170 });
  await new Promise(r => setImmediate(r));

  const t0 = START;
  const t1 = START + 6 * HOUR;
  const t2 = START + 12 * HOUR;
  const t3 = START + 18 * HOUR;
  env.exports.renderFamilyReport({
    group: "晴空家庭",
    now: t3,
    uploadAllowed: true,
    pools: [{
      name: "Claude",
      start: t0,
      reset: RESET,
      read: t3,
      used: 45,
      estimate: 1000,
      observations: [
        { at: t0, used: 5, usd: 10 },
        { at: t1, used: 18, usd: 35 },
        { at: t2, used: 30, usd: 60 },
        { at: t3, used: 45, usd: 90 }
      ]
    }],
    members: [{
      name: "小林",
      you: true,
      usage: [{
        pool: "Claude",
        at: t3,
        input: 30,
        output: 60,
        cache: 0,
        timeline: [
          { at: t0, usd: 10, deltaUsd: 10 },
          { at: t1, usd: 35, deltaUsd: 25 },
          { at: t2, usd: 60, deltaUsd: 25 },
          { at: t3, usd: 90, deltaUsd: 30 }
        ]
      }]
    }]
  });

  const trendHost = env.byId.get("familyTrend");
  const stage = trendHost.querySelector(".svg-stage");
  const hbStage = trendHost.querySelector(".heartbeat-stage");
  assert.ok(stage, "main chart stage must render");
  assert.ok(hbStage, "heartbeat stage must render");

  const mainSvg = stage.querySelector("svg");
  const hbSvg = hbStage.querySelector("svg");
  assert.equal(mainSvg.getAttribute("width"), "180", "main chart SVG width must clamp to 180px at 170px container");
  assert.equal(hbSvg.getAttribute("width"), "180", "heartbeat SVG width must clamp to 180px at 170px container");

  // Accessibility attributes
  assert.equal(hbStage.tabIndex, 0);
  assert.equal(hbStage.getAttribute("role"), "slider");
  assert.equal(hbStage.getAttribute("aria-valuemin"), "1");
  const maxBins = Number(hbStage.getAttribute("aria-valuemax"));
  assert.ok(maxBins >= 40);

  // 1. Desktop handoff: hover main chart -> move to heartbeat -> main crosshair remains highlighted (0.65)
  stage.onpointermove({ pointerType: "mouse", clientX: 80, clientY: 50 });
  const cross = stage.querySelector(".chart-crosshair");
  assert.equal(cross.getAttribute("opacity"), "0.65");
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage);

  hbStage.onpointermove({ pointerType: "mouse", clientX: 90, clientY: 6 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage);
  assert.equal(cross.getAttribute("opacity"), "0.65", "main chart crosshair must stay highlighted after handoff to heartbeat");

  hbStage.onpointerleave({ pointerType: "mouse" });
  assert.equal(cross.getAttribute("opacity"), "0.22");
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 2. Touch vertical scroll disambiguation -> does NOT open tooltip
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null);
  hbStage.onpointermove({ pointerType: "touch", clientX: 92, clientY: 32 });
  assert.equal(env.exports.getActiveTipCtrl(), null);
  hbStage.onpointerup({ pointerType: "touch", clientX: 92, clientY: 32 });
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 3. Touch single tap opens tip; second tap on same bin closes tip
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage);
  assert.equal(cross.getAttribute("opacity"), "0.65");

  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null);
  assert.equal(cross.getAttribute("opacity"), "0.22");

  // Touch cancel resets state
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointercancel({ pointerType: "touch" });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 4. Keyboard navigation & onblur safety
  let prevented = 0;
  const keyEv = key => ({ key, preventDefault() { prevented++; } });
  hbStage.onkeydown(keyEv("ArrowRight"));
  assert.equal(hbStage.getAttribute("aria-valuenow"), "1");
  assert.equal(cross.getAttribute("opacity"), "0.65");
  hbStage.onkeydown(keyEv("ArrowRight"));
  assert.equal(hbStage.getAttribute("aria-valuenow"), "2");
  hbStage.onkeydown(keyEv("End"));
  assert.equal(hbStage.getAttribute("aria-valuenow"), String(maxBins));
  hbStage.onkeydown(keyEv("Home"));
  assert.equal(hbStage.getAttribute("aria-valuenow"), "1");
  hbStage.onkeydown(keyEv("Escape"));
  assert.equal(env.exports.getActiveTipCtrl(), null);
  assert.equal(cross.getAttribute("opacity"), "0.22");
  assert.ok(prevented >= 5);

  // Main chart takes over activeTipCtrl -> hbStage.onblur must NOT clear main chart state
  hbStage.onkeydown(keyEv("ArrowRight"));
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage);
  stage.onpointermove({ pointerType: "mouse", clientX: 80, clientY: 50 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage);
  hbStage.onblur();
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage);
  assert.equal(cross.getAttribute("opacity"), "0.65");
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

test("panel.html marks all error states and quota:* prefixes as data-err and holds 10s lock across 1700ms polls", async () => {
  let syncState = "rejected";
  let pollState = "waiting";
  const env = bootPanel(async body => {
    if (body.op === "sync") return okJson({ server: "https://family.test", state: syncState });
    if (body.op === "report") return okJson({ state: "offline" });
    return okJson({ server: "https://family.test", state: pollState });
  });
  await new Promise(r => setImmediate(r));

  const allErrorStates = [
    "denied", "expired", "identity", "invite", "storage", "refresh", "offline",
    "rejected", "proxy-env-blocked", "update-failed", "integrity",
    "quota:no_exe", "quota:timeout", "quota:exec_err", "quota:parse_err", "quota:email_mismatch", "quota:no_reset", "quota:custom_err"
  ];
  for (const state of allErrorStates) {
    assert.equal(env.exports.isErrorState(state), true, `isErrorState(${state}) must be true`);
    env.exports.render({ server: "https://family.test", state }, false);
    assert.equal(env.byId.get("state").dataset.err, "true", `render(${state}) must set dataset.err="true"`);
  }
  for (const nonErr of ["sent", "waiting", "off", "view-only", "quota", "evidence", "busy"]) {
    assert.equal(env.exports.isErrorState(nonErr), false, `isErrorState(${nonErr}) must be false`);
    env.exports.render({ server: "https://family.test", state: nonErr }, false);
    assert.equal(env.byId.get("state").dataset.err, "false", `render(${nonErr}) must set dataset.err="false"`);
  }

  // Manual sync returning newly covered states locks error banner for 10s against 1700ms status poll
  for (const state of ["rejected", "proxy-env-blocked", "integrity", "quota:no_exe", "quota:timeout"]) {
    syncState = state;
    pollState = "sent";
    await env.exports.act("sync");
    const st = env.byId.get("state");
    assert.equal(st.dataset.err, "true", `manual sync(${state}) must set dataset.err="true"`);
    assert.equal(st.dataset.ok, "false", `manual sync(${state}) must set dataset.ok="false"`);
    const lockedMsg = st.textContent;

    // Trigger 1700ms poll immediately: must NOT overwrite the locked error message or data-err
    await env.exports.act("status", {}, true);
    assert.equal(st.textContent, lockedMsg, `1700ms poll must not overwrite locked ${state} error`);
    assert.equal(st.dataset.err, "true", `1700ms poll must keep dataset.err="true" for ${state}`);
  }
});

test("panel.html markSessionExpired sets dataset.ok='false' and dataset.err='true' on 403", async () => {
  const env = bootPanel(async body => {
    if (body.op === "status") return { ok: false, status: 403, async json() { return {}; } };
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  const st = env.byId.get("state");
  assert.equal(st.dataset.ok, "false");
  assert.equal(st.dataset.err, "true");
  assert.match(st.textContent, /会话令牌已失效/);
});

test("panel.html mounts member card before drawing timeline and flushes pending charts when host becomes visible", async () => {
  const observed = [];
  class FakeResizeObserver {
    constructor(cb) { this.cb = cb; }
    observe(el) { observed.push({ el, connectedAtObserve: el.isConnected }); }
    disconnect() {}
  }
  const fakeParent = { postMessage() {} };
  const env = bootPanel(
    async body => {
      if (body.op === "status") return okJson({ state: "off", server: "" });
      return okJson({});
    },
    {
      trackConnected: true,
      sizeOverride: { width: 0, height: 0 }, // start hidden / unmeasured
      ResizeObserver: FakeResizeObserver,
      parentWindow: fakeParent
    }
  );
  await new Promise(r => setImmediate(r));

  // Hide panel from host side first
  env.emitWindow("message", {
    source: fakeParent,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible: false }
  });

  env.exports.renderFamilyReport({
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{
      name: "Gemini", start: START, reset: RESET, read: NOW, used: 25, estimate: 1000,
      observations: [{ at: START, used: 0, usd: 0 }, { at: START + HOUR, used: 25, usd: 250 }]
    }],
    members: [{
      name: "林尘", you: true,
      usage: [{
        pool: "Gemini", input: 100, output: 150, cache: 0,
        timeline: [{ at: START, usd: 0 }, { at: START + HOUR, usd: 250 }]
      }]
    }]
  });

  // Member card must already be connected to DOM when watchChartBox observes its stage
  assert.ok(observed.length >= 2, "ResizeObserver should observe trend and member timeline stages");
  assert.ok(observed.every(o => o.connectedAtObserve === true), "every chart stage must be connected before watchChartBox observes it");
  // While hidden (0x0), no SVG drawn yet (queued in pendingChartDraws)
  assert.equal(env.byId.get("familyTrend").querySelectorAll("svg").length, 0, "unmeasured trend chart waits in pending queue");
  assert.equal(env.byId.get("familyMembers").querySelectorAll("svg").length, 0, "unmeasured member chart waits in pending queue");

  // Panel becomes visible with real layout dimensions -> visibility message flushes pendingChartDraws
  env.doc._sizeOverride = { width: 560, height: 146 };
  env.emitWindow("message", {
    source: fakeParent,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible: true }
  });
  assert.ok(env.byId.get("familyTrend").querySelectorAll("svg").length >= 2, "trend & heartbeat SVGs flushed on visibility=true");
  assert.equal(env.byId.get("familyMembers").querySelectorAll("svg").length, 1, "member timeline SVG flushed on visibility=true");
});

test("panel.html supports early reset full/post scope toggle, divider markers, and single-point centered rendering", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  // 1. Early reset report: renders 全周期 / 仅重置后 toggle + divider line & badge
  const cycleStart = START - 24 * HOUR;
  const earlyResetAt = START;
  const earlyReport = {
    group: "提前重置家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{
      name: "Gemini",
      cycleStart,
      start: earlyResetAt,
      reset: RESET,
      read: NOW,
      used: 15,
      estimate: 1000,
      earlyResetCount: 1,
      earlyResetAt,
      earlyResets: [earlyResetAt],
      cycleObservations: [
        { at: cycleStart + HOUR, used: 40, usd: 400 },
        { at: earlyResetAt - HOUR, used: 80, usd: 800 },
        { at: earlyResetAt + HOUR, used: 15, usd: 150 }
      ],
      observations: [
        { at: earlyResetAt + HOUR, used: 15, usd: 150 }
      ]
    }],
    members: [{
      name: "林尘", you: true,
      usage: [{
        pool: "Gemini", input: 75, output: 75, cache: 0,
        totalTokens: 150000, estimatedTokens: false,
        preReset: { input: 400, output: 400, cache: 0 },
        preResetTokens: 800000, preResetEstimatedTokens: true,
        cycleTimeline: [
          { at: cycleStart + HOUR, usd: 400 },
          { at: earlyResetAt - HOUR, usd: 800 },
          { at: earlyResetAt + HOUR, usd: 950 }
        ],
        timeline: [
          { at: earlyResetAt + HOUR, usd: 150 }
        ]
      }]
    }, {
      name: "沉舟",
      usage: [{
        pool: "Gemini", at: 0, input: 0, output: 0, cache: 0,
        preReset: { input: 120, output: 80, cache: 0, inputTokens: 120000, outputTokens: 80000, cacheTokens: 0 },
        cycleTimeline: [
          { at: cycleStart + HOUR, usd: 200 }
        ]
      }]
    }]
  };

  env.exports.renderFamilyReport(earlyReport);
  const poolsEl = env.byId.get("familyPools");
  const trendEl = env.byId.get("familyTrend");
  const membersEl = env.byId.get("familyMembers");
  const buttons = trendEl.querySelectorAll("button");
  const fullBtn = buttons.find(b => b.textContent === "全周期");
  const postBtn = buttons.find(b => b.textContent === "仅重置后");
  assert.ok(fullBtn && postBtn, "early reset report must render 全周期 and 仅重置后 buttons");
  assert.equal(fullBtn.getAttribute("aria-pressed"), "true");
  assert.equal(trendEl.querySelectorAll(".early-reset-line").length, 1, "full-cycle trend must draw early-reset-line");
  assert.equal(trendEl.querySelectorAll(".early-reset-badge").length, 1, "full-cycle trend must draw early-reset-badge");
  assert.equal(membersEl.querySelectorAll(".early-reset-line").length, 2, "full-cycle member timelines must draw early-reset-line for both members");

  // Full-cycle member card header USD & tokens include preReset; pre-reset-only member shows archived spend (not 本周暂无上报)
  const fullCards = membersEl.querySelectorAll(".mem-card");
  assert.equal(fullCards.length, 2);
  assert.ok(fullCards[0].textContent.includes("$950.00"), "full-cycle active member header must sum post+pre ($950.00), got: " + fullCards[0].textContent);
  assert.ok(fullCards[0].textContent.includes("≈ 950K tok"), "full-cycle active member header must sum tokens and preserve estimated flag, got: " + fullCards[0].textContent);
  assert.ok(fullCards[1].textContent.includes("$200.00"), "full-cycle pre-reset-only member must show archived $200.00, got: " + fullCards[1].textContent);
  assert.ok(fullCards[1].textContent.includes("200K tok"), "full-cycle pre-reset-only member must fallback to usageTokens(preReset), got: " + fullCards[1].textContent);
  assert.ok(!fullCards[1].textContent.includes("本周暂无上报"), "pre-reset-only member must not show 本周暂无上报");

  // Pool card bottom 本期成员合计 includes preReset USD & tokens without falsely marking 部分证据
  const poolMetaText = poolsEl.querySelector(".pool-meta-bar").textContent;
  assert.ok(poolMetaText.includes("本期成员合计 $1150.00"), "pool bottom total must include preReset ($1150.00), got: " + poolMetaText);
  assert.ok(poolMetaText.includes("≈ 1.15M tok"), "pool bottom total must include preReset tokens, got: " + poolMetaText);
  assert.ok(!poolMetaText.includes("部分证据"), "complete pre-reset-only member must not falsely mark 部分证据, got: " + poolMetaText);

  // Switch to 仅重置后: member card headers drop back to post-reset single segment
  postBtn.click();
  assert.equal(trendEl.querySelectorAll(".early-reset-line").length, 0, "post-reset scope hides early-reset-line");
  assert.equal(membersEl.querySelectorAll(".early-reset-line").length, 0, "post-reset member timeline hides early-reset-line");
  assert.ok(trendEl.querySelectorAll("svg").length >= 1, "single post-reset point still renders trend SVG");
  assert.equal(membersEl.querySelector(".mem-tl").querySelectorAll("svg").length, 1, "single post-reset point still renders member timeline SVG");
  const postCards = membersEl.querySelectorAll(".mem-card");
  assert.ok(postCards[0].textContent.includes("$150.00"), "post-reset active member header must show $150.00, got: " + postCards[0].textContent);
  assert.ok(!postCards[0].textContent.includes("$950.00"), "post-reset active member header must not include preReset");
  assert.ok(postCards[0].textContent.includes("150K tok") && !postCards[0].textContent.includes("≈ 150K tok"), "post-reset active member tokens must drop preReset & estimated flag, got: " + postCards[0].textContent);
  assert.ok(postCards[1].textContent.includes("$0.00"), "post-reset pre-reset-only member header must show $0.00, got: " + postCards[1].textContent);
  assert.ok(!postCards[1].textContent.includes("200K tok"), "post-reset pre-reset-only member must not show preReset tokens");

  // 1b. Early-reset pool WITHOUT server estimate: fallbackEstimate must still divide ONLY post-reset amount ($150 / 15% = $1000),
  // while pool bottom 本期成员合计 still shows full-cycle $1150.00.
  const fallbackReport = JSON.parse(JSON.stringify(earlyReport));
  delete fallbackReport.pools[0].estimate;
  fallbackReport.pools[0].observations = [];
  env.exports.renderFamilyReport(fallbackReport);
  const fbPoolCard = env.byId.get("familyPools").querySelector(".pool-card");
  assert.ok(fbPoolCard.textContent.includes("至少 $1000.00") || fbPoolCard.textContent.includes("≈ $1000.00"),
    "fallbackEstimate must use post-reset single-pool amount ($150 / 15% = $1000), got: " + fbPoolCard.textContent);
  assert.ok(fbPoolCard.querySelector(".pool-meta-bar").textContent.includes("本期成员合计 $1150.00"),
    "pool bottom total must still include preReset ($1150.00) when using fallbackEstimate");

  // 1c. Early-reset member cards merge preReset anomaly badges and .mem-win-fill segments in full scope and revert in post scope
  const mergedReport = {
    group: "提前重置明细家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{
      name: "Gemini",
      cycleStart,
      start: earlyResetAt,
      reset: RESET,
      read: NOW,
      used: 20,
      estimate: 1000,
      earlyResetCount: 1,
      earlyResetAt,
      earlyResets: [earlyResetAt],
      cycleObservations: [
        { at: cycleStart + HOUR, used: 40, usd: 400 },
        { at: earlyResetAt + HOUR, used: 20, usd: 200 }
      ],
      observations: [
        { at: earlyResetAt + HOUR, used: 20, usd: 200 }
      ]
    }],
    members: [{
      name: "跨段成员", you: true,
      usage: [{
        pool: "Gemini",
        input: 50, output: 50, cache: 0,
        windowPct: 60, sharePct: 50,
        unpriced: 2,
        models: [
          { model: "gemini-3-pro", unpriced: 1 },
          { model: "claude-post-only", unpriced: 1 }
        ],
        incomplete: false, overlap: false, retained: false,
        preReset: {
          input: 100, output: 150, cache: 50,
          unpriced: 3,
          models: [
            { model: "gemini-3-pro", unpriced: 2 },
            { model: "gemini-pre-only", unpriced: 1 }
          ],
          incomplete: true, overlap: true, retained: true
        }
      }]
    }, {
      name: "仅重置前有窗",
      usage: [{
        pool: "Gemini",
        input: 0, output: 0, cache: 0,
        windowPct: 20,
        unpriced: 0,
        preReset: {
          input: 120, output: 80, cache: 0,
          unpriced: 4
        }
      }]
    }, {
      name: "非有限兜底",
      usage: [{
        pool: "Gemini",
        input: 30, output: 70, cache: 0,
        windowPct: 10,
        preReset: {
          input: 100, output: 50, cache: Number.NaN
        }
      }]
    }, {
      name: "无窗仅重置前",
      usage: [{
        pool: "Gemini",
        input: 0, output: 0, cache: 0,
        preReset: {
          input: 30, output: 20, cache: 0,
          incomplete: true
        }
      }]
    }]
  };

  env.exports.renderFamilyReport(mergedReport);
  const mFullBtns = env.byId.get("familyTrend").querySelectorAll("button");
  const mFullBtn = mFullBtns.find(b => b.textContent === "全周期");
  const mPostBtn = mFullBtns.find(b => b.textContent === "仅重置后");
  assert.ok(mFullBtn && mPostBtn, "merged early-reset report must render scope toggle buttons");
  if (mFullBtn.getAttribute("aria-pressed") !== "true") mFullBtn.click();

  const fullMergedCards = env.byId.get("familyMembers").querySelectorAll(".mem-card");
  assert.equal(fullMergedCards.length, 4);

  // Member 0 (full): merged unpriced count & deduplicated model tooltip + preReset anomaly tags + 3-segment bar
  const m0FullTags = fullMergedCards[0].querySelectorAll(".tag");
  const m0FullTagTexts = m0FullTags.map(t => t.textContent);
  const m0FullUnpriced = m0FullTags.find(t => t.textContent.startsWith("未定价"));
  assert.ok(m0FullUnpriced, "full-cycle cross-segment member must render unpriced tag");
  assert.equal(m0FullUnpriced.textContent, "未定价 ×5");
  assert.equal(m0FullUnpriced.title, "未定价：gemini-3-pro ×3、claude-post-only ×1、gemini-pre-only ×1");
  assert.ok(m0FullTagTexts.includes("部分覆盖"), "full-cycle must merge preReset incomplete tag");
  assert.ok(m0FullTagTexts.includes("可能重叠"), "full-cycle must merge preReset overlap tag");
  assert.ok(m0FullTagTexts.includes("保留较高记录"), "full-cycle must merge preReset retained tag");
  const m0FullSegs = fullMergedCards[0].querySelector(".mem-win-fill").children;
  assert.equal(m0FullSegs.length, 3, "full-cycle cross-segment bar must render input/output/cache segments");
  assert.equal(m0FullSegs[0].style.width, "37.50%");
  assert.equal(m0FullSegs[0].style.background, "var(--input)");
  assert.equal(m0FullSegs[1].style.width, "50.00%");
  assert.equal(m0FullSegs[1].style.background, "var(--output)");
  assert.equal(m0FullSegs[2].style.width, "12.50%");
  assert.equal(m0FullSegs[2].style.background, "var(--cache)");

  // Member 1 (full): pre-reset-only spend renders unnamed unpriced fallback & colored bar segments
  const m1FullUnpriced = fullMergedCards[1].querySelectorAll(".tag").find(t => t.textContent.startsWith("未定价"));
  assert.ok(m1FullUnpriced, "full-cycle pre-reset-only member must render unpriced tag");
  assert.equal(m1FullUnpriced.textContent, "未定价 ×4");
  assert.equal(m1FullUnpriced.title, "未定价 4 笔（未上报模型名）");
  const m1FullSegs = fullMergedCards[1].querySelector(".mem-win-fill").children;
  assert.equal(m1FullSegs.length, 2, "full-cycle pre-reset-only bar must render archived input/output segments");
  assert.equal(m1FullSegs[0].style.width, "60.00%");
  assert.equal(m1FullSegs[1].style.width, "40.00%");

  // Member 2 (full): non-finite preReset is skipped without producing NaN%
  const m2FullSegs = fullMergedCards[2].querySelector(".mem-win-fill").children;
  assert.equal(m2FullSegs.length, 2, "invalid preReset must be ignored while keeping valid post-reset segments");
  assert.equal(m2FullSegs[0].style.width, "30.00%");
  assert.equal(m2FullSegs[1].style.width, "70.00%");

  // Member 3 (full): no windowPct and no softLimit omits .mem-win-bar while showing archived spend & badge
  assert.equal(fullMergedCards[3].querySelector(".mem-win-bar"), null, "member without windowPct or softLimit must not render .mem-win-bar");
  assert.ok(fullMergedCards[3].textContent.includes("$50.00"), "member without bar must still show archived spend");
  assert.ok(fullMergedCards[3].querySelectorAll(".tag").some(t => t.textContent === "部分覆盖"), "member without bar must still show preReset badge");

  // Switch to 仅重置后: badges and bar segments revert strictly to post-reset focusUse
  mPostBtn.click();
  const postMergedCards = env.byId.get("familyMembers").querySelectorAll(".mem-card");
  const m0PostTags = postMergedCards[0].querySelectorAll(".tag");
  const m0PostTagTexts = m0PostTags.map(t => t.textContent);
  const m0PostUnpriced = m0PostTags.find(t => t.textContent.startsWith("未定价"));
  assert.ok(m0PostUnpriced, "post-reset cross-segment member must keep post-reset unpriced tag");
  assert.equal(m0PostUnpriced.textContent, "未定价 ×2");
  assert.equal(m0PostUnpriced.title, "未定价：gemini-3-pro ×1、claude-post-only ×1");
  assert.equal(m0PostTagTexts.includes("部分覆盖"), false, "post-reset must drop preReset-only incomplete tag");
  assert.equal(m0PostTagTexts.includes("可能重叠"), false, "post-reset must drop preReset-only overlap tag");
  assert.equal(m0PostTagTexts.includes("保留较高记录"), false, "post-reset must drop preReset-only retained tag");
  const m0PostSegs = postMergedCards[0].querySelector(".mem-win-fill").children;
  assert.equal(m0PostSegs.length, 2, "post-reset cross-segment bar must revert to post-reset input/output only");
  assert.equal(m0PostSegs[0].style.width, "50.00%");
  assert.equal(m0PostSegs[1].style.width, "50.00%");

  assert.equal(postMergedCards[1].querySelectorAll(".tag").some(t => t.textContent.startsWith("未定价")), false,
    "post-reset pre-reset-only member must drop preReset unpriced tag");
  assert.equal(postMergedCards[1].querySelector(".mem-win-fill").children.length, 0,
    "post-reset pre-reset-only member with $0 post spend must render empty bar fill");
  assert.equal(postMergedCards[3].querySelectorAll(".tag").some(t => t.textContent === "部分覆盖"), false,
    "post-reset must drop preReset incomplete tag on member without bar");

  // 2. Single-point report without early reset: no scope toggle, point centered at padL + plotW / 2, hover tooltip works
  const singleAt = Date.UTC(2026, 11, 20, 4, 0, 0);
  env.exports.renderFamilyReport({
    group: "单点家庭",
    now: singleAt,
    uploadAllowed: true,
    pools: [{
      name: "Claude",
      start: singleAt - HOUR,
      reset: singleAt + 167 * HOUR,
      read: singleAt,
      used: 12,
      estimate: 500,
      observations: [{ at: singleAt, used: 12, usd: 60 }]
    }],
    members: [{
      name: "苏砚", you: true,
      usage: [{
        pool: "Claude", input: 20, output: 40, cache: 0,
        timeline: [{ at: singleAt, usd: 60 }]
      }]
    }]
  });
  const singleTrend = env.byId.get("familyTrend");
  assert.equal(singleTrend.querySelectorAll("button").some(b => b.textContent === "全周期"), false, "no scope toggle when earlyReset metadata absent");
  const svg = singleTrend.querySelector(".svg-stage").querySelector("svg");
  assert.ok(svg, "single-point family trend must render SVG instead of returning empty");
  const circles = svg.querySelectorAll("circle");
  assert.ok(circles.length >= 2, "single-point chart must render plotted point circles");
  const cross = svg.querySelector(".chart-crosshair");
  assert.ok(cross, "single-point chart must have crosshair");
  const cx = Number(cross.getAttribute("x1"));
  assert.ok(cx > 150 && cx < 420, `single-point x (${cx}) should be centered in plot area`);
  assert.equal(env.byId.get("familyMembers").querySelector(".mem-tl").querySelectorAll("svg").length, 1, "single-point member timeline renders SVG");
});

test("panel.html formats dates in fixed Asia/Shanghai timezone and adds year on cross-year ranges", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  // 2026-12-31T18:30:00Z is 2027-01-01 02:30:00 in Asia/Shanghai (UTC+8)
  const crossTs = Date.UTC(2026, 11, 31, 18, 30, 0);
  assert.equal(env.exports.date(crossTs), "2027/01/01 02:30:00");
  assert.equal(env.exports.shortDate(crossTs), "01/01 02:30");
  assert.equal(env.exports.shortDate(crossTs, true), "02:30");
  assert.equal(env.exports.shortDate(crossTs, false, true), "2027/01/01 02:30");

  // Cross-year trend chart includes 2026/ and 2027/ in X-axis ticks and pool meta bar
  const t2026 = Date.UTC(2026, 11, 29, 10, 0, 0); // 2026/12/29 18:00 CST
  const t2027 = Date.UTC(2027, 0, 2, 10, 0, 0);   // 2027/01/02 18:00 CST
  const reset2027 = Date.UTC(2027, 0, 5, 10, 0, 0);
  env.exports.renderFamilyReport({
    group: "跨年家庭",
    now: t2027,
    uploadAllowed: true,
    pools: [{
      name: "Gemini", start: t2026, reset: reset2027, read: t2027, used: 20, estimate: 1000,
      observations: [{ at: t2026, used: 5, usd: 50 }, { at: t2027, used: 20, usd: 200 }]
    }],
    members: [{
      name: "小林", you: true,
      usage: [{
        pool: "Gemini", input: 80, output: 120, cache: 0,
        timeline: [{ at: t2026, usd: 50 }, { at: t2027, usd: 200 }]
      }]
    }]
  });
  const xAxisText = env.byId.get("familyTrend").querySelector(".chart-x-axis").textContent;
  assert.match(xAxisText, /2026\/12\/29/);
  assert.match(xAxisText, /2027\/01\/02/);
  const poolMetaText = env.byId.get("familyPools").querySelector(".pool-meta-bar").textContent;
  assert.match(poolMetaText, /2026\/12\/29/);
  assert.match(poolMetaText, /2027\/01\/05/);
});

test("panel.html preserves scroll position on manual readFamily refresh and unlocks immediately on wheel/touchstart", async () => {
  const sampleReport = {
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used: 30, estimate: 1000 }],
    members: [{ name: "小林", you: true, usage: [{ pool: "Gemini", input: 100, output: 200, cache: 0 }] }]
  };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson({ server: "https://family.test", state: "sent", sent: NOW, until: RESET });
    if (body.op === "report") return okJson(sampleReport);
    return okJson({});
  }, { mainHeight: 1200 });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // Initial load complete; simulate user scrolled down to member list
  env.sandbox.scrollY = 460;
  env.scrollCalls.length = 0;

  await env.exports.readFamily();
  assert.equal(env.mainEl.style.minHeight, "1200px", "minHeight lock active during re-render frame");
  assert.ok(env.scrollCalls.some(c => c.top === 460 && c.behavior === "instant"), "scroll position restored immediately");

  // Complete rAF without user scroll -> minHeight lock released
  env.flushRaf();
  assert.equal(env.mainEl.style.minHeight, "", "minHeight lock cleared after rAF");

  // Second refresh: user scrolls via wheel before rAF -> lock immediately released and rAF does not snap back
  env.sandbox.scrollY = 520;
  env.scrollCalls.length = 0;
  await env.exports.readFamily();
  assert.equal(env.mainEl.style.minHeight, "1200px");
  env.sandbox.scrollY = 680;
  env.emitWindow("wheel", {});
  assert.equal(env.mainEl.style.minHeight, "", "wheel must immediately release minHeight lock");
  const callsAfterWheel = env.scrollCalls.length;
  env.flushRaf();
  assert.equal(env.scrollCalls.length, callsAfterWheel, "rAF must not override user scroll after wheel");
  assert.equal(env.sandbox.scrollY, 680);
});

test("panel.html maps update-failed, 5 new skipReasonLabels, and audit warning/anomaly to Chinese labels", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  // 1. update-failed state message and error classification
  assert.equal(env.exports.isErrorState("update-failed"), true);
  const updateFailedMsg = env.exports.resolveStateMessage("update-failed");
  assert.match(updateFailedMsg, /升级失败/);
  assert.doesNotMatch(updateFailedMsg, /状态未知/);

  // 2. renderLocalDiagnostics maps all 5 newly added skip reason keys without leaking raw English keys
  const newSkips = {
    "env-endpoint-override": 2,
    "hosts-hijack": 1,
    "env-signin-override": 3,
    "db-limit": 4,
    "foreign-owner": 5
  };
  env.exports.renderLocalDiagnostics({ skipped: newSkips });
  const diagEl = env.byId.get("localDiag");
  assert.equal(diagEl.hidden, false);
  const diagText = diagEl.textContent;
  assert.match(diagText, /环境变量端点覆盖 ×2/);
  assert.match(diagText, /Hosts 劫持 ×1/);
  assert.match(diagText, /环境变量登录覆盖 ×3/);
  assert.match(diagText, /数据库读取限额 ×4/);
  assert.match(diagText, /非本人归属会话 ×5/);
  for (const rawKey of Object.keys(newSkips)) {
    assert.equal(diagText.includes(rawKey), false, `localDiag must not leak raw skip key: ${rawKey}`);
  }

  // 3. auditSummary maps warning and anomaly to 异常告警 instead of 状态未知
  const warnSummary = env.exports.auditSummary({ status: "warning", samples: 6, signals: [{ kind: "gap" }] });
  const anomalySummary = env.exports.auditSummary({ status: "anomaly", samples: 8, signals: [{ kind: "leak_risk" }] });
  assert.match(warnSummary, /反向校验：异常告警/);
  assert.match(anomalySummary, /反向校验：异常告警/);
  assert.doesNotMatch(warnSummary, /状态未知/);
  assert.doesNotMatch(anomalySummary, /状态未知/);
});

test("panel.html renders incomplete, overlap, and retained tags on member cards and incomplete notice on local #pools", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  env.exports.renderFamilyReport({
    group: "覆盖度家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{
      name: "Gemini", start: START, reset: RESET, read: NOW, used: 35, estimate: 1000,
      audit: { status: "warning", samples: 5, signals: [{ kind: "gap", detail: "差额偏大" }] }
    }],
    members: [
      {
        name: "成员甲", you: true,
        usage: [{ pool: "Gemini", input: 40, output: 60, cache: 0, incomplete: true, overlap: true, retained: true }]
      },
      {
        name: "成员乙",
        usage: [{ pool: "Gemini", input: 20, output: 30, cache: 0, incomplete: false, overlap: false, retained: false }]
      }
    ]
  });

  const poolCardText = env.byId.get("familyPools").querySelector(".pool-card").textContent;
  assert.match(poolCardText, /反向校验：异常告警/);

  const cards = env.byId.get("familyMembers").querySelectorAll(".mem-card");
  assert.equal(cards.length, 2);
  const tags0 = cards[0].querySelectorAll(".tag").map(el => el.textContent);
  assert.ok(tags0.includes("部分覆盖"), `expected 部分覆盖 tag, got: ${tags0.join(", ")}`);
  assert.ok(tags0.includes("可能重叠"), `expected 可能重叠 tag, got: ${tags0.join(", ")}`);
  assert.ok(tags0.includes("保留较高记录"), `expected 保留较高记录 tag, got: ${tags0.join(", ")}`);

  const tags1 = cards[1].querySelectorAll(".tag").map(el => el.textContent);
  assert.equal(tags1.includes("部分覆盖"), false);
  assert.equal(tags1.includes("可能重叠"), false);
  assert.equal(tags1.includes("保留较高记录"), false);

  // Local #pools list renders 部分覆盖 alongside 可能重叠 and 本周额度曾恢复
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    sent: NOW,
    until: RESET,
    windows: [
      {
        pool: "Gemini",
        used: 35,
        read: NOW,
        reset: RESET,
        input: 12.5,
        output: 25.5,
        cache: 2,
        unpriced: 0,
        incomplete: true,
        overlap: true,
        recovered: true
      },
      {
        pool: "Claude",
        used: 10,
        read: NOW,
        reset: RESET,
        input: 5,
        output: 5,
        cache: 0,
        unpriced: 0,
        incomplete: false,
        overlap: false,
        recovered: false
      }
    ]
  }, false);

  const localItems = env.byId.get("pools").querySelectorAll(".local-pool-item");
  assert.equal(localItems.length, 2);
  assert.match(localItems[0].textContent, /部分覆盖/);
  assert.match(localItems[0].textContent, /可能重叠/);
  assert.match(localItems[0].textContent, /本周额度曾恢复/);
  assert.doesNotMatch(localItems[1].textContent, /部分覆盖|可能重叠|本周额度曾恢复/);
});

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

const VALID_INVITE = `https://family.test#${"a".repeat(80)}`;

test("panel.html async join accepts syncing without error lock, renders on next poll, clears #invite, and handles async failure", async () => {
  let statusResp = { busy: false, state: "off", server: "" };
  let joinResp = { busy: true, state: "syncing", server: "" };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "join") return okJson(joinResp);
    if (body.op === "report") return okJson({ state: "offline" });
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  const inviteEl = env.byId.get("invite");
  const joinBtn = env.byId.get("join");
  const st = env.byId.get("state");

  inviteEl.value = VALID_INVITE;
  env.exports.preview();
  assert.equal(joinBtn.disabled, false);

  // 1. Submit valid invite -> backend returns async syncing with empty server
  await joinBtn.onclick();
  assert.equal(st.dataset.err, "false", "syncing transition must not trigger error banner");
  assert.equal(st.dataset.ok, "false");
  assert.match(st.textContent, /正在核验授权并同步/);
  assert.equal(env.exports.getFlags().pinnedErrorUntil, 0, "syncing transition must not set 10s error lock");
  assert.equal(env.exports.getFlags().pendingJoin, true, "pendingJoin tracks in-flight async join");
  assert.equal(inviteEl.value, VALID_INVITE, "#invite stays populated until server confirms join");

  // 2. Subsequent 1.7s poll returns joined state -> immediately renders joined view and clears #invite
  statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  await env.exports.act("status", {}, true);
  assert.equal(env.byId.get("member").hidden, false, "joined view must render immediately on next poll");
  assert.equal(env.byId.get("setup").hidden, true);
  assert.equal(st.dataset.ok, "true");
  assert.equal(st.dataset.err, "false");
  assert.equal(inviteEl.value, "", "#invite must be cleared after async join completes");
  assert.equal(env.exports.getFlags().pendingJoin, false);
  assert.equal(joinBtn.disabled, true, "preview() refreshed after clearing #invite");

  // 3. Async join failing on next poll shows red error and preserves #invite for editing
  statusResp = { busy: false, state: "off", server: "" };
  await env.exports.act("status", {}, true);
  inviteEl.value = VALID_INVITE;
  env.exports.preview();
  await joinBtn.onclick();
  assert.equal(env.exports.getFlags().pendingJoin, true);

  statusResp = { busy: false, state: "invite", server: "" };
  await env.exports.act("status", {}, true);
  assert.equal(st.dataset.err, "true", "async join failure must show red error state");
  assert.match(st.textContent, /请检查完整邀请和服务地址/);
  assert.equal(inviteEl.value, VALID_INVITE, "failed join must preserve #invite for user edits");
  assert.equal(env.exports.getFlags().pendingJoin, false);
  assert.equal(joinBtn.disabled, false, "user can retry after async join failure");

  // 4. Synchronous join error triggers red error banner and 10s lock
  joinResp = { busy: false, state: "denied", server: "" };
  await joinBtn.onclick();
  assert.equal(st.dataset.err, "true");
  assert.ok(env.exports.getFlags().pinnedErrorUntil > Date.now(), "explicit error state sets error lock");
  assert.equal(inviteEl.value, VALID_INVITE);
});

test("panel.html splits poll and write locks so in-flight status polls never drop join, sync, or stop", async () => {
  let activePoll = null;
  const env = bootPanel(async body => {
    if (body.op === "status") {
      if (activePoll) return activePoll.promise;
      return okJson({ busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET });
    }
    if (body.op === "sync") return okJson({ busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET });
    if (body.op === "stop") return okJson({ busy: false, state: "off", server: "" });
    if (body.op === "join") return okJson({ busy: true, state: "syncing", server: "" });
    if (body.op === "report") return okJson({ state: "offline" });
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  // Start an in-flight status poll
  activePoll = deferred();
  const poll1 = env.exports.act("status", {}, true);
  assert.equal(env.exports.getFlags().polling, true);

  // Concurrent status poll while polling is skipped
  const callsBeforeDup = env.fetchCalls.length;
  const dupPoll = await env.exports.act("status", {}, true);
  assert.equal(dupPoll, null);
  assert.equal(env.fetchCalls.length, callsBeforeDup, "duplicate status poll must be skipped");

  // 1. Click sync while status poll is in-flight -> NOT dropped
  const syncPromise = env.byId.get("syncBtn").onclick();
  assert.equal(env.fetchCalls.at(-1).body.op, "sync", "sync must be sent while status poll is in-flight");
  await syncPromise;

  // 2. Click stop (#remove) while status poll is still in-flight -> NOT dropped
  env.byId.get("stop").onclick();
  const stopPromise = env.byId.get("remove").onclick();
  assert.equal(env.fetchCalls.at(-1).body.op, "stop", "stop must be sent while status poll is in-flight");
  assert.equal(env.fetchCalls.at(-1).body.consent, true);
  await stopPromise;

  // 3. Click join while status poll is still in-flight -> NOT dropped
  env.byId.get("invite").value = VALID_INVITE;
  env.exports.preview();
  const joinPromise = env.byId.get("join").onclick();
  assert.equal(env.fetchCalls.at(-1).body.op, "join", "join must be sent while status poll is in-flight");
  await joinPromise;

  // Finish the old poll cleanly
  activePoll.resolve(okJson({ busy: false, state: "sent", server: "https://family.test" }));
  await poll1;
  assert.equal(env.exports.getFlags().polling, false);
  assert.equal(env.exports.getFlags().writing, false);
});

test("panel.html discards stale status poll responses and errors that started before a foreground write", async () => {
  let pollDeferred = null;
  let stopDeferred = null;
  const env = bootPanel(async body => {
    if (body.op === "status") {
      if (pollDeferred) return pollDeferred.promise;
      return okJson({ busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET });
    }
    if (body.op === "stop") {
      if (stopDeferred) return stopDeferred.promise;
      return okJson({ busy: false, state: "off", server: "" });
    }
    if (body.op === "join") return okJson({ busy: true, state: "syncing", server: "" });
    if (body.op === "report") return okJson({ state: "offline" });
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  // 1. Poll starts while joined -> user stops -> stale poll resolves late with old joined snapshot
  pollDeferred = deferred();
  const stalePoll = env.exports.act("status", {}, true);
  env.byId.get("stop").onclick();
  await env.byId.get("remove").onclick();
  assert.equal(env.byId.get("member").hidden, true, "stop must switch UI to logged-out view");
  assert.equal(env.byId.get("setup").hidden, false);

  pollDeferred.resolve(okJson({ busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET }));
  const staleResult = await stalePoll;
  assert.equal(staleResult, null, "stale poll must be discarded");
  assert.equal(env.byId.get("member").hidden, true, "stale poll must not re-open joined view after stop");
  assert.equal(env.byId.get("setup").hidden, false);

  // 2. Poll starts while off -> user joins (syncing) -> stale poll rejects with network error
  pollDeferred = deferred();
  const staleErrPoll = env.exports.act("status", {}, true);
  env.byId.get("invite").value = VALID_INVITE;
  env.exports.preview();
  await env.byId.get("join").onclick();
  assert.equal(env.byId.get("state").dataset.err, "false");
  assert.match(env.byId.get("state").textContent, /正在核验授权并同步/);

  pollDeferred.reject(new Error("stale network failure"));
  assert.equal(await staleErrPoll, null);
  assert.equal(env.byId.get("state").dataset.err, "false", "stale poll error must not overwrite syncing state");
  assert.match(env.byId.get("state").textContent, /正在核验授权并同步/);
});

test("panel.html #remove disables buttons during stop and closes confirm bar only after backend confirms exit", async () => {
  let stopHandler = async () => okJson({ busy: false, state: "off", server: "" });
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson({ busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET });
    if (body.op === "stop") return stopHandler(body);
    if (body.op === "report") return okJson({ state: "offline" });
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  const stopBtn = env.byId.get("stop");
  const confirmBar = env.byId.get("confirm");
  const cancelBtn = env.byId.get("cancel");
  const removeBtn = env.byId.get("remove");
  const st = env.byId.get("state");

  // Open confirmation bar
  stopBtn.onclick();
  assert.equal(stopBtn.hidden, true);
  assert.equal(confirmBar.hidden, false);

  // 1. HTTP 503 keeps confirmation bar visible and displays error banner
  stopHandler = async () => ({ ok: false, status: 503, async json() { return {}; } });
  await removeBtn.onclick();
  assert.equal(confirmBar.hidden, false, "confirm bar must remain visible on HTTP 503");
  assert.equal(stopBtn.hidden, true);
  assert.equal(removeBtn.disabled, false, "remove button must re-enable after failure");
  assert.equal(cancelBtn.disabled, false);
  assert.equal(st.dataset.err, "true");
  assert.match(st.textContent, /插件正在同步/);

  // 2. Network error keeps confirmation bar visible and displays error banner
  stopHandler = async () => { throw new Error("network down"); };
  await removeBtn.onclick();
  assert.equal(confirmBar.hidden, false, "confirm bar must remain visible on network error");
  assert.equal(st.dataset.err, "true");
  assert.match(st.textContent, /无法连接本机插件/);

  // 3. Backend returning non-off state (storage error) keeps confirmation bar visible
  stopHandler = async () => okJson({ busy: false, state: "storage", server: "" });
  await removeBtn.onclick();
  assert.equal(confirmBar.hidden, false, "confirm bar must remain visible when stop returns storage error");
  assert.equal(st.dataset.err, "true");

  // 4. While stop is in-flight, buttons are disabled and duplicate clicks are ignored; closes on { state: "off", server: "" }
  const pendingStop = deferred();
  stopHandler = () => pendingStop.promise;
  const callsBeforeStop = env.fetchCalls.length;
  const inFlight = removeBtn.onclick();
  assert.equal(removeBtn.disabled, true, "remove button must be disabled while stop is in-flight");
  assert.equal(cancelBtn.disabled, true, "cancel button must be disabled while stop is in-flight");
  assert.equal(confirmBar.hidden, false, "confirm bar must stay visible while waiting for stop confirmation");
  removeBtn.click(); // duplicate click ignored
  assert.equal(env.fetchCalls.length, callsBeforeStop + 1, "duplicate remove click must not send second stop");

  pendingStop.resolve(okJson({ busy: false, state: "off", server: "" }));
  await inFlight;
  assert.equal(confirmBar.hidden, true, "confirm bar closes after backend confirms state==='off' and empty server");
  assert.equal(stopBtn.hidden, false);
  assert.equal(removeBtn.disabled, false);
  assert.equal(cancelBtn.disabled, false);
  assert.equal(env.byId.get("member").hidden, true);
  assert.equal(env.byId.get("setup").hidden, false);
});

function makeFamilyReport(used = 25, usd = 120) {
  return {
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used, estimate: 1000 }],
    members: [{ name: "小林", you: true, usage: [{ pool: "Gemini", input: usd, output: 0, cache: 0 }] }]
  };
}

test("panel.html auto-refreshes read-only report when data.sent advances without duplicating initial load and resets on stop", async () => {
  let nowMs = NOW;
  let statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  let reportUsed = 25;
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "report") return okJson(makeFamilyReport(reportUsed, reportUsed * 4));
    if (body.op === "stop") return okJson({ busy: false, state: "off", server: "" });
    return okJson({});
  }, { now: () => nowMs });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  assert.equal(reportCalls().length, 1, "initial joined load must fetch report exactly once");
  assert.deepEqual(reportCalls()[0].body, { op: "report" });
  assert.equal(env.exports.getFlags().lastSeenSent, NOW);
  assert.equal(env.exports.getFlags().lastReportFetchAt, NOW);

  // Subsequent poll with unchanged data.sent must not re-fetch report
  nowMs += 1700;
  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 1, "unchanged data.sent must not trigger report fetch");

  // Scroll down, then advance data.sent -> triggers read-only report fetch and preserves scroll
  env.sandbox.scrollX = 0;
  env.sandbox.scrollY = 240;
  reportUsed = 40;
  nowMs += 1700;
  statusResp = { ...statusResp, sent: NOW + 5000 };
  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "advancing data.sent must trigger exactly one read-only report refresh");
  assert.deepEqual(reportCalls()[1].body, { op: "report" });
  assert.equal(env.exports.getFlags().lastSeenSent, NOW + 5000);
  assert.equal(env.exports.getFlags().lastReportFetchAt, nowMs);
  assert.equal(env.sandbox.scrollY, 240, "auto-refresh must preserve scroll position");

  // Repeating the same newer data.sent does not fetch again
  nowMs += 1700;
  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2);

  // Stopping resets lastSeenSent and lastReportFetchAt; rejoining fetches once cleanly
  env.byId.get("stop").onclick();
  await env.byId.get("remove").onclick();
  assert.equal(env.exports.getFlags().reportLoaded, false);
  assert.equal(env.exports.getFlags().lastSeenSent, 0);
  assert.equal(env.exports.getFlags().lastReportFetchAt, 0);

  nowMs += 1700;
  statusResp = { ...statusResp, sent: NOW + 6000 };
  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3, "rejoining after stop must fetch initial report once");
  assert.equal(env.exports.getFlags().lastSeenSent, NOW + 6000);
});

test("panel.html throttles host visibility and document visibilitychange report refreshes to 30s and resets on manual refresh", async () => {
  let nowMs = NOW;
  const parentWin = { postMessage() {} };
  const statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "report") return okJson(makeFamilyReport(30, 120));
    return okJson({});
  }, { now: () => nowMs, parentWindow: parentWin });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  const sendHostVisibility = visible => env.emitWindow("message", {
    source: parentWin,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible }
  });

  assert.equal(reportCalls().length, 1);

  // 1. Host visibility return before 30s is throttled (status still runs, report does not)
  sendHostVisibility(false);
  nowMs += 29_999;
  sendHostVisibility(true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 1, "host visibility return <30s must not trigger report fetch");

  // 2. Host visibility return at >=30s triggers one read-only report fetch
  sendHostVisibility(false);
  nowMs += 1;
  sendHostVisibility(true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "host visibility return >=30s must trigger report fetch");
  assert.deepEqual(reportCalls()[1].body, { op: "report" });

  // 3. Browser visibilitychange before 30s is throttled
  env.doc.hidden = true;
  env.emitDocument("visibilitychange");
  nowMs += 20_000;
  env.doc.hidden = false;
  env.emitDocument("visibilitychange");
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "visibilitychange <30s must not trigger report fetch");

  // 4. Browser visibilitychange at >=30s triggers one read-only report fetch
  env.doc.hidden = true;
  env.emitDocument("visibilitychange");
  nowMs += 10_000;
  env.doc.hidden = false;
  env.emitDocument("visibilitychange");
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3, "visibilitychange >=30s must trigger report fetch");

  // 5. Manual click on #readFamily resets the 30s throttle window
  nowMs += 10_000;
  await env.byId.get("readFamily").onclick();
  assert.equal(reportCalls().length, 4);
  assert.equal(env.exports.getFlags().lastReportFetchAt, nowMs);

  env.doc.hidden = true;
  env.emitDocument("visibilitychange");
  nowMs += 25_000;
  env.doc.hidden = false;
  env.emitDocument("visibilitychange");
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 4, "manual refresh must reset 30s visibility throttle window");
});

test("panel.html refreshes report every 90s via single 1700ms interval when visible and pauses when hidden or sessionExpired", async () => {
  let nowMs = NOW;
  let statusCode = 200;
  const parentWin = { postMessage() {} };
  const statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  const env = bootPanel(async body => {
    if (statusCode === 403) return { ok: false, status: 403, async json() { return {}; } };
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "report") return okJson(makeFamilyReport(35, 140));
    return okJson({});
  }, { now: () => nowMs, parentWindow: parentWin });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(env.intervals.length, 1, "panel.html must keep a single 1700ms interval");
  assert.equal(env.intervals[0].ms, 1700);

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  assert.equal(reportCalls().length, 1);

  // Before 90s: 1700ms tick polls status only
  nowMs += 89_999;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 1, "visible poll before 90s must not refresh report");

  // At 90s: 1700ms tick polls status and refreshes report once
  nowMs += 1;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "visible poll at 90s must refresh report once");
  assert.deepEqual(reportCalls()[1].body, { op: "report" });

  // Immediately next 1700ms tick does not re-fetch report
  nowMs += 1700;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2);

  // Hidden (document.hidden or hostVisible=false) pauses both polling and report refresh even past 90s
  nowMs += 120_000;
  env.doc.hidden = true;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "document.hidden must pause 90s report refresh");

  env.doc.hidden = false;
  env.emitWindow("message", {
    source: parentWin,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible: false }
  });
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "host visibility=false must pause 90s report refresh");

  // Session expiry (403) clears interval and blocks subsequent auto-refreshes
  env.emitWindow("message", {
    source: parentWin,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible: true }
  });
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3);

  statusCode = 403;
  nowMs += 120_000;
  await env.exports.act("status", {}, true);
  assert.equal(env.exports.getFlags().sessionExpired, true);
  assert.equal(env.intervals[0].cleared, true);

  env.doc.hidden = true;
  env.emitDocument("visibilitychange");
  env.doc.hidden = false;
  env.emitDocument("visibilitychange");
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3, "sessionExpired must suppress visibility and poll report refreshes");
});

test("panel.html coordinates auto-refresh with PR #44 writing/polling/actionSeq and readingFamily locks", async () => {
  let nowMs = NOW;
  let syncDeferred = null;
  let reportDeferred = null;
  let statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "sync") {
      if (syncDeferred) return syncDeferred.promise;
      return okJson({ ...statusResp, sent: NOW + 10_000 });
    }
    if (body.op === "report") {
      if (reportDeferred) return reportDeferred.promise;
      return okJson(makeFamilyReport(45, 180));
    }
    return okJson({});
  }, { now: () => nowMs });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  assert.equal(reportCalls().length, 1);

  // 1. While a foreground write (sync) is in-flight, visibility/poll/render must NOT start background report fetches
  syncDeferred = deferred();
  const syncPromise = env.byId.get("syncBtn").onclick();
  assert.equal(env.exports.getFlags().writing, true);

  nowMs += 120_000;
  assert.equal(env.exports.maybeRefreshFamilyReport(30_000), false, "writing lock must block visibility/poll report refresh");
  env.intervals[0].fn();
  env.emitDocument("visibilitychange");
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 1, "no background report fetch may fire while writing is true");

  // Even if sync returns a newer data.sent synchronously while writing is still true inside act(),
  // render() defers the refresh until writing clears, then next status poll picks it up.
  statusResp = { ...statusResp, sent: NOW + 10_000 };
  syncDeferred.resolve(okJson(statusResp));
  await syncPromise;
  assert.equal(env.exports.getFlags().writing, false);
  assert.equal(reportCalls().length, 1, "report refresh is not started mid-write");

  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "next status poll after write finishes refreshes report for new data.sent");
  assert.equal(env.exports.getFlags().lastSeenSent, NOW + 10_000);

  // 2. While readingFamily is in-flight, concurrent visibility/poll/data.sent triggers are deduplicated
  reportDeferred = deferred();
  nowMs += 120_000;
  const manualRead = env.exports.readFamily();
  assert.equal(env.exports.getFlags().readingFamily, true);
  assert.equal(reportCalls().length, 3);

  assert.equal(env.exports.maybeRefreshFamilyReport(0), false, "readingFamily lock must prevent concurrent report fetch");
  statusResp = { ...statusResp, sent: NOW + 20_000 };
  await env.exports.act("status", {}, true);
  assert.equal(reportCalls().length, 3, "in-flight report fetch must not be duplicated");

  reportDeferred.resolve(okJson(makeFamilyReport(55, 220)));
  await manualRead;
  assert.equal(env.exports.getFlags().readingFamily, false);
  assert.equal(env.exports.getFlags().lastSeenSent, NOW + 10_000, "lastSeenSent must not advance while report fetch was in-flight");

  // Once the in-flight report finishes, the next status poll picks up the newer data.sent
  reportDeferred = null;
  await env.exports.act("status", {}, true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 4, "post-sync report refresh must fire after prior in-flight readFamily completes");
  assert.equal(env.exports.getFlags().lastSeenSent, NOW + 20_000);
});

test("panel.html guards readFamily with reportSeq so stale group A responses cannot overwrite group B or block group B initial load", async () => {
  let nowMs = NOW;
  let statusResp = { busy: false, state: "sent", server: "https://family-a.test", sent: NOW, until: RESET, scope: { cli: true } };
  const pendingReports = [];
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "stop") return okJson({ busy: false, state: "off", server: "" });
    if (body.op === "join") return okJson({ busy: false, state: "sent", server: body.server, sent: NOW + 1000, until: RESET, scope: { cli: true } });
    if (body.op === "report") {
      const d = deferred();
      pendingReports.push(d);
      return d.promise;
    }
    return okJson({});
  }, { now: () => nowMs });
  await new Promise(r => setImmediate(r));

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  assert.equal(reportCalls().length, 1, "group A initial report fetch started");
  assert.equal(env.exports.getFlags().readingFamily, true);
  assert.equal(env.exports.getFlags().activeServer, "https://family-a.test");
  const reportA = pendingReports[0];

  // 1. Stop group A and immediately join group B while group A's report is still in-flight
  nowMs += 1000;
  env.byId.get("stop").onclick();
  await env.byId.get("remove").onclick();
  assert.equal(env.exports.getFlags().activeServer, "");
  assert.equal(env.exports.getFlags().readingFamily, false, "stop must release readingFamily so new group is not blocked");
  assert.equal(env.exports.getFlags().hasRenderedReport, false);
  assert.equal(env.exports.getFlags().lastReportFetchAt, 0);

  nowMs += 1000;
  statusResp = { busy: false, state: "sent", server: "https://family-b.test", sent: NOW + 1000, until: RESET, scope: { cli: true } };
  await env.exports.act("join", { invite: "B-INVITE", server: "https://family-b.test" });
  assert.equal(reportCalls().length, 2, "group B initial readFamily must fire immediately without being dropped by stale group A request");
  assert.equal(env.exports.getFlags().readingFamily, true);
  assert.equal(env.exports.getFlags().activeServer, "https://family-b.test");
  const groupBFetchAt = env.exports.getFlags().lastReportFetchAt;
  assert.equal(groupBFetchAt, nowMs);
  const reportB = pendingReports[1];

  // 2. Stale group A response arrives while group B request is still in-flight -> MUST be ignored completely
  reportA.resolve(okJson({ ...makeFamilyReport(88, 350), group: "家庭 A" }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(env.exports.getFlags().hasRenderedReport, false, "stale group A response must not mark hasRenderedReport=true");
  assert.notEqual(env.byId.get("familyName").textContent, "家庭 A", "stale group A response must not overwrite group B DOM");
  assert.equal(env.exports.getFlags().readingFamily, true, "stale group A finally must not clear group B readingFamily lock");
  assert.equal(env.exports.getFlags().lastReportFetchAt, groupBFetchAt);

  // 3. Group B response arrives -> renders group B cleanly
  reportB.resolve(okJson({ ...makeFamilyReport(22, 90), group: "家庭 B" }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.exports.getFlags().readingFamily, false);
  assert.equal(env.byId.get("familyName").textContent, "家庭 B");

  // 4. Direct server switch (B -> C) without intermediate !data.server while B refresh is in-flight
  nowMs += 1000;
  const inflightB = env.exports.readFamily();
  assert.equal(reportCalls().length, 3);
  const staleB = pendingReports[2];

  nowMs += 1000;
  env.exports.render({ busy: false, state: "sent", server: "https://family-c.test", sent: NOW + 2000, until: RESET, scope: { cli: true } }, true);
  assert.equal(reportCalls().length, 4, "direct server switch must start group C initial readFamily");
  const reportC = pendingReports[3];

  staleB.resolve(okJson({ ...makeFamilyReport(77, 300), group: "家庭 B 旧数据" }));
  await inflightB;
  assert.equal(env.exports.getFlags().hasRenderedReport, false);
  assert.equal(env.exports.getFlags().readingFamily, true);

  reportC.resolve(okJson({ ...makeFamilyReport(11, 44), group: "家庭 C" }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(env.byId.get("familyName").textContent, "家庭 C");
  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.exports.getFlags().readingFamily, false);

  // 5. Exit (!data.server) while report is in-flight, and stale response returns while logged out (no rejoin)
  nowMs += 1000;
  const inflightC = env.exports.readFamily();
  assert.equal(reportCalls().length, 5);
  const staleC = pendingReports[4];

  env.exports.render({ busy: false, state: "off", server: "" }, true);
  assert.equal(env.exports.getFlags().activeServer, "");
  assert.equal(env.exports.getFlags().lastReportFetchAt, 0);

  staleC.resolve({ ok: false, status: 403, async json() { return {}; } });
  await inflightC;
  assert.equal(env.exports.getFlags().hasRenderedReport, false);
  assert.equal(env.exports.getFlags().lastReportFetchAt, 0);
  assert.equal(env.exports.getFlags().sessionExpired, false, "stale 403 after logout must not mark sessionExpired");

  // 6. !reportLoaded branch must not call readFamily when sessionExpired is true
  env.exports.markSessionExpired();
  assert.equal(env.exports.getFlags().sessionExpired, true);
  env.exports.render({ busy: false, state: "sent", server: "https://family-c.test", sent: NOW + 3000, until: RESET }, false);
  assert.equal(reportCalls().length, 5, "initial !reportLoaded render must respect sessionExpired");
  assert.equal(env.exports.getFlags().reportLoaded, false);
});

test("panel.html throttles auto-refresh retries to 30s (visibility) and 90s (poll) after transient report failures", async () => {
  let nowMs = NOW;
  let reportMode = "ok";
  const parentWin = { postMessage() {} };
  const statusResp = { busy: false, state: "sent", server: "https://family.test", sent: NOW, until: RESET, scope: { cli: true } };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson(statusResp);
    if (body.op === "report") {
      if (reportMode === "503") return { ok: false, status: 503, async json() { return {}; } };
      if (reportMode === "offline") return okJson({ state: "offline" });
      if (reportMode === "throw") throw new Error("network down");
      return okJson(makeFamilyReport(30, 120));
    }
    return okJson({});
  }, { now: () => nowMs, parentWindow: parentWin });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const reportCalls = () => env.fetchCalls.filter(c => c.body.op === "report");
  const sendHostVisibility = visible => env.emitWindow("message", {
    source: parentWin,
    origin: "http://127.0.0.1:4321",
    data: { familyBridge: 1, type: "visibility", visible }
  });
  assert.equal(reportCalls().length, 1);
  assert.equal(env.exports.getFlags().hasRenderedReport, true);

  // 1. 503 failure still sets lastReportFetchAt and enforces 30s visibility throttle
  reportMode = "503";
  nowMs += 90_000;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2);
  assert.equal(env.exports.getFlags().hasRenderedReport, true, "503 must preserve prior rendered report");
  assert.equal(env.exports.getFlags().lastReportFetchAt, nowMs);

  sendHostVisibility(false);
  nowMs += 29_999;
  sendHostVisibility(true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 2, "visibility retry <30s after 503 failure must be throttled");

  reportMode = "offline";
  sendHostVisibility(false);
  nowMs += 1;
  sendHostVisibility(true);
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3, "visibility retry at 30s after 503 failure must fire");
  assert.equal(env.exports.getFlags().hasRenderedReport, true, "offline must preserve prior rendered report");

  // 2. Network/offline failure enforces 90s periodic poll throttle boundary
  nowMs += 89_999;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 3, "poll retry <90s after offline failure must be throttled");

  reportMode = "throw";
  nowMs += 1;
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 4, "poll retry at 90s after offline failure must fire");
  assert.equal(env.exports.getFlags().hasRenderedReport, true, "network error must preserve prior rendered report");

  // Immediately after network throw, <30s visibility and <90s poll remain throttled
  env.doc.hidden = true;
  env.emitDocument("visibilitychange");
  nowMs += 29_999;
  env.doc.hidden = false;
  env.emitDocument("visibilitychange");
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(reportCalls().length, 4, "retries <30s/<90s after network error must stay throttled");
});

test("panel.html renders 4 auto-upgrade badge states and manual upgrade button labels", () => {
  const env = bootPanel(body => {
    if (body.op === "report") {
      return okJson({ group: "家庭", now: NOW, uploadAllowed: true, pools: [], members: [] });
    }
    return okJson({
      server: "https://family.test",
      state: "sent",
      scope: { cli: true },
      sent: NOW,
      until: RESET,
      intervalSeconds: 300,
      version: "1.2.6",
      autoUpgrade: true,
      serverAutoUpgrade: true
    });
  });

  const badge = env.byId.get("autoUpgradeBadge");
  const toggle = env.byId.get("autoUpgradeToggle");
  const btn = env.byId.get("checkUpgrade");
  const sent = env.byId.get("sent");

  // Default: both ON, no available update -> badge hidden, button says 检查更新.
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: true,
    serverAutoUpgrade: true
  });
  assert.equal(toggle.checked, true);
  assert.equal(badge.hidden, true);
  assert.equal(btn.textContent, "检查更新");

  // 1. Admin manual target when local auto-upgrade is OFF.
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: false,
    serverAutoUpgrade: false,
    availableUpdate: "1.2.9",
    manualTarget: true
  });
  assert.equal(toggle.checked, false);
  assert.equal(badge.hidden, false);
  assert.equal(badge.className, "tag warning");
  assert.equal(badge.textContent, "管理员定向推送 1.2.9（本机已关闭自动更新）");
  assert.equal(btn.textContent, "立即升级 1.2.9");
  assert.match(sent.textContent, /管理员已定向推送 1\.2\.9/);

  // 2. Both server and local disabled (no manual target).
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: false,
    serverAutoUpgrade: false,
    availableUpdate: "1.2.8",
    manualTarget: false
  });
  assert.equal(badge.hidden, false);
  assert.equal(badge.className, "tag warning");
  assert.equal(badge.textContent, "服务端与本机均已关闭静默自动升级");
  assert.equal(btn.textContent, "立即升级 1.2.8");

  // 3. Server disabled only (local ON).
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: true,
    serverAutoUpgrade: false
  });
  assert.equal(toggle.checked, true);
  assert.equal(badge.hidden, false);
  assert.equal(badge.className, "tag warning");
  assert.equal(badge.textContent, "服务端已关闭静默自动升级");
  assert.equal(btn.textContent, "检查更新");

  // 4a. Local disabled with available update -> 待手动升级 <ver>.
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: false,
    serverAutoUpgrade: true,
    availableUpdate: "1.2.7"
  });
  assert.equal(badge.hidden, false);
  assert.equal(badge.className, "tag");
  assert.equal(badge.textContent, "待手动升级 1.2.7");
  assert.equal(btn.textContent, "立即升级 1.2.7");

  // 4b. Local disabled without available update -> 已关闭本机静默自动更新.
  env.exports.render({
    server: "https://family.test",
    state: "sent",
    scope: { cli: true },
    sent: NOW,
    until: RESET,
    intervalSeconds: 300,
    version: "1.2.6",
    autoUpgrade: false,
    serverAutoUpgrade: true
  });
  assert.equal(badge.hidden, false);
  assert.equal(badge.className, "tag");
  assert.equal(badge.textContent, "已关闭本机静默自动更新");
  assert.equal(btn.textContent, "检查更新");
});

test("panel.html autoUpgradeToggle persists via set-auto-upgrade, rolls back on failure, and checkUpgrade triggers upgrade", async () => {
  let setMode = "ok";
  let upgradeMode = "up-to-date";
  let currentAuto = true;
  const env = bootPanel(body => {
    if (body.op === "report") {
      return okJson({ group: "家庭", now: NOW, uploadAllowed: true, pools: [], members: [] });
    }
    if (body.op === "set-auto-upgrade") {
      if (setMode === "storage") {
        return okJson({
          server: "https://family.test",
          state: "storage",
          scope: { cli: true },
          sent: NOW,
          until: RESET,
          version: "1.2.6",
          autoUpgrade: currentAuto
        });
      }
      if (setMode === "503") {
        return { ok: false, status: 503, async json() { return {}; } };
      }
      if (setMode === "throw") {
        throw new Error("connection refused");
      }
      currentAuto = Boolean(body.autoUpgrade);
      return okJson({
        server: "https://family.test",
        state: "sent",
        scope: { cli: true },
        sent: NOW,
        until: RESET,
        version: "1.2.6",
        autoUpgrade: currentAuto,
        serverAutoUpgrade: true
      });
    }
    if (body.op === "upgrade") {
      if (upgradeMode === "async") {
        return okJson({
          server: "https://family.test",
          state: "sent",
          busy: true,
          scope: { cli: true },
          sent: NOW,
          until: RESET,
          version: "1.2.6",
          autoUpgrade: currentAuto,
          serverAutoUpgrade: true
        });
      }
      return okJson({
        server: "https://family.test",
        state: "sent",
        busy: false,
        scope: { cli: true },
        sent: NOW,
        until: RESET,
        version: "1.2.6",
        autoUpgrade: currentAuto,
        serverAutoUpgrade: true,
        upgradeResult: upgradeMode
      });
    }
    return okJson({
      server: "https://family.test",
      state: "sent",
      scope: { cli: true },
      sent: NOW,
      until: RESET,
      version: "1.2.6",
      autoUpgrade: currentAuto,
      serverAutoUpgrade: true,
      upgradeResult: upgradeMode === "async" ? "installed" : "",
      update: upgradeMode === "async" ? "1.2.9" : ""
    });
  });

  await new Promise(r => setImmediate(r));
  const toggle = env.byId.get("autoUpgradeToggle");
  const stateEl = env.byId.get("state");
  const checkBtn = env.byId.get("checkUpgrade");

  assert.equal(toggle.checked, true);

  // 1. Toggle OFF succeeds.
  toggle.checked = false;
  toggle.onchange();
  await new Promise(r => setImmediate(r));
  assert.equal(toggle.checked, false, "toggle stays unchecked on success");
  assert.match(stateEl.textContent, /已关闭本机静默自动更新/);
  assert.ok(env.fetchCalls.some(c => c.body.op === "set-auto-upgrade" && c.body.autoUpgrade === false));

  // 2. Toggle ON fails with storage -> rolls back to false.
  setMode = "storage";
  toggle.checked = true;
  toggle.onchange();
  await new Promise(r => setImmediate(r));
  assert.equal(toggle.checked, false, "toggle must roll back to false on storage error");
  assert.match(stateEl.textContent, /无法保存本机更新设置/);

  // 3. Toggle ON fails with 503 -> rolls back to false.
  setMode = "503";
  toggle.checked = true;
  toggle.onchange();
  await new Promise(r => setImmediate(r));
  assert.equal(toggle.checked, false, "toggle must roll back to false on 503");

  // 4. Toggle ON fails with network throw -> rolls back to false.
  setMode = "throw";
  toggle.checked = true;
  toggle.onchange();
  await new Promise(r => setImmediate(r));
  assert.equal(toggle.checked, false, "toggle must roll back to false on network error");
  assert.match(stateEl.textContent, /无法连接本机插件/);

  // 5. Clicking checkUpgrade triggers op: "upgrade" and surfaces synchronous result.
  upgradeMode = "up-to-date";
  checkBtn.onclick();
  await new Promise(r => setImmediate(r));
  assert.ok(env.fetchCalls.some(c => c.body.op === "upgrade"));
  assert.equal(stateEl.textContent, "当前已是最新版本。");

  // 6. Async upgrade reports busy first, then displays installed message on next status poll.
  upgradeMode = "async";
  checkBtn.onclick();
  await new Promise(r => setImmediate(r));
  assert.equal(stateEl.textContent, "正在检查并安装更新…");
  await env.exports.act("status", {}, true);
  assert.match(stateEl.textContent, /已下载并安装新版本 1\.2\.9/);
});

test("panel.html narrow-screen Y-axis widens left track to >=44px with synced xwrap padding and preserves desktop 52px layout", async () => {
  // Desktop default (>460px) preserved
  assert.match(panelHtml, /\.mem-tl-plot\s*\{\s*display:\s*grid;\s*grid-template-columns:\s*52px minmax\(0,\s*1fr\);\s*gap:\s*5px\s*\}/);
  assert.match(panelHtml, /\.mem-tl-xwrap\s*\{\s*padding-left:\s*57px\s*\}/);

  // Narrow screen (<=460px): left column >= 44px and xwrap padding-left === leftCol + gap
  const mediaMatch = panelHtml.match(/@media\s*\(max-width:\s*460px\)\s*\{([\s\S]*?)\n\}/);
  assert.ok(mediaMatch, "panel.html must define @media (max-width: 460px)");
  const mediaBody = mediaMatch[1];
  const plotMatch = mediaBody.match(/\.mem-tl-plot\s*\{[^}]*grid-template-columns:\s*(\d+)px\s+minmax\(0,\s*1fr\)[^}]*gap:\s*(\d+)px/);
  const xwrapMatch = mediaBody.match(/\.mem-tl-xwrap\s*\{[^}]*padding-left:\s*(\d+)px/);
  assert.ok(plotMatch, "narrow-screen @media must configure .mem-tl-plot grid-template-columns and gap");
  assert.ok(xwrapMatch, "narrow-screen @media must configure .mem-tl-xwrap padding-left");
  const leftColPx = Number(plotMatch[1]);
  const gapPx = Number(plotMatch[2]);
  const xwrapPadPx = Number(xwrapMatch[1]);
  assert.ok(leftColPx >= 44, `narrow-screen .mem-tl-plot left column must be >= 44px, got ${leftColPx}px`);
  assert.equal(xwrapPadPx, leftColPx + gapPx, "narrow-screen .mem-tl-xwrap padding-left must equal left column + gap");

  // Axis formatting for 6-7 char labels ($123.4 / $0.0012) stays compact and finite
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));
  assert.equal(env.exports.moneyAxis(0.0012), "$0.0012");
  assert.equal(env.exports.moneyAxis(123.4), "$123");
  assert.deepEqual(env.exports.formatMoneyAxisTicks(0.0012, [0, 0.5, 1]), ["$0", "$0.0006", "$0.0012"]);
  assert.deepEqual(env.exports.formatMoneyAxisTicks(9.8, [0, 0.5, 1]), ["$0", "$4.9", "$9.8"]);
});

test("panel.html renderMemberTimeline uses unified isBuckets so full-cycle cycleTimeline draws solid line across >2h gaps", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  const cycleStart = START - 24 * HOUR;
  const earlyResetAt = START;
  const pool = {
    name: "Gemini",
    cycleStart,
    start: earlyResetAt,
    reset: RESET,
    read: NOW,
    used: 20,
    estimate: 1000,
    earlyResetCount: 1,
    earlyResetAt,
    earlyResets: [earlyResetAt]
  };
  const use = {
    pool: "Gemini",
    input: 50,
    output: 50,
    cache: 0,
    // timelineSource intentionally NOT "buckets" to verify cycleTimeline full-cycle fallback
    timelineSource: "samples",
    cycleTimeline: [
      { at: cycleStart + HOUR, usd: 100 },
      { at: cycleStart + 6 * HOUR, usd: 250 }, // 5h idle gap (> 2h / 90m SLEEP_GAP_MS)
      { at: earlyResetAt + 4 * HOUR, usd: 400 }
    ],
    timeline: [
      { at: earlyResetAt + HOUR, usd: 50 },
      { at: earlyResetAt + 5 * HOUR, usd: 100 } // 4h idle gap (> 90m SLEEP_GAP_MS)
    ]
  };

  // Full-cycle scope: cycleTimeline is bucketed -> title is 30m 分桶时序 and NO dashed gap path
  const fullHost = env.doc.createElement("div");
  env.doc.body.append(fullHost);
  env.exports.renderMemberTimeline(fullHost, use, pool, "var(--member-0)", null, NOW, "m1", "full");
  assert.match(fullHost.textContent, /本周期 30m 分桶时序/);
  const fullPaths = fullHost.querySelectorAll("path");
  const fullGapPaths = fullPaths.filter(p => p.getAttribute("stroke-dasharray") === "3 3");
  const fullSolidPaths = fullPaths.filter(p => p.getAttribute("stroke-width") === "1.7");
  assert.equal(fullGapPaths.length, 0, "full-cycle cycleTimeline must pass Infinity gapMS and draw no dashed gap path");
  assert.equal(fullSolidPaths.length, 1, "full-cycle cycleTimeline must draw continuous solid path");

  // Post-reset scope with non-bucket timelineSource: title is 本周期消耗时序 and >2h gap draws dashed gap path
  const postHost = env.doc.createElement("div");
  env.doc.body.append(postHost);
  env.exports.renderMemberTimeline(postHost, use, pool, "var(--member-0)", null, NOW, "m1", "post");
  assert.match(postHost.textContent, /本周期消耗时序/);
  const postPaths = postHost.querySelectorAll("path");
  const postGapPaths = postPaths.filter(p => p.getAttribute("stroke-dasharray") === "3 3");
  assert.equal(postGapPaths.length, 1, "non-bucket post-reset timeline must still draw dashed gap path across >2h silence");
});

test("panel.html posts familyBridge reconnect on 403 and consecutive network disconnects with deduplication", async () => {
  // 1. HTTP 403 in act() triggers reconnect once with reason="token-expired"
  const sent403 = [];
  const parent403 = { postMessage(msg, target) { sent403.push({ msg, target }); } };
  const env403 = bootPanel(async () => ({ ok: false, status: 403, async json() { return {}; } }), { parentWindow: parent403 });
  await new Promise(r => setImmediate(r));
  await env403.exports.act("status", {}, true);

  const reconnectMsgs403 = sent403.filter(x => x.msg?.familyBridge === 1 && x.msg?.type === "reconnect");
  assert.equal(reconnectMsgs403.length, 1, "403 must post exactly one deduplicated reconnect message");
  assert.equal(reconnectMsgs403[0].msg.reason, "token-expired");
  assert.equal(env403.exports.getFlags().sessionExpired, true);
  assert.equal(env403.exports.getFlags().reconnectRequested, true);

  // 2. Consecutive network errors (fetch rejects) trigger reconnect on 3rd failure, not on 1st/2nd
  const sentNet = [];
  const parentNet = { postMessage(msg, target) { sentNet.push({ msg, target }); } };
  let failNetwork = false;
  const envNet = bootPanel(async body => {
    if (failNetwork) throw new Error("Failed to fetch");
    if (body.op === "status") return okJson({ state: "sent", server: "https://family.test", sent: NOW, until: RESET });
    if (body.op === "report") return okJson(makeFamilyReport(20, 80));
    return okJson({});
  }, { parentWindow: parentNet });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  failNetwork = true;
  await envNet.exports.act("status", {}, true);
  await envNet.exports.act("status", {}, true);
  assert.equal(sentNet.filter(x => x.msg?.type === "reconnect").length, 0, "1-2 transient network errors must not trigger reconnect");
  assert.equal(envNet.exports.getFlags().sessionExpired, false);

  await envNet.exports.act("status", {}, true);
  const reconnectMsgsNet = sentNet.filter(x => x.msg?.familyBridge === 1 && x.msg?.type === "reconnect");
  assert.equal(reconnectMsgsNet.length, 1, "3rd consecutive network disconnect must trigger reconnect");
  assert.equal(reconnectMsgsNet[0].msg.reason, "network-disconnected");
  assert.equal(envNet.exports.getFlags().sessionExpired, true);
});

test("panel.html isolates non-fatal runtime errors and unhandledrejection locally without posting host error", async () => {
  const sent = [];
  const parentWin = { postMessage(msg, target) { sent.push({ msg, target }); } };
  const origConsoleError = console.error;
  const logged = [];
  console.error = (...args) => logged.push(args);
  try {
    const env = bootPanel(async () => okJson({ state: "off", server: "" }), { parentWindow: parentWin });
    await new Promise(r => setImmediate(r));

    env.emitWindow("error", { error: new TypeError("minor render glitch"), message: "minor render glitch" });
    let prevented = false;
    env.emitWindow("unhandledrejection", {
      reason: new Error("transient async glitch"),
      preventDefault() { prevented = true; }
    });

    assert.equal(prevented, true, "unhandledrejection must call preventDefault()");
    assert.equal(sent.filter(x => x.msg?.type === "error").length, 0, "non-fatal errors must NOT post type=error to host");
    assert.ok(logged.length >= 2, "non-fatal errors must be logged locally");
    assert.equal(env.intervals[0].cleared, false, "polling interval must remain active after non-fatal error");
    assert.match(env.byId.get("state").textContent, /临时异常/);

    // Explicit fatal error is still forwarded with fatal: true
    const fatalErr = Object.assign(new Error("fatal boot corruption"), { fatal: true });
    env.emitWindow("error", { error: fatalErr, message: fatalErr.message });
    const fatalMsgs = sent.filter(x => x.msg?.type === "error");
    assert.equal(fatalMsgs.length, 1);
    assert.equal(fatalMsgs[0].msg.fatal, true);
  } finally {
    console.error = origConsoleError;
  }
});

test("page/boot.js handles reconnect with origin checks, stale-endpoint skipping, backoff remount, and non-rejecting error notice", async () => {
  const oldToken = "a".repeat(64);
  const newToken = "b".repeat(64);
  const oldUrl = `http://127.0.0.1:4100/#${oldToken}`;
  const newUrl = `http://127.0.0.1:4200/#${newToken}`;

  let nowMs = 10_000;
  let currentEndpoint = oldUrl;
  let scriptLoads = 0;
  const delays = [];
  const postedToFrame = [];
  const winListeners = new Map();
  const statusBox = { hidden: false };
  const notice = { textContent: "" };
  const frame = {
    src: "",
    hidden: true,
    onload: null,
    contentWindow: {
      postMessage(msg, target) { postedToFrame.push({ msg, target }); }
    }
  };
  const retry = { onclick: null, disabled: false, textContent: "" };

  // Simulate host.mjs 5s restart delay: first 3 reconnect script loads still return oldUrl or empty, 4th returns newUrl
  let reconnectLoadCounter = 0;
  let inReconnectPhase = false;
  const head = {
    appendChild(script) {
      scriptLoads++;
      if (inReconnectPhase) {
        reconnectLoadCounter++;
        if (reconnectLoadCounter === 1) sandbox.familyPanel = oldUrl; // stale endpoint still on disk
        else if (reconnectLoadCounter <= 3) sandbox.familyPanel = ""; // cleared while restarting
        else sandbox.familyPanel = newUrl; // new process wrote new port & token
      } else {
        sandbox.familyPanel = currentEndpoint;
      }
      queueMicrotask(() => script.onload && script.onload());
    }
  };

  class FakeDate extends Date {
    static now() { return nowMs; }
  }
  const origConsoleError = console.error;
  const bootErrors = [];
  const unhandled = [];
  const onUnhandled = err => unhandled.push(err);
  process.on("unhandledRejection", onUnhandled);
  console.error = (...args) => bootErrors.push(args);

  const sandbox = {
    console,
    Date: FakeDate, RegExp, Promise, Set, URL, Error,
    setTimeout(fn, ms) {
      delays.push(ms);
      queueMicrotask(fn);
      return 1;
    },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    navigator: { platform: "Win32", userAgent: "Windows" },
    magpie: {
      ready: Promise.resolve({ dark: true }),
      onTheme() {},
      onVisibility() {},
      visible: true,
      service: ""
    },
    location: { hostname: "127.0.0.1", href: "http://127.0.0.1/" },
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

  const emitMsg = ev => {
    for (const fn of winListeners.get("message") || []) fn(ev);
  };
  async function flush() {
    for (let i = 0; i < 60; i++) await new Promise(r => setImmediate(r));
  }

  try {
    new vm.Script(bootJs, { filename: "community-plugins/family-usage/page/boot.js" }).runInContext(vm.createContext(sandbox));
    await flush();

    // Initial mount succeeded on oldUrl
    assert.equal(frame.src, oldUrl);
    assert.equal(frame.hidden, false);
    assert.equal(statusBox.hidden, true);
    assert.equal(scriptLoads, 1);

    // 1. Forged origin / wrong source / wrong bridge version must be ignored
    emitMsg({ source: {}, origin: "http://127.0.0.1:4100", data: { familyBridge: 1, type: "reconnect" } });
    emitMsg({ source: frame.contentWindow, origin: "http://evil.example", data: { familyBridge: 1, type: "reconnect" } });
    emitMsg({ source: frame.contentWindow, origin: "http://127.0.0.1:4100", data: { familyBridge: 2, type: "reconnect" } });
    await flush();
    assert.equal(frame.src, oldUrl, "invalid reconnect messages must be ignored");
    assert.equal(scriptLoads, 1);

    // 2. Valid reconnect skips stale oldUrl, backs off until newUrl appears, and remounts + resyncs state
    inReconnectPhase = true;
    emitMsg({
      source: frame.contentWindow,
      origin: "http://127.0.0.1:4100",
      data: { familyBridge: 1, type: "reconnect", reason: "token-expired" }
    });
    await flush();

    assert.equal(reconnectLoadCounter, 4, "boot.js must skip stale oldUrl and keep polling until new endpoint arrives");
    assert.ok(delays.length >= 3, "boot.js must apply backoff delays across reconnect attempts");
    assert.equal(frame.src, newUrl, "boot.js must remount iframe with new port and token");
    assert.equal(frame.hidden, false);
    assert.equal(statusBox.hidden, true);

    // Simulate new iframe onload/ready -> theme & visibility synced
    postedToFrame.length = 0;
    frame.onload();
    assert.ok(postedToFrame.some(x => x.msg?.type === "theme" && x.msg?.theme?.dark === true));
    assert.ok(postedToFrame.some(x => x.msg?.type === "visibility" && x.msg?.visible === true));

    // 3. Cooldown prevents immediate reconnect loop right after remount
    const loadsBeforeCooldown = scriptLoads;
    nowMs += 500; // < RECONNECT_COOLDOWN_MS (3000ms)
    emitMsg({
      source: frame.contentWindow,
      origin: "http://127.0.0.1:4200",
      data: { familyBridge: 1, type: "reconnect", reason: "token-expired" }
    });
    await flush();
    assert.equal(scriptLoads, loadsBeforeCooldown, "reconnect within cooldown must be throttled");

    // 4. Error bridge message shows retryable status bar and NEVER triggers unhandled Promise.reject
    emitMsg({
      source: frame.contentWindow,
      origin: "http://127.0.0.1:4200",
      data: { familyBridge: 1, type: "error", message: "渲染遇到问题" }
    });
    await flush();
    assert.equal(unhandled.length, 0, "boot.js must NOT produce unhandled Promise.reject on error message");
    assert.ok(bootErrors.length >= 1, "boot.js must log error message");
    assert.equal(statusBox.hidden, false);
    assert.equal(frame.hidden, true);
    assert.equal(retry.disabled, false);
    assert.match(notice.textContent, /渲染遇到问题/);
    assert.match(notice.textContent, /重新连接/);
  } finally {
    process.off("unhandledRejection", onUnhandled);
    console.error = origConsoleError;
  }
});

test("panel.html parses server#invite, clears invite input after successful join, and preserves input on failure", async () => {
  let joinResponder = () => okJson({ state: "sent", server: "https://family.example.org", sent: NOW, until: RESET });
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson({ state: "off", server: "" });
    if (body.op === "join") return joinResponder(body);
    if (body.op === "report") return okJson({ group: "晴空家庭", now: NOW, pools: [], members: [] });
    return okJson({});
  });
  await new Promise(r => setImmediate(r));

  const inviteEl = env.byId.get("invite");
  const serverEl = env.byId.get("server");
  const joinBtn = env.byId.get("join");
  const setupEl = env.byId.get("setup");
  const hex80 = "a".repeat(80);

  // Invalid inputs keep join disabled
  for (const bad of ["", "https://family.example.org", "http://evil.example#" + hex80, "https://family.example.org#short"]) {
    inviteEl.value = bad;
    setupEl.oninput();
    assert.equal(joinBtn.disabled, true, `expected join disabled for invalid invite: ${bad}`);
    assert.match(serverEl.textContent, /请粘贴完整邀请/);
  }

  // Valid loopback URL with certificate suffix enables join and previews server
  inviteEl.value = `http://127.0.0.1:8443/#${hex80}.cert-pin_1`;
  setupEl.oninput();
  assert.equal(joinBtn.disabled, false);
  assert.match(serverEl.textContent, /上报至 http:\/\/127\.0\.0\.1:8443/);
  assert.match(serverEl.textContent, /邀请内含指定证书/);

  // Join failure (denied without server) keeps invite value for user correction and shows error
  const validInvite = `https://family.example.org/#${hex80}`;
  inviteEl.value = validInvite;
  setupEl.oninput();
  joinResponder = () => okJson({ state: "denied", server: "" });
  await joinBtn.onclick();
  assert.equal(inviteEl.value, validInvite, "failed join must preserve invite input");
  assert.equal(env.byId.get("state").dataset.err, "true");

  // Join success clears sensitive invite input immediately and sends trimmed server + invite
  joinResponder = () => okJson({ state: "sent", server: "https://family.example.org", sent: NOW, until: RESET });
  await joinBtn.onclick();
  const lastJoin = env.fetchCalls.filter(c => c.body.op === "join").at(-1);
  assert.equal(lastJoin.body.server, "https://family.example.org");
  assert.equal(lastJoin.body.invite, validInvite);
  assert.equal(inviteEl.value, "", "successful join must clear sensitive invite input");
  assert.equal(joinBtn.disabled, true);
  assert.equal(env.byId.get("setup").hidden, true);
  assert.equal(env.byId.get("member").hidden, false);
});

test("panel.html handles sync/stop UI flow and /member HTTP 403/503 responses while preserving rendered report", async () => {
  let syncResp = okJson({ state: "sent", server: "https://family.example.org", sent: NOW + 1000, until: RESET });
  let stopResp = okJson({ state: "off", server: "" });
  let statusResp = okJson({ state: "sent", server: "https://family.example.org", sent: NOW, until: RESET, scope: { cli: true } });
  let reportResp = okJson({
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used: 30, estimate: 1000 }],
    members: [{ name: "小林", you: true, usage: [{ pool: "Gemini", input: 50, output: 100, cache: 0 }] }]
  });

  const env = bootPanel(async body => {
    if (body.op === "status") return statusResp;
    if (body.op === "report") return reportResp;
    if (body.op === "sync") return syncResp;
    if (body.op === "stop") return stopResp;
    return okJson({});
  });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1);

  // 1. Sync button triggers /member op="sync", restores label, and handles HTTP 503 busy
  syncResp = { ok: false, status: 503, async json() { return {}; } };
  await env.byId.get("syncBtn").onclick();
  assert.equal(env.byId.get("syncBtn").disabled, false);
  assert.equal(env.byId.get("syncBtn").textContent, "立即同步");
  assert.match(env.byId.get("state").textContent, /正在同步|稍后/);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1, "503 on sync must preserve rendered pools");

  // 2. HTTP 503 on /member report preserves previously rendered report
  reportResp = { ok: false, status: 503, async json() { return {}; } };
  await env.exports.readFamily();
  assert.equal(env.exports.getFlags().hasRenderedReport, true);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1);
  assert.match(env.byId.get("familyState").textContent, /暂保留上次数据/);

  // 3. Stop flow: stop -> confirm -> cancel -> stop -> remove calls op="stop" with consent:true
  const stopBtn = env.byId.get("stop");
  const confirmBox = env.byId.get("confirm");
  const cancelBtn = env.byId.get("cancel");
  const removeBtn = env.byId.get("remove");

  stopBtn.onclick();
  assert.equal(stopBtn.hidden, true);
  assert.equal(confirmBox.hidden, false);
  cancelBtn.onclick();
  assert.equal(stopBtn.hidden, false);
  assert.equal(confirmBox.hidden, true);

  stopBtn.onclick();
  await removeBtn.onclick();
  const stopCall = env.fetchCalls.find(c => c.body.op === "stop");
  assert.ok(stopCall, "remove click must call /member with op=stop");
  assert.equal(stopCall.body.consent, true);
  assert.equal(stopBtn.hidden, false);
  assert.equal(confirmBox.hidden, true);
  assert.equal(removeBtn.disabled, false);
  assert.equal(env.byId.get("setup").hidden, false);
  assert.equal(env.byId.get("member").hidden, true);

  // 4. HTTP 403 on /member marks session expired, clears polling interval, and preserves report if rendered
  statusResp = okJson({ state: "sent", server: "https://family.example.org", sent: NOW, until: RESET });
  reportResp = okJson({
    group: "晴空家庭",
    now: NOW,
    uploadAllowed: true,
    pools: [{ name: "Gemini", start: START, reset: RESET, read: NOW, used: 30, estimate: 1000 }],
    members: []
  });
  await env.exports.act("status");
  await new Promise(r => setImmediate(r));
  assert.equal(env.exports.getFlags().hasRenderedReport, true);

  reportResp = { ok: false, status: 403, async json() { return {}; } };
  await env.exports.readFamily();
  assert.equal(env.exports.getFlags().sessionExpired, true);
  assert.equal(env.intervals[0].cleared, true, "403 must stop polling interval");
  assert.match(env.byId.get("state").textContent, /会话令牌已失效/);
  assert.match(env.byId.get("familyState").textContent, /暂保留上次数据/);
  assert.equal(env.byId.get("familyPools").querySelectorAll(".pool-card").length, 1);
});

test("page/boot.js and panel.html bridge messages sync theme, visibility, family:theme, and applyHostTheme with origin/source checks", async () => {
  // Part A: boot.js forwards onTheme/onVisibility and responds to ready handshake
  const postedToFrame = [];
  let themeCb = null;
  let visCb = null;
  const bootWinListeners = new Map();
  const frameStub = {
    src: "",
    hidden: true,
    onload: null,
    contentWindow: {
      postMessage(msg, targetOrigin) { postedToFrame.push({ msg, targetOrigin }); }
    }
  };
  const validUrl = `http://127.0.0.1:4321/#${"b".repeat(64)}`;
  const bootSandbox = {
    Date, RegExp, Promise, Set, URL,
    origin: "http://127.0.0.1:7863",
    setTimeout: fn => { queueMicrotask(fn); return 1; },
    addEventListener(type, fn) {
      if (!bootWinListeners.has(type)) bootWinListeners.set(type, new Set());
      bootWinListeners.get(type).add(fn);
    },
    navigator: { platform: "Win32", userAgent: "Windows" },
    magpie: {
      ready: Promise.resolve({ dark: true, wall: true }),
      onTheme(fn) { themeCb = fn; },
      onVisibility(fn) { visCb = fn; },
      visible: true,
      service: ""
    },
    location: { hostname: "127.0.0.1", href: "http://127.0.0.1/" },
    document: {
      head: {
        appendChild(script) {
          bootSandbox.familyPanel = validUrl;
          queueMicrotask(() => script.onload && script.onload());
        }
      },
      getElementById(id) {
        if (id === "shell-status") return { hidden: false };
        if (id === "notice") return { textContent: "" };
        if (id === "panel-frame") return frameStub;
        if (id === "retry") return { onclick: null, disabled: false, textContent: "" };
        return null;
      },
      createElement() { return { src: "", onload: null, onerror: null, remove() {} }; }
    }
  };
  bootSandbox.window = bootSandbox;
  bootSandbox.globalThis = bootSandbox;
  new vm.Script(bootJs, { filename: "community-plugins/family-usage/page/boot.js" }).runInContext(vm.createContext(bootSandbox));
  for (let i = 0; i < 10; i++) await new Promise(r => setImmediate(r));

  assert.equal(frameStub.src, validUrl);
  const dispatchBootMsg = ev => {
    for (const fn of [...(bootWinListeners.get("message") || [])]) fn(ev);
  };
  // Untrusted origin/source ignored
  dispatchBootMsg({ source: {}, origin: "http://127.0.0.1:4321", data: { familyBridge: 1, type: "ready" } });
  dispatchBootMsg({ source: frameStub.contentWindow, origin: "https://evil.example", data: { familyBridge: 1, type: "ready" } });
  assert.equal(postedToFrame.length, 0);

  // Valid ready handshake pushes current theme and visibility
  dispatchBootMsg({ source: frameStub.contentWindow, origin: "http://127.0.0.1:4321", data: { familyBridge: 1, type: "ready" } });
  assert.equal(postedToFrame.length, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(postedToFrame[0].msg)), { familyBridge: 1, type: "theme", theme: { dark: true, wall: true } });
  assert.deepEqual(JSON.parse(JSON.stringify(postedToFrame[1].msg)), { familyBridge: 1, type: "visibility", visible: true });

  // onTheme and onVisibility push updates to panel
  themeCb({ dark: false, wall: false, tokens: { accent: "#0055ff" } });
  visCb(false);
  assert.deepEqual(JSON.parse(JSON.stringify(postedToFrame[2].msg)), { familyBridge: 1, type: "theme", theme: { dark: false, wall: false, tokens: { accent: "#0055ff" } } });
  assert.deepEqual(JSON.parse(JSON.stringify(postedToFrame[3].msg)), { familyBridge: 1, type: "visibility", visible: false });

  // Part B: panel.html handles bridge theme/visibility, family:theme, and applyHostTheme
  const hostPosted = [];
  const parentWin = { postMessage(msg, targetOrigin) { hostPosted.push({ msg, targetOrigin }); } };
  const env = bootPanel(async body => {
    if (body.op === "status") return okJson({ state: "sent", server: "https://family.example.org", sent: NOW, until: RESET });
    if (body.op === "report") return okJson({ group: "晴空家庭", now: NOW, pools: [], members: [] });
    return okJson({});
  }, { parentWindow: parentWin });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // Initial ready handshake posted to parent
  assert.ok(hostPosted.some(m => m.msg?.familyBridge === 1 && m.msg?.type === "ready"));

  const rootEl = env.doc.documentElement;
  // Untrusted origin ignored
  env.emitWindow("message", {
    source: parentWin,
    origin: "https://evil.example",
    data: { familyBridge: 1, type: "theme", theme: { dark: true, wall: true } }
  });
  assert.equal(rootEl.dataset.theme, undefined);

  // Valid familyBridge theme calls applyHostTheme: sets dark, colorScheme, wall attr, valid --magpie-* tokens, ignores bad keys
  env.emitWindow("message", {
    source: parentWin,
    origin: "http://127.0.0.1:4321",
    data: {
      familyBridge: 1,
      type: "theme",
      theme: { dark: true, wall: true, tokens: { bg: " #121212 ", "bad key!": "x", accent: "#3b82f6" } }
    }
  });
  assert.equal(rootEl.dataset.theme, "dark");
  assert.equal(rootEl.style.colorScheme, "dark");
  assert.equal(rootEl.getAttribute("data-magpie-wall"), "");
  assert.equal(rootEl.style.getPropertyValue("--magpie-bg"), "#121212");
  assert.equal(rootEl.style.getPropertyValue("--magpie-accent"), "#3b82f6");
  assert.equal(rootEl.style.getPropertyValue("--magpie-bad key!"), "");

  // Clearing token + switching to light + wall=false
  env.emitWindow("message", {
    source: parentWin,
    origin: "http://wails.localhost",
    data: { familyBridge: 1, type: "theme", theme: { dark: false, wall: false, tokens: { accent: "" } } }
  });
  assert.equal(rootEl.dataset.theme, "light");
  assert.equal(rootEl.style.colorScheme, "light only");
  assert.equal(rootEl.getAttribute("data-magpie-wall"), null);
  assert.equal(rootEl.style.getPropertyValue("--magpie-accent"), "");

  // family:theme message syncs theme, contrast, colorblind
  env.emitWindow("message", {
    source: parentWin,
    origin: "null",
    data: { type: "family:theme", theme: "dark", contrast: "more", colorblind: "1" }
  });
  assert.equal(rootEl.dataset.theme, "dark");
  assert.equal(rootEl.dataset.contrast, "more");
  assert.equal(rootEl.dataset.colorblind, "1");

  // visibility false pauses interval polling; visibility true triggers immediate status poll
  const callsBeforeVis = env.fetchCalls.length;
  env.emitWindow("message", { source: parentWin, origin: "http://127.0.0.1:4321", data: { familyBridge: 1, type: "visibility", visible: false } });
  env.intervals[0].fn();
  await new Promise(r => setImmediate(r));
  assert.equal(env.fetchCalls.length, callsBeforeVis, "hostVisible=false must pause interval polling");

  env.emitWindow("message", { source: parentWin, origin: "http://127.0.0.1:4321", data: { familyBridge: 1, type: "visibility", visible: true } });
  await new Promise(r => setImmediate(r));
  assert.ok(env.fetchCalls.length > callsBeforeVis, "returning to hostVisible=true must trigger status poll");
});

test("host.mjs clearStaleEndpoint removes stale endpoint, closes lock fd in finally, and enforces error code whitelist", () => {
  const hostSource = fs.readFileSync(path.join(pluginDir, "host.mjs"), "utf8");
  const loadClearStaleEndpoint = ({ baseDir, fsMock }) => {
    const transformed = hostSource
      .replace(/^import\s+.*$/gm, "")
      .replace(/import\.meta\.dir/g, "__metaDir")
      .replace(/export\s+default\s+async\s+function\s+family/, "async function family") +
      "\n;globalThis.__clearStaleEndpoint = clearStaleEndpoint;";
    const sandbox = {
      join: path.join,
      closeSync: fsMock.closeSync,
      existsSync: fsMock.existsSync,
      openSync: fsMock.openSync,
      unlinkSync: fsMock.unlinkSync,
      __metaDir: baseDir,
      process,
      Error
    };
    sandbox.globalThis = sandbox;
    new vm.Script(transformed, { filename: "community-plugins/family-usage/host.mjs" }).runInContext(vm.createContext(sandbox));
    return sandbox.__clearStaleEndpoint;
  };

  // 1. Happy path: active.lock exists -> opens lock, unlinks page/endpoint.js, closes descriptor in finally
  const events = [];
  const clearHappy = loadClearStaleEndpoint({
    baseDir: "/plugin-root",
    fsMock: {
      existsSync(p) { events.push(["exists", p]); return true; },
      openSync(p, mode) { events.push(["open", p, mode]); return 42; },
      unlinkSync(p) { events.push(["unlink", p]); },
      closeSync(fd) { events.push(["close", fd]); }
    }
  });
  clearHappy("/data-dir");
  assert.deepEqual(events, [
    ["exists", path.join("/data-dir", "family-member", "active.lock")],
    ["open", path.join("/data-dir", "family-member", "active.lock"), "r"],
    ["unlink", path.join("/plugin-root", "page", "endpoint.js")],
    ["close", 42]
  ]);

  // 2. Whitelisted error codes (ENOENT, EBUSY, EPERM, EACCES, UNKNOWN) are swallowed and fd is still closed
  for (const code of ["ENOENT", "EBUSY", "EPERM", "EACCES", "UNKNOWN"]) {
    let closedFd = null;
    const clearAllowed = loadClearStaleEndpoint({
      baseDir: "/plugin-root",
      fsMock: {
        existsSync: () => true,
        openSync: () => 99,
        unlinkSync: () => { const err = new Error(code); err.code = code; throw err; },
        closeSync: fd => { closedFd = fd; }
      }
    });
    assert.doesNotThrow(() => clearAllowed("/data-dir"), `whitelisted code ${code} must be swallowed`);
    assert.equal(closedFd, 99, `lock descriptor must be closed in finally for ${code}`);
  }

  // 3. Non-whitelisted error codes (e.g. EIO, EISDIR) are rethrown and fd is still closed
  for (const code of ["EIO", "EISDIR"]) {
    let closedFd = null;
    const clearDisallowed = loadClearStaleEndpoint({
      baseDir: "/plugin-root",
      fsMock: {
        existsSync: () => true,
        openSync: () => 77,
        unlinkSync: () => { const err = new Error(code); err.code = code; throw err; },
        closeSync: fd => { closedFd = fd; }
      }
    });
    assert.throws(() => clearDisallowed("/data-dir"), err => err.code === code, `non-whitelisted code ${code} must be rethrown`);
    assert.equal(closedFd, 77, `lock descriptor must still be closed in finally on ${code}`);
  }
});

test("panel.html decouples zero-usage online heartbeat from area chart and renders permanent presence indicators on member cards", async () => {
  const env = bootPanel(async () => okJson({ state: "off", server: "" }));
  await new Promise(r => setImmediate(r));

  const now = Date.UTC(2026, 11, 28, 12, 0, 0);
  const start = now - 24 * HOUR;
  const reset = start + 7 * 24 * HOUR;
  const twoMinAgo = now - 2 * 60_000;
  const threeHrsAgo = now - 3 * HOUR;

  env.exports.renderFamilyReport({
    group: "在线心跳家庭",
    now,
    uploadAllowed: true,
    pools: [{
      name: "Gemini",
      start,
      reset,
      read: now,
      used: 20,
      estimate: 1000,
      observations: [
        { at: start + HOUR, used: 5, usd: 50 },
        { at: now - 30 * 60_000, used: 20, usd: 200 }
      ]
    }],
    members: [
      {
        name: "消费成员",
        you: true,
        online: true,
        lastSeen: twoMinAgo,
        clientState: "online",
        usage: [{
          pool: "Gemini",
          at: now - 30 * 60_000,
          input: 80,
          output: 120,
          cache: 0,
          timeline: [
            { at: start + HOUR, usd: 50, deltaUsd: 50 },
            { at: now - 30 * 60_000, usd: 200, deltaUsd: 150 }
          ]
        }]
      },
      {
        name: "在线待核验",
        online: true,
        lastSeen: twoMinAgo,
        clientState: "evidence",
        usage: []
      },
      {
        name: "离线零消费",
        online: false,
        lastSeen: threeHrsAgo,
        clientState: "offline",
        usage: []
      }
    ]
  });

  // Case D: area chart excludes zero-usage members (no "2 人堆叠"/"3 人堆叠" tag), while heartbeat strip renders multi-member pulses
  const trendHost = env.byId.get("familyTrend");
  const stackTag = trendHost.querySelectorAll(".tag").find(t => t.textContent.includes("人堆叠"));
  assert.equal(stackTag, undefined, "area chart must exclude zero-usage members from stacked series");
  const hbStrip = trendHost.querySelector(".heartbeat-strip");
  assert.ok(hbStrip, "heartbeat strip must render");
  assert.match(hbStrip.querySelector(".heartbeat-head").textContent, /成员采样心跳/, "heartbeat header must reflect multiple heartbeat members");
  const hbSvg = hbStrip.querySelector(".heartbeat-svg");
  assert.ok(hbSvg, "heartbeat SVG must render");
  const coloredRects = hbSvg.querySelectorAll("rect").filter(r => r.getAttribute("fill") && r.getAttribute("fill") !== "var(--fg)" && r.getAttribute("fill") !== "var(--tone-5)");
  const distinctColors = new Set(coloredRects.map(r => r.getAttribute("fill")));
  assert.ok(distinctColors.size >= 2, `heartbeat strip must include zero-usage member pulse alongside consumption member, got ${distinctColors.size} colors`);

  // Case E: member cards permanently show presence dot, relative time, and evidence/online copy instead of "本周暂无上报"
  const cards = env.byId.get("familyMembers").querySelectorAll(".mem-card");
  assert.equal(cards.length, 3);

  // Card 0: online consumption member -> green dot + 2分钟前 + .mem-dot preserved
  assert.ok(cards[0].querySelector(".mem-dot"), "existing .mem-dot color swatch must be preserved");
  assert.ok(cards[0].querySelector(".presence-dot.online"), "online member must render green .presence-dot.online");
  assert.match(cards[0].querySelector(".mem-presence").textContent, /在线.*2分钟前/);

  // Card 1: online zero-usage evidence member -> orange warn dot + 2分钟前 + "已在线 · 待核验" (not "本周暂无上报")
  assert.ok(cards[1].querySelector(".mem-dot"), "existing .mem-dot must be preserved on zero-usage member");
  assert.ok(cards[1].querySelector(".presence-dot.warn"), "evidence member must render orange .presence-dot.warn");
  assert.match(cards[1].querySelector(".mem-presence").textContent, /在线 · 待核验.*2分钟前/);
  assert.match(cards[1].textContent, /已在线 · 待核验/);
  assert.doesNotMatch(cards[1].textContent, /本周暂无上报/);

  // Card 2: offline zero-usage member -> gray offline dot + 3小时前 + "本周暂无上报"
  assert.ok(cards[2].querySelector(".presence-dot.offline"), "offline member must render gray .presence-dot.offline");
  assert.match(cards[2].querySelector(".mem-presence").textContent, /离线.*3小时前/);
  assert.match(cards[2].textContent, /本周暂无上报/);
});

test("panel.html heartbeat scales stage height across 1/2/4/6/8 members, locks per-member Y lanes, renders independent obs ticks, and highlights hovered lane", async () => {
  const t0 = START;
  const tConcurrent = START + 2 * HOUR;
  const tSolo = START + 8 * HOUR;
  const tObsOnly = START + 14 * HOUR;
  const tEnd = START + 20 * HOUR;
  const expectedHeights = new Map([
    [1, 15],
    [2, 22],
    [4, 36],
    [6, 44],
    [8, 56]
  ]);
  let prevH = 0;

  for (const count of [1, 2, 4, 6, 8]) {
    const env = bootPanel(async () => okJson({ state: "off", server: "" }));
    await new Promise(r => setImmediate(r));

    const members = Array.from({ length: count }, (_, idx) => {
      const total = (count - idx) * 20;
      const timeline = [
        { at: tConcurrent, usd: total * 0.5, deltaUsd: 12 }
      ];
      if (idx === 0 || idx === count - 1) {
        timeline.push({ at: tSolo, usd: total, deltaUsd: 10 });
      }
      return {
        name: `成员${idx + 1}`,
        you: idx === 0,
        usage: [{
          pool: "Claude",
          at: tEnd,
          input: total * 0.4,
          output: total * 0.6,
          cache: 0,
          timeline
        }]
      };
    });

    env.exports.renderFamilyReport({
      group: "晴空家庭",
      now: tEnd,
      uploadAllowed: true,
      pools: [{
        name: "Claude",
        start: t0,
        reset: RESET,
        read: tEnd,
        used: 55,
        estimate: 1000,
        observations: [
          { at: t0, used: 5, usd: 10 },
          { at: tConcurrent, used: 20, usd: 40 },
          { at: tObsOnly, used: 40, usd: 80 },
          { at: tEnd, used: 55, usd: 110 }
        ]
      }],
      members
    });

    const trendHost = env.byId.get("familyTrend");
    const hbStage = trendHost.querySelector(".heartbeat-stage");
    assert.ok(hbStage, `heartbeat stage must render for ${count} members`);
    const wantH = expectedHeights.get(count);
    assert.equal(hbStage.style.height, `${wantH}px`, `hbStage.style.height must be ${wantH}px for ${count} members`);
    assert.ok(wantH > prevH, `stage height must strictly increase (${prevH} -> ${wantH})`);
    prevH = wantH;

    const hbSvg = hbStage.querySelector("svg");
    assert.ok(hbSvg, `heartbeat SVG must render for ${count} members`);
    assert.equal(hbSvg.getAttribute("height"), String(wantH), `SVG height must equal ${wantH} for ${count} members`);
    assert.equal(hbSvg.getAttribute("preserveAspectRatio"), null, "heartbeat SVG must not set preserveAspectRatio=none");
    const vbParts = hbSvg.getAttribute("viewBox").trim().split(/\s+/).map(Number);
    assert.equal(vbParts[3], wantH, `SVG viewBox height must equal ${wantH} for ${count} members`);

    const lines = hbSvg.querySelectorAll("line");
    assert.equal(lines.length, count + 3, `expected ${count + 3} <line> elements for ${count} members`);

    const rects = hbSvg.querySelectorAll("rect");
    const obsRects = rects.filter(r => r.getAttribute("fill") === "var(--tone-5)");
    const memberRects = rects.filter(r => r.getAttribute("fill") !== "var(--fg)" && r.getAttribute("fill") !== "var(--tone-5)");

    assert.ok(memberRects.length >= count, `expected at least ${count} member rects, got ${memberRects.length}`);
    for (const r of memberRects) {
      assert.ok(Number(r.getAttribute("height")) >= 4, `member rect height must be >= 4px for ${count} members, got ${r.getAttribute("height")}`);
    }

    const byX = new Map();
    for (const r of memberRects) {
      const x = r.getAttribute("x");
      if (!byX.has(x)) byX.set(x, []);
      byX.get(x).push(r);
    }
    const binsWithRects = [...byX.values()].sort((a, b) => Number(a[0].getAttribute("x")) - Number(b[0].getAttribute("x")));
    assert.equal(binsWithRects.length, 2, `expected 2 active member bins for ${count} members`);
    const concurrentBin = binsWithRects[0];
    const soloBin = binsWithRects[1];
    assert.equal(concurrentBin.length, count, `concurrent bin must render all ${count} members`);
    assert.equal(soloBin[0].getAttribute("y"), concurrentBin[0].getAttribute("y"), `member 1 Y must remain identical across concurrency changes (${count} members)`);
    if (count > 1) {
      assert.equal(soloBin[soloBin.length - 1].getAttribute("y"), concurrentBin[count - 1].getAttribute("y"), `member ${count} Y must remain identical across concurrency changes`);
    }

    assert.ok(obsRects.length >= 4, `expected obs ticks in both active and empty bins for ${count} members, got ${obsRects.length}`);
    const concurrentX = concurrentBin[0].getAttribute("x");
    assert.ok(obsRects.some(r => r.getAttribute("x") === concurrentX), `obs tick must render independently in member-active bin (${count} members)`);
    for (const r of obsRects) {
      assert.equal(r.getAttribute("opacity"), "0.72");
      assert.equal(Number(r.getAttribute("y")), wantH - 6);
      assert.equal(Number(r.getAttribute("height")), 4);
    }

    if (count === 4) {
      hbStage.clientHeight = wantH;
      const clientX = Number(concurrentX) + 1;
      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: 4.5 });
      const hbTip = env.doc.body.querySelector(".heartbeat-tip");
      assert.ok(hbTip && !hbTip.hidden, "heartbeat tip must be visible on hover");
      const items0 = hbTip.querySelectorAll(".heartbeat-tip-item");
      assert.equal(items0.length, 4, "tooltip must keep all 4 active members");
      const hovered0 = items0.filter(el => el.classList.contains("is-hovered"));
      assert.equal(hovered0.length, 1);
      assert.ok(hovered0[0].textContent.includes("成员1"), `expected 成员1 highlighted, got ${hovered0[0].textContent}`);
      assert.match(hbTip.textContent, /含系统观测采样/);

      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: 18.5 });
      const hovered2 = hbTip.querySelectorAll(".heartbeat-tip-item").filter(el => el.classList.contains("is-hovered"));
      assert.equal(hovered2.length, 1);
      assert.ok(hovered2[0].textContent.includes("成员3"), `expected 成员3 highlighted, got ${hovered2[0].textContent}`);

      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: wantH - 4 });
      const obsNotes = hbTip.querySelectorAll(".heartbeat-tip-empty");
      assert.ok(obsNotes.some(el => el.classList.contains("is-hovered")), "hovering observation band must highlight observation note");

      hbStage.onkeydown({ key: "ArrowRight", preventDefault() {} });
      const hoveredKey = hbTip.querySelectorAll(".heartbeat-tip-item").filter(el => el.classList.contains("is-hovered"));
      assert.equal(hoveredKey.length, 0, "keyboard navigation must not highlight a single member lane");
    }
  }
});

test("panel.html handles restart-required with Chinese guidance, hides #setup and #stopBox when unenrolled, and does not style as error", async () => {
  const env = bootPanel(async () => okJson({ state: "restart-required", server: "", busy: false }));
  await new Promise(r => setImmediate(r));

  assert.equal(env.exports.isErrorState("restart-required"), false);
  const msg = env.exports.resolveStateMessage("restart-required");
  assert.ok(msg.trim().length > 0, "restart-required message must not be empty");
  assert.doesNotMatch(msg, /状态未知/);
  assert.match(msg, /自动升级/);
  assert.match(msg, /重启 Antigravity|重载 MCP 插件/);
  assert.match(msg, /无需重新输入邀请码/);

  const stateEl = env.byId.get("state");
  assert.equal(stateEl.textContent, msg);
  assert.equal(stateEl.dataset.err, "false");
  assert.equal(stateEl.dataset.ok, "false");
  assert.equal(env.byId.get("setup").hidden, true, "#setup must stay hidden during restart-required");
  assert.equal(env.byId.get("stopBox").hidden, true, "#stopBox must stay hidden during restart-required when server is empty");

  // Also verify restart-required with an active server keeps #setup hidden and non-error state
  const envEnrolled = bootPanel(async url => {
    if (String(url).includes("/member")) return okJson({ state: "waiting" });
    return okJson({ state: "restart-required", server: "https://family.example.invalid", busy: false });
  });
  await new Promise(r => setImmediate(r));
  assert.equal(envEnrolled.byId.get("state").textContent, msg);
  assert.equal(envEnrolled.byId.get("state").dataset.err, "false");
  assert.equal(envEnrolled.byId.get("setup").hidden, true);
});

