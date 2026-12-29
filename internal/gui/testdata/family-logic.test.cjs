// Zero-external-dependency logic & lightweight DOM regression suite for internal/gui/family.html.
const assert = require("node:assert/strict");
const cp = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");
const { fixture: dashboardFixture } = require("./family-dashboard.cjs");

const familyHtmlPath = path.join(__dirname, "../family.html");
const familyHtml = fs.readFileSync(familyHtmlPath, "utf8");

function extractScript(html) {
  const match = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(match, "family.html must have an inline <script>");
  return match[1];
}

const familyScriptSource = extractScript(familyHtml);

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
  constructor(tagName, ownerDocument, ns = null, opts = null) {
    this.tagName = String(tagName || "div").toUpperCase();
    this.nodeName = this.tagName;
    this.namespaceURI = ns;
    this.ownerDocument = ownerDocument;
    this.children = [];
    this.childNodes = this.children;
    this.parentNode = null;
    this.parentElement = null;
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
    this.hidden = false;
    this.disabled = false;
    this.required = false;
    this.min = "";
    this.max = "";
    this.step = "";
    this.value = "";
    this.title = "";
    this.type = "";
    this.id = "";
    this.className = "";
    this.clientWidth = opts?.defaultClientWidth ?? 800;
    this.clientHeight = 200;
    this.offsetWidth = opts?.defaultClientWidth ?? 800;
    this.offsetHeight = 200;
    this.scrollWidth = opts?.defaultClientWidth ?? 800;
    this.scrollHeight = 200;
    this._listeners = new Map();
    this.onclick = null;
    this.onchange = null;
    this.oninput = null;
    this.selected = false;
    this.checked = false;
    this.required = false;
    this.min = "";
    this.max = "";
  }

  get validity() {
    if (this.tagName === "INPUT" && this.type === "number") {
      const raw = String(this.value ?? "").trim();
      if (raw === "") return { valid: !this.required };
      const num = Number(raw);
      if (!Number.isFinite(num)) return { valid: false };
      if (this.min !== "" && num < Number(this.min)) return { valid: false };
      if (this.max !== "" && num > Number(this.max)) return { valid: false };
      return { valid: true };
    }
    return { valid: true };
  }

  get valueAsNumber() {
    const raw = String(this.value ?? "").trim();
    return raw === "" ? NaN : Number(raw);
  }

  contains(node) {
    let cur = node;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  closest(selector) {
    const groups = String(selector || "").split(",").map(s => s.trim()).filter(Boolean);
    let cur = this;
    while (cur && cur instanceof FakeElement) {
      if (groups.some(g => cur._matchesSimple(g))) return cur;
      cur = cur.parentNode;
    }
    return null;
  }

  get isConnected() {
    let cur = this;
    while (cur) {
      if (cur === this.ownerDocument?.documentElement || cur === this.ownerDocument?.body) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  get childElementCount() {
    return this.children.filter(c => c instanceof FakeElement).length;
  }

  get firstChild() { return this.children[0] || null; }
  get firstElementChild() { return this.children.find(c => c instanceof FakeElement) || null; }
  get lastChild() { return this.children[this.children.length - 1] || null; }

  get textContent() {
    if (!this.children.length) return this._text;
    return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join("");
  }

  set textContent(val) {
    this.children.length = 0;
    this._text = val === null || val === undefined ? "" : String(val);
  }

  get innerText() {
    if (this.hidden) return "";
    if (!this.children.length) return this._text;
    return this.children.map(c => (typeof c === "string" ? c : c.innerText)).filter(Boolean).join(" ");
  }

  set innerHTML(val) {
    this.children.length = 0;
    this._text = String(val || "");
  }

  _normalize(nodes) {
    const out = [];
    for (const n of nodes) {
      if (n === null || n === undefined) continue;
      if (typeof n === "string" || typeof n === "number") {
        out.push(String(n));
      } else {
        if (n.parentNode) n.remove();
        n.parentNode = this;
        n.parentElement = this;
        out.push(n);
      }
    }
    return out;
  }

  append(...nodes) {
    if (this._text && nodes.length) {
      this.children.push(this._text);
      this._text = "";
    }
    this.children.push(...this._normalize(nodes));
  }

  appendChild(node) {
    this.append(node);
    return node;
  }

  prepend(...nodes) {
    if (this._text && nodes.length) {
      this.children.push(this._text);
      this._text = "";
    }
    this.children.unshift(...this._normalize(nodes));
  }

  replaceChildren(...nodes) {
    for (const c of this.children) {
      if (c && typeof c === "object") { c.parentNode = null; c.parentElement = null; }
    }
    this.children.length = 0;
    this._text = "";
    this.children.push(...this._normalize(nodes));
  }

  remove() {
    if (!this.parentNode) return;
    const idx = this.parentNode.children.indexOf(this);
    if (idx >= 0) this.parentNode.children.splice(idx, 1);
    this.parentNode = null;
    this.parentElement = null;
  }

  setAttribute(k, v) {
    const val = String(v);
    this.attributes.set(k, val);
    if (k === "id") this.id = val;
    if (k === "class") this.className = val;
    if (k === "title") this.title = val;
    if (k.startsWith("data-")) {
      const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[camel] = val;
    }
  }

  getAttribute(k) {
    if (k === "id") return this.id || null;
    if (k === "class") return this.className || null;
    return this.attributes.has(k) ? this.attributes.get(k) : null;
  }

  removeAttribute(k) {
    this.attributes.delete(k);
    if (k === "id") this.id = "";
    if (k === "class") this.className = "";
  }

  addEventListener(type, fn) {
    if (!this._listeners.has(type)) this._listeners.set(type, new Set());
    this._listeners.get(type).add(fn);
  }

  removeEventListener(type, fn) {
    this._listeners.get(type)?.delete(fn);
  }

  dispatchEvent(ev) {
    const listeners = [...(this._listeners.get(ev.type) || [])];
    for (const fn of listeners) fn.call(this, ev);
  }

  click() {
    if (this.disabled) return;
    const ev = { type: "click", target: this, currentTarget: this, preventDefault() {}, stopPropagation() {} };
    if (typeof this.onclick === "function") this.onclick(ev);
    this.dispatchEvent(ev);
  }

  get valueAsNumber() {
    if (this.type !== "number") return NaN;
    const raw = String(this.value ?? "").trim();
    return raw === "" ? NaN : Number(raw);
  }

  get validity() {
    if (this.type === "number") {
      const raw = String(this.value ?? "").trim();
      if (raw === "") return { valid: !this.required };
      const num = Number(raw);
      if (!Number.isFinite(num)) return { valid: false };
      if (this.min !== "" && num < Number(this.min)) return { valid: false };
      if (this.max !== "" && num > Number(this.max)) return { valid: false };
    }
    return { valid: true };
  }

  contains(node) {
    let cur = node;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  select() { this.selected = true; }
  setSelectionRange() {}
  focus() {
    if (this.ownerDocument) this.ownerDocument.activeElement = this;
  }
  blur() {
    if (this.ownerDocument && this.ownerDocument.activeElement === this) {
      this.ownerDocument.activeElement = this.ownerDocument.body;
    }
  }
  scrollIntoView() {}
  contains(node) {
    let cur = node;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  getBoundingClientRect() {
    return { left: 0, top: 0, right: this.clientWidth, bottom: this.clientHeight, width: this.clientWidth, height: this.clientHeight };
  }

  _matchesSimple(sel) {
    sel = sel.trim();
    if (!sel) return false;
    let requireEnabled = false;
    let requireDisabled = false;
    if (sel.endsWith(":enabled")) {
      requireEnabled = true;
      sel = sel.slice(0, -":enabled".length);
    } else if (sel.endsWith(":disabled")) {
      requireDisabled = true;
      sel = sel.slice(0, -":disabled".length);
    }
    if (requireEnabled && this.disabled) return false;
    if (requireDisabled && !this.disabled) return false;
    if (!sel) return true;
    if (sel.startsWith("#")) return this.id === sel.slice(1);
    if (sel.startsWith(".")) {
      const classes = sel.slice(1).split(".");
      return classes.every(c => this.classList.contains(c));
    }
    const attrMatch = sel.match(/^\[([^=\]]+)(?:=["']?([^"'\]]*)["']?)?\]$/);
    if (attrMatch) {
      const val = this.getAttribute(attrMatch[1]);
      return attrMatch[2] === undefined ? val !== null : val === attrMatch[2];
    }
    const tagAndClass = sel.match(/^([a-zA-Z0-9_-]+)\.(.+)$/);
    if (tagAndClass) {
      if (this.tagName !== tagAndClass[1].toUpperCase()) return false;
      return tagAndClass[2].split(".").every(c => this.classList.contains(c));
    }
    return this.tagName === sel.toUpperCase();
  }

  querySelectorAll(selector) {
    const groups = selector.split(",").map(s => s.trim()).filter(Boolean);
    const results = [];
    const walk = node => {
      for (const child of node.children) {
        if (!(child instanceof FakeElement)) continue;
        for (const g of groups) {
          const parts = g.split(/\s+/).filter(Boolean);
          if (parts.length === 1 && child._matchesSimple(parts[0])) {
            results.push(child);
            break;
          } else if (parts.length === 2 && child._matchesSimple(parts[1])) {
            let p = child.parentNode;
            while (p && p instanceof FakeElement) {
              if (p._matchesSimple(parts[0])) { results.push(child); break; }
              p = p.parentNode;
            }
          }
        }
        walk(child);
      }
    };
    walk(this);
    return results;
  }

  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }
}

function bootFamily(initialPayload, opts = {}) {
  const postedMessages = [];
  const windowListeners = new Map();
  const docListeners = new Map();
  const timers = [];
  const intervals = [];
  let nextTimerId = 1;
  let execCopyResult = opts.execCopyResult ?? false;
  let execCopyCalls = 0;
  let fakeNow = typeof opts.initialNow === "number"
    ? opts.initialNow
    : (typeof opts.now === "number" ? opts.now : null);

  const RealDate = Date;
  function FakeDate(...args) {
    if (new.target) {
      if (args.length === 0 && fakeNow !== null) return new RealDate(fakeNow);
      return new RealDate(...args);
    }
    return new RealDate(fakeNow !== null ? fakeNow : RealDate.now()).toString();
  }
  FakeDate.prototype = RealDate.prototype;
  FakeDate.now = () => (fakeNow !== null ? fakeNow : RealDate.now());
  FakeDate.UTC = RealDate.UTC.bind(RealDate);
  FakeDate.parse = RealDate.parse.bind(RealDate);

  const initialHidden = Boolean(opts.hidden);
  const doc = {
    hidden: initialHidden,
    visibilityState: initialHidden ? "hidden" : "visible",
    activeElement: null,
    documentElement: null,
    body: null,
    head: null,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, new Set());
      docListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { docListeners.get(type)?.delete(fn); },
    createElement(tag) { return new FakeElement(tag, doc, null, opts); },
    createElementNS(ns, tag) { return new FakeElement(tag, doc, ns, opts); },
    createTextNode(text) { return String(text ?? ""); },
    getElementById(id) { return doc.documentElement.querySelector(`#${id}`); },
    querySelector(sel) { return doc.documentElement.querySelector(sel); },
    querySelectorAll(sel) { return doc.documentElement.querySelectorAll(sel); },
    execCommand(cmd) {
      if (cmd === "copy") execCopyCalls++;
      return execCopyResult;
    }
  };
  doc.documentElement = new FakeElement("html", doc);
  doc.head = new FakeElement("head", doc);
  doc.body = new FakeElement("body", doc);
  const mainEl = new FakeElement("main", doc);
  mainEl.id = "root";
  doc.body.append(mainEl);
  doc.documentElement.append(doc.head, doc.body);

  const parentObj = {
    postMessage(msg, targetOrigin) { postedMessages.push({ msg, targetOrigin }); }
  };

  const sandbox = {
    console,
    Math, Date: FakeDate, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error, TypeError, RangeError, Infinity, NaN, isFinite, isNaN, parseFloat, parseInt, encodeURIComponent, decodeURIComponent,
    queueMicrotask,
    performance: { now: () => FakeDate.now() },
    document: doc,
    parent: parentObj,
    navigator: {
      clipboard: opts.clipboard !== undefined ? opts.clipboard : undefined
    },
    location: { hash: "", href: "http://127.0.0.1/", hostname: "127.0.0.1" },
    scrollX: 0,
    scrollY: 0,
    innerWidth: 1440,
    innerHeight: 1000,
    scrollTo(a, b) {
      if (typeof a === "object" && a) { sandbox.scrollX = a.left || 0; sandbox.scrollY = a.top || 0; }
      else { sandbox.scrollX = a || 0; sandbox.scrollY = b || 0; }
    },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    addEventListener(type, fn) {
      if (!windowListeners.has(type)) windowListeners.set(type, new Set());
      windowListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { windowListeners.get(type)?.delete(fn); },
    setTimeout(fn, delay) {
      const id = nextTimerId++;
      timers.push({ id, fn, delay, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const t = timers.find(x => x.id === id);
      if (t) t.cleared = true;
    },
    setInterval(fn, delay) {
      const id = nextTimerId++;
      const step = Math.max(1, Number(delay) || 1);
      const now = FakeDate.now();
      intervals.push({ id, fn, delay: step, nextAt: now + step, cleared: false });
      return id;
    },
    clearInterval(id) {
      const t = intervals.find(x => x.id === id);
      if (t) t.cleared = true;
    },
    requestAnimationFrame(fn) {
      const id = nextTimerId++;
      timers.push({ id, fn, delay: 16, cleared: false });
      return id;
    },
    cancelAnimationFrame(id) {
      const t = timers.find(x => x.id === id);
      if (t) t.cleared = true;
    },
    ResizeObserver: undefined
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.__REPORT__ = initialPayload;

  const ctx = vm.createContext(sandbox);
  const exportsHook = `
;globalThis.__testExports = {
  vpsLoginCmd,
  vpsRefreshBadge,
  syncServerClock,
  serverNowMs,
  calcCooldownSeconds,
  getCooldownState: () => ({ clockOffsetMs, hasServerClockSync, activeCooldownUntil, hasTimer: cooldownTimer !== null }),
  copyText,
  fallbackCopy,
  wholeEstimate,
  localPoolEstimateNoCross,
  deriveEstimateBiasNote,
  cycleBaselineEstimate,
  selectReliableHistoryEstimate,
  EARLY_RESET_ANCHOR_CLEAN_USED_PCT,
  buildStackedMemberData,
  evalMemberTimelineAt,
  renderInteractiveAreaChart,
  renderAnalyticsRow,
  unpricedModelSummary,
  isValidReportPayload,
  getActiveTipCtrl: () => activeTipCtrl,
  positionChartTip,
  hideChartTip,
  setActiveTipCtrl,
  bindTipHoverBridge,
  drawColumnPlot,
  draw,
  parseAuditTag,
  hasActiveInlineEdit,
  flushPendingPollUpdate,
  capacityEditor,
  attachMemberLimitEditor,
  collectMemberAuditSignals,
  renderMemberAuditFold,
  renderAuditDrawer,
  renderColoredHeartbeat,
  poolCycleAmount,
  memberCycleAmount,
  memberHasCycleData,
  resolveMemberCycleTokens,
  resolveMemberCycleModels,
  collectPoolModelsDetailed,
  detailRows,
  date,
  getState: () => ({ payload, hasValidData, admin, reports, refreshBanner, view, group, poolKey, search, page }),
  getInlineState: () => ({ pendingPollPayload, saving: !!saving, savingLimit: savingLimits.size > 0, savingLimitsSize: savingLimits.size }),
  getPollState: () => ({
    pollTimer,
    gentlePollTimer,
    pollAttempts,
    maxPollAttempts: getMaxPollAttempts(),
    pollDenied,
    hostVisible,
    isEffectivelyHidden: isEffectivelyHidden(),
    lastReportSyncAt,
    REFRESH_POLL_INTERVAL_MS,
    GENTLE_POLL_INTERVAL_MS,
    VISIBILITY_RESYNC_THROTTLE_MS
  }),
  setView: v => { view = v; draw(); }
};`;
  new vm.Script(familyScriptSource + exportsHook, { filename: "internal/gui/family.html" }).runInContext(ctx);

  return {
    ctx,
    doc,
    mainEl,
    parentObj,
    postedMessages,
    windowListeners,
    docListeners,
    timers,
    intervals,
    exports: sandbox.__testExports,
    setExecCopyResult(v) { execCopyResult = v; },
    getExecCopyCalls() { return execCopyCalls; },
    activeIntervals() { return intervals.filter(x => !x.cleared); },
    activeTimers() { return timers.filter(t => !t.cleared); },
    setNow(ms) { fakeNow = ms; },
    getNow() { return FakeDate.now(); },
    advanceTime(ms) {
      if (fakeNow === null) fakeNow = RealDate.now();
      const target = fakeNow + ms;
      while (true) {
        let next = null;
        for (const it of intervals) {
          if (it.cleared) continue;
          if (it.nextAt <= target && (!next || it.nextAt < next.nextAt)) next = it;
        }
        if (!next) break;
        fakeNow = next.nextAt;
        next.nextAt += next.delay;
        next.fn();
      }
      fakeNow = target;
    },
    setVisibility(stateOrHidden) {
      const hidden = typeof stateOrHidden === "string"
        ? stateOrHidden === "hidden"
        : Boolean(stateOrHidden);
      doc.hidden = hidden;
      doc.visibilityState = hidden ? "hidden" : "visible";
      for (const fn of [...(docListeners.get("visibilitychange") || [])]) fn({ type: "visibilitychange" });
    },
    dispatchDocEvent(type, ev = {}) {
      for (const fn of [...(docListeners.get(type) || [])]) fn({ type, ...ev });
    },
    dispatchParentMessage(data) {
      for (const fn of [...(windowListeners.get("message") || [])]) {
        fn({ source: parentObj, data });
      }
    },
    flushTimers() {
      const pending = timers.splice(0, timers.length);
      for (const t of pending) if (!t.cleared) t.fn();
    }
  };
}

const HOUR = 3600_000;
const NOW = Date.UTC(2026, 11, 19, 10, 0, 0);
const START = NOW - 48 * HOUR;
const RESET = START + 168 * HOUR;

function baseReport(pools, extra = {}) {
  return { group: "晴空家庭", now: NOW, pools, ...extra };
}

test("wholeEstimate & deriveEstimateBiasNote cover multi-level fallbacks and anomaly rules", () => {
  const env = bootFamily(baseReport([]));
  const { wholeEstimate, deriveEstimateBiasNote } = env.exports;

  // 1. Aligned server estimate -> normal bias, empty note
  const aligned = wholeEstimate({
    name: "Gemini", used: 20, atRead: 400, estimate: 2000,
    estimateBasis: "aligned", estimateBias: "normal", estimateNote: "",
    total: { input: 150, output: 220, cache: 30, unpriced: 0 }, coverage: "complete"
  }, []);
  assert.equal(aligned.value, 2000);
  assert.equal(aligned.basis, "aligned");
  assert.equal(aligned.bias, "normal");
  assert.equal(aligned.note, "");

  // 2. Server estimate omitted -> Priority 2: used > 0 && atRead > 0 (recovered)
  const recovered = wholeEstimate({
    name: "Gemini", used: 25, atRead: 420, reason: "recovered",
    total: { input: 200, output: 200, cache: 50, unpriced: 0 }
  }, []);
  assert.equal(recovered.value, 1680);
  assert.equal(recovered.basis, "live_at_read");
  assert.equal(recovered.bias, "uncertain");
  assert.match(recovered.note, /回升/);

  // 3. Priority 3: used > 0 && total > 0 with quotaBehindUsage -> live_total high bias
  const behind = wholeEstimate({
    name: "Claude & GPT", used: 20, atRead: 0, quotaBehindUsage: true,
    total: { input: 200, output: 250, cache: 40, unpriced: 0 }, coverage: "complete"
  }, []);
  assert.equal(behind.value, 2450);
  assert.equal(behind.basis, "live_total");
  assert.equal(behind.bias, "high");
  assert.match(behind.note, /可能偏高.*落后于用量/);

  // 4. Unpriced calls lower-bound bias
  const unpricedPool = wholeEstimate({
    name: "Gemini", used: 25, atRead: 0,
    total: { input: 100, output: 100, cache: 0, unpriced: 4 }, coverage: "complete"
  }, []);
  assert.equal(unpricedPool.value, 800);
  assert.equal(unpricedPool.bias, "low");
  assert.equal(unpricedPool.lowerBound, true);
  assert.match(unpricedPool.note, /未定价/);

  // 5. Priority 4: used === 0 falls back to observations (cycle_history)
  const fromObs = wholeEstimate({
    name: "GPT", used: 0, atRead: 0,
    total: { input: 0, output: 0, cache: 0, unpriced: 0 },
    observations: [
      { at: START + HOUR, used: 10, usd: 180 },
      { at: START + 2 * HOUR, used: 25, usd: 475 }
    ]
  }, []);
  assert.equal(fromObs.value, 1900);
  assert.equal(fromObs.basis, "cycle_history");
  assert.equal(fromObs.bias, "uncertain");

  // 6. Priority 5: prior_cycle from history.estimate
  const fromHist = wholeEstimate({
    name: "GPT", used: 0, atRead: 0, observations: [],
    total: { input: 0, output: 0, cache: 0, unpriced: 0 },
    history: [{ start: START - 168 * HOUR, end: START, estimate: 1850, input: 100, output: 100, cache: 0 }]
  }, []);
  assert.equal(fromHist.value, 1850);
  assert.equal(fromHist.basis, "prior_cycle");
  assert.equal(fromHist.bias, "uncertain");

  // 7. Priority 6: cross-family plan_history (scaled by capacityX)
  const targetPool = {
    name: "Gemini", used: 0, atRead: 0, observations: [], history: [],
    total: { input: 0, output: 0, cache: 0, unpriced: 0 },
    audit: { capacityX: 20 }
  };
  const donorPool = {
    name: "Gemini", used: 50, atRead: 500, read: NOW,
    total: { input: 200, output: 250, cache: 50, unpriced: 0 },
    audit: { capacityX: 10 }
  };
  const fromCross = wholeEstimate(targetPool, [{ group: "海风家庭", pools: [donorPool] }]);
  assert.equal(fromCross.value, 2000);
  assert.equal(fromCross.basis, "plan_history");
  assert.equal(fromCross.bias, "uncertain");

  // 8. Anomaly: prejoin_pollution -> severe high bias
  const prejoin = deriveEstimateBiasNote("live_total", {
    name: "Gemini", used: 20,
    audit: { signals: [{ kind: "prejoin_pollution", detail: "入组前旧账" }] }
  }, 5000);
  assert.equal(prejoin.bias, "high");
  assert.match(prejoin.note, /异常偏高/);

  // 9. All-zero no-data fallback renders "暂无历史估值", never "待计价估值" or "NaN"
  const emptyEnv = bootFamily(baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 0,
    total: { input: 0, output: 0, cache: 0, unpriced: 0 },
    members: [], observations: [], history: []
  }]));
  const text = emptyEnv.mainEl.textContent;
  assert.match(text, /暂无历史估值/);
  assert.doesNotMatch(text, /待计价估值|NaN|Infinity/);
});

test("buildStackedMemberData handles early-reset full vs post scopes and sleep-gap interpolation", () => {
  const earlyAt = NOW - 4 * HOUR;
  const pool = {
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 10,
    earlyResetCount: 1, earlyResetAt: earlyAt,
    members: [
      {
        name: "小林", input: 10, output: 20, cache: 5,
        preResetTotal: { input: 40, output: 60, cache: 10 },
        timelineSource: "buckets",
        timeline: [
          { at: earlyAt + 10 * 60_000, usd: 15, deltaUsd: 15 },
          { at: NOW - 10 * 60_000, usd: 35, deltaUsd: 20 }
        ],
        cycleTimeline: [
          { at: START + HOUR, usd: 50, deltaUsd: 50 },
          { at: earlyAt - HOUR, usd: 110, deltaUsd: 60 },
          { at: NOW - 10 * 60_000, usd: 145, deltaUsd: 35 }
        ]
      },
      {
        name: "子墨", input: 0, output: 0, cache: 0,
        preResetTotal: { input: 30, output: 20, cache: 0 },
        timelineSource: "buckets",
        timeline: [
          { at: earlyAt + 10 * 60_000, usd: 164.2, deltaUsd: 0 },
          { at: NOW - 10 * 60_000, usd: 164.2, deltaUsd: 0 }
        ],
        cycleTimeline: [
          { at: START + HOUR, usd: 50, deltaUsd: 50 },
          { at: earlyAt - HOUR, usd: 50, deltaUsd: 0 }
        ]
      },
      { name: "免报成员", coverage: "exempt", input: 0, output: 0, cache: 0 }
    ]
  };
  const env = bootFamily(baseReport([pool]));
  const { buildStackedMemberData, evalMemberTimelineAt } = env.exports;

  // Post-reset scope must exclude $0 member ("子墨") and exempt member
  const post = buildStackedMemberData(pool, [{ at: earlyAt, used: 0, usd: 0 }, { at: NOW, used: 10, usd: 35 }], [], null, "post");
  assert.ok(post);
  assert.deepEqual(Array.from(post.members, m => m.name), ["小林"]);
  assert.equal(post.grid.at(-1).total, 35);

  // Full-cycle scope includes both active members with archived pre-reset spend, still excludes exempt
  const full = buildStackedMemberData(pool, [{ at: START, used: 0, usd: 0 }, { at: NOW, used: 10, usd: 195 }], [], null, "full");
  assert.ok(full);
  assert.deepEqual(Array.from(full.members, m => m.name), ["小林", "子墨"]);
  assert.equal(full.grid.at(-1).total, 195);

  // Sleep gap (>90m) holds flat instead of linearly interpolating
  const pts = [{ at: START, usd: 10 }, { at: START + 3 * HOUR, usd: 40 }];
  assert.equal(evalMemberTimelineAt(pts, START + HOUR, false), 10);
  // Short gap (30m) interpolates linearly
  const closePts = [{ at: START, usd: 10 }, { at: START + 30 * 60_000, usd: 40 }];
  assert.equal(evalMemberTimelineAt(closePts, START + 15 * 60_000, false), 25);
});

test("unpricedModelSummary surfaces named unpriced models and unnamed remainder", () => {
  const env = bootFamily(baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 10, output: 20, cache: 0, unpriced: 5 },
    members: [{
      name: "林尘", at: NOW, coverage: "complete", input: 10, output: 20, cache: 0, unpriced: 5,
      models: [
        { model: "gemini-4-neon", input: 10, output: 20, cache: 0, unpriced: 0 },
        { model: "gemini-future-x", input: 0, output: 0, cache: 0, unpriced: 3 }
      ]
    }]
  }]));
  const { unpricedModelSummary, setView } = env.exports;
  assert.equal(
    unpricedModelSummary({
      unpriced: 5,
      models: [{ model: "gemini-future-x", unpriced: 3 }]
    }),
    "gemini-future-x ×3、另有 2 次未上报模型名"
  );
  assert.match(env.mainEl.textContent, /gemini-future-x/);
  assert.match(env.mainEl.textContent, /未定价 ×3/);
  setView("models");
  assert.match(env.mainEl.textContent, /gemini-future-x/);
  assert.match(env.mainEl.textContent, /未上报模型名/);
});

