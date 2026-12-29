// Pure-Node regression suite verifying admin family.html diagnostic & local sync dictionary parity.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const familyHtmlPath = path.resolve(__dirname, "../family.html");
const familyHtml = fs.readFileSync(familyHtmlPath, "utf8");

function extractInlineScript(html) {
  const match = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(match, "internal/gui/family.html must contain an inline <script>");
  return match[1];
}

class MiniElement {
  constructor(tagName) {
    this.tagName = String(tagName || "div").toUpperCase();
    this.children = [];
    this.childNodes = this.children;
    this.parentNode = null;
    this.attributes = new Map();
    this.dataset = {};
    this.style = { setProperty() {}, getPropertyValue() { return ""; }, removeProperty() {} };
    this.classList = { add() {}, remove() {}, contains() { return false; }, toggle() { return false; } };
    this._text = "";
    this.id = "";
    this.className = "";
    this.title = "";
    this.hidden = false;
  }
  get textContent() {
    if (!this.children.length) return this._text;
    return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join("");
  }
  set textContent(v) {
    this.children.length = 0;
    this._text = v === null || v === undefined ? "" : String(v);
  }
  append(...nodes) {
    if (this._text && nodes.length) { this.children.push(this._text); this._text = ""; }
    for (const n of nodes) {
      if (n === null || n === undefined) continue;
      if (typeof n === "string" || typeof n === "number") this.children.push(String(n));
      else { n.parentNode = this; this.children.push(n); }
    }
  }
  appendChild(n) { this.append(n); return n; }
  replaceChildren(...nodes) {
    this.children.length = 0;
    this._text = "";
    this.append(...nodes);
  }
  remove() {}
  setAttribute(k, v) {
    this.attributes.set(k, String(v));
    if (k === "id") this.id = String(v);
    if (k === "class") this.className = String(v);
    if (k === "title") this.title = String(v);
  }
  getAttribute(k) { return this.attributes.get(k) || null; }
  addEventListener() {}
  removeEventListener() {}
  querySelector() { return null; }
  querySelectorAll() { return []; }
}