test("transient report errors preserve rendered data while fresh errors show empty state", () => {
  // 1. Fresh error -> empty state
  const deniedEnv = bootFamily({ error: "denied" });
  assert.match(deniedEnv.mainEl.textContent, /没有家庭组查看权限/);

  const unavailEnv = bootFamily({ error: "unavailable" });
  assert.match(unavailEnv.mainEl.textContent, /家庭组报表暂不可用/);

  // 2. Valid report -> transient error preserves DOM and sets stale banner
  const validPayload = dashboardFixture();
  const env = bootFamily(validPayload);
  assert.equal(env.exports.getState().hasValidData, true);
  assert.match(env.mainEl.textContent, /晴空家庭/);
  const beforeSections = env.mainEl.querySelectorAll("section.family").length;
  assert.equal(beforeSections, 3);

  env.dispatchParentMessage({ type: "family:report-update-error", error: "unavailable" });
  assert.equal(env.mainEl.querySelectorAll("section.family").length, 3, "transient error must not wipe rendered sections");
  assert.equal(env.exports.getState().refreshBanner?.staleNotice, true);
  assert.match(env.exports.getState().refreshBanner?.text || "", /暂保留上次数据/);

  // Invalid report-update payload also preserves previously rendered data
  env.dispatchParentMessage({ type: "family:report-update", payload: { error: "offline" } });
  assert.equal(env.mainEl.querySelectorAll("section.family").length, 3);

  // Subsequent valid update clears stale banner
  env.dispatchParentMessage({ type: "family:report-update", payload: validPayload });
  assert.equal(env.exports.getState().refreshBanner, null);
});

test("sandboxed clipboard copy proxies via parent and checks document.execCommand('copy') return value", async () => {
  // Case 1: parent copy returns false, navigator.clipboard rejects, AND execCommand('copy') returns false (sandboxed iframe)
  const envFail = bootFamily(baseReport([]), {
    clipboard: { writeText: () => Promise.reject(new Error("blocked")) },
    execCopyResult: false
  });
  const btn1 = envFail.doc.createElement("button");
  btn1.textContent = "复制";
  const p1 = envFail.exports.copyText("secret-cmd", btn1);
  // Simulate parent rejecting copy request
  const copyReq1 = envFail.postedMessages.find(m => m.msg && m.msg.type === "family:copy")?.msg;
  assert.ok(copyReq1, "copyText should request parent proxy copy inside iframe");
  envFail.dispatchParentMessage({ type: "family:copy-result", id: copyReq1.id, ok: false });
  const ok1 = await p1;
  assert.equal(ok1, false);
  assert.equal(envFail.getExecCopyCalls(), 1);
  assert.notEqual(btn1.textContent, "已复制", "must NOT show '已复制' when execCommand('copy') returns false");
  assert.equal(btn1.textContent, "复制失败，请手动选中复制");
  assert.equal(envFail.doc.body.querySelectorAll("textarea").length, 0, "temporary textarea must be cleaned up");
  envFail.flushTimers();
  assert.equal(btn1.textContent, "复制");

  // Case 2: parent proxy fails, fallbackCopy succeeds when execCommand('copy') returns true
  const envOk = bootFamily(baseReport([]), {
    clipboard: undefined,
    execCopyResult: true
  });
  const btn2 = envOk.doc.createElement("button");
  btn2.textContent = "复制";
  const p2 = envOk.exports.copyText("family-owner-login -Email 'owner@example.com'", btn2);
  const copyReq2 = envOk.postedMessages.find(m => m.msg && m.msg.type === "family:copy")?.msg;
  envOk.dispatchParentMessage({ type: "family:copy-result", id: copyReq2.id, ok: false });
  const ok2 = await p2;
  assert.equal(ok2, true);
  assert.equal(envOk.getExecCopyCalls(), 1);
  assert.equal(btn2.textContent, "已复制");
  envOk.flushTimers();
  assert.equal(btn2.textContent, "复制");

  // Case 3: parent proxy fails, navigator.clipboard.writeText resolves
  let written = "";
  const envClip = bootFamily(baseReport([]), {
    clipboard: { writeText: txt => { written = txt; return Promise.resolve(); } }
  });
  const btn3 = envClip.doc.createElement("button");
  btn3.textContent = "复制";
  const p3 = envClip.exports.copyText("hello", btn3);
  const copyReq3 = envClip.postedMessages.find(m => m.msg && m.msg.type === "family:copy")?.msg;
  envClip.dispatchParentMessage({ type: "family:copy-result", id: copyReq3.id, ok: false });
  const ok3 = await p3;
  assert.equal(ok3, true);
  assert.equal(written, "hello");
  assert.equal(btn3.textContent, "已复制");

  // Case 4: parent proxy succeeds directly without needing clipboard or execCommand
  const envProxy = bootFamily(baseReport([]), {
    clipboard: undefined,
    execCopyResult: false
  });
  const btn4 = envProxy.doc.createElement("button");
  btn4.textContent = "复制";
  const p4 = envProxy.exports.copyText("proxied-text", btn4);
  const copyReq4 = envProxy.postedMessages.find(m => m.msg && m.msg.type === "family:copy")?.msg;
  envProxy.dispatchParentMessage({ type: "family:copy-result", id: copyReq4.id, ok: true });
  const ok4 = await p4;
  assert.equal(ok4, true);
  assert.equal(envProxy.getExecCopyCalls(), 0);
  assert.equal(btn4.textContent, "已复制");

  // Case 5: rapid double click clears previous feedback timer and preserves original label
  const envRapid = bootFamily(baseReport([]), {
    clipboard: undefined,
    execCopyResult: true
  });
  const btn5 = envRapid.doc.createElement("button");
  btn5.textContent = "复制";
  const p5a = envRapid.exports.copyText("first-click", btn5);
  const req5a = envRapid.postedMessages.at(-1)?.msg;
  envRapid.dispatchParentMessage({ type: "family:copy-result", id: req5a.id, ok: false });
  assert.equal(await p5a, true);
  assert.equal(btn5.textContent, "已复制");
  assert.equal(btn5.dataset.origLabel, "复制");
  const firstFeedbackTimer = envRapid.timers.findLast(t => !t.cleared && t.delay > 800);
  assert.ok(firstFeedbackTimer, "expected copy feedback reset timer");
  const p5b = envRapid.exports.copyText("second-click", btn5);
  const req5b = envRapid.postedMessages.at(-1)?.msg;
  envRapid.dispatchParentMessage({ type: "family:copy-result", id: req5b.id, ok: false });
  assert.equal(await p5b, true);
  assert.equal(firstFeedbackTimer.cleared, true, "rapid click must clear previous feedback timer");
  assert.equal(btn5.dataset.origLabel, "复制", "rapid click must not overwrite origLabel");
  assert.equal(btn5.textContent, "已复制");
  envRapid.flushTimers();
  assert.equal(btn5.textContent, "复制");

  // Case 6: embedded iframe 800ms parent proxy timeout degrades cleanly without hanging
  const envTimeout = bootFamily(baseReport([]), {
    clipboard: undefined,
    execCopyResult: false
  });
  const btn6 = envTimeout.doc.createElement("button");
  btn6.textContent = "复制";
  const p6 = envTimeout.exports.copyText("timeout-cmd", btn6);
  const timeoutTimer = envTimeout.timers.find(t => !t.cleared && t.delay === 800);
  assert.ok(timeoutTimer, "expected 800ms copyViaParent timeout timer");
  timeoutTimer.fn();
  assert.equal(await p6, false);
  assert.equal(btn6.textContent, "复制失败，请手动选中复制");
});

test("vpsLoginCmd escapes special characters, single-quotes emails, and strips control characters", () => {
  const env = bootFamily(baseReport([]));
  const { vpsLoginCmd } = env.exports;

  assert.equal(vpsLoginCmd(""), "");
  assert.equal(vpsLoginCmd("   \r\n  "), "");
  assert.equal(vpsLoginCmd("\r\n\t\x00  "), "");
  assert.equal(vpsLoginCmd("owner@example.com"), "family-owner-login -Email 'owner@example.com'");
  assert.equal(vpsLoginCmd("  owner+tag@sub.example.com  "), "family-owner-login -Email 'owner+tag@sub.example.com'");
  assert.equal(vpsLoginCmd("a\r\nb\x00@example.com"), "family-owner-login -Email 'ab@example.com'");
  assert.equal(vpsLoginCmd("a b@example.com"), "family-owner-login -Email 'a b@example.com'");
  assert.equal(vpsLoginCmd("o'hara@example.com; whoami"), "family-owner-login -Email 'o''hara@example.com; whoami'");
  assert.equal(vpsLoginCmd("$(calc)@example.com\r\nwhoami"), "family-owner-login -Email '$(calc)@example.comwhoami'");
  assert.doesNotMatch(vpsLoginCmd("x@y.com\nrm -rf /"), /[\r\n]/);

  const malicious = [
    "a' ; touch /tmp/pwned ; echo '",
    "owner@example.com; whoami",
    "owner@example.com | cat /etc/passwd",
    "$(id)",
    "`id`",
    "foo bar baz",
    "a'b'c\nrm -rf /"
  ];
  for (const payload of malicious) {
    const cmd = vpsLoginCmd(payload);
    assert.ok(cmd.startsWith("family-owner-login -Email '") && cmd.endsWith("'"), `must be single-quoted: ${cmd}`);
    assert.doesNotMatch(cmd, /[\r\n\x00]/, `must not contain control chars: ${cmd}`);
    if (process.platform !== "win32") {
      const binDir = fs.mkdtempSync(path.join(os.tmpdir(), "fam-cmd-"));
      const stubPath = path.join(binDir, "family-owner-login");
      fs.writeFileSync(stubPath, '#!/bin/sh\nprintf "ARGC=%d\\nARG1=%s\\nARG2=%s\\n" "$#" "$1" "$2"\n', { mode: 0o700 });
      try {
        const out = cp.execFileSync("/bin/sh", ["-c", cmd], {
          encoding: "utf8",
          env: { ...process.env, PATH: `${binDir}:${process.env.PATH || ""}` }
        });
        assert.ok(out.startsWith("ARGC=2\nARG1=-Email\nARG2="), `unexpected sh tokenization for ${payload}: ${out}`);
      } finally {
        fs.rmSync(binDir, { recursive: true, force: true });
      }
    }
  }
});

test("family.html renders local multi-slot upload strip via both family:local-status and family:report-update", () => {
  const validPayload = dashboardFixture();
  const env = bootFamily(validPayload);
  assert.equal(env.doc.querySelector("#localUploadSlots"), null, "strip stays hidden when localStatus is null");

  const untilA = Date.UTC(2027, 0, 20, 0, 0, 0);
  const untilB = Date.UTC(2027, 0, 25, 0, 0, 0);
  const activeStatus = {
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: true,
    matched: true,
    slotCount: 2,
    slots: [
      { binding: "a".repeat(64), code: "1122334455667788", state: "active", active: true, matched: true, until: untilA, sync: { state: "sent", sent: Date.UTC(2026, 11, 26, 8, 30, 0) } },
      { binding: "b".repeat(64), code: "99aabbccddeeff00", state: "standby", active: false, matched: false, until: untilB, sync: { state: "sent" } }
    ]
  };
  const unboundStatus = {
    signedIn: true,
    activeAccount: "ga***@ex***.invalid",
    uploading: true,
    matched: false,
    slotCount: 2,
    slots: [
      { binding: "a".repeat(64), code: "1122334455667788", state: "standby", active: false, matched: false, until: untilA },
      { binding: "b".repeat(64), code: "99aabbccddeeff00", state: "standby", active: false, matched: false, until: untilB }
    ]
  };

  // Path 1: real-time host push via family:local-status
  env.dispatchParentMessage({
    type: "family:local-status",
    localStatus: activeStatus
  });
  const stripLocalActive = env.doc.querySelector("#localUploadSlots");
  assert.ok(stripLocalActive, "expected #localUploadSlots to render via family:local-status");
  assert.deepEqual(
    stripLocalActive.querySelectorAll(".local-slot-chip").map(el => el.dataset.state),
    ["active", "standby"]
  );
  assert.match(stripLocalActive.textContent, /本机多账号上报（活跃 · al\*\*\*@ex\*\*\*\.invalid）/);
  assert.match(stripLocalActive.textContent, /上报中/);
  assert.match(stripLocalActive.textContent, /待命中/);
  assert.match(stripLocalActive.textContent, /#11223344/);
  assert.match(stripLocalActive.textContent, /#99aabbcc/);

  env.dispatchParentMessage({
    type: "family:local-status",
    localStatus: unboundStatus
  });
  const stripLocalUnbound = env.doc.querySelector("#localUploadSlots");
  assert.ok(stripLocalUnbound);
  assert.deepEqual(
    stripLocalUnbound.querySelectorAll(".local-slot-chip").map(el => el.dataset.state),
    ["standby", "standby"]
  );
  assert.match(stripLocalUnbound.textContent, /本机上报已停传（当前账号未绑定上报凭据 · ga\*\*\*@ex\*\*\*\.invalid）/);
  assert.doesNotMatch(stripLocalUnbound.textContent, /identity/i);

  // Path 2: report refresh carrying localStatus via family:report-update
  env.dispatchParentMessage({
    type: "family:report-update",
    payload: validPayload,
    localStatus: activeStatus
  });
  const stripReportActive = env.doc.querySelector("#localUploadSlots");
  assert.ok(stripReportActive, "expected #localUploadSlots to render via family:report-update");
  assert.deepEqual(
    stripReportActive.querySelectorAll(".local-slot-chip").map(el => el.dataset.state),
    ["active", "standby"]
  );
  assert.match(stripReportActive.textContent, /本机多账号上报（活跃 · al\*\*\*@ex\*\*\*\.invalid）/);

  // Unbound account C via family:report-update -> shows localized paused notice while slots remain standby.
  env.dispatchParentMessage({
    type: "family:report-update",
    payload: validPayload,
    localStatus: unboundStatus
  });
  const stripUnbound = env.doc.querySelector("#localUploadSlots");
  assert.ok(stripUnbound);
  assert.deepEqual(
    stripUnbound.querySelectorAll(".local-slot-chip").map(el => el.dataset.state),
    ["standby", "standby"]
  );
  assert.match(stripUnbound.textContent, /本机上报已停传（当前账号未绑定上报凭据 · ga\*\*\*@ex\*\*\*\.invalid）/);
  assert.doesNotMatch(stripUnbound.textContent, /identity/i);
  assert.doesNotMatch(stripUnbound.textContent, /NaN|Infinity|今天|近 7 天|近 30 天|5 小时/);
});

test("family:local-status updates #localUploadSlots in-place without disrupting active inline edit and defers unmounted strip", async () => {
  const validPayload = dashboardFixture();
  const env = bootFamily(validPayload);
  const untilA = Date.UTC(2027, 0, 20, 0, 0, 0);
  const untilB = Date.UTC(2027, 0, 25, 0, 0, 0);

  // Case 1: Strip is NOT yet mounted while an inline edit input is active -> defer mounting until edit finishes.
  const editorWrap = env.doc.createElement("div");
  editorWrap.className = "capacity-bar";
  const editInput = env.doc.createElement("input");
  editInput.value = "123.45";
  editorWrap.append(editInput);
  env.mainEl.append(editorWrap);
  editInput.focus();

  env.dispatchParentMessage({
    type: "family:local-status",
    localStatus: {
      signedIn: true,
      activeAccount: "al***@ex***.invalid",
      uploading: true,
      matched: true,
      slotCount: 1,
      slots: [
        { binding: "a".repeat(64), code: "1122334455667788", state: "active", active: true, matched: true, until: untilA, sync: { state: "sent", sent: Date.UTC(2026, 11, 26, 8, 30, 0) } }
      ]
    }
  });
  assert.equal(env.doc.activeElement, editInput, "unmounted strip update must not steal focus during inline edit");
  assert.equal(editInput.value, "123.45", "inline edit input value must remain intact");
  assert.equal(env.doc.querySelector("#localUploadSlots"), null, "unmounted strip should wait until inline edit finishes");

  // Finish inline edit -> focusout flushes deferred localStatus refresh.
  editorWrap.remove();
  env.doc.activeElement = null;
  env.mainEl.dispatchEvent({ type: "focusout" });
  await new Promise(resolve => queueMicrotask(resolve));
  const mountedStrip = env.doc.querySelector("#localUploadSlots");
  assert.ok(mountedStrip, "deferred #localUploadSlots should mount once inline edit ends");
  assert.match(mountedStrip.textContent, /#11223344/);

  // Case 2: Strip IS already mounted while an inline edit input is active -> update in-place immediately without redrawing page.
  const editorWrap2 = env.doc.createElement("div");
  editorWrap2.className = "limit-editor-bar";
  const editInput2 = env.doc.createElement("input");
  editInput2.value = "88.5";
  editorWrap2.append(editInput2);
  env.mainEl.append(editorWrap2);
  editInput2.focus();

  env.dispatchParentMessage({
    type: "family:local-status",
    localStatus: {
      signedIn: true,
      activeAccount: "be***@ex***.invalid",
      uploading: true,
      matched: true,
      slotCount: 2,
      slots: [
        { binding: "a".repeat(64), code: "1122334455667788", state: "standby", active: false, matched: false, until: untilA, sync: { state: "sent" } },
        { binding: "b".repeat(64), code: "99aabbccddeeff00", state: "active", active: true, matched: true, until: untilB, sync: { state: "sent", sent: Date.UTC(2026, 11, 26, 9, 15, 0) } }
      ]
    }
  });
  assert.equal(env.doc.querySelector("#localUploadSlots"), mountedStrip, "#localUploadSlots node should be updated in-place");
  assert.match(mountedStrip.textContent, /be\*\*\*@ex\*\*\*\.invalid/);
  assert.match(mountedStrip.textContent, /#99aabbcc/);
  assert.equal(env.doc.activeElement, editInput2, "in-place strip update must preserve inline edit focus");
  assert.equal(editInput2.value, "88.5", "in-place strip update must preserve uncommitted input value");
  assert.equal(editorWrap2.isConnected, true, "in-place strip update must not destroy inline editor DOM");

  // Case 3: Unbinding all slots removes #localUploadSlots in-place without destroying inline edit.
  env.dispatchParentMessage({
    type: "family:local-status",
    localStatus: { signedIn: true, uploading: false, matched: false, slotCount: 0, slots: [] }
  });
  assert.equal(env.doc.querySelector("#localUploadSlots"), null, "empty slots should remove #localUploadSlots");
  assert.equal(env.doc.activeElement, editInput2);
  assert.equal(editorWrap2.isConnected, true);
});

test("family.html maps all server sync states including abnormal and quota:* substates to Chinese labels", () => {
  const validPayload = dashboardFixture();
  const env = bootFamily(validPayload);
  const cases = [
    ["proxy-env-blocked", /代理环境拦截/],
    ["integrity", /完整性校验失败/],
    ["rejected", /服务端已拒绝/],
    ["expired", /授权已过期/],
    ["quota:email_mismatch", /额度账号不匹配/],
    ["quota:no_exe", /未找到 AGY CLI/],
    ["quota:timeout", /读额度超时/],
    ["quota:exec_err", /读额度失败/],
    ["quota:parse_err", /额度解析失败/],
    ["quota:no_reset", /缺重置时间/],
    ["quota:unknown_future", /待刷额度/],
    ["evidence", /待核验记录/],
    ["refresh", /额度刷新失败/],
    ["update-failed", /插件升级失败/],
    ["storage", /授权数据异常/],
  ];
  for (const [state, pattern] of cases) {
    env.dispatchParentMessage({
      type: "family:local-status",
      localStatus: {
        signedIn: true,
        activeAccount: "al***@ex***.invalid",
        uploading: true,
        matched: true,
        slotCount: 1,
        slots: [
          { binding: "a".repeat(64), code: "1122334455667788", state: "active", active: true, matched: true, sync: { state } }
        ]
      }
    });
    const strip = env.doc.querySelector("#localUploadSlots");
    assert.ok(strip, `expected strip for sync state ${state}`);
    assert.match(strip.textContent, pattern, `expected Chinese label for sync state ${state}, got: ${strip.textContent}`);
    assert.doesNotMatch(strip.textContent, /等待首次同步/, `abnormal state ${state} must not fall back to waiting`);
  }
});

test("inline editors defer background poll updates, flush on blur, and release save locks on failure", async () => {
  const makeAdminPayload = (revision, used) => ({
    revision,
    reports: [{
      group: "晴空家庭",
      now: NOW,
      pools: [{
        name: "Gemini",
        start: START,
        reset: RESET,
        read: NOW,
        used,
        estimate: 2000,
        audit: { capacityX: 20 },
        total: { input: 100, output: 150, cache: 50, unpriced: 0 },
        members: [{ name: "alice@example.com", alias: "小林", input: 100, output: 150, cache: 50, quotaLimitX: 4 }]
      }]
    }]
  });

  const initial = makeAdminPayload(5, 25);
  const env = bootFamily(initial);
  const { hasActiveInlineEdit, capacityEditor, attachMemberLimitEditor, getState, getInlineState } = env.exports;
  assert.equal(hasActiveInlineEdit(), false);

  // 1. Capacity editor: active input protects editor from poll redraw, and capacity-result failure unlocks saving.
  const capHost = env.doc.createElement("div");
  const capSlot = env.doc.createElement("div");
  const capTrigger = env.doc.createElement("button");
  capHost.append(capTrigger, capSlot);
  env.mainEl.append(capHost);
  capacityEditor(capSlot, capTrigger, initial.reports[0], initial.reports[0].pools[0]);
  capTrigger.click();

  const capInput = capSlot.querySelector("input");
  const capSave = capSlot.querySelector("button.primary");
  const capStatus = capSlot.querySelector("[role=status]");
  assert.ok(capInput && capSave && capStatus);
  assert.equal(hasActiveInlineEdit(), true, "focused capacity input must mark inline edit active");

  const pollV6 = makeAdminPayload(6, 40);
  env.dispatchParentMessage({ type: "family:report-update", fromPoll: true, payload: pollV6 });
  assert.equal(getState().payload.revision, 5, "background poll must not clobber active capacity editor");
  assert.equal(getInlineState().pendingPollPayload.revision, 6, "background poll payload must be buffered");
  assert.ok(capSlot.querySelector(".capacity-bar"), "capacity editor must remain mounted");

  capInput.value = "10";
  capInput.oninput();
  capSave.click();
  assert.equal(getInlineState().saving, true);
  assert.equal(env.postedMessages.at(-1)?.msg?.type, "family:capacity");
  assert.equal(capSave.disabled, true);

  // Failure result must release saving lock and re-enable controls
  env.dispatchParentMessage({ type: "family:capacity-result", ok: false });
  assert.equal(getInlineState().saving, false, "family:capacity-result failure must release saving lock");
  assert.equal(capSave.disabled, false);
  assert.match(capStatus.textContent, /保存失败/);

  // Blurring out after closing editor flushes buffered poll payload via focusout microtask
  capSlot.replaceChildren();
  env.doc.activeElement = null;
  assert.equal(hasActiveInlineEdit(), false);
  env.mainEl.dispatchEvent({ type: "focusout", target: capInput });
  await Promise.resolve();
  assert.equal(getInlineState().pendingPollPayload, null, "focusout must flush pendingPollPayload");
  assert.equal(getState().payload.revision, 6, "flushed poll payload must update rendered revision");

  // 2. Member limit editor: .limit-editor-bar defers poll updates, failure unlocks savingLimits, cancel flushes.
  const limHost = env.doc.createElement("div");
  const limSlot = env.doc.createElement("div");
  const limTrigger = env.doc.createElement("button");
  limHost.append(limTrigger, limSlot);
  env.mainEl.append(limHost);
  const currentPayload = getState().payload;
  attachMemberLimitEditor(limSlot, limTrigger, currentPayload.reports[0].pools[0].members[0], currentPayload.reports[0].pools[0]);
  limTrigger.click();

  assert.ok(limSlot.querySelector(".limit-editor-bar"));
  assert.equal(hasActiveInlineEdit(), true);

  const pollV7 = makeAdminPayload(7, 55);
  env.dispatchParentMessage({ type: "family:report-update", fromPoll: true, payload: pollV7 });
  assert.equal(getState().payload.revision, 6, "background poll must not destroy open member limit editor");
  assert.equal(getInlineState().pendingPollPayload.revision, 7);

  const limSave = limSlot.querySelector("button.primary");
  const limCancel = limSlot.querySelectorAll("button").find(b => b.textContent === "取消");
  const limStatus = limSlot.querySelector("[role=status]");
  limSave.click();
  assert.equal(getInlineState().savingLimit, true);
  assert.equal(env.postedMessages.at(-1)?.msg?.type, "family:member-limit");

  env.dispatchParentMessage({ type: "family:member-limit-result", ok: false, email: "alice@example.com" });
  assert.equal(getInlineState().savingLimit, false, "family:member-limit-result failure must release savingLimits lock");
  assert.equal(limSave.disabled, false);
  assert.match(limStatus.textContent, /保存失败/);

  // Closing editor triggers flushPendingPollUpdate and applies revision 7
  env.doc.activeElement = null;
  limCancel.click();
  assert.equal(getInlineState().pendingPollPayload, null);
  assert.equal(getState().payload.revision, 7);
});

test("audit signals, audit drawer, and colored heartbeat strip render anomalies and sync time range", () => {
  const earlyAt = NOW - 4 * HOUR;
  const memberA = {
    name: "alice@example.com",
    alias: "小林",
    input: 20,
    output: 30,
    cache: 5,
    preResetTotal: { input: 10, output: 15, cache: 0 },
    timelineSource: "buckets",
    timeline: [
      { at: earlyAt + 30 * 60_000, usd: 20, deltaUsd: 20 },
      { at: NOW - 30 * 60_000, usd: 55, deltaUsd: 35 }
    ],
    cycleTimeline: [
      { at: START + 2 * HOUR, usd: 25, deltaUsd: 25 },
      { at: earlyAt + 30 * 60_000, usd: 45, deltaUsd: 20 },
      { at: NOW - 30 * 60_000, usd: 80, deltaUsd: 35 }
    ],
    transportAudit: {
      endpointVars: ["GOOGLE_API_BASE_URL"],
      hostsHijacks: ["generativelanguage.googleapis.com"],
      customCAVars: ["NODE_EXTRA_CA_CERTS"],
      proxyVars: ["HTTPS_PROXY"],
      winINetProxy: true,
      winINetProxyHost: "127.0.0.1:7890",
      envSignInVars: ["GEMINI_API_KEY"]
    },
    truncationAudit: {
      count: 3,
      files: ["evidence.jsonl"],
      reason: "log rotated"
    },
    devices: [
      {
        label: "Work-PC",
        transportAudit: { blocked: true, reasons: ["检测到代理篡改"] }
      }
    ]
  };
  const memberB = {
    name: "bob@example.com",
    alias: "子墨",
    input: 10,
    output: 10,
    cache: 0,
    timelineSource: "buckets",
    timeline: [
      { at: earlyAt + 30 * 60_000, usd: 20, deltaUsd: 20 }
    ],
    cycleTimeline: [
      { at: START + 2 * HOUR, usd: 10, deltaUsd: 10 },
      { at: earlyAt + 30 * 60_000, usd: 30, deltaUsd: 20 }
    ]
  };
  const pool = {
    name: "Gemini",
    start: earlyAt,
    cycleStart: START,
    reset: RESET,
    read: NOW,
    used: 35,
    earlyResetCount: 1,
    earlyResetAt: earlyAt,
    total: { input: 30, output: 40, cache: 5, unpriced: 0 },
    members: [memberA, memberB],
    audit: {
      status: "review",
      observedX: 8.5,
      explainedX: 5.0,
      unknownX: 3.5,
      samples: 12,
      signals: [
        { kind: "leak_risk", member: "alice@example.com", model: "gemini-4-neon", detail: "存在未解释消耗差额" },
        { kind: "prejoin_pollution", member: "bob@example.com", detail: "入组前旧账混入" }
      ],
      rates: [{ model: "gemini-4-neon", usdPerX: 12.5, samples: 10 }],
      intervals: [
        { start: START + HOUR, end: START + 2 * HOUR, observedX: 3.0, explainedX: 2.0, unknownX: 1.0, usd: 25, status: "review" }
      ]
    }
  };

  const env = bootFamily(baseReport([pool]));
  const { collectMemberAuditSignals, renderMemberAuditFold, renderAuditDrawer, renderColoredHeartbeat, date } = env.exports;

  // 1. collectMemberAuditSignals extracts member + device transport and truncation signals
  const signals = collectMemberAuditSignals(memberA);
  assert.ok(Array.isArray(signals) && signals.length === 8, `expected 8 audit signals, got ${signals?.length}`);
  assert.deepEqual(
    Array.from(signals, s => s.label),
    ["传输审计拦截", "API 端点覆盖", "hosts 劫持信号", "自定义 CA 证书", "代理环境变量", "系统代理已启用", "环境变量凭据覆盖", "本地证据截断审计"]
  );
  assert.equal(signals[0].scope, "Work-PC");

  // 2. renderMemberAuditFold renders danger summary and all signal rows
  const foldHost = env.doc.createElement("div");
  renderMemberAuditFold(foldHost, memberA);
  const fold = foldHost.querySelector(".mem-audit-fold");
  assert.ok(fold, "expected .mem-audit-fold");
  assert.equal(fold.classList.contains("danger"), true);
  assert.match(fold.textContent, /传输风险与截断审计 · 8 项信号/);
  assert.match(fold.textContent, /Work-PC/);
  assert.match(fold.textContent, /evidence\.jsonl/);

  // 3. renderAuditDrawer renders high-severity alert, signals, rates, and intervals
  const drawerHost = env.doc.createElement("div");
  renderAuditDrawer(drawerHost, pool);
  assert.match(drawerHost.textContent, /异常告警/);
  assert.ok(drawerHost.querySelector(".audit-signals.danger"));
  assert.match(drawerHost.textContent, /疑似漏报/);
  assert.match(drawerHost.textContent, /疑似串账/);
  assert.match(drawerHost.textContent, /gemini-4-neon/);
  assert.ok(drawerHost.querySelector("table.audit-intervals"));

  // 4. renderColoredHeartbeat syncs header time range with domain and renders colored ticks
  const hbFullHost = env.doc.createElement("div");
  const memberColors = new Map();
  renderColoredHeartbeat(
    hbFullHost,
    pool,
    [{ at: START + HOUR }, { at: NOW }],
    [],
    { first: START, last: NOW, padL: 8, padR: 8 },
    memberColors,
    "full"
  );
  const fullStrip = hbFullHost.querySelector(".heartbeat-strip");
  assert.ok(fullStrip, "expected .heartbeat-strip for full scope");
  assert.match(fullStrip.textContent, /成员采样心跳/);
  assert.ok(fullStrip.textContent.includes(`${date(START)} → ${date(NOW)}`), "heartbeat header must sync with full domain range");
  const fullRects = fullStrip.querySelectorAll("rect");
  assert.ok(fullRects.length >= 4, `expected stacked member heartbeat rects, got ${fullRects.length}`);

  const hbPostHost = env.doc.createElement("div");
  renderColoredHeartbeat(
    hbPostHost,
    pool,
    [{ at: earlyAt }, { at: NOW }],
    [],
    { first: earlyAt, last: NOW, padL: 8, padR: 8 },
    memberColors,
    "post"
  );
  const postStrip = hbPostHost.querySelector(".heartbeat-strip");
  assert.ok(postStrip, "expected .heartbeat-strip for post scope");
  assert.ok(postStrip.textContent.includes(`${date(earlyAt)} → ${date(NOW)}`), "heartbeat header must sync with post-reset domain range");
  assert.ok(postStrip.querySelectorAll("rect").length < fullRects.length, "post scope should exclude pre-reset heartbeat ticks");
});

test("buildStackedMemberData and dual-axis fallback clear lastUsed across early reset markers in full scope", () => {
  const earlyAt = START + 24 * HOUR;
  const postGapAt = earlyAt + 2 * HOUR;
  const postObsAt = earlyAt + 4 * HOUR;
  const pool = {
    name: "Claude",
    cycleStart: START,
    start: earlyAt,
    reset: RESET,
    read: NOW,
    used: 12,
    earlyResetCount: 1,
    earlyResetAt: earlyAt,
    earlyResets: [earlyAt],
    members: [
      {
        name: "小林",
        at: NOW,
        coverage: "complete",
        input: 10,
        output: 20,
        cache: 0,
        preReset: { input: 40, output: 60, cache: 0 },
        cycleTimeline: [
          { at: START + HOUR, usd: 40, deltaUsd: 40 },
          { at: earlyAt - HOUR, usd: 100, deltaUsd: 60 },
          { at: postGapAt, usd: 115, deltaUsd: 15 },
          { at: postObsAt, usd: 130, deltaUsd: 15 }
        ]
      }
    ]
  };
  const rows = [
    { at: START + HOUR, used: 30, usd: 40 },
    { at: earlyAt - HOUR, used: 88, usd: 100 },
    { at: postObsAt, used: 12, usd: 130 }
  ];
  const env = bootFamily(baseReport([pool]));
  const { buildStackedMemberData, renderInteractiveAreaChart } = env.exports;

  // 1. Stacked path: grid point after earlyAt and before next official obs must have used === null
  const full = buildStackedMemberData(pool, rows, [], null, "full");
  assert.ok(full);
  const beforePt = full.grid.find(p => p.at === earlyAt - HOUR);
  const gapPt = full.grid.find(p => p.at === postGapAt);
  const afterPt = full.grid.find(p => p.at === postObsAt);
  assert.equal(beforePt.used, 88);
  assert.equal(gapPt.used, null, "full scope must clear carried-forward lastUsed after early reset before next official obs");
  assert.equal(afterPt.used, 12);

  // 2. Dual-axis fallback path (no active stacked members -> uses fallbackUsdPts + usedPts)
  const fallbackPool = {
    name: "FallbackPool",
    cycleStart: START,
    start: earlyAt,
    reset: RESET,
    read: NOW,
    used: 12,
    earlyResetCount: 1,
    earlyResetAt: earlyAt,
    earlyResets: [earlyAt],
    members: []
  };
  const target = env.doc.createElement("div");
  env.doc.body.append(target);
  const buckets = [
    { at: START + HOUR, usd: 40 },
    { at: earlyAt - HOUR, usd: 100 },
    { at: postGapAt, usd: 115 },
    { at: postObsAt, usd: 130 }
  ];
  const domain = renderInteractiveAreaChart(target, fallbackPool, rows, buckets, "dual", null, "full", "g::FallbackPool");
  assert.ok(domain);
  // Hover at postGapAt: readout primary must show "—" instead of pre-reset 88%
  domain.hoverAt(postGapAt);
  const primary = target.querySelector(".tr-used");
  assert.equal(primary.textContent, "—", "dual-axis fallback must not carry forward pre-reset used% past early reset");
  // Hover at postObsAt: readout primary shows new official 12%
  domain.hoverAt(postObsAt);
  assert.match(primary.textContent, /12%/);
});

test("family.html skips renderColoredHeartbeat when renderInteractiveAreaChart returns null", () => {
  const pool = {
    name: "EmptyTrend",
    start: START,
    reset: RESET,
    read: NOW,
    used: 0,
    observations: [{ at: START, usd: null, used: null }],
    members: []
  };
  const env = bootFamily(baseReport([pool]));
  const { renderInteractiveAreaChart, renderAnalyticsRow } = env.exports;

  const directTarget = env.doc.createElement("div");
  env.doc.body.append(directTarget);
  const domain = renderInteractiveAreaChart(directTarget, pool, [], [], "used", null, "full", "g::EmptyTrend");
  assert.equal(domain, null);

  // Also verify via renderAnalyticsRow when a mode has no valid points (e.g. pool with history so trendCol renders, but empty readings for active mode)
  const host = env.doc.createElement("div");
  env.doc.body.append(host);
  const poolWithEmptyUsed = {
    name: "EmptyMode",
    start: START,
    reset: RESET,
    read: NOW,
    observations: [{ at: START, used: 10 }],
    history: [{ start: START - 7 * 24 * HOUR, end: START, input: 1, output: 1, cache: 0 }],
    members: [{ name: "小林", at: NOW, coverage: "complete", input: 0, output: 0, cache: 0 }]
  };
  // Force empty readings by passing a pool whose cycleObservations are invalid timestamps
  poolWithEmptyUsed.earlyResetCount = 1;
  poolWithEmptyUsed.cycleObservations = [{ at: 0, used: 10 }];
  renderAnalyticsRow(host, { group: "晴空家庭" }, poolWithEmptyUsed, null);
  assert.equal(host.querySelector(".heartbeat-strip"), null, "heartbeat strip must not render when domain is null");
});

test("family.html heartbeat enforces minW=180 alignment, syncs main crosshair on handoff, and supports touch & keyboard a11y", () => {
  const t0 = START;
  const t1 = START + 6 * HOUR;
  const t2 = START + 12 * HOUR;
  const t3 = START + 18 * HOUR;
  const pool = {
    name: "Claude",
    start: t0,
    reset: RESET,
    read: t3,
    used: 45,
    observations: [
      { at: t0, used: 5, usd: 10 },
      { at: t1, used: 18, usd: 35 },
      { at: t2, used: 30, usd: 60 },
      { at: t3, used: 45, usd: 90 }
    ],
    members: [
      {
        name: "小林",
        at: t3,
        coverage: "complete",
        input: 30,
        output: 60,
        cache: 0,
        timeline: [
          { at: t0, usd: 10, deltaUsd: 10 },
          { at: t1, usd: 35, deltaUsd: 25 },
          { at: t2, usd: 60, deltaUsd: 25 },
          { at: t3, usd: 90, deltaUsd: 30 }
        ]
      }
    ]
  };

  // Boot with 170px container width to verify minW=180 alignment
  const env = bootFamily(baseReport([pool]), { defaultClientWidth: 170 });
  const stage = env.mainEl.querySelector(".chart-stage");
  const hbStage = env.mainEl.querySelector(".heartbeat-stage");
  assert.ok(stage, "main chart stage must render");
  assert.ok(hbStage, "heartbeat stage must render");

  const mainSvg = stage.querySelector("svg");
  const hbSvg = hbStage.querySelector("svg");
  assert.equal(mainSvg.getAttribute("width"), "180", "main chart SVG width must clamp to 180px at 170px container");
  assert.equal(hbSvg.getAttribute("width"), "180", "heartbeat SVG width must clamp to 180px at 170px container");

  // Accessibility attributes on hbStage
  assert.equal(hbStage.tabIndex, 0);
  assert.equal(hbStage.getAttribute("role"), "slider");
  assert.equal(hbStage.getAttribute("aria-valuemin"), "1");
  const maxBins = Number(hbStage.getAttribute("aria-valuemax"));
  assert.ok(maxBins >= 40, "aria-valuemax must reflect rendered bin count");

  // 1. Desktop handoff: hover main chart first, then move into heartbeat strip -> main crosshair must stay highlighted (0.65)
  stage.onpointermove({ pointerType: "mouse", clientX: 80, clientY: 50 });
  const cross = stage.querySelector(".chart-crosshair");
  assert.equal(cross.getAttribute("opacity"), "0.65");
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage);

  hbStage.onpointermove({ pointerType: "mouse", clientX: 90, clientY: 6 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage, "heartbeat tip should become activeTipCtrl");
  assert.equal(cross.getAttribute("opacity"), "0.65", "main chart crosshair must remain highlighted after handoff to heartbeat");
  const hbTip = env.doc.querySelector(".heartbeat-tip");
  assert.ok(hbTip && !hbTip.hidden, "heartbeat tip should be visible");

  // Leave heartbeat via mouse -> hides tip and resets crosshair
  hbStage.onpointerleave({ pointerType: "mouse" });
  assert.equal(cross.getAttribute("opacity"), "0.22");
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 2. Touch vertical scroll disambiguation -> must NOT pop up tooltip
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null, "touch pointerdown must not immediately open tip before scroll disambiguation");
  hbStage.onpointermove({ pointerType: "touch", clientX: 92, clientY: 32 }); // dy=22 > dx=2
  assert.equal(env.exports.getActiveTipCtrl(), null, "vertical touch scroll must not open heartbeat tip");
  hbStage.onpointerup({ pointerType: "touch", clientX: 92, clientY: 32 });
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 3. Touch single tap opens tip; second tap on same bin closes tip
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage, "single touch tap should open heartbeat tip");
  assert.equal(cross.getAttribute("opacity"), "0.65");

  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null, "second touch tap on same bin should dismiss heartbeat tip");
  assert.equal(cross.getAttribute("opacity"), "0.22");

  // Touch cancel resets pending state
  hbStage.onpointerdown({ pointerType: "touch", clientX: 90, clientY: 10 });
  hbStage.onpointercancel({ pointerType: "touch" });
  hbStage.onpointerup({ pointerType: "touch", clientX: 90, clientY: 10 });
  assert.equal(env.exports.getActiveTipCtrl(), null);

  // 4. Keyboard navigation: ArrowRight, ArrowLeft, End, Home, Escape, and onblur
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

  // Keyboard open -> main chart takes over -> hbStage.onblur must NOT clear main chart tip/crosshair
  hbStage.onkeydown(keyEv("ArrowRight"));
  assert.equal(env.exports.getActiveTipCtrl()?.stage, hbStage);
  stage.onpointermove({ pointerType: "mouse", clientX: 80, clientY: 50 });
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage);
  hbStage.onblur();
  assert.equal(env.exports.getActiveTipCtrl()?.stage, stage, "hbStage.onblur must not clear main chart activeTipCtrl");
  assert.equal(cross.getAttribute("opacity"), "0.65");
});

test("family.html toggles .is-scrollable on overflowing .chart-tip, preserves internal pointerdown, and bridges pointerleave", () => {
  const env = bootFamily(baseReport([]));
  const { positionChartTip, hideChartTip, setActiveTipCtrl, bindTipHoverBridge } = env.exports;

  const stage = env.doc.createElement("div");
  env.mainEl.append(stage);
  const tip = env.doc.createElement("div");
  tip.className = "chart-tip";
  const tipChild = env.doc.createElement("div");
  tip.append(tipChild);

  let dismissed = 0;
  const dismiss = () => {
    dismissed++;
    hideChartTip(tip);
  };
  setActiveTipCtrl({ stage, tip, reposition: () => {}, dismiss });

  // Non-overflowing tip stays non-scrollable (pointer-events: none via CSS)
  tip.clientHeight = 120;
  tip.scrollHeight = 120;
  positionChartTip(stage, tip, 100, 40);
  assert.equal(tip.classList.contains("is-scrollable"), false);
  assert.equal(tip.parentNode.id, "chartTipLayer");

  // Overflowing tip gains .is-scrollable
  tip.clientHeight = 120;
  tip.scrollHeight = 320;
  positionChartTip(stage, tip, 100, 40);
  assert.equal(tip.classList.contains("is-scrollable"), true);

  // pointerdown inside tip (e.g. scrollbar drag / touch scroll) does NOT dismiss
  env.dispatchDocEvent("pointerdown", { target: tipChild });
  assert.equal(dismissed, 0);
  assert.equal(tip.hidden, false);

  // pointerleave from stage into tip does NOT dismiss; leaving across gap cancels if pointer enters tip
  stage.onpointerleave = bindTipHoverBridge(stage, tip, dismiss);
  stage.onpointerleave({ pointerType: "mouse", relatedTarget: tipChild });
  assert.equal(dismissed, 0);
  stage.onpointerleave({ pointerType: "mouse", relatedTarget: null });
  assert.equal(dismissed, 0, "scrollable tip waits briefly while crossing gap");
  tip.onpointerenter({});
  env.flushTimers();
  assert.equal(dismissed, 0, "entering tip cancels pending gap-dismiss timer");

  // Leaving tip back into stage does NOT dismiss
  tip.onpointerleave({ pointerType: "mouse", relatedTarget: stage });
  assert.equal(dismissed, 0);

  // Leaving tip to outside dismisses immediately and clears .is-scrollable
  const outside = env.doc.createElement("div");
  env.doc.body.append(outside);
  tip.onpointerleave({ pointerType: "mouse", relatedTarget: outside });
  assert.equal(dismissed, 1);
  assert.equal(tip.hidden, true);
  assert.equal(tip.classList.contains("is-scrollable"), false);

  // Re-open and verify external pointerdown dismisses immediately
  setActiveTipCtrl({ stage, tip, reposition: () => {}, dismiss });
  positionChartTip(stage, tip, 100, 40);
  assert.equal(tip.hidden, false);
  env.dispatchDocEvent("pointerdown", { target: outside });
  assert.equal(dismissed, 2);
  assert.equal(tip.hidden, true);
});

test("family.html drawColumnPlot mounts .chart-tip into #chartTipLayer with touch toggle and outside-click dismiss", () => {
  const env = bootFamily(baseReport([]));
  const { drawColumnPlot } = env.exports;

  const host = env.doc.createElement("div");
  env.mainEl.append(host);
  const rows = [
    { start: START, end: START + 24 * HOUR, usd: 12.5 },
    { start: START + 24 * HOUR, end: START + 48 * HOUR, usd: 25.0 }
  ];
  drawColumnPlot(host, rows, [["usd", "已计价", "tone-3"]], v => `$${v}`, true);

  const buttons = host.querySelectorAll(".bar-cols button");
  assert.equal(buttons.length, 2);
  assert.equal(host.querySelector(".bar-tip"), null, "bar-tip must not be mounted locally inside .bar-plot");

  // Touch tap opens tip in #chartTipLayer (ignoring synthetic mouseenter/focus before click)
  buttons[0].onpointerdown({ pointerType: "touch" });
  buttons[0].onmouseenter({});
  buttons[0].onfocus({});
  buttons[0].click();
  const layer = env.doc.getElementById("chartTipLayer");
  assert.ok(layer, "expected #chartTipLayer to exist");
  const tip = layer.querySelector(".chart-tip.bar-tip");
  assert.ok(tip, "expected drawColumnPlot tooltip in #chartTipLayer");
  assert.equal(tip.hidden, false);
  assert.match(tip.textContent, /\$12\.5/);

  // Tapping same column again toggles closed
  buttons[0].onpointerdown({ pointerType: "touch" });
  buttons[0].onmouseenter({});
  buttons[0].onfocus({});
  buttons[0].click();
  assert.equal(tip.hidden, true);

  // Opening column 2 and clicking outside dismisses via global activeTipCtrl pointerdown
  buttons[1].onmouseenter({});
  assert.equal(tip.hidden, false);
  assert.match(tip.textContent, /\$25/);
  const outside = env.doc.createElement("div");
  env.doc.body.append(outside);
  env.dispatchDocEvent("pointerdown", { target: outside });
  assert.equal(tip.hidden, true);
});

test("family.html draw({ preserveScroll: true }) cleans up previous window scroll-lock listeners across rapid redraws and non-preserveScroll draws", () => {
  const env = bootFamily(dashboardFixture());
  const { draw } = env.exports;
  const countListeners = () => (
    (env.windowListeners.get("wheel")?.size || 0) +
    (env.windowListeners.get("touchstart")?.size || 0) +
    (env.windowListeners.get("pointerdown")?.size || 0)
  );

  assert.equal(countListeners(), 0, "initial non-preserveScroll draw leaves no scroll-lock listeners");

  // Rapid consecutive preserveScroll draws must keep at most 1 set of 3 listeners
  draw({ preserveScroll: true });
  assert.equal(countListeners(), 3);
  draw({ preserveScroll: true });
  assert.equal(countListeners(), 3);
  draw({ preserveScroll: true });
  assert.equal(countListeners(), 3);

  // A subsequent draw({ preserveScroll: false }) immediately cancels pending RAF and removes all 3 listeners
  draw({ preserveScroll: false });
  assert.equal(countListeners(), 0, "non-preserveScroll draw must clean up pending scroll-lock listeners");

  // Flushing cancelled timers must not re-add or leave any listeners
  env.flushTimers();
  assert.equal(countListeners(), 0);
});

test("artifacts.js mount/unmount prevents duplicate keydown bindings and stops handling Escape after unmount", () => {
  const artifactsPath = path.join(__dirname, "../assets/plugins/library/artifacts.js");
  const artifactsSource = fs.readFileSync(artifactsPath, "utf8");
  const docListeners = new Map();
  const winListeners = new Map();
  let closeCalled = 0;

  const makeEl = () => {
    const fieldCache = new Map();
    const elements = new Proxy({}, {
      get(_, key) {
        if (!fieldCache.has(key)) {
          fieldCache.set(key, {
            value: "",
            checked: false,
            disabled: false,
            validity: { valid: true },
            oninput: null,
            onchange: null
          });
        }
        return fieldCache.get(key);
      }
    });
    return {
      hidden: false,
      disabled: false,
      checked: false,
      value: "",
      textContent: "",
      innerHTML: "",
      dataset: {},
      isConnected: true,
      elements,
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      querySelector() { return makeEl(); },
      querySelectorAll() { return []; },
      append() {},
      replaceChildren() {},
      addEventListener() {},
      removeEventListener() {}
    };
  };

  const doc = {
    documentElement: makeEl(),
    head: makeEl(),
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, new Set());
      docListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { docListeners.get(type)?.delete(fn); },
    querySelector() { return null; }
  };

  const sandbox = {
    console,
    Math, Date, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error, URL, URLSearchParams,
    document: doc,
    location: { search: "", origin: "http://127.0.0.1", pathname: "/", hash: "" },
    web: false,
    remotePage: false,
    t: s => s,
    api: () => Promise.resolve({}),
    statusErr: () => {},
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { winListeners.get(type)?.delete(fn); }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;

  // Instrument closePreview and expose active setter inside artifactsPage to observe Escape handling
  const instrumented = artifactsSource
    .replace(
      "function closePreview() {",
      "globalThis.__setActive = v => { active = v; }; function closePreview() { globalThis.__onClosePreview(); return;"
    );
  sandbox.__onClosePreview = () => { closeCalled++; };

  const ctx = vm.createContext(sandbox);
  new vm.Script(instrumented + "\n;globalThis.__page = artifactsPage();", { filename: "artifacts.js" }).runInContext(ctx);

  const page = sandbox.__page;
  const main = makeEl();
  page.mount(main);
  page.mount(main); // Remounting without unmount must not duplicate keydown listener
  assert.equal(docListeners.get("keydown")?.size || 0, 1);

  // While mounted with an active preview, Escape triggers closePreview exactly once
  sandbox.__setActive({ id: "art-1", version: 0 });
  for (const fn of [...(docListeners.get("keydown") || [])]) fn({ key: "Escape" });
  assert.equal(closeCalled, 1);

  page.unmount();
  assert.equal(docListeners.get("keydown")?.size || 0, 0, "unmount must remove document keydown listener");

  // Dispatching Escape after unmount must not invoke closePreview
  for (const fn of [...(docListeners.get("keydown") || [])]) fn({ key: "Escape" });
  assert.equal(closeCalled, 1);

  // Remounting after unmount re-binds cleanly and unmount cleans it up again
  page.mount(main);
  assert.equal(docListeners.get("keydown")?.size || 0, 1);
  page.unmount();
  assert.equal(docListeners.get("keydown")?.size || 0, 0);
});