function loadFamilyDiagHelpers() {
  const doc = {
    hidden: false,
    documentElement: new MiniElement("html"),
    head: new MiniElement("head"),
    body: new MiniElement("body"),
    createElement: tag => new MiniElement(tag),
    createElementNS: (_ns, tag) => new MiniElement(tag),
    createTextNode: text => String(text ?? ""),
    getElementById(id) { return id === "root" ? rootEl : null; },
    querySelector(sel) { return (sel === "#root" || sel === "main") ? rootEl : null; },
    querySelectorAll() { return []; },
    addEventListener() {},
    removeEventListener() {}
  };
  const rootEl = new MiniElement("main");
  rootEl.id = "root";
  doc.body.append(rootEl);
  doc.documentElement.append(doc.head, doc.body);

  const sandbox = {
    console,
    Math, Date, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error,
    TypeError, RangeError, Infinity, NaN, isFinite, isNaN, parseFloat, parseInt,
    encodeURIComponent, decodeURIComponent, Intl,
    queueMicrotask,
    performance: { now: () => Date.now() },
    document: doc,
    parent: { postMessage() {} },
    navigator: {},
    location: { hash: "", href: "http://127.0.0.1/", hostname: "127.0.0.1" },
    scrollX: 0,
    scrollY: 0,
    innerWidth: 1280,
    innerHeight: 800,
    scrollTo() {},
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    addEventListener() {},
    removeEventListener() {},
    setTimeout: () => 1,
    clearTimeout() {},
    requestAnimationFrame: () => 1,
    cancelAnimationFrame() {},
    __REPORT__: { group: "测试家庭", now: Date.UTC(2026, 11, 20, 10, 0, 0), pools: [] }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;

  const ctx = vm.createContext(sandbox);
  const scriptSource = extractInlineScript(familyHtml);
  const exportsHook = `
;globalThis.__diagParityExports = {
  classifyClientDiag,
  resolveLocalSyncText,
  summarizeMemberDeviceDiags,
  populateLocalSlotsStrip,
  setLocalStatus: s => { localStatus = s; }
};`;
  new vm.Script(scriptSource + exportsHook, { filename: "internal/gui/family.html" }).runInContext(ctx);
  return { doc, exports: sandbox.__diagParityExports };
}

test("classifyClientDiag('refresh') classifies refresh failure as warn with 额度刷新失败 semantics", () => {
  const { exports } = loadFamilyDiagHelpers();
  const diag = exports.classifyClientDiag("refresh");

  assert.equal(diag.group, "warn");
  assert.equal(diag.tone, "warn");
  assert.equal(diag.rank, 2);
  assert.equal(diag.abnormal, true);
  assert.match(diag.short, /额度刷新失败/);
  assert.doesNotMatch(diag.short, /^刷新中$/);
  assert.match(diag.detail, /刷新失败/);

  const summary = exports.summarizeMemberDeviceDiags({
    devices: [{ deviceId: "dev-1", label: "Workstation", state: "refresh", online: true }]
  });
  assert.equal(summary.grouped.warn.length, 1);
  assert.equal(summary.grouped.info.length, 0);
  assert.equal(summary.abnormal.length, 1);
  assert.equal(summary.abnormal[0].diag.short, diag.short);
});

test("resolveLocalSyncText('denied') returns non-empty Chinese text and renders in local slots strip", () => {
  const { doc, exports } = loadFamilyDiagHelpers();
  const deniedLabel = exports.resolveLocalSyncText("denied");

  assert.equal(typeof deniedLabel, "string");
  assert.ok(deniedLabel.trim().length > 0, "resolveLocalSyncText('denied') must not be empty");
  assert.match(deniedLabel, /[\u4e00-\u9fff]/, "resolveLocalSyncText('denied') must be Chinese text");
  assert.equal(exports.resolveLocalSyncText("refresh"), "额度刷新失败");

  exports.setLocalStatus({
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: false,
    matched: true,
    slotCount: 1,
    slots: [
      {
        binding: "b".repeat(64),
        code: "9988776655443322",
        state: "revoked",
        active: false,
        matched: true,
        sync: { state: "denied" }
      }
    ]
  });
  const strip = doc.createElement("div");
  exports.populateLocalSlotsStrip(strip);
  assert.ok(strip.textContent.includes(deniedLabel), `expected strip to render '${deniedLabel}', got: ${strip.textContent}`);
});

test("classifyClientDiag and resolveLocalSyncText handle restart-required and reported without unknown anomaly fallback", () => {
  const { doc, exports } = loadFamilyDiagHelpers();

  const restartDiag = exports.classifyClientDiag("restart-required");
  assert.equal(restartDiag.group, "info");
  assert.equal(restartDiag.tone, "accent");
  assert.equal(restartDiag.rank, 1);
  assert.equal(restartDiag.abnormal, true);
  assert.doesNotMatch(restartDiag.short, /状态异常/);
  assert.match(restartDiag.short, /待重启/);
  assert.match(restartDiag.detail, /Antigravity|MCP/);

  const reportedDiag = exports.classifyClientDiag("reported");
  assert.equal(reportedDiag.group, "normal");
  assert.equal(reportedDiag.tone, "");
  assert.equal(reportedDiag.rank, 0);
  assert.equal(reportedDiag.abnormal, false);
  assert.doesNotMatch(reportedDiag.short, /状态异常/);
  assert.match(reportedDiag.short, /历史归档/);
  assert.match(reportedDiag.detail, /历史归档/);

  const summary = exports.summarizeMemberDeviceDiags({
    devices: [
      { deviceId: "dev-restart", label: "MacBook", state: "restart-required", online: true },
      { deviceId: "dev-archived", label: "OldPC", state: "reported", online: false }
    ]
  });
  assert.equal(summary.grouped.danger.length, 0);
  assert.equal(summary.grouped.warn.length, 0);
  assert.equal(summary.grouped.info.length, 1);
  assert.equal(summary.grouped.info[0].d.deviceId, "dev-restart");
  assert.equal(summary.abnormal.length, 1);

  const restartSyncLabel = exports.resolveLocalSyncText("restart-required");
  const reportedSyncLabel = exports.resolveLocalSyncText("reported");
  assert.equal(restartSyncLabel, "待重启生效");
  assert.equal(reportedSyncLabel, "历史归档");

  exports.setLocalStatus({
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: false,
    matched: true,
    slotCount: 2,
    slots: [
      {
        binding: "c".repeat(64),
        code: "1122334455667788",
        state: "active",
        active: true,
        matched: true,
        sync: { state: "restart-required" }
      },
      {
        binding: "d".repeat(64),
        code: "8877665544332211",
        state: "revoked",
        active: false,
        matched: true,
        sync: { state: "reported" }
      }
    ]
  });
  const strip = doc.createElement("div");
  exports.populateLocalSlotsStrip(strip);
  assert.ok(strip.textContent.includes(restartSyncLabel), `expected strip to render '${restartSyncLabel}', got: ${strip.textContent}`);
  assert.ok(strip.textContent.includes(reportedSyncLabel), `expected strip to render '${reportedSyncLabel}', got: ${strip.textContent}`);
});