test("parseAuditTag maps all 6 standard prefixes, bare wininet-proxy, multi-colon values, and unknown tags", () => {
  const env = bootFamily(baseReport([]));
  const { parseAuditTag } = env.exports;
  const plain = v => JSON.parse(JSON.stringify(v));

  assert.deepEqual(plain(parseAuditTag("endpoint-override:https://proxy.example.com:8443/v1")), {
    tone: "danger",
    label: "端点覆盖",
    detail: "https://proxy.example.com:8443/v1"
  });
  assert.deepEqual(plain(parseAuditTag("hosts-hijack:api.openai.com")), {
    tone: "danger",
    label: "Hosts 劫持",
    detail: "api.openai.com"
  });
  assert.deepEqual(plain(parseAuditTag("custom-ca:SSL_CERT_FILE")), {
    tone: "warn",
    label: "自定义 CA",
    detail: "SSL_CERT_FILE"
  });
  assert.deepEqual(plain(parseAuditTag("env-signin:GOOGLE_API_KEY")), {
    tone: "warn",
    label: "环境变量登录",
    detail: "GOOGLE_API_KEY"
  });
  assert.deepEqual(plain(parseAuditTag("proxy-env:HTTPS_PROXY")), {
    tone: "accent",
    label: "代理环境变量",
    detail: "HTTPS_PROXY"
  });
  assert.deepEqual(plain(parseAuditTag("wininet-proxy")), {
    tone: "accent",
    label: "系统代理",
    detail: "检测到 Windows 系统代理配置"
  });
  assert.deepEqual(plain(parseAuditTag("wininet-proxy:127.0.0.1:7890")), {
    tone: "accent",
    label: "系统代理",
    detail: "127.0.0.1:7890"
  });
  assert.deepEqual(plain(parseAuditTag("future-audit:foo:bar")), {
    tone: "warn",
    label: "传输审计信号",
    detail: "future-audit:foo:bar"
  });
  assert.equal(parseAuditTag(""), null);
  assert.equal(parseAuditTag("   "), null);
  assert.equal(parseAuditTag(null), null);
  assert.equal(parseAuditTag(123), null);
});

test("collectMemberAuditSignals prioritizes device audit, deduplicates member audit, and preserves fallbacks", () => {
  const env = bootFamily(baseReport([]));
  const { collectMemberAuditSignals } = env.exports;
  const plain = v => JSON.parse(JSON.stringify(v));

  // Missing or empty audit returns null without throwing
  assert.equal(collectMemberAuditSignals(null), null);
  assert.equal(collectMemberAuditSignals({ name: "clean@example.com", audit: [], devices: [{ deviceId: "d1", audit: [] }] }), null);

  // Coexistence of m.audit and d.audit: device-level tags take priority with scope;
  // member-level only appends uncovered tags; multiple devices keep their own scoped entries.
  const deduped = collectMemberAuditSignals({
    name: "alice@example.com",
    audit: [
      "endpoint-override:https://relay.example.com:8443",
      "wininet-proxy",
      "custom-ca:NODE_EXTRA_CA_CERTS"
    ],
    devices: [
      {
        deviceId: "dev-mac",
        label: "MacBook Pro",
        audit: ["endpoint-override:https://relay.example.com:8443", "wininet-proxy", "wininet-proxy"]
      },
      {
        deviceId: "dev-win",
        label: "Win 台式机",
        audit: ["wininet-proxy"]
      }
    ]
  });
  assert.deepEqual(plain(deduped), [
    { scope: "MacBook Pro", tone: "danger", label: "端点覆盖", detail: "https://relay.example.com:8443" },
    { scope: "MacBook Pro", tone: "accent", label: "系统代理", detail: "检测到 Windows 系统代理配置" },
    { scope: "Win 台式机", tone: "accent", label: "系统代理", detail: "检测到 Windows 系统代理配置" },
    { scope: "", tone: "warn", label: "自定义 CA", detail: "NODE_EXTRA_CA_CERTS" }
  ]);

  // Fallback when devices list is absent or empty
  const memberOnly = collectMemberAuditSignals({
    name: "bob@example.com",
    audit: ["hosts-hijack:generativelanguage.googleapis.com", "proxy-env:HTTP_PROXY"]
  });
  assert.deepEqual(plain(memberOnly), [
    { scope: "", tone: "danger", label: "Hosts 劫持", detail: "generativelanguage.googleapis.com" },
    { scope: "", tone: "accent", label: "代理环境变量", detail: "HTTP_PROXY" }
  ]);

  // Legacy transportAudit and truncationAudit remain supported
  const legacy = collectMemberAuditSignals({
    name: "legacy@example.com",
    transportAudit: { customCAVars: ["SSL_CERT_FILE"] },
    truncationAudit: { count: 2, reason: "log rotated" }
  });
  assert.equal(legacy.length, 2);
  assert.equal(legacy[0].label, "自定义 CA 证书");
  assert.equal(legacy[1].label, "本地证据截断审计");
});

test("renderMemberAuditFold computes worstTone and renders at both active detail and exempt member call sites", () => {
  const env = bootFamily(baseReport([]));
  const { renderMemberAuditFold } = env.exports;

  // Direct worstTone checks: accent, warn, danger
  const hostAccent = env.doc.createElement("div");
  renderMemberAuditFold(hostAccent, { audit: ["proxy-env:HTTPS_PROXY", "wininet-proxy"] });
  const foldAccent = hostAccent.querySelector("details.mem-audit-fold");
  assert.ok(foldAccent);
  assert.ok(foldAccent.classList.contains("accent"));
  assert.match(foldAccent.querySelector("summary").textContent, /传输风险与截断审计 · 2 项信号/);

  const hostWarn = env.doc.createElement("div");
  renderMemberAuditFold(hostWarn, { audit: ["proxy-env:HTTPS_PROXY", "env-signin:API_KEY"] });
  const foldWarn = hostWarn.querySelector("details.mem-audit-fold");
  assert.ok(foldWarn.classList.contains("warn"));

  const hostDanger = env.doc.createElement("div");
  renderMemberAuditFold(hostDanger, { audit: ["wininet-proxy", "custom-ca:CA", "hosts-hijack:api.example.com"] });
  const foldDanger = hostDanger.querySelector("details.mem-audit-fold");
  assert.ok(foldDanger.classList.contains("danger"));

  // Full page render covering both family.html call sites:
  // 1) Active member detail panel (mem-audit-fold)
  // 2) Exempt/passive member row (mem-audit-fold mem-exempt-audit)
  const payload = dashboardFixture();
  const pool = payload.reports[0].pools[0];
  const activeMember = pool.members.find(m => m.coverage !== "exempt" && m.coverage !== "waiting");
  assert.ok(activeMember, "fixture must include an active member");
  activeMember.audit = ["endpoint-override:https://proxy.example.com:8443", "wininet-proxy"];
  activeMember.devices = [
    {
      deviceId: "dev-1",
      label: "主力机",
      usd: 12.5,
      online: true,
      audit: ["endpoint-override:https://proxy.example.com:8443", "wininet-proxy"]
    }
  ];
  pool.members.push({
    name: "exempt-audit@example.com",
    alias: "免报测试",
    coverage: "exempt",
    codes: [],
    audit: ["custom-ca:NODE_EXTRA_CA_CERTS", "wininet-proxy:127.0.0.1:7890"]
  });

  const rendered = bootFamily(payload);
  const allFolds = rendered.doc.querySelectorAll("details.mem-audit-fold");
  assert.ok(allFolds.length >= 2, `expected at least 2 audit folds (active + exempt), got ${allFolds.length}`);

  const activeFold = allFolds.find(el => !el.classList.contains("mem-exempt-audit"));
  assert.ok(activeFold, "expected active member detail panel audit fold");
  assert.ok(activeFold.classList.contains("danger"));
  assert.match(activeFold.textContent, /传输风险与截断审计 · 2 项信号/);
  assert.match(activeFold.textContent, /端点覆盖/);
  assert.match(activeFold.textContent, /\[主力机\]/);
  assert.match(activeFold.textContent, /https:\/\/proxy\.example\.com:8443/);
  assert.match(activeFold.textContent, /系统代理/);

  const exemptFold = allFolds.find(el => el.classList.contains("mem-exempt-audit"));
  assert.ok(exemptFold, "expected exempt member row audit fold");
  assert.ok(exemptFold.classList.contains("warn"));
  assert.match(exemptFold.textContent, /传输风险与截断审计 · 2 项信号/);
  assert.match(exemptFold.textContent, /自定义 CA/);
  assert.match(exemptFold.textContent, /NODE_EXTRA_CA_CERTS/);
  assert.match(exemptFold.textContent, /系统代理/);
  assert.match(exemptFold.textContent, /127\.0\.0\.1:7890/);
});

test("artifacts.js formats auditBadge tooltips and auditDetailText summaries with Chinese labels while preserving blocking logic", () => {
  const artifactsPath = path.join(__dirname, "../assets/plugins/library/artifacts.js");
  const src = fs.readFileSync(artifactsPath, "utf8");
  const start = src.indexOf("const isBlockingAudit =");
  const end = src.indexOf("if (devices.length > 0)", start);
  assert.ok(start > 0 && end > start, "must locate audit helpers in artifacts.js");
  const snippet = src.slice(start, end);

  const badge = (text, cls) => ({ text, cls, title: "" });
  const ctx = vm.createContext({ badge });
  const exportsObj = vm.runInContext(`(() => { ${snippet}\n return { isBlockingAudit, formatAuditTag, auditBadge, auditDetailText }; })()`, ctx);

  assert.equal(exportsObj.formatAuditTag("endpoint-override:https://proxy.example.com:8443"), "端点覆盖 https://proxy.example.com:8443");
  assert.equal(exportsObj.formatAuditTag("hosts-hijack:api.openai.com"), "Hosts 劫持 api.openai.com");
  assert.equal(exportsObj.formatAuditTag("custom-ca:SSL_CERT_FILE"), "自定义 CA SSL_CERT_FILE");
  assert.equal(exportsObj.formatAuditTag("proxy-env:HTTPS_PROXY"), "代理环境变量 HTTPS_PROXY");
  assert.equal(exportsObj.formatAuditTag("wininet-proxy"), "系统代理");
  assert.equal(exportsObj.formatAuditTag("wininet-proxy:127.0.0.1:7890"), "系统代理 127.0.0.1:7890");
  assert.equal(exportsObj.formatAuditTag("env-signin:GOOGLE_API_KEY"), "环境变量登录 GOOGLE_API_KEY");
  assert.equal(exportsObj.formatAuditTag("unknown-tag:foo:bar"), "unknown-tag:foo:bar");

  const blockingBadge = exportsObj.auditBadge({
    audit: ["endpoint-override:https://proxy.example.com:8443", "wininet-proxy"]
  });
  assert.equal(blockingBadge.text, "传输阻断 (2)");
  assert.equal(blockingBadge.cls, "fd-danger-badge");
  assert.equal(blockingBadge.title, "传输风险摘要：\n端点覆盖 https://proxy.example.com:8443\n系统代理");

  const warnBadge = exportsObj.auditBadge({
    audit: ["custom-ca:SSL_CERT_FILE", "proxy-env:HTTPS_PROXY", "wininet-proxy", "env-signin:API_KEY"]
  });
  assert.equal(warnBadge.text, "传输风险 (4)");
  assert.equal(warnBadge.cls, "fd-warn");
  assert.equal(
    exportsObj.auditDetailText({
      audit: ["custom-ca:SSL_CERT_FILE", "proxy-env:HTTPS_PROXY", "wininet-proxy", "env-signin:API_KEY"]
    }),
    "传输风险: 自定义 CA SSL_CERT_FILE, 代理环境变量 HTTPS_PROXY, 系统代理 等 4 项"
  );
  assert.equal(exportsObj.auditBadge({ audit: [] }), null);
  assert.equal(exportsObj.auditDetailText({ audit: [] }), "");
});

test("capacity editor survives background poll updates after input focusout until closed", async () => {
  const initial = dashboardFixture();
  const env = bootFamily(initial);

  // Open the first capacity editor ("设置整窗倍数")
  const capBtn = env.mainEl.querySelectorAll("button").find(b => /整窗倍数/.test(b.textContent) && !b.hidden);
  assert.ok(capBtn, "expected an admin capacity editor trigger button");
  capBtn.click();

  const bar = env.mainEl.querySelector(".capacity-bar");
  assert.ok(bar, "capacity editor (.capacity-bar) must open");
  const input = bar.querySelector("input");
  assert.ok(input);
  assert.equal(env.doc.activeElement, input);
  assert.equal(env.exports.hasActiveInlineEdit(), true);

  // Blur input and fire focusout on mainEl; editor is still open so poll must be deferred
  input.blur();
  assert.equal(env.exports.hasActiveInlineEdit(), true, "hasActiveInlineEdit must detect open .capacity-bar even after blur");

  const updated = dashboardFixture();
  updated.revision = 18;
  updated.reports[0].group = "晴空家庭-轮询更新";
  env.dispatchParentMessage({ type: "family:report-update", payload: updated, fromPoll: true });

  env.mainEl.dispatchEvent({ type: "focusout", target: input });
  await Promise.resolve();

  assert.ok(env.mainEl.querySelector(".capacity-bar"), "open capacity editor must not be destroyed by poll update after focusout");
  assert.equal(env.exports.getState().payload.revision, 17, "poll payload must stay deferred while capacity editor is open");

  // Cancelling the editor flushes the deferred poll payload
  const cancelBtn = bar.querySelectorAll("button").find(b => b.textContent === "取消");
  assert.ok(cancelBtn);
  cancelBtn.click();
  assert.equal(env.mainEl.querySelector(".capacity-bar"), null);
  assert.equal(env.exports.getState().payload.revision, 18, "deferred poll payload should flush once capacity editor closes");
  assert.match(env.mainEl.textContent, /晴空家庭-轮询更新/);
});

test("capacity save success restores previously enabled controls even when soft refresh returns report-update-error", () => {
  const initial = dashboardFixture();
  const env = bootFamily(initial);

  // Add a pre-existing disabled button to verify it stays disabled after save completes
  const preDisabled = env.doc.createElement("button");
  preDisabled.textContent = "原本禁用";
  preDisabled.disabled = true;
  env.mainEl.append(preDisabled);

  const capBtn = env.mainEl.querySelectorAll("button").find(b => /整窗倍数/.test(b.textContent) && !b.hidden);
  assert.ok(capBtn);
  const otherBtn = env.mainEl.querySelectorAll("button").find(b => b !== capBtn && !b.disabled && !b.hidden);
  assert.ok(otherBtn, "expected another enabled button on the page");

  capBtn.click();
  const bar = env.mainEl.querySelector(".capacity-bar");
  assert.ok(bar);
  const input = bar.querySelector("input");
  const saveBtn = bar.querySelectorAll("button").find(b => b.textContent === "保存");
  input.value = "150";
  input.oninput();
  assert.equal(saveBtn.disabled, false);

  // Submitting disables all previously enabled controls on the page
  saveBtn.click();
  assert.equal(otherBtn.disabled, true, "page controls should be disabled while capacity save is in flight");
  assert.equal(preDisabled.disabled, true);
  const capMsg = env.postedMessages.find(m => m.msg?.type === "family:capacity")?.msg;
  assert.ok(capMsg);
  assert.equal(capMsg.capacityX, 150);

  // Host reports capacity save succeeded, then softUpdateFamilyReport fails with report-update-error
  env.dispatchParentMessage({ type: "family:capacity-result", ok: true });
  env.dispatchParentMessage({ type: "family:report-update-error", error: "unavailable", fromPoll: false });

  assert.equal(env.mainEl.querySelector(".capacity-bar"), null, "capacity editor should be removed on save success");
  assert.equal(capBtn.disabled, false, "capacity trigger should be re-enabled on save success");
  assert.equal(otherBtn.disabled, false, "previously enabled page controls must be restored on save success");
  assert.equal(preDisabled.disabled, true, "controls that were already disabled before save must remain disabled");
  assert.equal(env.exports.getState().refreshBanner?.staleNotice, true);
});

test("member limit editors isolate saves by email, show busy feedback on concurrent submit, and ignore stale/mismatched receipts", () => {
  const initial = dashboardFixture();
  const env = bootFamily(initial);

  const limitBtns = env.mainEl.querySelectorAll("button.mem-limit-btn").filter(b => !b.hidden);
  assert.ok(limitBtns.length >= 2, "expected at least two admin member limit buttons");

  // Open two member limit editors simultaneously
  limitBtns[0].click();
  limitBtns[1].click();
  const bars = env.mainEl.querySelectorAll(".limit-editor-bar");
  assert.equal(bars.length, 2, "both member limit editors should be open simultaneously");

  const barA = bars[0];
  const barB = bars[1];
  const inputA = barA.querySelector("input");
  const saveA = barA.querySelectorAll("button").find(b => b.textContent === "保存");
  const inputB = barB.querySelector("input");
  const saveB = barB.querySelectorAll("button").find(b => b.textContent === "保存");
  const feedbackB = barB.querySelector('[role="status"]');

  inputA.value = "10";
  inputA.oninput();
  saveA.click();

  const limitMsgs1 = env.postedMessages.filter(m => m.msg?.type === "family:member-limit");
  assert.equal(limitMsgs1.length, 1);
  const emailA = limitMsgs1[0].msg.email;
  assert.ok(emailA);

  // Concurrent submit on editor B while editor A is saving must show busy feedback and not post
  inputB.value = "20";
  inputB.oninput();
  saveB.click();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:member-limit").length, 1, "concurrent submit must not post a second request");
  assert.match(feedbackB.textContent, /进行中|稍候/);
  assert.equal(saveB.disabled, false, "editor B controls must remain interactive after busy feedback");

  // Missing email or mismatched email receipt must be ignored and keep editor A saving
  env.dispatchParentMessage({ type: "family:member-limit-result", ok: true });
  env.dispatchParentMessage({ type: "family:member-limit-result", ok: true, email: "other@example.com" });
  assert.equal(barA.isConnected, true, "mismatched/missing email receipt must not close editor A");
  assert.equal(env.exports.hasActiveInlineEdit(), true);

  // Matching email closes only editor A, leaving editor B open and ready to submit
  env.dispatchParentMessage({ type: "family:member-limit-result", ok: true, email: emailA });
  assert.equal(barA.isConnected, false, "matching email receipt must close editor A");
  assert.equal(barB.isConnected, true, "editor B must remain open after editor A finishes");

  // Now editor B can submit cleanly
  saveB.click();
  const limitMsgs2 = env.postedMessages.filter(m => m.msg?.type === "family:member-limit");
  assert.equal(limitMsgs2.length, 2);
  const emailB = limitMsgs2[1].msg.email;
  assert.notEqual(emailB, emailA);

  // Timeout clears editor B's pending entry, restores controls, and late receipt is safely ignored
  env.flushTimers();
  assert.equal(barB.isConnected, true, "editor B stays open after timeout failure");
  assert.equal(saveB.disabled, false, "editor B controls re-enabled after timeout");
  assert.match(feedbackB.textContent, /失败/);

  env.dispatchParentMessage({ type: "family:member-limit-result", ok: true, email: emailB });
  assert.equal(barB.isConnected, true, "late receipt after timeout must be safely ignored");
});

test("unified full-cycle aggregation helpers handle early-reset, fallback, and non-early-reset inputs consistently", () => {
  const env = bootFamily(baseReport([]));
  const {
    poolCycleAmount,
    memberCycleAmount,
    memberHasCycleData,
    resolveMemberCycleTokens,
    resolveMemberCycleModels
  } = env.exports;

  // 1. poolCycleAmount: earlyResetCount > 0 with cycleTotal
  const poolWithCycleTotal = {
    name: "claude",
    earlyResetCount: 1,
    total: { input: 5, output: 10, cache: 1 },
    cycleTotal: { input: 25, output: 50, cache: 5 },
    members: []
  };
  assert.deepEqual(
    JSON.parse(JSON.stringify(poolCycleAmount(poolWithCycleTotal))),
    { input: 25, output: 50, cache: 5 }
  );

  // 2. poolCycleAmount: earlyResetCount > 0 without cycleTotal falls back to total + member preReset
  const poolFallbackMembers = {
    name: "claude",
    earlyResetCount: 1,
    total: { input: 5, output: 10, cache: 1 },
    members: [
      { name: "a@example.com", coverage: "complete", preReset: { input: 10, output: 20, cache: 2 } },
      { name: "exempt@example.com", coverage: "exempt", preReset: { input: 99, output: 99, cache: 99 } }
    ]
  };
  const fbAmt = JSON.parse(JSON.stringify(poolCycleAmount(poolFallbackMembers)));
  assert.equal(fbAmt.input, 15);
  assert.equal(fbAmt.output, 30);
  assert.equal(fbAmt.cache, 3);

  // 3. poolCycleAmount: earlyResetCount === 0 returns pool.total unchanged
  const normalPool = {
    name: "claude",
    earlyResetCount: 0,
    total: { input: 4, output: 8, cache: 2 },
    cycleTotal: { input: 99, output: 99, cache: 99 }
  };
  assert.deepEqual(
    JSON.parse(JSON.stringify(poolCycleAmount(normalPool))),
    { input: 4, output: 8, cache: 2 }
  );

  // 4. memberCycleAmount & memberHasCycleData
  const preOnlyMember = {
    name: "bob@example.com",
    coverage: "waiting",
    at: 0,
    input: null,
    output: null,
    cache: null,
    preReset: { input: 15, output: 30, cache: 3, unpriced: 2, models: [{ model: "claude-opus-4", input: 15, output: 30, cache: 3, unpriced: 2 }] },
    preResetTokens: 500000,
    preResetEstimatedTokens: true
  };
  assert.equal(memberHasCycleData(preOnlyMember), true);
  const preOnlyAmt = JSON.parse(JSON.stringify(memberCycleAmount(preOnlyMember)));
  assert.equal(preOnlyAmt.input, 15);
  assert.equal(preOnlyAmt.output, 30);
  assert.equal(preOnlyAmt.cache, 3);
  assert.equal(preOnlyAmt.unpriced, 2);

  const emptyWaiting = { name: "dave@example.com", coverage: "waiting", at: 0, input: null, output: null, cache: null };
  assert.equal(memberHasCycleData(emptyWaiting), false);
  assert.equal(memberCycleAmount(emptyWaiting).input, null);

  // 5. resolveMemberCycleTokens merges post + preReset tokens and propagates estimated flag
  const bothMember = {
    name: "alice@example.com",
    coverage: "complete",
    at: NOW - HOUR,
    input: 3,
    output: 6,
    cache: 1,
    totalTokens: 100000,
    estimatedTokens: false,
    preReset: { input: 5, output: 10, cache: 1 },
    preResetTokens: 200000,
    preResetEstimatedTokens: true
  };
  const bothTok = JSON.parse(JSON.stringify(resolveMemberCycleTokens(bothMember, "claude")));
  assert.equal(bothTok.total, 300000);
  assert.equal(bothTok.estimated, true);

  // 6. resolveMemberCycleModels respects full vs post scope and merges unpriced counts
  const modelsFull = JSON.parse(JSON.stringify(resolveMemberCycleModels(preOnlyMember, poolWithCycleTotal, "full")));
  assert.equal(modelsFull.models.length, 1);
  assert.equal(modelsFull.models[0].model, "claude-opus-4");
  assert.equal(modelsFull.unpriced, 2);
  const modelsPost = JSON.parse(JSON.stringify(resolveMemberCycleModels(preOnlyMember, poolWithCycleTotal, "post")));
  assert.equal(modelsPost.models.length, 0);
  assert.equal(modelsPost.unpriced, 0);
});

test("early-reset full-cycle aggregation aligns summary strip, members, models, and details views with overview", () => {
  const pool = {
    name: "claude",
    start: NOW - 12 * HOUR,
    cycleStart: START,
    reset: RESET,
    read: NOW - 5 * 60_000,
    used: 18,
    earlyResetCount: 1,
    earlyResetAt: NOW - 12 * HOUR,
    archivedPreResetUsd: 64,
    total: { input: 5, output: 10, cache: 1 },
    cycleTotal: { input: 25, output: 50, cache: 5 },
    members: [
      {
        name: "alice@example.com",
        salutation: "爱丽丝",
        coverage: "complete",
        at: NOW - HOUR,
        input: 3,
        output: 6,
        cache: 1,
        totalTokens: 100000,
        estimatedTokens: false,
        unpriced: 0,
        models: [{ model: "claude-sonnet-4", input: 3, output: 6, cache: 1, unpriced: 0 }],
        preReset: {
          input: 5,
          output: 10,
          cache: 1,
          unpriced: 1,
          models: [{ model: "claude-sonnet-4", input: 5, output: 10, cache: 1, unpriced: 1 }]
        },
        preResetTokens: 200000,
        preResetEstimatedTokens: false,
        cycleModels: [{ model: "claude-sonnet-4", input: 8, output: 16, cache: 2, unpriced: 1 }]
      },
      {
        name: "bob@example.com",
        salutation: "鲍勃",
        coverage: "waiting",
        at: 0,
        input: 0,
        output: 0,
        cache: 0,
        totalTokens: 0,
        unpriced: 0,
        models: [],
        preReset: {
          input: 15,
          output: 30,
          cache: 3,
          unpriced: 2,
          models: [{ model: "claude-opus-4", input: 15, output: 30, cache: 3, unpriced: 2 }]
        },
        preResetTokens: 500000,
        preResetEstimatedTokens: true
      },
      {
        name: "carol@example.com",
        salutation: "卡罗尔",
        coverage: "complete",
        at: NOW - 2 * HOUR,
        input: 2,
        output: 4,
        cache: 0,
        totalTokens: 50000,
        estimatedTokens: false,
        unpriced: 0,
        models: [{ model: "claude-haiku-4", input: 2, output: 4, cache: 0, unpriced: 0 }]
      },
      {
        name: "dave@example.com",
        salutation: "戴夫",
        coverage: "waiting",
        at: 0,
        input: null,
        output: null,
        cache: null
      },
      {
        name: "exempt@example.com",
        salutation: "免报成员",
        coverage: "exempt",
        at: 0,
        input: null,
        output: null,
        cache: null
      }
    ],
    history: [
      { start: START - 168 * HOUR, end: START, input: 10, output: 20, cache: 2 }
    ]
  };

  const payload = {
    admin: true,
    revision: 1,
    reports: [baseReport([pool])]
  };
  const env = bootFamily(payload);

  // Overview: verify collectPoolModelsDetailed preserves full vs post switching and active panel order
  const overviewFullModels = JSON.parse(JSON.stringify(env.exports.collectPoolModelsDetailed(pool, "full")));
  assert.deepEqual(
    overviewFullModels.map(r => [r.model, r.usd]),
    [["claude-opus-4", 48], ["claude-sonnet-4", 26], ["claude-haiku-4", 6]]
  );
  const overviewPostModels = JSON.parse(JSON.stringify(env.exports.collectPoolModelsDetailed(pool, "post")));
  assert.deepEqual(
    overviewPostModels.map(r => [r.model, r.usd]),
    [["claude-sonnet-4", 10], ["claude-haiku-4", 6]]
  );
  const overviewActiveOrder = env.mainEl.querySelectorAll(".mem-panel").map(el => el.querySelector(".mem-name-top b").textContent);
  assert.deepEqual(overviewActiveOrder, ["鲍勃", "爱丽丝", "卡罗尔"]);

  // Members view + Summary Strip (4-cell strip renders on non-overview views)
  env.exports.setView("members");
  const summaryCells = env.mainEl.querySelectorAll(".summary-strip .summary-cell");
  assert.ok(summaryCells.length >= 3, "expected full summary strip on members view");
  const costCellText = summaryCells[2].textContent;
  assert.match(costCellText, /\$80\.00/, "summary strip must show full-cycle pool total $80.00");
  assert.match(costCellText, /≈ 850K tokens/, "summary strip must show full-cycle tokens (≈ 850K) with estimated marker");

  // Members view: active panels order must match overview (sorted by memberCycleTotalUsd)
  const membersActiveOrder = env.mainEl.querySelectorAll(".mem-panel").map(el => el.querySelector(".mem-name-top b").textContent);
  assert.deepEqual(membersActiveOrder, overviewActiveOrder);

  // Members view: all-members summary table must include pre-reset-only member Bob with full amounts & tokens
  const memberRows = env.mainEl.querySelectorAll("tbody tr");
  const findRowByText = (rows, needle) => rows.find(tr => tr.textContent.includes(needle));
  const bobMemberRow = findRowByText(memberRows, "鲍勃");
  const aliceMemberRow = findRowByText(memberRows, "爱丽丝");
  const daveMemberRow = findRowByText(memberRows, "戴夫");
  assert.ok(bobMemberRow, "expected Bob row in members summary table");
  assert.match(bobMemberRow.textContent, /≈ 500K/);
  assert.match(bobMemberRow.textContent, /\$15\.00/);
  assert.match(bobMemberRow.textContent, /\$30\.00/);
  assert.match(bobMemberRow.textContent, /\$3\.00/);
  assert.match(bobMemberRow.textContent, /\$48\.00/);
  assert.ok(aliceMemberRow, "expected Alice row in members summary table");
  assert.match(aliceMemberRow.textContent, /300K/);
  assert.match(aliceMemberRow.textContent, /\$26\.00/);
  assert.ok(daveMemberRow, "expected Dave row in members summary table");
  assert.doesNotMatch(daveMemberRow.textContent, /\$/);

  // Models view: includes archived preReset models & unpriced calls, no false missing-model warning
  env.exports.setView("models");
  assert.doesNotMatch(env.mainEl.textContent, /未携带模型分类/, "must not falsely warn about missing models when archived models exist");
  const modelRows = env.mainEl.querySelectorAll("tbody tr");
  const opusRow = findRowByText(modelRows, "claude-opus-4");
  const sonnetRow = findRowByText(modelRows, "claude-sonnet-4");
  const haikuRow = findRowByText(modelRows, "claude-haiku-4");
  assert.ok(opusRow, "expected Bob's archived claude-opus-4 row in models view");
  assert.match(opusRow.textContent, /\$48\.00/);
  assert.match(opusRow.textContent, /2 笔/);
  assert.ok(sonnetRow, "expected Alice's full-cycle claude-sonnet-4 row in models view");
  assert.match(sonnetRow.textContent, /\$26\.00/);
  assert.match(sonnetRow.textContent, /1 笔/);
  assert.ok(haikuRow, "expected Carol's claude-haiku-4 row in models view");
  assert.match(haikuRow.textContent, /\$6\.00/);

  // Details view: current rows show full-cycle amounts including pre-reset-only member Bob
  env.exports.setView("details");
  const detailTrs = env.mainEl.querySelectorAll("tbody tr");
  const bobDetailRow = findRowByText(detailTrs, "鲍勃");
  const aliceDetailRow = findRowByText(detailTrs, "爱丽丝");
  const daveDetailRow = findRowByText(detailTrs, "戴夫");
  assert.ok(bobDetailRow, "expected Bob row in details view");
  assert.match(bobDetailRow.textContent, /\$15\.00/);
  assert.match(bobDetailRow.textContent, /\$30\.00/);
  assert.match(bobDetailRow.textContent, /\$3\.00/);
  assert.match(bobDetailRow.textContent, /\$48\.00/);
  assert.ok(aliceDetailRow, "expected Alice row in details view");
  assert.match(aliceDetailRow.textContent, /\$8\.00/);
  assert.match(aliceDetailRow.textContent, /\$16\.00/);
  assert.match(aliceDetailRow.textContent, /\$2\.00/);
  assert.match(aliceDetailRow.textContent, /\$26\.00/);
  assert.ok(daveDetailRow, "expected Dave row in details view");
  assert.doesNotMatch(daveDetailRow.textContent, /\$/);

  // Switch details timeRange filter to "past" and verify pool.history stays untouched ($32.00)
  const rangeSelect = env.mainEl.querySelectorAll("select").find(s => s.getAttribute("aria-label") === "周期");
  assert.ok(rangeSelect, "expected time range selector in details view");
  rangeSelect.value = "past";
  rangeSelect.onchange();
  const pastTrs = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(pastTrs.length, 1);
  assert.match(pastTrs[0].textContent, /家庭合计/);
  assert.match(pastTrs[0].textContent, /\$32\.00/);
});

function cooldownAdminPayload(serverNow, cooldownUntil, extra = {}) {
  const pool = {
    name: "Gemini",
    start: serverNow - 48 * HOUR,
    reset: serverNow + 120 * HOUR,
    read: serverNow - 60_000,
    used: 20,
    total: { input: 50, output: 60, cache: 10, unpriced: 0 },
    coverage: "complete",
    members: []
  };
  return {
    serverTimeMs: serverNow,
    reports: [
      {
        group: "晴空家庭",
        owner: "owner-a@example.com",
        now: serverNow,
        pools: [pool],
        refreshStatus: {
          mode: cooldownUntil > serverNow ? "cooldown" : "live-agy",
          source: "vps-gcp-agy",
          egress: "us-west-1",
          updatedAt: serverNow - 60_000,
          cooldownUntil
        }
      }
    ],
    ...extra
  };
}

test("cooldown controller syncs button, title, toast, and vpsRefreshBadge every second with a single timer and recovers at zero without auto-refresh", () => {
  const serverNow = NOW;
  const cooldownUntil = serverNow + 5_000;
  const initial = cooldownAdminPayload(serverNow, 0);
  const env = bootFamily(initial, { initialNow: serverNow });

  const btn = env.mainEl.querySelector(".btn-refresh-all");
  const toast = env.mainEl.querySelector("#refreshToast");
  const badgeNode = env.mainEl.querySelector('[data-vps-refresh-badge="1"]');
  assert.ok(btn && toast && badgeNode);
  assert.equal(btn.disabled, false);
  assert.equal(btn.querySelector("span").textContent, "刷新全部额度");
  assert.equal(env.activeIntervals().length, 0, "no interval should run when not in cooldown");

  // Trigger cooldown via family:refresh-quotas-result
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    cooldown: true,
    cooldownUntil,
    cooldownSeconds: 5,
    serverTimeMs: serverNow,
    message: "防风控冷却中（剩余 5s），已展示最新读数"
  });

  assert.equal(btn.disabled, true, "refresh button must be disabled during cooldown");
  assert.equal(btn.querySelector("span").textContent, "冷却中 (5s)");
  assert.equal(btn.title, "防风控冷却中（剩余 5s），已展示最新读数");
  assert.equal(toast.hidden, false);
  assert.equal(toast.textContent, "防风控冷却中（剩余 5s），已展示最新读数");
  assert.match(badgeNode.title, /当前防风控冷却剩余 5s/);
  assert.equal(env.activeIntervals().length, 1, "exactly one 1s interval must be registered");

  // Sending duplicate cooldown responses or redrawing must NOT create additional timers
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    cooldown: true,
    cooldownUntil,
    cooldownSeconds: 5,
    serverTimeMs: serverNow
  });
  env.exports.draw();
  assert.equal(env.activeIntervals().length, 1, "redraws and duplicate events must not stack intervals");

  // Tick down 1s at a time: 4s, 3s, 2s, 1s
  for (const expected of [4, 3, 2, 1]) {
    env.advanceTime(1000);
    const liveBtn = env.mainEl.querySelector(".btn-refresh-all");
    const liveToast = env.mainEl.querySelector("#refreshToast");
    const liveBadge = env.mainEl.querySelector('[data-vps-refresh-badge="1"]');
    assert.equal(liveBtn.disabled, true);
    assert.equal(liveBtn.querySelector("span").textContent, `冷却中 (${expected}s)`);
    assert.equal(liveBtn.title, `防风控冷却中（剩余 ${expected}s），已展示最新读数`);
    assert.equal(liveToast.textContent, `防风控冷却中（剩余 ${expected}s），已展示最新读数`);
    assert.match(liveBadge.title, new RegExp(`当前防风控冷却剩余 ${expected}s`));
  }

  // Final second hits 0: timer clears, button recovers, cooldown toast clears, NO auto-refresh message sent
  env.advanceTime(1000);
  const doneBtn = env.mainEl.querySelector(".btn-refresh-all");
  const doneToast = env.mainEl.querySelector("#refreshToast");
  const doneBadge = env.mainEl.querySelector('[data-vps-refresh-badge="1"]');
  assert.equal(env.activeIntervals().length, 0, "interval must stop at 0");
  assert.equal(env.exports.getCooldownState().hasTimer, false);
  assert.equal(doneBtn.disabled, false, "button must recover to enabled at 0");
  assert.equal(doneBtn.querySelector("span").textContent, "刷新全部额度");
  assert.equal(doneBtn.title, "");
  assert.equal(doneToast.hidden, true, "cooldown-only toast must be cleared at 0");
  assert.equal(doneToast.textContent, "");
  assert.doesNotMatch(doneBadge.title, /当前防风控冷却剩余/);
  assert.match(doneBadge.title, /单号手动冷却 3 分钟/);
  assert.equal(
    env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length,
    0,
    "cooldown expiry must NEVER auto-trigger family:refresh-quotas"
  );

  // Manual click after recovery works immediately without page reload
  doneBtn.click();
  assert.equal(
    env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length,
    1,
    "manual click after cooldown expiry should trigger refresh"
  );
});

test("server clock calibrator corrects +60s fast and -60s slow client clocks within 1s and falls back to report.now and Date.now()", () => {
  const serverNow = NOW;
  const cooldownUntil = serverNow + 180_000;

  // Case 1: Client clock is 60s FAST relative to server
  const fastClientNow = serverNow + 60_000;
  const envFast = bootFamily(cooldownAdminPayload(serverNow, cooldownUntil), { initialNow: fastClientNow });
  let btn = envFast.mainEl.querySelector(".btn-refresh-all");
  assert.equal(btn.disabled, true);
  assert.equal(btn.querySelector("span").textContent, "冷却中 (180s)");
  assert.equal(envFast.exports.getCooldownState().clockOffsetMs, -60_000);
  envFast.advanceTime(3_000);
  assert.equal(btn.querySelector("span").textContent, "冷却中 (177s)");
  assert.match(envFast.mainEl.querySelector('[data-vps-refresh-badge="1"]').title, /剩余 177s/);

  // Case 2: Client clock is 60s SLOW relative to server (via family:refresh-quotas-result)
  const slowClientNow = serverNow - 60_000;
  const envSlow = bootFamily(cooldownAdminPayload(serverNow, 0, { serverTimeMs: undefined }), { initialNow: slowClientNow });
  envSlow.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    cooldown: true,
    cooldownUntil: serverNow + 120_000,
    cooldownSeconds: 120,
    serverTimeMs: serverNow
  });
  const slowBtn = envSlow.mainEl.querySelector(".btn-refresh-all");
  assert.equal(envSlow.exports.getCooldownState().clockOffsetMs, 60_000);
  assert.equal(slowBtn.querySelector("span").textContent, "冷却中 (120s)");
  envSlow.advanceTime(2_000);
  assert.equal(slowBtn.querySelector("span").textContent, "冷却中 (118s)");

  // Case 3: Missing serverTimeMs falls back to report.now
  const noServerTimePayload = cooldownAdminPayload(serverNow, serverNow + 90_000);
  delete noServerTimePayload.serverTimeMs;
  const envFallbackReportNow = bootFamily(noServerTimePayload, { initialNow: serverNow + 45_000 });
  assert.equal(envFallbackReportNow.exports.getCooldownState().clockOffsetMs, -45_000);
  assert.equal(envFallbackReportNow.mainEl.querySelector(".btn-refresh-all span").textContent, "冷却中 (90s)");
  envFallbackReportNow.advanceTime(5_000);
  assert.equal(envFallbackReportNow.mainEl.querySelector(".btn-refresh-all span").textContent, "冷却中 (85s)");

  // Case 4: Missing both serverTimeMs and report.now falls back to local Date.now()
  const localOnlyPayload = cooldownAdminPayload(serverNow, serverNow + 30_000);
  delete localOnlyPayload.serverTimeMs;
  localOnlyPayload.reports[0].now = 0;
  const envLocalOnly = bootFamily(localOnlyPayload, { initialNow: serverNow });
  assert.equal(envLocalOnly.exports.getCooldownState().hasServerClockSync, false);
  assert.equal(envLocalOnly.mainEl.querySelector(".btn-refresh-all span").textContent, "冷却中 (30s)");
  envLocalOnly.advanceTime(4_000);
  assert.equal(envLocalOnly.mainEl.querySelector(".btn-refresh-all span").textContent, "冷却中 (26s)");
});

test("visibilitychange pauses timer when hidden and immediately resyncs or recovers from wall clock when visible", () => {
  const serverNow = NOW;
  const cooldownUntil = serverNow + 100_000;
  const env = bootFamily(cooldownAdminPayload(serverNow, cooldownUntil), { initialNow: serverNow + 30_000 });

  const btn = env.mainEl.querySelector(".btn-refresh-all");
  const badge = env.mainEl.querySelector('[data-vps-refresh-badge="1"]');
  assert.equal(btn.querySelector("span").textContent, "冷却中 (100s)");
  assert.equal(env.activeIntervals().length, 1);

  // Switch tab to hidden -> timer must pause immediately
  env.setVisibility("hidden");
  assert.equal(env.activeIntervals().length, 0, "timer must pause when document becomes hidden");
  assert.equal(env.exports.getCooldownState().hasTimer, false);

  // Advance wall clock by 65s while hidden -> paused timer does not tick DOM
  env.advanceTime(65_000);
  assert.equal(btn.querySelector("span").textContent, "冷却中 (100s)");

  // Return to visible -> immediately jumps to 35s and resumes single timer
  env.setVisibility("visible");
  assert.equal(btn.querySelector("span").textContent, "冷却中 (35s)");
  assert.equal(btn.title, "防风控冷却中（剩余 35s），已展示最新读数");
  assert.match(badge.title, /当前防风控冷却剩余 35s/);
  assert.equal(env.activeIntervals().length, 1, "timer must resume when cooldown still remains");

  // Hide again, advance wall clock past expiry (+40s), return to visible -> recovers immediately with 0 timers
  env.setVisibility("hidden");
  assert.equal(env.activeIntervals().length, 0);
  env.advanceTime(40_000);
  env.setVisibility("visible");
  assert.equal(btn.disabled, false);
  assert.equal(btn.querySelector("span").textContent, "刷新全部额度");
  assert.equal(btn.title, "");
  assert.doesNotMatch(badge.title, /当前防风控冷却剩余/);
  assert.equal(env.activeIntervals().length, 0, "expired cooldown must not restart interval on visible");
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("partial multi-family cooldown keeps top refresh enabled while ticking individual family vpsRefreshBadge", () => {
  const serverNow = NOW;
  const base = cooldownAdminPayload(serverNow, serverNow + 3_000);
  base.reports.push({
    ...base.reports[0],
    group: "海风家庭",
    owner: "owner-b@example.com",
    refreshStatus: {
      mode: "live-agy",
      source: "vps-gcp-agy",
      egress: "us-west-1",
      updatedAt: serverNow - 60_000,
      cooldownUntil: 0
    }
  });
  const env = bootFamily(base, { initialNow: serverNow });
  const btn = env.mainEl.querySelector(".btn-refresh-all");
  const badges = env.mainEl.querySelectorAll('[data-vps-refresh-badge="1"]');
  assert.equal(badges.length, 2);
  assert.equal(btn.disabled, false, "top button stays enabled when not all bound families are in cooldown");
  assert.equal(btn.querySelector("span").textContent, "刷新全部额度");
  assert.match(badges[0].title, /当前防风控冷却剩余 3s/);
  assert.doesNotMatch(badges[1].title, /当前防风控冷却剩余/);
  assert.equal(env.activeIntervals().length, 1);

  env.advanceTime(2_000);
  assert.match(badges[0].title, /当前防风控冷却剩余 1s/);
  env.advanceTime(1_000);
  assert.doesNotMatch(badges[0].title, /当前防风控冷却剩余/);
  assert.equal(env.activeIntervals().length, 0);
});

test("member mode runs gentle read-only polling (60-120s), preserves scroll on update, and never triggers family:refresh-quotas", () => {
  const memberReport = (groupName, used = 25) => baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used, estimate: 1000,
    total: { input: 100, output: 150, cache: 20, unpriced: 0 },
    members: [{ name: "member-a", at: NOW, coverage: "complete", input: 100, output: 150, cache: 20 }]
  }], { group: groupName });

  const env = bootFamily(memberReport("成员家庭-初始", 25), { now: NOW });
  assert.equal(env.exports.getState().admin, false);

  const pollState = env.exports.getPollState();
  assert.ok(
    pollState.GENTLE_POLL_INTERVAL_MS >= 60_000 && pollState.GENTLE_POLL_INTERVAL_MS <= 120_000,
    `gentle poll interval must be within 60-120s, got ${pollState.GENTLE_POLL_INTERVAL_MS}`
  );
  assert.equal(pollState.lastReportSyncAt, NOW);
  assert.equal(pollState.pollTimer, null, "member mode must never schedule admin short-poll timer");
  assert.notEqual(pollState.gentlePollTimer, null, "member mode must schedule gentle poll timer on visible load");

  const active = env.activeTimers();
  assert.equal(active.length, 1);
  assert.equal(active[0].delay, pollState.GENTLE_POLL_INTERVAL_MS);

  // Fire gentle timer -> emits read-only family:poll-report
  env.advanceTime(pollState.GENTLE_POLL_INTERVAL_MS);
  env.flushTimers();
  const pollMsgs = env.postedMessages.filter(m => m.msg?.type === "family:poll-report");
  assert.equal(pollMsgs.length, 1);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);

  // Simulate scrolled viewport and incoming poll update
  env.ctx.scrollY = 420;
  env.dispatchParentMessage({
    type: "family:report-update",
    payload: memberReport("成员家庭-已同步", 32),
    fromPoll: true
  });
  assert.match(env.mainEl.textContent, /成员家庭-已同步/);
  assert.equal(env.ctx.scrollY, 420, "scroll position must be preserved after poll redraw");
  assert.equal(env.exports.getPollState().lastReportSyncAt, NOW + pollState.GENTLE_POLL_INTERVAL_MS);
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null, "gentle poll must reschedule after update");
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("admin mode switches between idle gentle polling and adaptive 4s refresh short polling then falls back to gentle polling", () => {
  const idleFixture = () => {
    const f = dashboardFixture();
    for (const r of f.reports) {
      if (r.refreshStatus) r.refreshStatus = { ...r.refreshStatus, refreshing: false, mode: "idle" };
    }
    return f;
  };
  const refreshingFixture = () => {
    const f = idleFixture();
    f.reports[0].refreshStatus = { refreshing: true, mode: "refreshing" };
    return f;
  };

  const env = bootFamily(idleFixture(), { now: NOW });
  assert.equal(env.exports.getState().admin, true);
  const { GENTLE_POLL_INTERVAL_MS, REFRESH_POLL_INTERVAL_MS, maxPollAttempts } = env.exports.getPollState();
  assert.equal(REFRESH_POLL_INTERVAL_MS, 4000);
  // 3 families in dashboardFixture -> Math.max(12, Math.min(30, 3 * 5)) = 15 (60s)
  assert.equal(maxPollAttempts, 15);

  // Idle admin starts with gentle polling only
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null);
  assert.equal(env.activeTimers().length, 1);
  assert.equal(env.activeTimers()[0].delay, GENTLE_POLL_INTERVAL_MS);

  // Enter running state via family:refresh-quotas-result -> switches to 4s short polling and cancels gentle timer
  env.dispatchParentMessage({ type: "family:refresh-quotas-result", ok: true, refreshing: true });
  assert.equal(env.exports.getPollState().gentlePollTimer, null, "gentle timer must stop while short poll is active");
  assert.notEqual(env.exports.getPollState().pollTimer, null);
  assert.equal(env.activeTimers().length, 1);
  assert.equal(env.activeTimers()[0].delay, 4000);

  // Run all adaptive short-poll attempts while report remains refreshing
  for (let i = 1; i <= maxPollAttempts; i++) {
    const shortTimer = env.activeTimers().find(t => t.delay === 4000);
    assert.ok(shortTimer, `expected 4s short-poll timer before attempt ${i}`);
    env.advanceTime(4000);
    env.flushTimers();
    assert.equal(env.exports.getPollState().pollAttempts, i);
    assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, i);
    env.dispatchParentMessage({ type: "family:report-update", payload: refreshingFixture(), fromPoll: true });
  }

  // After maxPollAttempts attempts, short poll stops, timeout warning is shown, and admin falls back to gentle polling
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.equal(env.exports.getState().refreshBanner?.state, "warn");
  assert.match(env.exports.getState().refreshBanner?.text || "", /后台仍在刷新/);
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null, "must fall back to gentle polling after max short-poll attempts");
  assert.ok(env.activeTimers().some(t => t.delay === GENTLE_POLL_INTERVAL_MS));

  // Starting another refresh and completing early before maxPollAttempts also falls back to gentle polling
  env.dispatchParentMessage({ type: "family:refresh-quotas-result", ok: true, refreshing: true });
  assert.equal(env.exports.getPollState().pollAttempts, 0);
  assert.notEqual(env.exports.getPollState().pollTimer, null);
  env.advanceTime(4000);
  env.flushTimers();
  env.dispatchParentMessage({ type: "family:report-update", payload: idleFixture(), fromPoll: true });
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.equal(env.exports.getState().refreshBanner?.state, "good");
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null, "must fall back to gentle polling after refresh completes");
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("adaptive short-poll budget scales with bound family count (4 families -> 20 attempts / 80s, capped at 30)", () => {
  const makeMultiFamily = (count, refreshing = false) => {
    const base = dashboardFixture();
    const template = base.reports[0];
    const reports = [];
    for (let i = 1; i <= count; i++) {
      reports.push({
        ...template,
        group: `Family-${i}`,
        owner: `owner${i}@example.com`,
        refreshStatus: {
          mode: refreshing ? "refreshing" : "live-agy",
          source: "vps-gcp-agy",
          egress: "us-west-1",
          refreshing,
          updatedAt: NOW - 60_000
        }
      });
    }
    return { ...base, reports };
  };

  // 1 bound family -> minimum floor of 12 attempts (48s)
  const env1 = bootFamily(makeMultiFamily(1, false), { now: NOW });
  assert.equal(env1.exports.getPollState().maxPollAttempts, 12);

  // 4 bound families -> 20 attempts (80s) covers serial VPS refresh beyond old 24s (6-attempt) cap
  const env4 = bootFamily(makeMultiFamily(4, false), { now: NOW });
  assert.equal(env4.exports.getPollState().maxPollAttempts, 20);
  env4.dispatchParentMessage({ type: "family:refresh-quotas-result", ok: true, refreshing: true });
  for (let i = 1; i <= 10; i++) {
    env4.advanceTime(4000);
    env4.flushTimers();
    env4.dispatchParentMessage({ type: "family:report-update", payload: makeMultiFamily(4, true), fromPoll: true });
  }
  // At 40s (10 attempts > old 6 attempts), must still be in active 4s short-polling with no premature warning
  assert.notEqual(env4.exports.getPollState().pollTimer, null, "4-family serial refresh must stay in short-poll past 24s");
  assert.equal(env4.exports.getState().refreshBanner?.state, "running");

  // Completing on attempt 11 transitions cleanly to good & gentle polling
  env4.advanceTime(4000);
  env4.flushTimers();
  env4.dispatchParentMessage({ type: "family:report-update", payload: makeMultiFamily(4, false), fromPoll: true });
  assert.equal(env4.exports.getPollState().pollTimer, null);
  assert.equal(env4.exports.getState().refreshBanner?.state, "good");
  assert.notEqual(env4.exports.getPollState().gentlePollTimer, null);

  // 7 bound families -> capped at 30 attempts (120s)
  const env7 = bootFamily(makeMultiFamily(7, false), { now: NOW });
  assert.equal(env7.exports.getPollState().maxPollAttempts, 30);
});

test("visibilitychange pauses all timers when hidden and applies 30s throttle vs remaining-interval reschedule on return", () => {
  const memberPayload = baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: []
  }]);
  const env = bootFamily(memberPayload, { now: NOW });
  const { GENTLE_POLL_INTERVAL_MS, VISIBILITY_RESYNC_THROTTLE_MS } = env.exports.getPollState();
  assert.equal(VISIBILITY_RESYNC_THROTTLE_MS, 30_000);
  assert.equal(env.activeTimers().length, 1);

  // 1. Hide page -> all timers cleared, zero polls while hidden
  env.advanceTime(10_000);
  env.setVisibility(true);
  assert.equal(env.exports.getPollState().gentlePollTimer, null);
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.equal(env.activeTimers().length, 0, "no polling timer may remain active while hidden");
  env.advanceTime(15_000); // total 25s since lastReportSyncAt (< 30s)
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0, "zero polls while hidden");

  // 2. Return before 30s elapsed (25s < 30s) -> no immediate poll, rescheduled for remaining interval (90s - 25s = 65s)
  env.setVisibility(false);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0, "must not immediately poll when < 30s elapsed");
  const remainingTimers = env.activeTimers();
  assert.equal(remainingTimers.length, 1);
  assert.equal(remainingTimers[0].delay, GENTLE_POLL_INTERVAL_MS - 25_000);

  // 3. Hide again and stay away past 30s (total 40s since lastReportSyncAt >= 30s) -> immediate catch-up poll & reset cycle
  env.setVisibility(true);
  assert.equal(env.activeTimers().length, 0);
  env.advanceTime(15_000); // total 40s elapsed
  env.setVisibility(false);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1, "must immediately catch up when >= 30s elapsed");
  const resetTimers = env.activeTimers();
  assert.equal(resetTimers.length, 1);
  assert.equal(resetTimers[0].delay, GENTLE_POLL_INTERVAL_MS, "cycle must reset to full gentle interval on catch-up");
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("member inline input focus defers gentle poll updates to pendingPollPayload and flushes on focusout preserving scroll", async () => {
  const memberPayload = groupName => baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: [{ name: "member-a", at: NOW, coverage: "complete", input: 100, output: 100, cache: 0 }]
  }], { group: groupName });

  const env = bootFamily(memberPayload("成员-旧视图"), { now: NOW });
  const input = env.doc.createElement("input");
  env.mainEl.append(input);
  input.focus();
  assert.equal(env.exports.hasActiveInlineEdit(), true);

  env.ctx.scrollY = 310;
  env.dispatchParentMessage({
    type: "family:report-update",
    payload: memberPayload("成员-暂存新视图"),
    fromPoll: true
  });
  assert.equal(env.exports.getInlineState().pendingPollPayload?.group, "成员-暂存新视图");
  assert.match(env.mainEl.textContent, /成员-旧视图/, "focused input must prevent poll redraw");

  // Blur + focusout flushes deferred update and preserves scroll
  input.blur();
  env.mainEl.dispatchEvent({ type: "focusout", target: input });
  await Promise.resolve();
  assert.equal(env.exports.getInlineState().pendingPollPayload, null);
  assert.match(env.mainEl.textContent, /成员-暂存新视图/);
  assert.equal(env.ctx.scrollY, 310, "scroll position must be preserved when flushing deferred poll update");
});

test("report-update-error stops all polling on denied and retries gently on transient unavailable while preserving snapshot", () => {
  const memberPayload = baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: []
  }], { group: "保留快照家庭" });
  const env = bootFamily(memberPayload, { now: NOW });
  const { GENTLE_POLL_INTERVAL_MS } = env.exports.getPollState();

  // Fire initial gentle poll, then simulate transient unavailable error
  env.advanceTime(GENTLE_POLL_INTERVAL_MS);
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1);

  env.dispatchParentMessage({ type: "family:report-update-error", error: "unavailable", fromPoll: true });
  assert.match(env.mainEl.textContent, /保留快照家庭/, "transient error must retain last valid snapshot");
  assert.equal(env.exports.getState().refreshBanner?.staleNotice, true);
  assert.equal(env.exports.getPollState().pollDenied, false);
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null, "transient error while visible must continue gentle retries");

  // Retry fires on gentle interval
  env.advanceTime(GENTLE_POLL_INTERVAL_MS);
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 2);

  // Now simulate denied error -> stops all polling permanently (even across visibilitychange)
  env.dispatchParentMessage({ type: "family:report-update-error", error: "denied", fromPoll: true });
  assert.match(env.mainEl.textContent, /保留快照家庭/, "denied error must retain last valid snapshot");
  assert.match(env.exports.getState().refreshBanner?.text || "", /权限已失效/);
  assert.equal(env.exports.getState().refreshBanner?.retry, false);
  assert.equal(env.exports.getPollState().pollDenied, true);
  assert.equal(env.exports.getPollState().gentlePollTimer, null);
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.equal(env.activeTimers().length, 0);

  // Visibility toggle after denied must NOT resume polling
  env.setVisibility(true);
  env.advanceTime(60_000);
  env.setVisibility(false);
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 2, "denied state must never emit further polls");
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("family:visibility pauses polling/cooldown on host leave, applies 30s throttle vs remaining-interval on return, and ignores redundant open()", () => {
  const memberPayload = baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: []
  }], {
    refreshStatus: { refreshing: false, cooldownUntil: NOW + 120_000 }
  });
  const env = bootFamily(memberPayload, { now: NOW });
  const { GENTLE_POLL_INTERVAL_MS, VISIBILITY_RESYNC_THROTTLE_MS } = env.exports.getPollState();
  assert.equal(VISIBILITY_RESYNC_THROTTLE_MS, 30_000);
  assert.equal(env.exports.getPollState().hostVisible, true);
  assert.equal(env.exports.getPollState().isEffectivelyHidden, false);
  assert.equal(env.activeTimers().length, 1);
  assert.equal(env.activeIntervals().length, 1, "cooldown countdown interval should be active while visible");

  // 1. Duplicate open() while already visible with active timer must not trigger redundant poll
  env.advanceTime(10_000);
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0, "redundant visible:true must not emit extra poll");
  assert.equal(env.activeTimers().length, 1);

  // 2. Host leave (family:visibility false) pauses polling & cooldown even though document.hidden stays false
  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  assert.equal(env.doc.hidden, false);
  assert.equal(env.exports.getPollState().hostVisible, false);
  assert.equal(env.exports.getPollState().isEffectivelyHidden, true);
  assert.equal(env.exports.getPollState().gentlePollTimer, null);
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.equal(env.activeTimers().length, 0, "all polling timers must be cleared while host is hidden");
  assert.equal(env.activeIntervals().length, 0, "cooldown countdown must pause while host is hidden");
  env.advanceTime(15_000); // total 25s since lastReportSyncAt (< 30s)
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0, "zero polls while host is hidden");

  // 3. Return before 30s elapsed (25s < 30s) -> no immediate poll, rescheduled for remaining interval (90s - 25s = 65s)
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.exports.getPollState().hostVisible, true);
  assert.equal(env.exports.getPollState().isEffectivelyHidden, false);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0, "must not immediately poll when < 30s elapsed");
  const remainingTimers = env.activeTimers();
  assert.equal(remainingTimers.length, 1);
  assert.equal(remainingTimers[0].delay, GENTLE_POLL_INTERVAL_MS - 25_000);
  assert.equal(env.activeIntervals().length, 1, "cooldown countdown must resume on return");

  // 4. Leave again and stay away past 30s (total 40s >= 30s) -> immediate read-only catch-up poll & reset gentle cycle
  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  assert.equal(env.activeTimers().length, 0);
  env.advanceTime(15_000); // total 40s elapsed
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1, "must immediately catch up when >= 30s elapsed");
  const resetTimers = env.activeTimers();
  assert.equal(resetTimers.length, 1);
  assert.equal(resetTimers[0].delay, GENTLE_POLL_INTERVAL_MS);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length, 0);
});

test("family:visibility resumes admin refresh short-polling and converges running banner after host tab switch", () => {
  const adminFixture = refreshing => ({
    admin: true,
    now: NOW,
    reports: [
      baseReport([{
        name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
        total: { input: 100, output: 100, cache: 0, unpriced: 0 },
        members: []
      }], {
        owner: "owner@example.invalid",
        refreshStatus: { refreshing, mode: refreshing ? "refreshing" : "idle" }
      })
    ]
  });

  const env = bootFamily(adminFixture(false), { now: NOW });
  const { REFRESH_POLL_INTERVAL_MS } = env.exports.getPollState();

  // Admin starts quota refresh -> banner enters running state and 4s short poll is scheduled
  env.dispatchParentMessage({ type: "family:refresh-quotas-status", state: "running", message: "正在触发刷新…" });
  env.dispatchParentMessage({ type: "family:refresh-quotas-result", ok: true, refreshing: true });
  env.dispatchParentMessage({ type: "family:report-update", payload: adminFixture(true), fromPoll: false });
  assert.equal(env.exports.getState().refreshBanner?.state, "running");
  assert.notEqual(env.exports.getPollState().pollTimer, null);

  // Simulate race: short poll fires (pollTimer becomes null), host was already hidden and replies family:visibility: false
  env.advanceTime(REFRESH_POLL_INTERVAL_MS);
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1);
  assert.equal(env.exports.getPollState().pollTimer, null);
  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  assert.equal(env.exports.getPollState().hostVisible, false);
  assert.equal(env.activeTimers().length, 0);

  // Return after 35s (>= 30s) -> immediate catch-up poll, then idle report converges banner to good & falls back to gentle polling
  env.advanceTime(35_000);
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 2, "must immediately poll to converge running banner");

  env.dispatchParentMessage({ type: "family:report-update", payload: adminFixture(false), fromPoll: true });
  assert.equal(env.exports.getState().refreshBanner?.state, "good", "running banner must converge to good after recovery poll");
  assert.equal(env.exports.getPollState().pollTimer, null);
  assert.notEqual(env.exports.getPollState().gentlePollTimer, null, "must fall back to gentle polling after refresh converges");
});

test("family:visibility respects pollDenied and combined browser + host hidden states", () => {
  const memberPayload = baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: []
  }], {
    refreshStatus: { refreshing: false, cooldownUntil: NOW + 120_000 }
  });
  const env = bootFamily(memberPayload, { now: NOW });

  // 1. Both browser and host hidden -> restoring only one must NOT resume polling or cooldown
  env.setVisibility(true);
  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  assert.equal(env.exports.getPollState().isEffectivelyHidden, true);
  assert.equal(env.activeTimers().length, 0);
  assert.equal(env.activeIntervals().length, 0);

  env.advanceTime(35_000);
  // Restore host only while browser is still hidden -> stays paused
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.exports.getPollState().hostVisible, true);
  assert.equal(env.exports.getPollState().isEffectivelyHidden, true);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0);
  assert.equal(env.activeTimers().length, 0);
  assert.equal(env.activeIntervals().length, 0);

  // Hide host again, then restore browser only -> still paused
  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  env.setVisibility(false);
  assert.equal(env.doc.hidden, false);
  assert.equal(env.exports.getPollState().hostVisible, false);
  assert.equal(env.exports.getPollState().isEffectivelyHidden, true);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 0);
  assert.equal(env.activeTimers().length, 0);
  assert.equal(env.activeIntervals().length, 0);

  // Now restore host too -> both visible -> resumes with immediate catch-up poll & cooldown
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  assert.equal(env.exports.getPollState().isEffectivelyHidden, false);
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1);
  assert.equal(env.activeTimers().length, 1);
  assert.equal(env.activeIntervals().length, 1);

  // 2. Enter pollDenied -> host leave & return must NEVER resume polling
  env.dispatchParentMessage({ type: "family:report-update-error", error: "denied", fromPoll: true });
  assert.equal(env.exports.getPollState().pollDenied, true);
  assert.equal(env.activeTimers().length, 0);

  env.dispatchParentMessage({ type: "family:visibility", visible: false });
  env.advanceTime(60_000);
  env.dispatchParentMessage({ type: "family:visibility", visible: true });
  env.flushTimers();
  assert.equal(env.postedMessages.filter(m => m.msg?.type === "family:poll-report").length, 1, "pollDenied must permanently block host visibility recovery");
  assert.equal(env.activeTimers().length, 0);
});

test("artifacts.js leave()/open() bridges family:visibility and saveCapacity replies visibility:false to raced hidden polls without API calls", async () => {
  const artifactsPath = path.join(__dirname, "../assets/plugins/library/artifacts.js");
  const artifactsSource = fs.readFileSync(artifactsPath, "utf8");
  const winListeners = new Map();
  const posted = [];
  const apiCalls = [];

  const frameWin = {
    postMessage(msg, targetOrigin) {
      posted.push({ msg, targetOrigin });
    }
  };
  const fakeFrame = {
    isConnected: true,
    dataset: { loaded: "1", hasError: "" },
    contentWindow: frameWin
  };

  const makeEl = () => {
    const fieldCache = new Map();
    const elements = new Proxy({}, {
      get(_, key) {
        if (!fieldCache.has(key)) {
          fieldCache.set(key, {
            value: "", checked: false, disabled: false,
            validity: { valid: true }, oninput: null, onchange: null
          });
        }
        return fieldCache.get(key);
      }
    });
    return {
      hidden: false, disabled: false, checked: false, value: "",
      textContent: "", innerHTML: "", dataset: {}, isConnected: true, elements,
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      querySelector(sel) {
        if (sel === "#artStage > #artFrame[sandbox][srcdoc]") return fakeFrame;
        return makeEl();
      },
      querySelectorAll() { return []; },
      append() {}, replaceChildren() {}, addEventListener() {}, removeEventListener() {}
    };
  };

  const doc = {
    documentElement: makeEl(),
    head: makeEl(),
    addEventListener() {},
    removeEventListener() {},
    querySelector() { return null; }
  };

  const sandbox = {
    console,
    Math, Date, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error, URL, URLSearchParams,
    document: doc,
    location: { search: "", origin: "http://127.0.0.1", pathname: "/", hash: "" },
    web: false,
    remotePage: false,
    t: s => s,
    api: (ep, body) => {
      apiCalls.push({ ep, body });
      if (ep === "artifacts") return Promise.resolve({ family: true, familyAdmin: true, artifacts: [] });
      return Promise.resolve({});
    },
    statusErr: () => {},
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { winListeners.get(type)?.delete(fn); }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;

  const instrumented = artifactsSource.replace(
    "const family = { id: \"builtin:family\", versions: [] };",
    "const family = { id: \"builtin:family\", versions: [] }; globalThis.__activateFamily = () => { if (!list.includes(family)) list.unshift(family); active = { id: family.id, version: 0 }; };"
  );
  const ctx = vm.createContext(sandbox);
  new vm.Script(instrumented + "\n;globalThis.__page = artifactsPage();", { filename: "artifacts.js" }).runInContext(ctx);

  const page = sandbox.__page;
  const main = makeEl();
  page.mount(main);
  sandbox.__activateFamily();

  const dispatchMsg = async (ev) => {
    for (const fn of [...(winListeners.get("message") || [])]) {
      await fn(ev);
    }
  };

  // 1. leave() notifies family iframe visible: false
  page.leave();
  assert.deepEqual(JSON.parse(JSON.stringify(posted[posted.length - 1])), {
    msg: { type: "family:visibility", visible: false },
    targetOrigin: "*"
  });

  // 2. While main.hidden === true, raced family:poll-report from valid iframe receives visibility: false without API call
  main.hidden = true;
  const apiBeforeHidden = apiCalls.length;
  await dispatchMsg({ origin: "null", source: frameWin, data: { type: "family:poll-report" } });
  assert.equal(apiCalls.length, apiBeforeHidden, "hidden poll-report must not trigger api(artifacts/family)");
  assert.deepEqual(JSON.parse(JSON.stringify(posted[posted.length - 1])), {
    msg: { type: "family:visibility", visible: false },
    targetOrigin: "*"
  });

  // 3. While main.hidden === true, non-poll messages (e.g. family:refresh / family:refresh-quotas) and untrusted origins are silently ignored
  const postedBeforeIgnored = posted.length;
  await dispatchMsg({ origin: "null", source: frameWin, data: { type: "family:refresh" } });
  await dispatchMsg({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  await dispatchMsg({ origin: "http://evil.invalid", source: frameWin, data: { type: "family:poll-report" } });
  await dispatchMsg({ origin: "null", source: {}, data: { type: "family:poll-report" } });
  assert.equal(posted.length, postedBeforeIgnored, "non-poll or untrusted hidden messages must not produce replies");
  assert.equal(apiCalls.length, apiBeforeHidden, "non-poll hidden messages must not trigger API calls");

  // 4. open() while main.hidden === true does not notify visible: true
  await page.open();
  assert.equal(posted.length, postedBeforeIgnored, "open() while container hidden must not emit visible: true");

  // 5. open() after main.hidden becomes false notifies visible: true
  main.hidden = false;
  await page.open();
  assert.deepEqual(JSON.parse(JSON.stringify(posted[posted.length - 1])), {
    msg: { type: "family:visibility", visible: true },
    targetOrigin: "*"
  });

  page.unmount();
});

test("cycleBaselineEstimate uses 1.0% early-reset anchor threshold instead of locking between 1% and 10%", () => {
  const env = bootFamily(baseReport([]));
  const { cycleBaselineEstimate, EARLY_RESET_ANCHOR_CLEAN_USED_PCT } = env.exports;
  assert.equal(EARLY_RESET_ANCHOR_CLEAN_USED_PCT, 1.0);

  const sharedHistory = [
    { start: START - 24 * HOUR, end: START, reset: RESET, reason: "early_reset", estimate: 2000, input: 300, output: 200, cache: 0, prevUsed: 25 }
  ];
  const postResetObs = [
    { at: START + HOUR, used: 5.5, usd: 55 },
    { at: START + 2 * HOUR, used: 6.0, usd: 60 },
    { at: START + 3 * HOUR, used: 6.5, usd: 65 }
  ];

  // Below 1.0% -> stays anchored to pre-reset baseline (2000)
  const anchored = cycleBaselineEstimate({
    name: "Gemini", reset: RESET, used: 0.6,
    history: sharedHistory,
    observations: postResetObs,
    members: []
  });
  assert.equal(anchored, 2000, "used < 1.0% must still anchor to early_reset baseline");

  // Between 1.0% and 10% (e.g., 6.5%) with >=3 valid observations -> computes live median (1000), NOT locked to 2000
  const unanchored = cycleBaselineEstimate({
    name: "Gemini", reset: RESET, used: 6.5,
    history: sharedHistory,
    observations: postResetObs,
    members: []
  });
  assert.equal(unanchored, 1000, "used in [1.0%, 10%) must not stay locked to early_reset baseline when observations are available");

  // Exact boundary 1.0% -> no longer anchored (< 1.0 is false)
  const atBoundary = cycleBaselineEstimate({
    name: "Gemini", reset: RESET, used: 1.0,
    history: sharedHistory,
    observations: postResetObs,
    members: []
  });
  assert.equal(atBoundary, 1000, "used === 1.0% must not be anchored by < 1.0% guard");
});

test("selectReliableHistoryEstimate, cycleBaselineEstimate, and localPoolEstimateNoCross apply 3-pass archive filtering", () => {
  const env = bootFamily(baseReport([]));
  const { selectReliableHistoryEstimate, cycleBaselineEstimate, localPoolEstimateNoCross } = env.exports;

  // Pass 1: skips incomplete, overlap, clamped (estimate === spend), and inverted (estimate < spend) to pick first complete reliable archive
  const pass1Hist = [
    { start: START - 50 * HOUR, end: START - 40 * HOUR, reason: "early_reset", estimate: 900, input: 100, output: 50, cache: 0, incomplete: true, prevUsed: 15 },
    { start: START - 80 * HOUR, end: START - 60 * HOUR, estimate: 1100, input: 200, output: 100, cache: 0, overlap: true },
    { start: START - 100 * HOUR, end: START - 90 * HOUR, estimate: 400, input: 200, output: 200, cache: 0 }, // clamped === spend
    { start: START - 120 * HOUR, end: START - 110 * HOUR, estimate: 150, input: 100, output: 100, cache: 0 }, // inverted < spend
    { start: START - 200 * HOUR, end: START - 168 * HOUR, estimate: 1850.556, input: 300, output: 200, cache: 0 }
  ];
  assert.equal(selectReliableHistoryEstimate(pass1Hist), 1850.56);
  const poolP1 = { name: "Gemini", used: 0, atRead: 0, total: { input: 0, output: 0, cache: 0, unpriced: 0 }, observations: [], history: pass1Hist };
  assert.equal(cycleBaselineEstimate(poolP1), 1850.56);
  const estP1 = localPoolEstimateNoCross(poolP1);
  assert.equal(estP1?.basis, "prior_cycle");
  assert.equal(estP1?.value, 1850.56);

  // Pass 2: no complete archive -> allows incomplete non-overlapping strictly above spend, preferring valid prevUsed
  const pass2Hist = [
    { start: START - 30 * HOUR, end: START - 20 * HOUR, reason: "early_reset", estimate: 1200, input: 100, output: 50, cache: 0, incomplete: true, prevUsed: 0 },
    { start: START - 60 * HOUR, end: START - 40 * HOUR, reason: "early_reset", estimate: 1500, input: 200, output: 100, cache: 0, incomplete: true, prevUsed: 20 },
    { start: START - 90 * HOUR, end: START - 70 * HOUR, estimate: 1700, input: 200, output: 100, cache: 0, overlap: true }
  ];
  assert.equal(selectReliableHistoryEstimate(pass2Hist), 1500, "Pass 2 must prefer incomplete archive with valid prevUsed");

  // Pass 2 fallback when none has valid prevUsed -> first unclamped non-overlap incomplete archive
  const pass2NoPrevHist = [
    { start: START - 30 * HOUR, end: START - 20 * HOUR, estimate: 1100, input: 100, output: 100, cache: 0, overlap: true },
    { start: START - 60 * HOUR, end: START - 40 * HOUR, estimate: 1350, input: 100, output: 50, cache: 0, incomplete: true }
  ];
  assert.equal(selectReliableHistoryEstimate(pass2NoPrevHist), 1350);

  // Pass 3: only overlap or clamped (estimate === spend) archives -> falls back to first non-inverted valid archive
  const pass3Hist = [
    { start: START - 30 * HOUR, end: START - 20 * HOUR, estimate: 100, input: 80, output: 50, cache: 0 }, // inverted (100 < 130)
    { start: START - 60 * HOUR, end: START - 40 * HOUR, estimate: 500, input: 250, output: 250, cache: 0, overlap: true }
  ];
  assert.equal(selectReliableHistoryEstimate(pass3Hist), 500);

  // All invalid / inverted -> returns 0 / null
  const invalidHist = [
    { start: START - 30 * HOUR, end: START - 20 * HOUR, estimate: 0, input: 100, output: 0, cache: 0 },
    { start: START - 60 * HOUR, end: START - 40 * HOUR, estimate: 120, input: 100, output: 50, cache: 0 } // inverted 120 < 150
  ];
  assert.equal(selectReliableHistoryEstimate(invalidHist), 0);
  const poolInvalid = { name: "Gemini", used: 0, atRead: 0, total: { input: 0, output: 0, cache: 0, unpriced: 0 }, observations: [], history: invalidHist };
  assert.equal(cycleBaselineEstimate(poolInvalid), 0);
  assert.equal(localPoolEstimateNoCross(poolInvalid), null);
});

test("effectiveUsageSince always formats in fixed Asia/Shanghai timezone across non-UTC+8 host timezones and ignores invalid values", () => {
  // 2026-04-15T20:35:00Z -> 2026-04-16 04:35 Asia/Shanghai (cross-day from UTC and America/Los_Angeles)
  const crossDayMs = Date.UTC(2026, 3, 15, 20, 35, 0);
  // 2026-04-15T16:00:00Z -> 2026-04-16 00:00 Asia/Shanghai (midnight hour 24 -> 00 normalization)
  const midnightMs = Date.UTC(2026, 3, 15, 16, 0, 0);

  const probeScript = `
    const fs = require("node:fs");
    const vm = require("node:vm");
    const html = fs.readFileSync(${JSON.stringify(familyHtmlPath)}, "utf8");
    const src = html.match(/<script\\b[^>]*>([\\s\\S]*?)<\\/script>/i)[1];
    // Verify shanghaiParts + effectiveUsageSince formatting by extracting helper behavior in a real TZ subprocess
    const fmt = new Intl.DateTimeFormat("zh-CN", {
      timeZone: "Asia/Shanghai",
      year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hour12: false
    });
    const m = src.match(/const sinceParts = shanghaiParts\\(m\\.effectiveUsageSince\\);/);
    if (!m) throw new Error("family.html must format effectiveUsageSince via shanghaiParts");
    const localGetterRe = /effectiveUsageSince[\\s\\S]{0,220}dt\\.get(?:Month|Date|Hours|Minutes)\\(/;
    if (localGetterRe.test(src)) throw new Error("family.html must not use local-timezone Date getters for effectiveUsageSince");
    function runParts(ms) {
      if (typeof ms !== "number" || !Number.isFinite(ms) || ms <= 86400000) return null;
      const out = {};
      for (const p of fmt.formatToParts(new Date(ms))) {
        if (p.type !== "literal") out[p.type] = p.value;
      }
      if (out.hour === "24") out.hour = "00";
      return \`自 \${out.month}-\${out.day} \${out.hour}:\${out.minute} 起计\`;
    }
    console.log(JSON.stringify({
      tz: process.env.TZ,
      crossDay: runParts(${crossDayMs}),
      midnight: runParts(${midnightMs})
    }));
  `;

  for (const tz of ["UTC", "America/Los_Angeles"]) {
    const out = cp.execFileSync(process.execPath, ["-e", probeScript], {
      env: { ...process.env, TZ: tz },
      encoding: "utf8"
    });
    const res = JSON.parse(out.trim());
    assert.equal(res.crossDay, "自 04-16 04:35 起计", `TZ=${tz} must render Beijing time for cross-day timestamp`);
    assert.equal(res.midnight, "自 04-16 00:00 起计", `TZ=${tz} must render 00:00 Beijing time for midnight timestamp`);
  }

  // Also verify live DOM rendering in bootFamily for valid, midnight, and invalid/non-positive/early timestamps
  const env = bootFamily(baseReport([{
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 100, output: 100, cache: 0, unpriced: 0 },
    members: [
      { name: "m-valid", at: NOW, coverage: "complete", input: 50, output: 50, cache: 0, effectiveUsageSince: crossDayMs },
      { name: "m-midnight", at: NOW, coverage: "complete", input: 30, output: 20, cache: 0, effectiveUsageSince: midnightMs },
      { name: "m-zero", at: NOW, coverage: "complete", input: 10, output: 10, cache: 0, effectiveUsageSince: 0 },
      { name: "m-neg", at: NOW, coverage: "complete", input: 10, output: 10, cache: 0, effectiveUsageSince: -5000 },
      { name: "m-early", at: NOW, coverage: "complete", input: 10, output: 10, cache: 0, effectiveUsageSince: 86400000 },
      { name: "m-nan", at: NOW, coverage: "complete", input: 10, output: 10, cache: 0, effectiveUsageSince: Number.NaN }
    ]
  }]));
  const tags = env.mainEl.querySelectorAll(".mem-meta-quiet").map(el => el.textContent).filter(t => t.includes("起计"));
  assert.deepEqual(tags, ["自 04-16 04:35 起计", "自 04-16 00:00 起计"], "only valid > 1970-01-02 timestamps should render Asia/Shanghai 起计 tags");
});

test("drawMode, drawMetric, and renderPool clean up stale tooltips from disconnected stages without dismissing connected tips", () => {
  const t0 = START + HOUR;
  const t1 = START + 2 * HOUR;
  const t2 = START + 3 * HOUR;
  const makePool = name => ({
    name, start: START, reset: RESET, read: t2, used: 25, estimate: 1000,
    total: { input: 120, output: 130, cache: 0, unpriced: 0 },
    readings: [
      { at: t0, used: 10 },
      { at: t1, used: 18 },
      { at: t2, used: 25 }
    ],
    history: [
      { start: START - 168 * HOUR, end: START, estimate: 980, input: 400, output: 500, cache: 0 }
    ],
    members: [
      {
        name: "member-a", at: t2, coverage: "complete", input: 120, output: 130, cache: 0,
        timeline: [
          { at: t0, usd: 80, deltaUsd: 80, totalTokens: 100000, windowPct: 8 },
          { at: t1, usd: 170, deltaUsd: 90, totalTokens: 220000, windowPct: 17 },
          { at: t2, usd: 250, deltaUsd: 80, totalTokens: 310000, windowPct: 25 }
        ]
      }
    ]
  });

  const env = bootFamily(baseReport([makePool("Gemini"), makePool("Claude")]));
  // Helper to register a visible tooltip on a given stage via production positionChartTip
  const mountTipOn = stage => {
    const tip = env.doc.createElement("div");
    tip.className = "chart-tip";
    tip.hidden = false;
    env.exports.positionChartTip(stage, tip, 10, 10);
    env.exports.setActiveTipCtrl({
      stage,
      tip,
      dismiss: () => env.exports.hideChartTip(tip),
      reposition: () => {}
    });
    return tip;
  };
  const getTipLayer = () => env.doc.getElementById("chartTipLayer");

  // 1. drawMode: switching trend mode clears trendBox & hbSlot and removes stale tooltip
  const trendStage = env.mainEl.querySelector(".trend .chart-stage");
  assert.ok(trendStage, "trend chart stage must render");
  const trendTip = mountTipOn(trendStage);
  assert.equal(env.exports.getActiveTipCtrl()?.stage, trendStage);
  assert.equal(getTipLayer().children.includes(trendTip), true);

  const trendBtns = env.mainEl.querySelectorAll("button").filter(b => ["双轴", "额度走势", "累计金额", "历史周账"].includes(b.textContent));
  const otherTrendBtn = trendBtns.find(b => b.getAttribute("aria-pressed") !== "true");
  assert.ok(otherTrendBtn, "must have an alternate trend mode button");
  otherTrendBtn.click();
  assert.equal(trendStage.isConnected, false, "old trend stage must be disconnected after drawMode");
  assert.equal(trendTip.hidden, true, "stale trend tooltip must be hidden after drawMode");
  assert.equal(getTipLayer().children.includes(trendTip), false, "stale trend tooltip must be removed from #chartTipLayer");
  assert.equal(env.exports.getActiveTipCtrl(), null, "activeTipCtrl must be cleared after drawMode");

  // 2. drawMetric: switching member timeline metric clears bodySlot and removes stale tooltip
  const memTlStage = env.mainEl.querySelector(".mem-tl-stage");
  assert.ok(memTlStage, "member timeline stage must render");
  const memTip = mountTipOn(memTlStage);
  assert.equal(env.exports.getActiveTipCtrl()?.stage, memTlStage);

  const metricBtns = env.mainEl.querySelectorAll("button").filter(b => ["金额 ($)", "Token", "整窗 %"].includes(b.textContent));
  const otherMetricBtn = metricBtns.find(b => b.getAttribute("aria-pressed") !== "true");
  assert.ok(otherMetricBtn, "must have an alternate member timeline metric button");
  otherMetricBtn.click();
  assert.equal(memTlStage.isConnected, false, "old member timeline stage must be disconnected after drawMetric");
  assert.equal(memTip.hidden, true, "stale member timeline tooltip must be hidden after drawMetric");
  assert.equal(getTipLayer().children.includes(memTip), false, "stale member timeline tooltip must be removed from #chartTipLayer");
  assert.equal(env.exports.getActiveTipCtrl(), null, "activeTipCtrl must be cleared after drawMetric");

  // 3. Connected tip outside cleared container must NOT be dismissed by drawMode
  const externalStage = env.doc.createElement("div");
  env.mainEl.appendChild(externalStage);
  const externalTip = mountTipOn(externalStage);
  const trendBtns2 = env.mainEl.querySelectorAll("button").filter(b => ["双轴", "额度走势", "累计金额", "历史周账"].includes(b.textContent));
  const nextTrendBtn = trendBtns2.find(b => b.getAttribute("aria-pressed") !== "true");
  nextTrendBtn.click();
  assert.equal(externalStage.isConnected, true);
  assert.equal(externalTip.hidden, false, "still-connected external tooltip must not be dismissed by drawMode");
  assert.equal(env.exports.getActiveTipCtrl()?.stage, externalStage);
  externalStage.remove();

  // 4. renderPool: switching pool tab clears pool body and removes stale tooltip
  const poolStage = env.mainEl.querySelector(".chart-stage");
  assert.ok(poolStage, "pool chart stage must render");
  const poolTip = mountTipOn(poolStage);
  const claudeTab = env.mainEl.querySelectorAll("button").find(b => b.textContent.includes("Claude"));
  assert.ok(claudeTab, "must have Claude pool tab button");
  claudeTab.click();
  assert.equal(poolStage.isConnected, false, "old pool stage must be disconnected after renderPool");
  assert.equal(poolTip.hidden, true, "stale pool tooltip must be hidden after renderPool");
  assert.equal(getTipLayer().children.includes(poolTip), false, "stale pool tooltip must be removed from #chartTipLayer");
  assert.equal(env.exports.getActiveTipCtrl(), null, "activeTipCtrl must be cleared after renderPool");
});

test("details search input does not filter members or models views and is preserved when returning to details", () => {
  const pool = {
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 30, estimate: 1000,
    total: { input: 150, output: 150, cache: 0, unpriced: 0 },
    members: [
      {
        name: "lin@example.com", alias: "小林", at: NOW, coverage: "complete",
        input: 100, output: 100, cache: 0,
        models: [{ model: "gemini-2.5-pro", input: 100, output: 100, cache: 0, unpriced: 0 }]
      },
      {
        name: "zimo@example.com", alias: "子墨", at: NOW, coverage: "complete",
        input: 50, output: 50, cache: 0,
        models: [{ model: "claude-sonnet-4", input: 50, output: 50, cache: 0, unpriced: 0 }]
      }
    ]
  };
  const env = bootFamily({ reports: [baseReport([pool])] }, { now: NOW });

  // Switch to details view and enter a keyword matching only 小林
  env.exports.setView("details");
  const searchInput = env.mainEl.querySelector("input");
  assert.ok(searchInput && searchInput.type === "search", "details view must render search input");
  searchInput.value = "小林";
  searchInput.oninput();
  assert.equal(env.exports.getState().search, "小林");
  let detailRowsEls = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(detailRowsEls.length, 1);
  assert.match(detailRowsEls[0].textContent, /小林/);

  // Switch to members view: both active member cards and summary table must show all members
  env.exports.setView("members");
  const memPanels = env.mainEl.querySelector(".mem-panels");
  assert.ok(memPanels, "members view must render active member panels");
  assert.equal(memPanels.children.length, 2, "active member cards must not be filtered by details search");
  const memberRows = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(memberRows.length, 2, "member summary table must not be filtered by details search");
  assert.match(env.mainEl.textContent, /小林/);
  assert.match(env.mainEl.textContent, /子墨/);
  assert.doesNotMatch(env.mainEl.textContent, /没有匹配的成员记录/);

  // Switch to models view: bar chart and model table must both include all models
  env.exports.setView("models");
  assert.equal(env.mainEl.querySelectorAll(".bar-row").length, 2);
  const modelRows = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(modelRows.length, 2, "model table must not be filtered by details search");
  assert.match(env.mainEl.textContent, /gemini-2\.5-pro/);
  assert.match(env.mainEl.textContent, /claude-sonnet-4/);
  assert.doesNotMatch(env.mainEl.textContent, /当前周期暂无模型分类记录/);

  // Switch back to details view: search term is preserved and still filters details
  env.exports.setView("details");
  const restoredInput = env.mainEl.querySelector("input");
  assert.equal(restoredInput.value, "小林");
  detailRowsEls = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(detailRowsEls.length, 1);
  assert.match(detailRowsEls[0].textContent, /小林/);

  // Whitespace-only input must not filter members, models, or details
  restoredInput.value = "   ";
  restoredInput.oninput();
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 2, "details view trims whitespace-only search");

  env.exports.setView("members");
  assert.equal(env.mainEl.querySelector(".mem-panels").children.length, 2);
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 2);

  env.exports.setView("models");
  assert.equal(env.mainEl.querySelectorAll(".bar-row").length, 2);
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 2);

  env.exports.setView("details");
  assert.equal(env.mainEl.querySelector("input").value, "   ");
});

test("stale admin group filter normalizes on refresh when remaining families drop to 1, >=2, or 0", () => {
  const makePool = (name = "Gemini") => ({
    name, start: START, reset: RESET, read: NOW, used: 20, estimate: 1000,
    total: { input: 60, output: 40, cache: 0, unpriced: 0 },
    members: [{ name: "a@example.com", label: "阿明", at: NOW, coverage: "complete", input: 60, output: 40, cache: 0 }]
  });
  const famA = baseReport([makePool()], { group: "晴空家庭" });
  const famB = baseReport([makePool()], { group: "海风家庭" });
  const famC = baseReport([makePool()], { group: "星河家庭" });

  // 1. 2 families -> select 海风家庭 -> refresh removes 海风家庭 leaving 1 family (selector hides)
  const env = bootFamily({ reports: [famA, famB] }, { now: NOW });
  const famSel = env.mainEl.querySelector('[aria-label="家庭组"]');
  assert.ok(famSel, "family selector must render when >1 families exist");
  famSel.value = "海风家庭";
  famSel.onchange();
  assert.equal(env.exports.getState().group, "海风家庭");
  assert.equal(env.mainEl.querySelectorAll(".card.family").length, 1);

  env.dispatchParentMessage({ type: "family:report-update", payload: { reports: [famA] } });
  assert.equal(env.exports.getState().group, "", "stale group must reset to empty");
  assert.equal(env.exports.getState().poolKey, "");
  assert.equal(env.exports.getState().page, 0);
  assert.equal(env.mainEl.querySelector('[aria-label="家庭组"]'), null, "selector hides when <=1 family remains");
  const cards = env.mainEl.querySelectorAll(".card.family");
  assert.equal(cards.length, 1, "remaining family card must render instead of blank screen");
  assert.equal(cards[0].dataset.group, "晴空家庭");

  // 2. 3 families -> select 星河家庭 -> refresh removes 星河家庭 leaving 2 families -> selector syncs to ""
  env.dispatchParentMessage({ type: "family:report-update", payload: { reports: [famA, famB, famC] } });
  const famSel3 = env.mainEl.querySelector('[aria-label="家庭组"]');
  famSel3.value = "星河家庭";
  famSel3.onchange();
  assert.equal(env.exports.getState().group, "星河家庭");

  env.dispatchParentMessage({ type: "family:report-update", payload: { reports: [famA, famB] } });
  assert.equal(env.exports.getState().group, "");
  const famSel2 = env.mainEl.querySelector('[aria-label="家庭组"]');
  assert.ok(famSel2);
  assert.equal(famSel2.value, "", "family selector must sync to 全部家庭 after normalization");
  assert.equal(env.mainEl.querySelectorAll(".card.family").length, 2);

  // 3. Refresh returning empty reports -> normalizes group and renders 还没有家庭组 empty state
  famSel2.value = "海风家庭";
  famSel2.onchange();
  env.dispatchParentMessage({ type: "family:report-update", payload: { reports: [] } });
  assert.equal(env.exports.getState().group, "");
  assert.equal(env.exports.getState().poolKey, "");
  assert.match(env.mainEl.textContent, /还没有家庭组/);
});

test("stale poolKey normalizes on refresh for both admin and non-admin when pool count drops to 1", () => {
  const geminiPool = {
    name: "Gemini", start: START, reset: RESET, read: NOW, used: 25, estimate: 1000,
    total: { input: 100, output: 50, cache: 0, unpriced: 0 },
    members: [{ name: "a@example.com", label: "阿明", at: NOW, coverage: "complete", input: 100, output: 50, cache: 0 }]
  };
  const claudePool = {
    name: "Claude & GPT", start: START, reset: RESET, read: NOW, used: 40, estimate: 1200,
    total: { input: 80, output: 80, cache: 0, unpriced: 0 },
    members: [{ name: "a@example.com", label: "阿明", at: NOW, coverage: "complete", input: 80, output: 80, cache: 0 }]
  };

  // Admin: select Claude & GPT -> refresh removes it leaving only Gemini
  const adminEnv = bootFamily({ reports: [baseReport([geminiPool, claudePool])] }, { now: NOW });
  const adminPoolSel = adminEnv.mainEl.querySelector('[aria-label="额度池"]');
  assert.ok(adminPoolSel);
  adminPoolSel.value = "Claude & GPT";
  adminPoolSel.onchange();
  assert.equal(adminEnv.exports.getState().poolKey, "Claude & GPT");

  adminEnv.dispatchParentMessage({ type: "family:report-update", payload: { reports: [baseReport([geminiPool])] } });
  assert.equal(adminEnv.exports.getState().poolKey, "", "stale admin poolKey must reset");
  assert.equal(adminEnv.mainEl.querySelector('[aria-label="额度池"]'), null, "pool selector hides when <=1 pool remains");
  assert.equal(adminEnv.mainEl.querySelectorAll(".card.family").length, 1);
  assert.doesNotMatch(adminEnv.mainEl.textContent, /该家庭没有匹配的额度池/);

  // Non-admin: select Claude & GPT -> refresh removes it leaving only Gemini
  const memberEnv = bootFamily(baseReport([geminiPool, claudePool]), { now: NOW });
  const memberPoolSel = memberEnv.mainEl.querySelector('[aria-label="额度池"]');
  assert.ok(memberPoolSel);
  memberPoolSel.value = "Claude & GPT";
  memberPoolSel.onchange();
  assert.equal(memberEnv.exports.getState().poolKey, "Claude & GPT");

  memberEnv.dispatchParentMessage({ type: "family:report-update", payload: baseReport([geminiPool]) });
  assert.equal(memberEnv.exports.getState().poolKey, "", "stale non-admin poolKey must reset");
  assert.equal(memberEnv.mainEl.querySelector('[aria-label="额度池"]'), null);
  assert.equal(memberEnv.mainEl.querySelectorAll(".card.family").length, 1, "non-admin board must render remaining pool");
  assert.doesNotMatch(memberEnv.mainEl.textContent, /等待成员首次上报|等待添加成员|该家庭没有匹配的额度池/);
});

test("valid group, poolKey, and page are preserved across background refresh for admin and non-admin", () => {
  const manyMembers = Array.from({ length: 28 }, (_, i) => ({
    name: `m${i}@example.com`, label: `成员${i}`, at: NOW, coverage: "complete",
    input: 10 + i, output: 5, cache: 0
  }));
  const makePools = (usedOffset = 0) => [
    {
      name: "Gemini", start: START, reset: RESET, read: NOW, used: 20 + usedOffset, estimate: 1000,
      total: { input: 50, output: 50, cache: 0, unpriced: 0 }, members: manyMembers.slice(0, 2)
    },
    {
      name: "Claude & GPT", start: START, reset: RESET, read: NOW, used: 30 + usedOffset, estimate: 1200,
      total: { input: 200, output: 140, cache: 0, unpriced: 0 }, members: manyMembers
    }
  ];

  // Admin: select group + poolKey + page 1 -> refresh keeps all three when still valid
  const adminEnv = bootFamily({
    reports: [
      baseReport(makePools(0), { group: "晴空家庭" }),
      baseReport(makePools(0), { group: "海风家庭" })
    ]
  }, { now: NOW });
  const famSel = adminEnv.mainEl.querySelector('[aria-label="家庭组"]');
  famSel.value = "海风家庭";
  famSel.onchange();
  const poolSel = adminEnv.mainEl.querySelector('[aria-label="额度池"]');
  poolSel.value = "Claude & GPT";
  poolSel.onchange();
  adminEnv.exports.setView("details");
  const nextBtn = adminEnv.mainEl.querySelectorAll(".pagination-acts button").find(b => b.textContent === "下一页");
  assert.ok(nextBtn && !nextBtn.disabled);
  nextBtn.click();
  assert.equal(adminEnv.exports.getState().page, 1);

  adminEnv.dispatchParentMessage({
    type: "family:report-update",
    fromPoll: true,
    payload: {
      reports: [
        baseReport(makePools(5), { group: "晴空家庭" }),
        baseReport(makePools(5), { group: "海风家庭" })
      ]
    }
  });
  assert.equal(adminEnv.exports.getState().group, "海风家庭");
  assert.equal(adminEnv.exports.getState().poolKey, "Claude & GPT");
  assert.equal(adminEnv.exports.getState().page, 1, "valid filters must not reset pagination on background refresh");

  // Non-admin: valid poolKey is preserved across refresh
  const memberEnv = bootFamily(baseReport(makePools(0)), { now: NOW });
  const mPoolSel = memberEnv.mainEl.querySelector('[aria-label="额度池"]');
  mPoolSel.value = "Claude & GPT";
  mPoolSel.onchange();
  assert.equal(memberEnv.exports.getState().poolKey, "Claude & GPT");

  memberEnv.dispatchParentMessage({
    type: "family:report-update",
    fromPoll: true,
    payload: baseReport(makePools(5))
  });
  assert.equal(memberEnv.exports.getState().poolKey, "Claude & GPT", "valid non-admin poolKey must be preserved on refresh");
});

test("VPS quota refresh state machine and updateRefreshControls cover all 5 branches (cooldown, refreshing, ok, unauthenticated/pending, failure retry)", () => {
  const adminPayload = {
    revision: 12,
    now: NOW,
    reports: [
      {
        group: "晴空家庭",
        owner: "owner@example.invalid",
        now: NOW,
        refreshStatus: { mode: "idle" },
        pools: [{
          name: "Gemini", start: START, reset: RESET, read: NOW, used: 25, estimate: 1000,
          total: { input: 100, output: 150, cache: 0, unpriced: 0 },
          members: []
        }]
      }
    ]
  };
  const env = bootFamily(adminPayload, { now: NOW });
  const getRefreshBtn = () => env.mainEl.querySelector(".btn-refresh-all");
  const getToast = () => env.mainEl.querySelector("#refreshToast");

  assert.ok(getRefreshBtn(), "admin view must render .btn-refresh-all");
  assert.ok(getToast(), "admin view must render #refreshToast");

  // 1. Branch: cooldown -> disables button with countdown, warn toast without retry button
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    cooldown: true,
    cooldownSeconds: 45,
    serverNow: NOW
  });
  assert.equal(getRefreshBtn().disabled, true);
  assert.match(getRefreshBtn().textContent, /冷却中 \(45s\)/);
  assert.equal(getToast().hidden, false);
  assert.equal(getToast().classList.contains("warn"), true);
  assert.equal(getToast().querySelector("button"), null);

  // 2. Branch: refreshing -> disables button with .spinning, schedules short poll
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    refreshing: true,
    message: "VPS 美区出口正在后台串行刷新"
  });
  assert.equal(getRefreshBtn().disabled, true);
  assert.equal(getRefreshBtn().classList.contains("spinning"), true);
  assert.match(getRefreshBtn().textContent, /正在刷新额度/);
  assert.equal(getToast().hidden, false);
  assert.match(getToast().textContent, /后台串行刷新/);
  assert.notEqual(env.exports.getPollState().pollTimer, null, "refreshing branch must schedule short poll");

  // 3. Branch: ok (after cooldown window expires) -> enables button, good toast
  env.advanceTime(46_000);
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    completed: true,
    message: "已同步最新额度"
  });
  assert.equal(getRefreshBtn().disabled, false);
  assert.equal(getRefreshBtn().classList.contains("spinning"), false);
  assert.match(getRefreshBtn().textContent, /刷新全部额度/);
  assert.equal(getToast().hidden, false);
  assert.equal(getToast().classList.contains("good"), true);
  assert.match(getToast().textContent, /已同步最新额度/);
  assert.equal(getToast().querySelector("button"), null);

  // 4a. Branch: unauthenticated -> warn toast without retry button, button stays enabled
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: false,
    unauthenticated: true
  });
  assert.equal(getRefreshBtn().disabled, false);
  assert.equal(getToast().classList.contains("warn"), true);
  assert.match(getToast().textContent, /尚未在 VPS 授权/);
  assert.equal(getToast().querySelector("button"), null);

  // 4b. Branch: pending -> warn toast without retry button
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    pending: true,
    message: "主号授权等待确认"
  });
  assert.equal(getToast().classList.contains("warn"), true);
  assert.match(getToast().textContent, /主号授权等待确认/);
  assert.equal(getToast().querySelector("button"), null);

  // 5. Branch: failure -> warn toast WITH retry button that posts family:refresh on click
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: false,
    message: "刷新失败，请重试"
  });
  assert.equal(getRefreshBtn().disabled, false);
  assert.equal(getToast().classList.contains("warn"), true);
  assert.match(getToast().textContent, /刷新失败/);
  const retryBtn = getToast().querySelector("button");
  assert.ok(retryBtn, "failure branch must render retry button in #refreshToast");
  assert.equal(retryBtn.textContent, "重试");

  const postedBeforeRetry = env.postedMessages.length;
  retryBtn.click();
  assert.equal(retryBtn.disabled, true);
  assert.equal(retryBtn.textContent, "重试中…");
  assert.deepEqual(
    JSON.parse(JSON.stringify(env.postedMessages.slice(postedBeforeRetry).map(m => m.msg))),
    [{ type: "family:refresh" }]
  );
});

test("family:theme synchronizes theme, contrast, and colorblind datasets on documentElement", () => {
  const env = bootFamily(baseReport([]), { now: NOW });
  const rootEl = env.doc.documentElement;

  // Set dark + more contrast + colorblind=1
  env.dispatchParentMessage({ type: "family:theme", theme: "dark", contrast: "more", colorblind: "1" });
  assert.equal(rootEl.dataset.theme, "dark");
  assert.equal(rootEl.dataset.contrast, "more");
  assert.equal(rootEl.dataset.colorblind, "1");

  // Switch to light without contrast/colorblind keys -> preserves existing contrast & colorblind
  env.dispatchParentMessage({ type: "family:theme", theme: "light" });
  assert.equal(rootEl.dataset.theme, "light");
  assert.equal(rootEl.dataset.contrast, "more");
  assert.equal(rootEl.dataset.colorblind, "1");

  // Explicit normal contrast and boolean true colorblind
  env.dispatchParentMessage({ type: "family:theme", theme: "light", contrast: "normal", colorblind: true });
  assert.equal(rootEl.dataset.contrast, "normal");
  assert.equal(rootEl.dataset.colorblind, "1");

  // Invalid / empty values clear datasets
  env.dispatchParentMessage({ type: "family:theme", theme: "auto", contrast: "", colorblind: false });
  assert.equal("theme" in rootEl.dataset, false);
  assert.equal("contrast" in rootEl.dataset, false);
  assert.equal("colorblind" in rootEl.dataset, false);
});

test("top-level members, models, and details views support switching, search filtering, and pagination", () => {
  // Build 27 members across 2 families to exercise details pagination (> pageSize=25) and cross-view filtering
  const membersA = Array.from({ length: 26 }, (_, i) => ({
    name: `m${String(i + 1).padStart(2, "0")}@example.invalid`,
    salutation: i === 0 ? "小林" : `成员${String(i + 1).padStart(2, "0")}`,
    at: NOW - (i + 1) * 60_000,
    coverage: i % 2 === 0 ? "complete" : "partial",
    input: 10 + (26 - i),
    output: 20 + (26 - i),
    cache: 2,
    unpriced: i === 0 ? 3 : 0,
    models: [
      { model: i === 0 ? "claude-opus-4-6" : "gpt-5.4", input: 10 + (26 - i), output: 20 + (26 - i), cache: 2, unpriced: i === 0 ? 3 : 0 }
    ]
  }));
  const membersB = [
    {
      name: "sea-member@example.invalid",
      salutation: "阿澄",
      at: NOW - 120_000,
      coverage: "complete",
      input: 5,
      output: 8,
      cache: 1,
      unpriced: 0,
      models: [{ model: "gemini-2.5-pro", input: 5, output: 8, cache: 1, unpriced: 0 }]
    }
  ];
  const payload = {
    revision: 5,
    now: NOW,
    reports: [
      {
        group: "晴空家庭",
        now: NOW,
        pools: [{
          name: "Claude & GPT", start: START, reset: RESET, read: NOW, used: 60, estimate: 2000,
          total: { input: 300, output: 500, cache: 44, unpriced: 3 },
          members: membersA,
          history: [{ start: START - 168 * HOUR, end: START, input: 10, output: 20, cache: 5, unpriced: 0 }]
        }]
      },
      {
        group: "海风家庭",
        now: NOW,
        pools: [{
          name: "Gemini", start: START, reset: RESET, read: NOW, used: 15, estimate: 500,
          total: { input: 5, output: 8, cache: 1, unpriced: 0 },
          members: membersB,
          history: []
        }]
      }
    ]
  };

  const env = bootFamily(payload, { now: NOW });

  // 1. Switch to models view -> verifies "模型汇总" heading, model bars, unpriced summary, and table rows
  env.exports.setView("models");
  assert.equal(env.exports.getState().view, "models");
  const modelHeadings = env.mainEl.querySelectorAll("h3").map(h => h.textContent);
  assert.ok(modelHeadings.includes("模型汇总"));
  assert.match(env.mainEl.textContent, /claude-opus-4-6/);
  assert.match(env.mainEl.textContent, /gemini-2\.5-pro/);
  assert.match(env.mainEl.textContent, /未定价调用分布/);

  // 2. Switch to members view -> verifies "活跃成员周期详情" & "全部成员汇总表" headings and all 27 summary rows
  env.exports.setView("members");
  assert.equal(env.exports.getState().view, "members");
  const memberHeadings = env.mainEl.querySelectorAll("h3").map(h => h.textContent);
  assert.ok(memberHeadings.includes("活跃成员周期详情"));
  assert.ok(memberHeadings.includes("全部成员汇总表"));
  const memberTableRows = env.mainEl.querySelectorAll("tbody tr");
  assert.equal(memberTableRows.length, 27);

  // 3. Switch to details view -> verifies pagination (pageSize=25 -> 25 rows on page 1, 2 rows on page 2)
  env.exports.setView("details");
  assert.equal(env.exports.getState().view, "details");
  assert.ok(env.mainEl.querySelectorAll("h3").some(h => h.textContent === "用量明细"));
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 25, "page 1 must show first 25 rows");
  assert.match(env.mainEl.querySelector(".pagination").textContent, /第 1–25 条，共 27 条/);

  const page1Btns = env.mainEl.querySelectorAll(".pagination-acts button");
  assert.equal(page1Btns.length, 2);
  assert.equal(page1Btns[0].disabled, true, "上一页 must be disabled on page 1");
  assert.equal(page1Btns[1].disabled, false, "下一页 must be enabled on page 1");

  // Click 下一页 -> page 2 shows remaining 2 rows
  page1Btns[1].click();
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 2, "page 2 must show remaining 2 rows");
  assert.match(env.mainEl.querySelector(".pagination").textContent, /第 26–27 条，共 27 条/);
  const page2Btns = env.mainEl.querySelectorAll(".pagination-acts button");
  assert.equal(page2Btns[0].disabled, false, "上一页 must be enabled on page 2");
  assert.equal(page2Btns[1].disabled, true, "下一页 must be disabled on last page");

  // Search filter in details view resets pagination to page 0 and matches by name/group
  const searchBox = env.mainEl.querySelectorAll("input").find(i => i.type === "search");
  assert.ok(searchBox, "details view must render search input");
  searchBox.value = "阿澄";
  searchBox.oninput();
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 1);
  assert.match(env.mainEl.querySelector("tbody tr").textContent, /阿澄/);
  assert.match(env.mainEl.querySelector(".pagination").textContent, /第 1–1 条，共 1 条/);

  // Clear search and switch cycle range to "past" -> shows archived history row ("家庭合计")
  searchBox.value = "";
  searchBox.oninput();
  const selects = env.mainEl.querySelectorAll("select");
  const periodSelect = selects.find(s => s.getAttribute("aria-label") === "周期");
  const statusSelect = selects.find(s => s.getAttribute("aria-label") === "状态");
  assert.ok(periodSelect && statusSelect);
  periodSelect.value = "past";
  periodSelect.onchange();
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 1);
  assert.match(env.mainEl.querySelector("tbody tr").textContent, /家庭合计/);

  // Back to current + filter by partial status -> 13 partial members
  periodSelect.value = "current";
  periodSelect.onchange();
  statusSelect.value = "partial";
  statusSelect.onchange();
  assert.equal(env.mainEl.querySelectorAll("tbody tr").length, 13);
});

test("card-level single-family refresh dispatches family parameter, isolates running state, and works with 0 pools", () => {
  const serverNow = NOW;
  const payload = cooldownAdminPayload(serverNow, 0);
  payload.reports[0].group = "Family-A";
  payload.reports[0].owner = "owner-a@example.com";
  payload.reports.push(
    {
      ...payload.reports[0],
      group: "Family-B",
      owner: "owner-b@example.com",
      refreshStatus: {
        mode: "live-agy",
        source: "vps-gcp-agy",
        egress: "us-west-1",
        updatedAt: serverNow - 60_000,
        cooldownUntil: 0
      }
    },
    {
      ...payload.reports[0],
      group: "Family-New",
      owner: "owner-new@example.com",
      pools: [],
      refreshStatus: {
        mode: "live-agy",
        source: "vps-gcp-agy",
        egress: "us-west-1",
        updatedAt: 0,
        cooldownUntil: 0
      }
    },
    {
      ...payload.reports[0],
      group: "Family-Unbound",
      owner: "",
      refreshStatus: null
    }
  );

  const env = bootFamily(payload, { initialNow: serverNow });
  const cardBtns = env.mainEl.querySelectorAll('[data-family-refresh-btn="1"]');
  assert.equal(cardBtns.length, 3, "only bound families (including 0-pool Family-New) render card refresh buttons");
  assert.deepEqual(
    cardBtns.map(b => b.getAttribute("data-group")),
    ["Family-A", "Family-B", "Family-New"]
  );

  // Click Family-A card refresh button -> sends family: "Family-A", disables only Family-A
  cardBtns[0].click();
  const refreshMsgs = () => env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas");
  assert.equal(refreshMsgs().length, 1);
  assert.deepEqual({ ...refreshMsgs()[0].msg }, { type: "family:refresh-quotas", family: "Family-A" });
  assert.equal(cardBtns[0].disabled, true, "Family-A card button must be disabled while refreshing");
  assert.equal(cardBtns[0].querySelector("span").textContent, "刷新中…");
  assert.equal(cardBtns[1].disabled, false, "Family-B card button must stay enabled while Family-A refreshes");
  assert.equal(cardBtns[2].disabled, false, "Family-New (0 pools) card button must stay enabled");

  // Bridge confirms Family-A queued -> Family-B and Family-New remain clickable
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    family: "Family-A",
    refreshing: true,
    queuedFamilies: ["Family-A"],
    serverTimeMs: serverNow,
    message: "Family-A 正在后台优先刷新"
  });
  assert.equal(cardBtns[0].disabled, true);
  assert.equal(cardBtns[1].disabled, false);

  // Click Family-New (pools.length === 0) to trigger initial sync
  cardBtns[2].click();
  assert.equal(refreshMsgs().length, 2);
  assert.deepEqual({ ...refreshMsgs()[1].msg }, { type: "family:refresh-quotas", family: "Family-New" });
  assert.equal(cardBtns[2].disabled, true);

  // Poll report arrives showing Family-A completed -> Family-A recovers while Family-New is still in-flight
  const updated = JSON.parse(JSON.stringify(payload));
  updated.serverTimeMs = serverNow + 4_000;
  updated.reports[0].refreshStatus.refreshing = false;
  updated.reports[0].refreshStatus.updatedAt = serverNow + 4_000;
  env.dispatchParentMessage({ type: "family:report-update", payload: updated, fromPoll: true });
  const afterPollBtns = env.mainEl.querySelectorAll('[data-family-refresh-btn="1"]');
  assert.equal(afterPollBtns[0].disabled, false, "Family-A recovers once poll reports non-refreshing");
  assert.equal(afterPollBtns[0].querySelector("span").textContent, "刷新额度");
  assert.equal(afterPollBtns[2].disabled, true, "in-flight Family-New remains disabled until result arrives");
});

test("top toolbar refresh button follows famSel single-family filter and restores full refresh on all-families", () => {
  const serverNow = NOW;
  const payload = cooldownAdminPayload(serverNow, serverNow + 5_000);
  payload.reports[0].group = "Family-A";
  payload.reports[0].owner = "owner-a@example.com";
  payload.reports.push({
    ...payload.reports[0],
    group: "Family-B",
    owner: "owner-b@example.com",
    refreshStatus: {
      mode: "live-agy",
      source: "vps-gcp-agy",
      egress: "us-west-1",
      updatedAt: serverNow - 60_000,
      cooldownUntil: 0
    }
  });

  const env = bootFamily(payload, { initialNow: serverNow });
  const topBtn = () => env.mainEl.querySelector(".btn-refresh-all");
  const famSel = () => env.mainEl.querySelectorAll(".ctrl-select").find(s => s.getAttribute("aria-label") === "家庭组");

  // All-families view: Family-B is not in cooldown -> top button enabled with "刷新全部额度"
  assert.equal(topBtn().disabled, false);
  assert.equal(topBtn().querySelector("span").textContent, "刷新全部额度");

  // Filter to Family-A (in 5s cooldown) -> top button shows Family-A's cooldown and is disabled
  famSel().value = "Family-A";
  famSel().onchange();
  assert.equal(topBtn().disabled, true, "top button must reflect selected Family-A cooldown");
  assert.equal(topBtn().querySelector("span").textContent, "冷却中 (5s)");

  // Filter to Family-B (no cooldown) -> top button shows "刷新当前家庭" and sends family: "Family-B"
  famSel().value = "Family-B";
  famSel().onchange();
  assert.equal(topBtn().disabled, false);
  assert.equal(topBtn().querySelector("span").textContent, "刷新当前家庭");
  topBtn().click();
  let msgs = env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas");
  assert.equal(msgs.length, 1);
  assert.deepEqual({ ...msgs[0].msg }, { type: "family:refresh-quotas", family: "Family-B" });

  // Complete Family-B refresh, switch back to All Families -> label restores to "刷新全部额度" and omits family
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    family: "Family-B",
    completed: true,
    serverTimeMs: serverNow
  });
  famSel().value = "";
  famSel().onchange();
  assert.equal(topBtn().disabled, false);
  assert.equal(topBtn().querySelector("span").textContent, "刷新全部额度");
  topBtn().click();
  msgs = env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas");
  assert.equal(msgs.length, 2);
  assert.deepEqual({ ...msgs[1].msg }, { type: "family:refresh-quotas" });
  assert.equal("family" in msgs[1].msg, false, "all-families refresh must omit family field");
});

test("single-family cooldown result isolates cooldown to target family without polluting activeCooldownUntil or other families", () => {
  const serverNow = NOW;
  const payload = cooldownAdminPayload(serverNow, 0);
  payload.reports[0].group = "Family-A";
  payload.reports[0].owner = "owner-a@example.com";
  payload.reports.push({
    ...payload.reports[0],
    group: "Family-B",
    owner: "owner-b@example.com",
    refreshStatus: {
      mode: "live-agy",
      source: "vps-gcp-agy",
      egress: "us-west-1",
      updatedAt: serverNow - 60_000,
      cooldownUntil: 0
    }
  });

  const env = bootFamily(payload, { initialNow: serverNow });
  const getCardBtn = grp => env.mainEl.querySelectorAll('[data-family-refresh-btn="1"]').find(b => b.getAttribute("data-group") === grp);
  const getBadge = grp => env.mainEl.querySelectorAll('[data-vps-refresh-badge="1"]').find(b => b.getAttribute("data-group") === grp);

  // Trigger single-family cooldown for Family-A (4s)
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    family: "Family-A",
    cooldown: true,
    cooldownUntil: serverNow + 4_000,
    cooldownSeconds: 4,
    serverTimeMs: serverNow
  });

  // Global activeCooldownUntil must remain 0; Family-B must remain untouched and clickable
  assert.equal(env.exports.getCooldownState().activeCooldownUntil, 0, "single-family cooldown must NOT pollute activeCooldownUntil");
  assert.equal(env.exports.getState().reports[1].refreshStatus.cooldownUntil, 0, "Family-B cooldownUntil must remain 0");
  assert.equal(getCardBtn("Family-A").disabled, true);
  assert.equal(getCardBtn("Family-A").querySelector("span").textContent, "冷却中 (4s)");
  assert.match(getBadge("Family-A").title, /当前防风控冷却剩余 4s/);
  assert.equal(getCardBtn("Family-B").disabled, false, "Family-B must remain clickable while Family-A is in cooldown");
  assert.doesNotMatch(getBadge("Family-B").title, /当前防风控冷却剩余/);
  assert.equal(env.mainEl.querySelector(".btn-refresh-all").disabled, false, "top button stays enabled in all-families view");
  assert.equal(env.activeIntervals().length, 1, "exactly one cooldown timer for Family-A");

  // Click Family-B immediately -> dispatches Family-B refresh without being blocked by Family-A
  getCardBtn("Family-B").click();
  const refreshMsgs = env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas");
  assert.equal(refreshMsgs.length, 1);
  assert.deepEqual({ ...refreshMsgs[0].msg }, { type: "family:refresh-quotas", family: "Family-B" });

  // Family-B also enters 2s cooldown -> still only ONE timer ticks both cards and badges
  env.dispatchParentMessage({
    type: "family:refresh-quotas-result",
    ok: true,
    family: "Family-B",
    cooldown: true,
    cooldownUntil: serverNow + 2_000,
    cooldownSeconds: 2,
    serverTimeMs: serverNow
  });
  assert.equal(env.activeIntervals().length, 1, "multi-family cooldowns must share a single 1s interval");
  assert.equal(getCardBtn("Family-B").disabled, true);
  assert.equal(getCardBtn("Family-B").querySelector("span").textContent, "冷却中 (2s)");

  // Advance 2s: Family-B recovers while Family-A still has 2s remaining
  env.advanceTime(2_000);
  assert.equal(getCardBtn("Family-B").disabled, false, "Family-B must recover at 0s");
  assert.equal(getCardBtn("Family-B").querySelector("span").textContent, "刷新额度");
  assert.equal(getCardBtn("Family-A").disabled, true);
  assert.equal(getCardBtn("Family-A").querySelector("span").textContent, "冷却中 (2s)");
  assert.equal(env.activeIntervals().length, 1);

  // Hide document -> single timer pauses
  env.setVisibility("hidden");
  assert.equal(env.activeIntervals().length, 0, "timer must pause when hidden");
  env.advanceTime(3_000);
  env.setVisibility("visible");

  // Return visible after Family-A expired -> both recovered, 0 timers, 0 auto-refreshes
  assert.equal(getCardBtn("Family-A").disabled, false);
  assert.equal(getCardBtn("Family-A").querySelector("span").textContent, "刷新额度");
  assert.equal(env.activeIntervals().length, 0);
  assert.equal(
    env.postedMessages.filter(m => m.msg?.type === "family:refresh-quotas").length,
    1,
    "cooldown expiry must NEVER auto-trigger family:refresh-quotas"
  );
});

test("presence decoupling: zero-usage evidence badge, heartbeat bar vs area chart separation, and permanent presence indicators without innerHTML", () => {
  const twoMinAgo = NOW - 2 * 60_000;
  const threeHrsAgo = NOW - 3 * HOUR;
  const payload = baseReport([{
    name: "Gemini",
    start: START,
    reset: RESET,
    read: NOW,
    used: 24,
    estimate: 1000,
    total: { input: 100, output: 140, cache: 0, unpriced: 0 },
    observations: [
      { at: START + HOUR, used: 5, usd: 50 },
      { at: NOW - 30 * 60_000, used: 24, usd: 240 }
    ],
    members: [
      {
        name: "active@example.invalid",
        alias: "活跃成员",
        at: NOW - 30 * 60_000,
        coverage: "complete",
        input: 100,
        output: 140,
        cache: 0,
        client: "agy-usage 0.4.20",
        online: false,
        clientState: "offline",
        lastSeen: threeHrsAgo,
        timeline: [
          { at: START + HOUR, usd: 50, deltaUsd: 50 },
          { at: NOW - 30 * 60_000, usd: 240, deltaUsd: 190 }
        ]
      },
      {
        name: "zero-ev@example.invalid",
        alias: "零消费待核验",
        at: 0,
        coverage: "waiting",
        input: 0,
        output: 0,
        cache: 0,
        client: "agy-usage 0.4.20",
        online: true,
        clientState: "evidence",
        lastSeen: twoMinAgo,
        devices: [{
          deviceId: "dev-zero-1",
          label: "Win-Desktop",
          client: "agy-usage",
          version: "0.4.20",
          online: true,
          state: "evidence",
          lastSeen: twoMinAgo,
          usd: 0
        }]
      }
    ]
  }], { now: NOW });

  const env = bootFamily(payload, { now: NOW });

  // Case A: zero-usage evidence member renders "无可核验调用" warn badge in exempt/passive row
  const exemptRows = env.mainEl.querySelectorAll(".mem-exempt-row");
  assert.equal(exemptRows.length, 1, "zero-usage member must render in passive/exempt row");
  const evBadge = exemptRows[0].querySelectorAll(".usage-source").find(el => el.textContent === "无可核验调用");
  assert.ok(evBadge, "zero-usage evidence member must render 无可核验调用 badge");
  assert.ok(evBadge.className.includes("warn"), "evidence badge must have warn tone");

  // Case B: heartbeat bar includes both active & zero-usage online members while area chart legend/series only includes active member
  const hbStrip = env.mainEl.querySelector(".heartbeat-strip");
  assert.ok(hbStrip, "heartbeat strip must render");
  assert.match(hbStrip.querySelector(".heartbeat-head").textContent, /成员采样心跳/, "heartbeat header must reflect multi-member visibility including zero-usage online member");
  const hbSvg = hbStrip.querySelector(".heartbeat-svg");
  assert.ok(hbSvg, "heartbeat SVG must render");
  const coloredRects = hbSvg.querySelectorAll("rect").filter(r => r.getAttribute("fill") && r.getAttribute("fill") !== "var(--fg)" && r.getAttribute("fill") !== "var(--tone-5)");
  const distinctColors = new Set(coloredRects.map(r => r.getAttribute("fill")));
  assert.equal(distinctColors.size, 2, "heartbeat strip must render colored pulses for both consumption member and zero-usage online member");
  // Area chart legend must NOT include zero-usage member
  const trendLegend = env.mainEl.querySelector(".trend-legend");
  if (trendLegend) {
    assert.doesNotMatch(trendLegend.textContent, /零消费待核验/, "area chart legend must exclude zero-usage member");
  }

  // Case C: permanent presence dots & relative time in both active panel and exempt row without relying on title hover or innerHTML
  const activePanels = env.mainEl.querySelectorAll(".mem-panel");
  assert.equal(activePanels.length, 1);
  const activePresence = activePanels[0].querySelector(".presence-inline");
  assert.ok(activePresence, "active member panel must permanently render .presence-inline");
  assert.ok(activePresence.querySelector(".presence-dot.offline"), "offline active member must render gray .presence-dot.offline");
  assert.match(activePresence.textContent, /离线.*3小时前/, "active member presence must show permanent offline status and 3小时前");

  const exemptPresence = exemptRows[0].querySelector(".presence-inline");
  assert.ok(exemptPresence, "passive/zero-usage member row must permanently render .presence-inline");
  assert.ok(exemptPresence.querySelector(".presence-dot.online"), "online zero-usage member must render green .presence-dot.online");
  assert.match(exemptPresence.textContent, /在线.*2分钟前/, "passive member presence must show permanent online status and 2分钟前");

  // Verify no innerHTML is used in renderMemberPresence
  const htmlSrc = fs.readFileSync(path.join(__dirname, "../family.html"), "utf8");
  const presFn = htmlSrc.slice(htmlSrc.indexOf("function renderMemberPresence"), htmlSrc.indexOf("function memberColorKey"));
  assert.equal(presFn.includes("innerHTML"), false, "renderMemberPresence must not use innerHTML");
});

test("family.html heartbeat scales stage height across 1/2/4/6/8 members, locks per-member Y lanes, renders independent obs ticks, and highlights hovered lane", () => {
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
        at: tEnd,
        coverage: "complete",
        input: total * 0.4,
        output: total * 0.6,
        cache: 0,
        timeline
      };
    });
    const pool = {
      name: "Claude",
      start: t0,
      reset: RESET,
      read: tEnd,
      used: 55,
      observations: [
        { at: t0, used: 5, usd: 10 },
        { at: tConcurrent, used: 20, usd: 40 },
        { at: tObsOnly, used: 40, usd: 80 },
        { at: tEnd, used: 55, usd: 110 }
      ],
      members
    };

    const env = bootFamily(baseReport([pool]));
    const hbStage = env.mainEl.querySelector(".heartbeat-stage");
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

    // Lane guides + obs band guide + baseline + hoverLaneLine = count + 3 <line> elements
    const lines = hbSvg.querySelectorAll("line");
    assert.equal(lines.length, count + 3, `expected ${count + 3} <line> elements (guides + baseline + hoverLaneLine) for ${count} members`);

    const rects = hbSvg.querySelectorAll("rect");
    // Filter out hoverRect (fill === var(--fg)) and obs ticks (fill === var(--tone-5))
    const obsRects = rects.filter(r => r.getAttribute("fill") === "var(--tone-5)");
    const memberRects = rects.filter(r => r.getAttribute("fill") !== "var(--fg)" && r.getAttribute("fill") !== "var(--tone-5)");

    // Every strong member rect must be >= 4px tall
    assert.ok(memberRects.length >= count, `expected at least ${count} member rects, got ${memberRects.length}`);
    for (const r of memberRects) {
      assert.ok(Number(r.getAttribute("height")) >= 4, `member rect height must be >= 4px for ${count} members, got ${r.getAttribute("height")}`);
    }

    // Same member across concurrent bin (tConcurrent) and solo/2-member bin (tSolo) must share identical Y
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
    const firstMemberConcurrentY = concurrentBin[0].getAttribute("y");
    const firstMemberSoloY = soloBin[0].getAttribute("y");
    assert.equal(firstMemberSoloY, firstMemberConcurrentY, `member 1 Y must remain identical across concurrency changes (${count} members)`);
    if (count > 1) {
      const lastMemberConcurrentY = concurrentBin[count - 1].getAttribute("y");
      const lastMemberSoloY = soloBin[soloBin.length - 1].getAttribute("y");
      assert.equal(lastMemberSoloY, lastMemberConcurrentY, `member ${count} Y must remain identical across concurrency changes`);
    }

    // Observation ticks must render at bottom band with opacity 0.72 in BOTH member-active (tConcurrent) AND member-empty (tObsOnly) bins
    assert.ok(obsRects.length >= 4, `expected obs ticks in both active and empty bins for ${count} members, got ${obsRects.length}`);
    const concurrentX = concurrentBin[0].getAttribute("x");
    assert.ok(obsRects.some(r => r.getAttribute("x") === concurrentX), `obs tick must render independently in member-active bin (${count} members)`);
    for (const r of obsRects) {
      assert.equal(r.getAttribute("opacity"), "0.72");
      assert.equal(Number(r.getAttribute("y")), wantH - 6);
      assert.equal(Number(r.getAttribute("height")), 4);
    }

    // Lane-aware hover on 4-member case: hovering lane 0 vs lane 2 highlights matching tooltip item
    if (count === 4) {
      hbStage.clientHeight = wantH;
      const clientX = Number(concurrentX) + 1;
      // Lane 0 center: padTop(2) + 0*(5+2) + 2.5 = 4.5
      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: 4.5 });
      const hbTip = env.doc.querySelector(".heartbeat-tip");
      assert.ok(hbTip && !hbTip.hidden, "heartbeat tip must be visible on hover");
      const items0 = hbTip.querySelectorAll(".heartbeat-tip-item");
      assert.equal(items0.length, 4, "tooltip must keep all 4 active members");
      const hovered0 = items0.filter(el => el.classList.contains("is-hovered"));
      assert.equal(hovered0.length, 1);
      assert.ok(hovered0[0].textContent.includes("成员1"), `expected 成员1 highlighted, got ${hovered0[0].textContent}`);
      assert.match(hbTip.textContent, /含系统观测采样/);

      // Lane 2 center: padTop(2) + 2*(5+2) + 2.5 = 18.5
      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: 18.5 });
      const items2 = hbTip.querySelectorAll(".heartbeat-tip-item");
      const hovered2 = items2.filter(el => el.classList.contains("is-hovered"));
      assert.equal(hovered2.length, 1);
      assert.ok(hovered2[0].textContent.includes("成员3"), `expected 成员3 highlighted, got ${hovered2[0].textContent}`);

      // Obs band center: wantH - 6 + 2 = 32
      hbStage.onpointermove({ pointerType: "mouse", clientX, clientY: wantH - 4 });
      const obsNotes = hbTip.querySelectorAll(".heartbeat-tip-empty");
      assert.ok(obsNotes.some(el => el.classList.contains("is-hovered")), "hovering observation band must highlight observation note");

      // Keyboard navigation does not lock a specific member lane
      hbStage.onkeydown({ key: "ArrowRight", preventDefault() {} });
      const hoveredKey = hbTip.querySelectorAll(".heartbeat-tip-item").filter(el => el.classList.contains("is-hovered"));
      assert.equal(hoveredKey.length, 0, "keyboard navigation must not highlight a single member lane");
    }
  }
});

