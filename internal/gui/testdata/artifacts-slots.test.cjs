// Zero-external-dependency unit regression suite for internal/gui/assets/plugins/library/artifacts.js.
// Loads the complete artifacts.js into a controlled vm sandbox (no source slicing).
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const artifactsPath = path.join(__dirname, "../assets/plugins/library/artifacts.js");
const artifactsSource = fs.readFileSync(artifactsPath, "utf8");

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
  constructor(tagName, ownerDocument) {
    this.tagName = String(tagName || "div").toUpperCase();
    this.nodeName = this.tagName;
    this.ownerDocument = ownerDocument;
    this.children = [];
    this.childNodes = this.children;
    this.parentNode = null;
    this.parentElement = null;
    this.attributes = new Map();
    this.dataset = {};
    this.style = {};
    this.classList = new FakeClassList(this);
    this._text = "";
    this.hidden = false;
    this.disabled = false;
    this.open = false;
    this.checked = false;
    this.value = "";
    this.name = "";
    this.type = "";
    this.id = "";
    this.className = "";
    this.title = "";
    this.placeholder = "";
    this.tabIndex = 0;
    this._srcdoc = "";
    this._listeners = new Map();
    this.onclick = null;
    this.onchange = null;
    this.oninput = null;
    this.onsubmit = null;
    this.ontoggle = null;
    this.onkeydown = null;
    this.onclose = null;
    this.elements = {};
    this.validity = { valid: true };
    if (this.tagName === "IFRAME") {
      this._posted = [];
      this.contentWindow = {
        postMessage: (msg, targetOrigin) => {
          this._posted.push({ msg, targetOrigin });
        }
      };
    }
  }

  get srcdoc() { return this._srcdoc; }
  set srcdoc(val) {
    this._srcdoc = String(val ?? "");
    this.attributes.set("srcdoc", this._srcdoc);
  }

  get isConnected() {
    let cur = this;
    while (cur) {
      if (cur === this.ownerDocument?.documentElement || cur === this.ownerDocument?.body) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  get textContent() {
    if (!this.children.length) return this._text;
    return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join("");
  }

  set textContent(val) {
    this.children.length = 0;
    this._text = val === null || val === undefined ? "" : String(val);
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

  insertBefore(node, refNode) {
    if (this._text) {
      this.children.push(this._text);
      this._text = "";
    }
    const [norm] = this._normalize([node]);
    if (norm === undefined) return node;
    if (!refNode) {
      this.children.push(norm);
      return node;
    }
    const idx = this.children.indexOf(refNode);
    if (idx < 0) this.children.push(norm);
    else this.children.splice(idx, 0, norm);
    return node;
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
    if (k === "name") this.name = val;
    if (k === "type") this.type = val;
    if (k === "title") this.title = val;
    if (k === "placeholder") this.placeholder = val;
    if (k.startsWith("data-")) {
      const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[camel] = val;
    }
  }

  getAttribute(k) {
    if (k === "id") return this.id || null;
    if (k === "class") return this.className || null;
    if (k === "name") return this.name || null;
    if (k === "type") return this.type || null;
    if (k === "placeholder") return this.placeholder || null;
    return this.attributes.has(k) ? this.attributes.get(k) : null;
  }

  addEventListener(type, fn) {
    if (!this._listeners.has(type)) this._listeners.set(type, new Set());
    this._listeners.get(type).add(fn);
  }

  removeEventListener(type, fn) {
    this._listeners.get(type)?.delete(fn);
  }

  reset() {}
  focus() {}
  select() {}
  setSelectionRange() {}
  showModal() { this.open = true; }
  close() { this.open = false; if (typeof this.onclose === "function") this.onclose(); }
  scrollIntoView() {}
  reportValidity() { return true; }
  getBoundingClientRect() { return { left: 0, top: 0, right: 800, bottom: 600, width: 800, height: 600 }; }

  _matchesCompound(sel) {
    let s = sel.trim();
    if (!s) return false;
    // Extract [attr] or [attr=val] constraints
    const attrs = [];
    s = s.replace(/\[([^=\]]+)(?:=["']?([^"'\]]*)["']?)?\]/g, (_, k, v) => {
      attrs.push([k.trim(), v]);
      return "";
    });
    for (const [k, v] of attrs) {
      const actual = this.getAttribute(k);
      if (v === undefined) {
        if (actual === null) return false;
      } else if (actual !== v) {
        return false;
      }
    }
    // Extract #id
    const idMatch = s.match(/#([a-zA-Z0-9_-]+)/);
    if (idMatch) {
      if (this.id !== idMatch[1]) return false;
      s = s.replace(idMatch[0], "");
    }
    // Extract .classes
    const classes = [];
    s = s.replace(/\.([a-zA-Z0-9_-]+)/g, (_, cls) => {
      classes.push(cls);
      return "";
    });
    for (const cls of classes) {
      if (!this.classList.contains(cls)) return false;
    }
    // Remaining tag name
    s = s.trim();
    if (s && this.tagName !== s.toUpperCase()) return false;
    return true;
  }

  closest(selector) {
    const groups = String(selector || "").split(",").map(s => s.trim()).filter(Boolean);
    let cur = this;
    while (cur && cur instanceof FakeElement) {
      if (groups.some(g => cur._matchesCompound(g))) return cur;
      cur = cur.parentNode;
    }
    return null;
  }

  querySelectorAll(selector) {
    const groups = selector.split(",").map(s => s.trim()).filter(Boolean);
    const results = [];
    const matchChain = (node, tokens) => {
      if (!node._matchesCompound(tokens[tokens.length - 1])) return false;
      if (tokens.length === 1) return true;
      let cur = node;
      for (let i = tokens.length - 2; i >= 0; i--) {
        if (tokens[i] === ">") {
          const parentTok = tokens[i - 1];
          i--;
          if (!cur.parentNode || !(cur.parentNode instanceof FakeElement) || !cur.parentNode._matchesCompound(parentTok)) {
            return false;
          }
          cur = cur.parentNode;
        } else {
          let p = cur.parentNode;
          let found = null;
          while (p && p instanceof FakeElement) {
            if (p._matchesCompound(tokens[i])) { found = p; break; }
            p = p.parentNode;
          }
          if (!found) return false;
          cur = found;
        }
      }
      return true;
    };
    const walk = node => {
      for (const child of node.children) {
        if (!(child instanceof FakeElement)) continue;
        for (const g of groups) {
          const tokens = g.replace(/\s*>\s*/g, " > ").split(/\s+/).filter(Boolean);
          if (matchChain(child, tokens)) {
            results.push(child);
            break;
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

  click() {
    if (this.disabled) return;
    const ev = { type: "click", target: this, currentTarget: this, preventDefault() {}, stopPropagation() {} };
    let cur = this;
    while (cur && cur instanceof FakeElement) {
      if (typeof cur.onclick === "function") cur.onclick(ev);
      cur = cur.parentNode;
    }
  }
}

function makeFamilyDeskStub(doc) {
  const cache = new Map();
  const dialog = new FakeElement("dialog", doc);
  dialog.id = "familyDesk";
  dialog.showModal = () => { dialog.open = true; };
  dialog.close = () => { dialog.open = false; if (typeof dialog.onclose === "function") dialog.onclose(); };
  const makeStub = sel => {
    if (!cache.has(sel)) {
      const node = new FakeElement(sel.includes("form") || sel === ".fd-editor" || sel === ".fd-connect" || sel === ".fd-create" || sel === ".fd-owner-editor" || sel === ".fd-policy" ? "form" : "div", doc);
      node.scrollIntoView = () => {};
      node.focus = () => {};
      node.select = () => {};
      node.closest = () => new FakeElement("label", doc);
      if (sel === ".fd-family-filter" || sel === ".fd-edit-family") {
        node.append(new FakeElement("summary", doc), new FakeElement("div", doc));
      }
      if (sel === ".fd-allow-native-remote") {
        node.className = "fd-allow-native-remote";
        node.type = "checkbox";
      }
      node.elements = new Proxy({}, {
        get(target, prop) {
          if (!(prop in target)) {
            target[prop] = new FakeElement("input", doc);
          }
          return target[prop];
        }
      });
      cache.set(sel, node);
    }
    return cache.get(sel);
  };
  dialog.querySelector = sel => makeStub(sel);
  dialog.querySelectorAll = () => [];
  return dialog;
}

function buildArtifactsMain(doc) {
  const main = new FakeElement("section", doc);
  main.id = "artMain";

  const toolbar = new FakeElement("div", doc);
  toolbar.className = "family-toolbar";
  const officeBtn = new FakeElement("button", doc);
  officeBtn.id = "familyOffice";
  const memberSettingsBtn = new FakeElement("button", doc);
  memberSettingsBtn.id = "familyMemberSettings";
  const syncOrcaBtn = new FakeElement("button", doc);
  syncOrcaBtn.id = "familySyncOrca";
  toolbar.append(officeBtn, memberSettingsBtn, syncOrcaBtn);

  const lockedDiv = new FakeElement("div", doc);
  lockedDiv.id = "familyLocked";

  const desk = makeFamilyDeskStub(doc);

  const join = new FakeElement("details", doc);
  join.id = "artFamily";
  const joinSummary = new FakeElement("summary", doc);
  joinSummary.setAttribute("data-t", "");
  joinSummary.textContent = "Join family usage";
  const identity = new FakeElement("strong", doc);
  identity.id = "familyIdentity";
  const checkBtn = new FakeElement("button", doc);
  checkBtn.id = "familyCheck";
  checkBtn.setAttribute("data-t", "");
  checkBtn.textContent = "Check account";

  const form = new FakeElement("form", doc);
  form.id = "familyInvite";
  const serverInput = new FakeElement("input", doc);
  serverInput.name = "server";
  serverInput.setAttribute("placeholder", "Family server");
  serverInput.setAttribute("aria-label", "Family server");
  serverInput.setAttribute("data-tp", "");
  const inviteInput = new FakeElement("input", doc);
  inviteInput.name = "invite";
  inviteInput.setAttribute("placeholder", "Invitation code");
  inviteInput.setAttribute("aria-label", "Invitation code");
  inviteInput.setAttribute("data-tp", "");
  const consentInput = new FakeElement("input", doc);
  consentInput.name = "consent";
  consentInput.type = "checkbox";
  form.elements = { server: serverInput, invite: inviteInput, consent: consentInput };
  form.append(serverInput, inviteInput);

  const sources = new FakeElement("div", doc);
  sources.id = "familySources";
  const desktop = new FakeElement("input", doc);
  desktop.name = "desktop";
  desktop.type = "checkbox";
  const cli = new FakeElement("input", doc);
  cli.name = "cli";
  cli.type = "checkbox";
  const gateway = new FakeElement("p", doc);
  gateway.id = "familyGateway";
  const trayWrap = new FakeElement("label", doc);
  const tray = new FakeElement("input", doc);
  tray.name = "tray";
  tray.type = "checkbox";
  trayWrap.append(tray);
  const other = new FakeElement("p", doc);
  other.id = "familyOther";
  sources.append(desktop, cli, gateway, trayWrap, other);

  const consentWrap = new FakeElement("div", doc);
  consentWrap.id = "familyConsent";
  const submitBtn = new FakeElement("button", doc);
  submitBtn.type = "submit";
  submitBtn.disabled = true;
  consentWrap.append(consentInput, submitBtn);

  const manage = new FakeElement("div", doc);
  manage.id = "artFamilyManage";
  manage.hidden = true;
  const inactive = new FakeElement("div", doc);
  inactive.id = "familyInactive";
  const progress = new FakeElement("div", doc);
  progress.id = "familyProgress";
  const slotsBox = new FakeElement("div", doc);
  slotsBox.id = "familySlots";
  slotsBox.hidden = true;
  const configureBtn = new FakeElement("button", doc);
  configureBtn.type = "button";
  configureBtn.setAttribute("data-action", "configure");
  configureBtn.setAttribute("data-t", "");
  configureBtn.textContent = "Save permissions";
  const refreshBtn = new FakeElement("button", doc);
  refreshBtn.type = "button";
  refreshBtn.setAttribute("data-action", "refresh");
  refreshBtn.setAttribute("data-t", "");
  refreshBtn.textContent = "Refresh AGY allowance once and sync";
  const syncBtn = new FakeElement("button", doc);
  syncBtn.type = "button";
  syncBtn.setAttribute("data-action", "sync");
  syncBtn.setAttribute("data-t", "");
  syncBtn.textContent = "Sync usage now";
  const stopDetails = new FakeElement("details", doc);
  const stopBtn = new FakeElement("button", doc);
  stopBtn.dataset.action = "stop";
  stopDetails.append(stopBtn);
  manage.append(inactive, progress, slotsBox, configureBtn, refreshBtn, syncBtn, stopDetails);

  const statusSpan = new FakeElement("span", doc);
  statusSpan.setAttribute("role", "status");

  join.append(joinSummary, identity, checkBtn, form, sources, consentWrap, manage, statusSpan);

  const artHead = new FakeElement("div", doc);
  artHead.className = "art-head";
  const artQ = new FakeElement("input", doc);
  artQ.id = "artQ";
  artHead.append(artQ);

  const artList = new FakeElement("div", doc);
  artList.id = "artList";

  const artView = new FakeElement("section", doc);
  artView.id = "artView";
  artView.hidden = true;
  const artBar = new FakeElement("div", doc);
  artBar.id = "artBar";
  const artStage = new FakeElement("div", doc);
  artStage.id = "artStage";
  artView.append(artBar, artStage);

  main.append(toolbar, lockedDiv, desk, join, artHead, artList, artView);
  return {
    main, toolbar, desk, officeBtn, memberSettingsBtn, join, joinSummary, form, serverInput, inviteInput, consentInput, submitBtn,
    identity, progress, slotsBox, manage, stopBtn, configureBtn, refreshBtn, syncBtn, statusSpan, checkBtn,
    artQ, artList, artView, artBar, artStage
  };
}

function bootArtifacts(apiHandler, opts = {}) {
  const windowListeners = new Map();
  const observers = [];
  const timers = [];
  let nextTimerId = 1;
  let execCopyResult = opts.execCopyResult ?? true;
  let clipboardImpl = opts.clipboard;
  let activeDict = opts.dict || null;

  class FakeMutationObserver {
    constructor(cb) {
      this._cb = cb;
      this._targets = [];
      observers.push(this);
    }
    observe(target, options) {
      this._targets.push({ target, options });
    }
    disconnect() {
      this._targets = [];
    }
    trigger(target) {
      if (this._targets.some(t => t.target === target)) {
        this._cb([{ target }], this);
      }
    }
  }

  const statusErrors = [];
  const doc = {
    hidden: false,
    documentElement: null,
    head: null,
    body: null,
    createElement(tag) { return new FakeElement(tag, doc); },
    createTextNode(text) { return String(text ?? ""); },
    getElementById(id) { return doc.documentElement.querySelector(`#${id}`); },
    querySelector(sel) { return doc.documentElement.querySelector(sel); },
    querySelectorAll(sel) { return doc.documentElement.querySelectorAll(sel); },
    addEventListener() {},
    removeEventListener() {},
    execCommand(cmd) {
      assert.equal(cmd, "copy");
      return execCopyResult;
    }
  };
  doc.documentElement = new FakeElement("html", doc);
  doc.head = new FakeElement("head", doc);
  doc.body = new FakeElement("body", doc);
  const refs = buildArtifactsMain(doc);
  doc.body.append(refs.main);
  doc.documentElement.append(doc.head, doc.body);

  const sandbox = {
    console,
    Math, Date, Number, String, Boolean, Array, Object, Map, Set, RegExp, JSON, Promise, Error, TypeError, URL, URLSearchParams,
    Option: function Option(text, value) {
      const o = doc.createElement("option");
      o.textContent = text === undefined || text === null ? "" : String(text);
      o.value = value === undefined || value === null ? o.textContent : String(value);
      return o;
    },
    web: false,
    remotePage: false,
    DOTS: "",
    COPY_ICON: "",
    location: { search: "", origin: "http://127.0.0.1:7863", href: "http://127.0.0.1:7863/" },
    document: doc,
    MutationObserver: FakeMutationObserver,
    navigator: {
      get clipboard() { return clipboardImpl; }
    },
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    t(key, vars) {
      let out = String((activeDict && activeDict[key]) || key);
      if (vars && typeof vars === "object") {
        for (const [k, v] of Object.entries(vars)) {
          out = out.replaceAll(`{${k}}`, String(v));
        }
      }
      return out;
    },
    el(tag, cls = "", text = "") {
      const node = doc.createElement(tag);
      if (cls) node.className = cls;
      if (text !== "" && text !== null && text !== undefined) node.textContent = String(text);
      return node;
    },
    svg() { return doc.createElement("svg"); },
    ago() { return "just now"; },
    menuOpener() {},
    openRowMenu() {},
    closeAgentMenu() {},
    copy() {},
    intlLang: () => "en-US",
    status() {},
    statusErr(e) { statusErrors.push(e); },
    api(endpoint, body) {
      return Promise.resolve(apiHandler(endpoint, body));
    },
    addEventListener(type, fn) {
      if (!windowListeners.has(type)) windowListeners.set(type, new Set());
      windowListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      windowListeners.get(type)?.delete(fn);
    },
    setTimeout(fn, delay) {
      const id = nextTimerId++;
      timers.push({ id, fn, delay, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const found = timers.find(x => x.id === id);
      if (found) found.cleared = true;
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;

  const ctx = vm.createContext(sandbox);
  new vm.Script(artifactsSource, { filename: "internal/gui/assets/plugins/library/artifacts.js" }).runInContext(ctx);
  const page = sandbox.artifactsPage();
  page.mount(refs.main);

  return {
    page,
    doc,
    timers,
    statusErrors,
    ...refs,
    setExecCopyResult(v) { execCopyResult = v; },
    setClipboard(impl) { clipboardImpl = impl; },
    setDict(dict) { activeDict = dict || null; },
    triggerRootMutation() {
      for (const obs of [...observers]) obs.trigger(doc.documentElement);
    },
    setHostAppearance({ theme, contrast, colorblind } = {}) {
      if (theme !== undefined) {
        if (theme) doc.documentElement.dataset.theme = theme;
        else delete doc.documentElement.dataset.theme;
      }
      if (contrast !== undefined) {
        if (contrast) doc.documentElement.dataset.contrast = contrast;
        else delete doc.documentElement.dataset.contrast;
      }
      if (colorblind !== undefined) {
        if (colorblind) doc.documentElement.dataset.colorblind = colorblind;
        else delete doc.documentElement.dataset.colorblind;
      }
      for (const obs of [...observers]) obs.trigger(doc.documentElement);
    },
    async dispatchWindowMessage(event) {
      for (const fn of [...(windowListeners.get("message") || [])]) {
        await fn(event);
      }
    }
  };
}

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

async function flushMicrotasks(n = 16) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test("artifacts.js renderSlots renders active, standby, expired, and revoked slots and hides when empty", async () => {
  const untilA = Date.UTC(2027, 0, 20, 0, 0, 0);
  const untilB = Date.UTC(2027, 0, 25, 0, 0, 0);
  const sentA = Date.UTC(2026, 11, 26, 8, 30, 0);
  let statusResp = {
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: true,
    matched: true,
    running: true,
    desktop: true,
    cli: false,
    available: true,
    tray: true,
    sync: { state: "sent", sent: sentA },
    slots: [
      { binding: "a".repeat(64), code: "1122334455667788", state: "active", active: true, server: "https://family-a.example.org/v1", until: untilA, sync: { state: "sent", sent: sentA } },
      { binding: "b".repeat(64), code: "99aabbccddeeff00", state: "standby", active: false, server: "https://family-b.example.org", until: untilB, sync: { state: "waiting" } },
      { binding: "c".repeat(64), code: "deadbeef11223344", state: "expired", active: false, until: untilA, sync: { state: "denied" } },
      { binding: "d".repeat(64), code: "cafebabe55667788", state: "revoked", active: false, until: untilB, sync: { state: "stopped" } }
    ]
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts/family/manage" && body?.action === "status") return statusResp;
    return {};
  });

  env.join.open = true;
  await env.join.ontoggle();

  assert.equal(env.slotsBox.hidden, false);
  const rows = env.slotsBox.querySelectorAll(".family-slot-row");
  assert.equal(rows.length, 4);
  assert.deepEqual(rows.map(r => r.dataset.state), ["active", "standby", "expired", "revoked"]);
  assert.match(env.slotsBox.textContent, /Bound upload accounts \(4\)/);
  assert.match(rows[0].textContent, /Uploading now/);
  assert.match(rows[0].textContent, /#11223344/);
  assert.match(rows[0].textContent, /al\*\*\*@ex\*\*\*\.invalid/);
  assert.match(rows[0].textContent, /family-a\.example\.org/);
  assert.match(rows[1].textContent, /Standby slot/);
  assert.match(rows[1].textContent, /#99aabbcc/);
  assert.match(rows[2].textContent, /Permit expired/);
  assert.match(rows[3].textContent, /Permit invalid/);

  // Empty slots list hides #familySlots
  statusResp = { ...statusResp, uploading: false, matched: false, slots: [] };
  await env.checkBtn.onclick();
  assert.equal(env.slotsBox.hidden, true);
  assert.equal(env.slotsBox.querySelectorAll(".family-slot-row").length, 0);

  env.page.unmount();
});

test("artifacts.js check() increments revision to discard stale out-of-order status responses", async () => {
  const req1 = deferred();
  const req2 = deferred();
  let callCount = 0;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      callCount++;
      return callCount === 1 ? req1.promise : req2.promise;
    }
    return {};
  });

  env.join.open = true;
  const p1 = env.join.ontoggle();
  const p2 = env.checkBtn.onclick();
  assert.equal(callCount, 2);

  // Newer response resolves first
  req2.resolve({
    signedIn: true,
    activeAccount: "newer@example.invalid",
    uploading: true,
    matched: true,
    running: true,
    slots: [
      { binding: "2".repeat(64), code: "22222222", state: "active", active: true }
    ]
  });
  await p2;
  assert.match(env.identity.textContent, /newer@example\.invalid/);
  assert.match(env.slotsBox.textContent, /#22222222/);

  // Older (stale) response resolves later and must be ignored
  req1.resolve({
    signedIn: true,
    activeAccount: "stale@example.invalid",
    uploading: true,
    matched: false,
    running: true,
    slots: [
      { binding: "1".repeat(64), code: "11111111", state: "standby", active: false }
    ]
  });
  await p1;
  assert.match(env.identity.textContent, /newer@example\.invalid/, "stale response must not overwrite newer identity");
  assert.match(env.slotsBox.textContent, /#22222222/, "stale response must not overwrite newer slots");
  assert.doesNotMatch(env.slotsBox.textContent, /#11111111/);

  // Closing details clears the 5000ms polling timer
  const pollTimer = env.timers.findLast(t => !t.cleared && t.delay === 5000);
  assert.ok(pollTimer, "expected 5000ms status polling timer while panel is open");
  env.join.open = false;
  env.join.ontoggle();
  assert.equal(pollTimer.cleared, true, "closing join details must clear active poll timer");

  env.page.unmount();
});

test("artifacts.js perform('stop-slot') enforces two-step confirmation before unbinding a slot", async () => {
  const bindingA = "a".repeat(64);
  const bindingB = "b".repeat(64);
  const calls = [];
  let slots = [
    { binding: bindingA, code: "11223344", state: "active", active: true },
    { binding: bindingB, code: "99aabbcc", state: "standby", active: false }
  ];

  const env = bootArtifacts((endpoint, body) => {
    calls.push({ endpoint, body });
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "al***@ex***.invalid",
        uploading: slots.length > 0,
        matched: slots.some(s => s.active),
        running: true,
        slots: [...slots]
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "stop") {
      slots = slots.filter(s => s.binding !== body.binding);
      return { state: "stopped" };
    }
    return {};
  });

  env.join.open = true;
  await env.join.ontoggle();

  // First click arms confirmation without issuing stop API call
  const firstUnbindBtn = env.slotsBox.querySelectorAll("button.family-slot-unbind")[0];
  assert.equal(firstUnbindBtn.textContent, "Unbind slot");
  firstUnbindBtn.click();
  await flushMicrotasks();

  assert.equal(calls.filter(c => c.body?.action === "stop").length, 0, "first click must not unbind immediately");
  const armedButtons = env.slotsBox.querySelectorAll("button.family-slot-unbind");
  assert.equal(armedButtons[0].textContent, "Confirm unbind");
  assert.equal(armedButtons[0].dataset.armed, "1");
  assert.equal(armedButtons[1].textContent, "Unbind slot");

  // Second click confirms unbind, calls stop with exact binding, and refreshes slots
  armedButtons[0].click();
  await flushMicrotasks();

  const stopCalls = calls.filter(c => c.body?.action === "stop");
  assert.equal(stopCalls.length, 1);
  assert.equal(stopCalls[0].body.binding, bindingA);
  assert.equal(env.statusSpan.textContent, "Account slot unbound.");
  const remainingRows = env.slotsBox.querySelectorAll(".family-slot-row");
  assert.equal(remainingRows.length, 1);
  assert.match(remainingRows[0].textContent, /#99aabbcc/);

  env.page.unmount();
});

test("artifacts.js saveCapacity validates family:copy origin, source, 4096 length cap, and clipboard fallbacks", async () => {
  const clipboardWrites = [];
  let clipboardShouldFail = false;

  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      return {
        html: '<html lang="zh-CN"><body>ok</body></html>',
        report: { group: "晴空家庭", pools: [] }
      };
    }
    return {};
  }, {
    execCopyResult: true,
    clipboard: {
      async writeText(text) {
        if (clipboardShouldFail) throw new Error("denied");
        clipboardWrites.push(text);
      }
    }
  });

  // Load artifacts list and open the built-in family preview so activeItem() === family and #artFrame is mounted
  await env.page.open();
  const familyRow = env.artList.querySelector(".art-row");
  assert.ok(familyRow, "expected built-in family row");
  familyRow.click();
  await flushMicrotasks();

  const frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame, "expected mounted sandboxed #artFrame with srcdoc");
  const frameWin = frame.contentWindow;

  // 1. Wrong origin -> ignored
  await env.dispatchWindowMessage({ origin: "https://evil.example", source: frameWin, data: { type: "family:copy", id: 1, text: "abc" } });
  assert.equal(frame._posted.length, 0);
  assert.equal(clipboardWrites.length, 0);

  // 2. Wrong source -> ignored
  await env.dispatchWindowMessage({ origin: "null", source: {}, data: { type: "family:copy", id: 2, text: "abc" } });
  assert.equal(frame._posted.length, 0);
  assert.equal(clipboardWrites.length, 0);

  // 3. Overlong text (> 4096) -> rejected with ok: false
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:copy", id: 3, text: "x".repeat(5000) } });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:copy-result", id: 3, ok: false });
  assert.equal(clipboardWrites.length, 0);

  // 4. Valid text -> succeeds via navigator.clipboard.writeText
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:copy", id: 4, text: "family-owner-login -Email 'a@b.com'" } });
  assert.deepEqual(clipboardWrites, ["family-owner-login -Email 'a@b.com'"]);
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:copy-result", id: 4, ok: true });

  // 5. Clipboard API rejects -> falls back to document.execCommand("copy") returning real boolean (true then false)
  clipboardShouldFail = true;
  env.setExecCopyResult(true);
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:copy", id: 5, text: "fallback-ok" } });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:copy-result", id: 5, ok: true });

  env.setExecCopyResult(false);
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:copy", id: 6, text: "fallback-fail" } });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:copy-result", id: 6, ok: false });

  env.page.unmount();
});

test("artifacts.js #familyDesk invite dialog defaults allowNativeRemote unchecked, sends true only when checked, and resets on reopen", async () => {
  // Verify template markup itself defines .fd-allow-native-remote without a default checked attribute.
  const checkboxMatch = artifactsSource.match(/<input[^>]*class="fd-allow-native-remote"[^>]*>/);
  assert.ok(checkboxMatch, "artifacts.js template must render .fd-allow-native-remote checkbox");
  assert.doesNotMatch(checkboxMatch[0], /\bchecked\b/i, ".fd-allow-native-remote must default unchecked in template HTML");

  const adminRequests = [];
  const mockBook = {
    revision: 7,
    families: ["Family-A"],
    owners: { "Family-A": "owner@example.invalid" },
    customers: [
      { email: "alice@example.invalid", family: "Family-A", alias: "Alice", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] },
      { email: "bob@example.invalid", family: "Family-A", alias: "Bob", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] }
    ],
    access: {},
    until: {},
    devices: {}
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family/admin") {
      adminRequests.push(body?.request);
      if (body?.request?.action === "list") {
        return mockBook;
      }
      if (body?.request?.action === "invite") {
        return { ...mockBook, invite: "https://family.example#code-" + adminRequests.length, allowNativeRemote: Boolean(body.request.allowNativeRemote) };
      }
    }
    return {};
  });

  await env.page.open();
  // Open #familyDesk in plugins mode ("成员与同步设置") so each customer row has an "邀请" button.
  env.memberSettingsBtn.click();
  await flushMicrotasks();

  const tbody = env.desk.querySelector("tbody");
  const inviteButtons = tbody.querySelectorAll("button").filter(b => b.textContent === "邀请");
  assert.equal(inviteButtons.length, 2, "expected invite buttons for both customers");

  const nativeCheckbox = env.desk.querySelector(".fd-allow-native-remote");
  const confirmSection = env.desk.querySelector(".fd-confirm");
  const warningEl = env.desk.querySelector(".fd-warning");
  const confirmYes = env.desk.querySelector(".fd-yes");

  // 1. Default invite for Alice: checkbox is unchecked, warning omits native remote note, request omits allowNativeRemote.
  inviteButtons[0].click();
  assert.equal(nativeCheckbox.checked, false, "allowNativeRemote checkbox must default unchecked");
  assert.doesNotMatch(warningEl.textContent, /远程原生客户端/);

  confirmYes.click();
  await flushMicrotasks();
  const defaultInviteReq = adminRequests.filter(r => r?.action === "invite")[0];
  assert.ok(defaultInviteReq, "expected default invite admin request");
  assert.equal(defaultInviteReq.email, "alice@example.invalid");
  assert.equal("allowNativeRemote" in defaultInviteReq, false, "unchecked checkbox must omit allowNativeRemote (default false)");

  // 2. Opt-in invite for Alice: checking checkbox updates warning and sends allowNativeRemote: true.
  const inviteButtonsAfter1 = tbody.querySelectorAll("button").filter(b => b.textContent === "邀请");
  inviteButtonsAfter1[0].click();
  assert.equal(nativeCheckbox.checked, false);
  nativeCheckbox.checked = true;
  confirmSection.onchange({ target: nativeCheckbox });
  assert.match(warningEl.textContent, /已允许原版 Magpie \/ 远程原生客户端接入/);

  confirmYes.click();
  await flushMicrotasks();
  const optInInviteReq = adminRequests.filter(r => r?.action === "invite")[1];
  assert.ok(optInInviteReq, "expected opt-in invite admin request");
  assert.equal(optInInviteReq.email, "alice@example.invalid");
  assert.equal(optInInviteReq.allowNativeRemote, true, "checked checkbox must send allowNativeRemote: true");

  // 3. Reopening invite for Bob MUST reset checkbox back to unchecked so opt-in never leaks.
  const inviteButtonsAfter2 = tbody.querySelectorAll("button").filter(b => b.textContent === "邀请");
  inviteButtonsAfter2[1].click();
  assert.equal(nativeCheckbox.checked, false, "reopening invite dialog must reset allowNativeRemote checkbox to unchecked");
  assert.doesNotMatch(warningEl.textContent, /远程原生客户端/);

  confirmYes.click();
  await flushMicrotasks();
  const bobInviteReq = adminRequests.filter(r => r?.action === "invite")[2];
  assert.equal(bobInviteReq.email, "bob@example.invalid");
  assert.equal("allowNativeRemote" in bobInviteReq, false, "subsequent invite must not leak allowNativeRemote: true");

  env.page.unmount();
});

test("artifacts.js #familyDesk per-member silent auto-upgrade toggle defaults ON, shows badge when OFF, and updates via set-member-auto-upgrade", async () => {
  const adminRequests = [];
  let revision = 10;
  const mockBook = {
    revision,
    families: ["Family-A"],
    owners: { "Family-A": "owner@example.invalid" },
    policy: { intervalSeconds: 300, autoUpgrade: true, releases: {}, selected: {}, latest: {} },
    customers: [
      { email: "alice@example.invalid", family: "Family-A", alias: "Alice", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] },
      { email: "bob@example.invalid", family: "Family-A", alias: "Bob", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] }
    ],
    effectiveAutoUpgrade: {
      "alice@example.invalid": true,
      "bob@example.invalid": true
    },
    access: {},
    until: {},
    devices: {}
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family/admin") {
      const req = body?.request;
      adminRequests.push(req);
      if (req?.action === "set-member-auto-upgrade") {
        const cust = mockBook.customers.find(c => c.email === req.email);
        if (cust) {
          if (req.clearAutoUpgrade) {
            delete cust.autoUpgrade;
            mockBook.effectiveAutoUpgrade[req.email] = mockBook.policy.autoUpgrade !== false;
          } else {
            cust.autoUpgrade = req.autoUpgrade;
            mockBook.effectiveAutoUpgrade[req.email] = Boolean(req.autoUpgrade);
          }
          mockBook.revision = ++revision;
        }
      }
      return JSON.parse(JSON.stringify(mockBook));
    }
    return {};
  });

  await env.page.open();
  env.memberSettingsBtn.click();
  await flushMicrotasks();

  const tbody = env.desk.querySelector("tbody");
  const getToggles = () => tbody.querySelectorAll(".fd-member-auto-upgrade");
  const getBadges = () => tbody.querySelectorAll(".fd-badge").map(b => b.textContent);

  // 1. Both members default checked (ON) with no disabled badge.
  const initialToggles = getToggles();
  assert.equal(initialToggles.length, 2, "expected per-member auto-upgrade toggle for both members");
  assert.equal(initialToggles[0].checked, true);
  assert.equal(initialToggles[1].checked, true);
  assert.equal(getBadges().includes("已关闭静默升级"), false);

  // 2. Uncheck Alice -> sends set-member-auto-upgrade with autoUpgrade: false and renders badge only for Alice.
  initialToggles[0].checked = false;
  initialToggles[0].onchange();
  await flushMicrotasks();

  const offReq = adminRequests.find(r => r?.action === "set-member-auto-upgrade");
  assert.ok(offReq, "expected set-member-auto-upgrade request");
  assert.equal(offReq.email, "alice@example.invalid");
  assert.equal(offReq.autoUpgrade, false);
  assert.equal("clearAutoUpgrade" in offReq, false);

  const afterOffToggles = getToggles();
  assert.equal(afterOffToggles[0].checked, false, "Alice toggle must stay unchecked after save");
  assert.equal(afterOffToggles[1].checked, true, "Bob toggle must remain checked");
  assert.equal(getBadges().filter(t => t === "已关闭静默升级").length, 1, "expected exactly one disabled badge");

  // 3. Re-check Alice when global autoUpgrade is ON -> clears override via clearAutoUpgrade: true and removes badge.
  afterOffToggles[0].checked = true;
  afterOffToggles[0].onchange();
  await flushMicrotasks();

  const onReq = adminRequests.filter(r => r?.action === "set-member-auto-upgrade")[1];
  assert.ok(onReq, "expected second set-member-auto-upgrade request");
  assert.equal(onReq.email, "alice@example.invalid");
  assert.equal(onReq.clearAutoUpgrade, true);
  assert.equal("autoUpgrade" in onReq, false);

  const afterOnToggles = getToggles();
  assert.equal(afterOnToggles[0].checked, true);
  assert.equal(getBadges().includes("已关闭静默升级"), false);

  env.page.unmount();
});

test("artifacts.js #familyDesk rolls back .fd-member-auto-upgrade checkbox on 409 conflict and network error without clearing notice or open editor", async () => {
  let failMode = "none";
  const mockBook = {
    revision: 12,
    families: ["Family-A"],
    owners: { "Family-A": "owner@example.invalid" },
    policy: { intervalSeconds: 300, autoUpgrade: true, releases: {}, selected: {}, latest: {} },
    customers: [
      { email: "alice@example.invalid", family: "Family-A", alias: "Alice", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] },
      { email: "bob@example.invalid", family: "Family-A", alias: "Bob", terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }] }
    ],
    effectiveAutoUpgrade: {
      "alice@example.invalid": true,
      "bob@example.invalid": false
    },
    access: {},
    until: {},
    devices: {}
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family/admin") {
      const req = body?.request;
      if (req?.action === "set-member-auto-upgrade") {
        if (failMode === "conflict") {
          return { failed: true, error: "conflict", message: "台账版本已变更（409），请刷新后重试" };
        }
        if (failMode === "network") {
          throw new Error("网络连接中断");
        }
      }
      return JSON.parse(JSON.stringify(mockBook));
    }
    return {};
  });

  await env.page.open();
  env.memberSettingsBtn.click();
  await flushMicrotasks();

  const tbody = env.desk.querySelector("tbody");
  const notice = env.desk.querySelector("[role=status]");
  const editor = env.desk.querySelector(".fd-editor");
  const getToggles = () => tbody.querySelectorAll(".fd-member-auto-upgrade");

  assert.equal(getToggles()[0].checked, true, "Alice starts checked");
  assert.equal(getToggles()[1].checked, false, "Bob starts unchecked");

  // Keep an editor open to ensure failure rollback does not wipe or close it.
  editor.hidden = false;

  // 1. 409 conflict when unchecking Alice -> must revert Alice back to checked and show error notice.
  failMode = "conflict";
  const aliceToggle1 = getToggles()[0];
  aliceToggle1.checked = false;
  await aliceToggle1.onchange();
  await flushMicrotasks();

  assert.equal(aliceToggle1.checked, true, "detached checkbox ref must revert to true on 409");
  assert.equal(getToggles()[0].checked, true, "re-rendered Alice checkbox must remain checked on 409");
  assert.equal(getToggles()[1].checked, false, "Bob checkbox must remain unchecked");
  assert.equal(notice.dataset.tone, "error", "error notice tone must be set");
  assert.match(notice.textContent, /409/, "error notice must display conflict message");
  assert.equal(editor.hidden, false, "failure rollback must not close open editor");

  // 2. Network error when checking Bob -> must revert Bob back to unchecked and show error notice.
  failMode = "network";
  const bobToggle = getToggles()[1];
  bobToggle.checked = true;
  await bobToggle.onchange();
  await flushMicrotasks();

  assert.equal(bobToggle.checked, false, "detached Bob checkbox ref must revert to false on network error");
  assert.equal(getToggles()[1].checked, false, "re-rendered Bob checkbox must remain unchecked on network error");
  assert.equal(notice.dataset.tone, "error", "error notice tone must be set on network error");
  assert.match(notice.textContent, /网络连接中断/, "error notice must display network failure message");
  assert.equal(editor.hidden, false, "network error rollback must not close open editor");

  env.page.unmount();
});

function loadLibraryI18n() {
  const i18nPath = path.join(__dirname, "../assets/plugins/library/i18n.js");
  const src = fs.readFileSync(i18nPath, "utf8");
  let captured = null;
  const ctx = vm.createContext({
    magpie: { strings(dict) { captured = dict; } }
  });
  new vm.Script(src, { filename: "internal/gui/assets/plugins/library/i18n.js" }).runInContext(ctx);
  return captured;
}

test("artifacts.js resolveSyncState evaluates lazily across language switches and perform() falls back unknown quota:* states", async () => {
  const dicts = loadLibraryI18n();
  let manageResult = { state: "quota:custom_err" };
  let statusResp = {
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: true,
    matched: true,
    running: true,
    desktop: true,
    cli: false,
    available: true,
    tray: false,
    sync: { state: "quota:custom_err" },
    slots: [
      { binding: "a".repeat(64), code: "11223344", state: "active", active: true, sync: { state: "quota:custom_err" } }
    ]
  };
  let deferStatusAfterAction = null;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      if (deferStatusAfterAction) {
        const d = deferStatusAfterAction;
        deferStatusAfterAction = null;
        return d.promise;
      }
      return statusResp;
    }
    if (endpoint === "artifacts/family/manage" && (body?.action === "sync" || body?.action === "configure")) {
      return manageResult;
    }
    return {};
  });

  // Mount started in English; open panel and verify initial English quota fallback.
  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(env.progress.textContent, "Refresh the AGY allowance in Usage, then sync again.");
  assert.match(env.slotsBox.textContent, /Refresh the AGY allowance in Usage, then sync again\./);

  // Switch runtime language to Korean without remounting and trigger perform('sync') with unknown quota:* sub-state.
  env.setDict(dicts.ko);
  const pendingStatus = deferred();
  deferStatusAfterAction = pendingStatus;
  manageResult = { state: "quota:custom_err" };
  env.syncBtn.click();
  await flushMicrotasks();
  assert.equal(env.progress.textContent, dicts.ko["Refresh the AGY allowance in Usage, then sync again."]);
  pendingStatus.resolve(statusResp);
  await flushMicrotasks();

  // perform('configure') with unknown non-quota:* state or empty response still falls back to generic failure in current language.
  manageResult = { state: "unrecognized_state" };
  statusResp = { ...statusResp, sync: { state: "sent" } };
  env.configureBtn.click();
  await flushMicrotasks();
  assert.equal(env.statusSpan.textContent, dicts.ko["Action failed. Check the connection and retry."]);

  manageResult = null;
  env.setDict(dicts.zh);
  env.configureBtn.click();
  await flushMicrotasks();
  assert.equal(env.statusSpan.textContent, dicts.zh["Action failed. Check the connection and retry."]);

  env.page.unmount();
});

test("artifacts.js relang() refreshes open #artFamily dynamic and static text without network calls, and is safe when collapsed or unloaded", async () => {
  const dicts = loadLibraryI18n();
  let statusCalls = 0;
  const sentAt = Date.UTC(2026, 11, 26, 8, 30, 0);
  const statusResp = {
    signedIn: true,
    activeAccount: "al***@ex***.invalid",
    uploading: true,
    matched: true,
    running: true,
    desktop: true,
    cli: false,
    available: true,
    tray: false,
    sync: { state: "quota:no_exe", sent: sentAt },
    slots: [
      { binding: "a".repeat(64), code: "11223344", state: "active", active: true, sync: { state: "waiting" } }
    ]
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      statusCalls++;
      return statusResp;
    }
    return {};
  });

  await env.page.open();

  // 1. Before status is fetched and while collapsed, relang() must not throw or issue network requests.
  env.setDict(dicts.zh);
  assert.doesNotThrow(() => env.page.relang());
  assert.equal(statusCalls, 0);
  assert.equal(env.joinSummary.textContent, dicts.zh["Join family usage"]);
  assert.equal(env.checkBtn.textContent, dicts.zh["Check account"]);
  assert.equal(env.inviteInput.placeholder, dicts.zh["Invitation code"]);
  assert.equal(env.inviteInput.getAttribute("aria-label"), dicts.zh["Invitation code"]);
  assert.equal(env.serverInput.placeholder, dicts.zh["Family server"]);
  assert.equal(env.syncBtn.textContent, dicts.zh["Sync usage now"]);

  // 2. Open #artFamily to load status in zh, then switch language to ko and call relang().
  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(statusCalls, 1);
  assert.match(env.identity.textContent, new RegExp(dicts.zh["AGY account verified"]));
  assert.match(env.progress.textContent, new RegExp(dicts.zh["AGY CLI not found. Install or configure AGY CLI to read allowance."]));
  assert.match(env.slotsBox.textContent, /活跃上报中/);

  env.setDict(dicts.ko);
  env.page.relang();
  assert.equal(statusCalls, 1, "relang() must not trigger extra status network calls");
  assert.match(env.identity.textContent, new RegExp(dicts.ko["AGY account verified"]));
  assert.match(env.progress.textContent, new RegExp(dicts.ko["AGY CLI not found. Install or configure AGY CLI to read allowance."]));
  assert.match(env.progress.textContent, new RegExp(dicts.ko["Last sent"]));
  assert.match(env.slotsBox.textContent, /이 컴퓨터에 연결된 전송 계정 \(1\)/);
  assert.match(env.slotsBox.textContent, new RegExp(dicts.ko["Uploading now"]));
  assert.match(env.slotsBox.textContent, new RegExp(dicts.ko["Waiting for the first sync."]));
  assert.match(env.slotsBox.textContent, new RegExp(dicts.ko["Unbind slot"]));
  assert.equal(env.joinSummary.textContent, dicts.ko["Join family usage"]);
  assert.equal(env.checkBtn.textContent, dicts.ko["Check account"]);
  assert.equal(env.inviteInput.placeholder, dicts.ko["Invitation code"]);
  assert.equal(env.inviteInput.getAttribute("aria-label"), dicts.ko["Invitation code"]);
  assert.equal(env.syncBtn.textContent, dicts.ko["Sync usage now"]);

  // 3. Collapsed panel with cached status: relang() does not issue network requests or throw.
  env.join.open = false;
  env.join.ontoggle();
  env.setDict(null); // back to English
  assert.doesNotThrow(() => env.page.relang());
  assert.equal(statusCalls, 1);
  assert.equal(env.joinSummary.textContent, "Join family usage");
  assert.equal(env.checkBtn.textContent, "Check account");
  assert.equal(env.inviteInput.placeholder, "Invitation code");

  env.page.unmount();
});

test("plugins/library/i18n.js has complete 5-locale parity including all 52 Korean family keys", () => {
  const dicts = loadLibraryI18n();
  assert.deepEqual(Object.keys(dicts).sort(), ["de", "ja", "ko", "zh", "zh-TW"]);
  const zhKeys = Object.keys(dicts.zh).sort();
  for (const lang of ["zh-TW", "ja", "de", "ko"]) {
    assert.deepEqual(Object.keys(dicts[lang]).sort(), zhKeys, `locale ${lang} must match zh key set`);
  }
  for (const key of [
    "Family usage",
    "Join family usage",
    "Check account",
    "Paste the full invitation",
    "Refresh the AGY allowance in Usage, then sync again.",
    "Action failed. Check the connection and retry."
  ]) {
    assert.ok(dicts.ko[key], `ko missing key ${key}`);
  }
});

test("artifacts.js mountFrame uses frameMountSeq to discard stale out-of-order responses/errors and preserve loading", async () => {
  const pending = [];
  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      const d = deferred();
      pending.push(d);
      return d.promise;
    }
    return {};
  });

  await env.page.open();

  const familyRow = env.artList.querySelector(".art-row");
  assert.ok(familyRow, "expected built-in family row");

  // 1. Concurrent mountFrame calls: newer fast response wins; late stale success must not overwrite.
  familyRow.click();
  assert.equal(pending.length, 1);
  assert.equal(env.artStage.classList.contains("loading"), true);

  const refreshBtn = env.artBar.querySelector(".art-refresh");
  assert.ok(refreshBtn, "expected preview refresh button");
  refreshBtn.click();
  assert.equal(pending.length, 2);
  assert.equal(env.artStage.classList.contains("loading"), true);

  pending[1].resolve({
    html: '<html lang="zh-CN"><body>newer-v2</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();

  let frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame, "expected mounted iframe after newer response");
  assert.match(frame.srcdoc, /newer-v2/);
  assert.equal(env.artStage.classList.contains("loading"), false);

  // Stale request #1 resolves later -> must be ignored completely.
  pending[0].resolve({
    html: '<html lang="zh-CN"><body>stale-v1</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();

  frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame);
  assert.match(frame.srcdoc, /newer-v2/, "stale success must not overwrite newer iframe");
  assert.doesNotMatch(frame.srcdoc, /stale-v1/);

  // 2. Stale error settling while newer request is still pending must neither show empty-state nor clear loading;
  //    and stale error settling after newer success must not wipe the rendered iframe.
  const backBtn = env.artBar.querySelector(".art-back");
  backBtn.click();
  assert.equal(env.artStage.children.length, 0);

  familyRow.click(); // pending[2] (stale)
  env.artBar.querySelector(".art-refresh").click(); // pending[3] (newer)
  assert.equal(pending.length, 4);
  assert.equal(env.artStage.classList.contains("loading"), true);

  // Stale request #2 rejects while #3 is still in flight -> loading must stay true and no empty-state shown.
  pending[2].reject(new Error("stale network error"));
  await flushMicrotasks();
  assert.equal(env.artStage.classList.contains("loading"), true, "stale rejection must not clear loading of newer request");
  assert.equal(env.artStage.querySelector(".empty-state"), null, "stale rejection must not render empty-state");

  // Newer request #3 resolves -> renders cleanly and clears loading.
  pending[3].resolve({
    html: '<html lang="zh-CN"><body>newer-v3</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();
  frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame);
  assert.match(frame.srcdoc, /newer-v3/);
  assert.equal(env.artStage.classList.contains("loading"), false);

  // 3. Stale rejection arriving AFTER newer success must not wipe rendered iframe.
  env.artBar.querySelector(".art-back").click();
  familyRow.click(); // pending[4] (stale)
  env.artBar.querySelector(".art-refresh").click(); // pending[5] (newer)
  assert.equal(pending.length, 6);

  pending[5].resolve({
    html: '<html lang="zh-CN"><body>newer-v4</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();
  pending[4].reject(new Error("late stale failure"));
  await flushMicrotasks();

  frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame, "late stale failure must not replace rendered iframe with error");
  assert.match(frame.srcdoc, /newer-v4/);
  assert.equal(env.artStage.querySelector(".empty-state"), null);

  // 4. closePreview() increments frameMountSeq and invalidates in-flight mountFrame.
  env.artBar.querySelector(".art-back").click();
  familyRow.click(); // pending[6]
  assert.equal(pending.length, 7);
  env.artBar.querySelector(".art-back").click(); // closePreview() while pending[6] is in flight
  pending[6].resolve({
    html: '<html lang="zh-CN"><body>after-close</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();
  assert.equal(env.artStage.children.length, 0, "in-flight mountFrame resolved after closePreview must not touch stage");

  env.page.unmount();
});

test("artifacts.js syncAppearance resets lastAppearance on closePreview/hide and syncs with mountFrame srcdoc", async () => {
  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      return {
        html: '<html lang="zh-CN"><body>family-ok</body></html>',
        report: { group: "晴空家庭", pools: [] }
      };
    }
    return {};
  });

  // Start in dark theme.
  env.doc.documentElement.dataset.theme = "dark";
  await env.page.open();

  const familyRow = env.artList.querySelector(".art-row");
  assert.ok(familyRow);

  // 1. Open family preview in dark theme -> srcdoc gets data-theme="dark".
  familyRow.click();
  await flushMicrotasks();
  const frame1 = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame1);
  assert.match(frame1.srcdoc, /data-theme="dark"/);

  // 2. Close preview -> switch host to light -> reopen preview (light) -> switch host back to dark.
  env.artBar.querySelector(".art-back").click();
  env.setHostAppearance({ theme: "light" });

  familyRow.click();
  await flushMicrotasks();
  const frame2 = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame2);
  assert.match(frame2.srcdoc, /data-theme="light"/);
  assert.equal(frame2._posted.length, 0);

  // Switching back to dark MUST post family:theme with dark theme (not swallowed by stale dark cache).
  env.setHostAppearance({ theme: "dark" });
  const darkMsg = frame2._posted.find(p => p.msg?.type === "family:theme");
  assert.ok(darkMsg, "expected family:theme postMessage after close -> light -> reopen -> dark");
  assert.deepEqual({ ...darkMsg.msg }, { type: "family:theme", theme: "dark", contrast: "", colorblind: "" });

  // 3. Contrast and colorblind changes also sync; hiding main clears cache so returning and toggling works.
  env.setHostAppearance({ contrast: "more", colorblind: "1" });
  assert.deepEqual({ ...frame2._posted.at(-1).msg }, { type: "family:theme", theme: "dark", contrast: "more", colorblind: "1" });

  env.main.hidden = true;
  env.setHostAppearance({ theme: "light" }); // while hidden, resets lastAppearance and does not post
  const postedBeforeShow = frame2._posted.length;
  env.main.hidden = false;
  env.setHostAppearance({ theme: "light" }); // cache was cleared while hidden -> posts current light theme
  assert.equal(frame2._posted.length, postedBeforeShow + 1);
  assert.deepEqual({ ...frame2._posted.at(-1).msg }, { type: "family:theme", theme: "light", contrast: "more", colorblind: "1" });

  env.page.unmount();
});

test("artifacts.js familyOffice refreshes active family dashboard on all write actions but skips read-only list", async () => {
  let familyFetchCount = 0;
  const adminActions = [];
  let revision = 20;
  let manualTarget = "";

  const makeBook = () => ({
    revision,
    families: ["Family-A"],
    owners: { "Family-A": "owner@example.invalid" },
    policy: { intervalSeconds: 300, autoUpgrade: true, releases: {}, selected: {}, latest: {} },
    customers: [
      {
        email: "alice@example.invalid",
        family: "Family-A",
        alias: "Alice",
        terms: [{ start: "2026-12-01", end: "2027-01-01", fen: 3000, product: "AGY 家庭组" }]
      }
    ],
    access: { "alice@example.invalid": "active" },
    until: { "alice@example.invalid": Date.UTC(2027, 0, 1) },
    devices: {},
    clients: {
      "alice@example.invalid": {
        client: "magpie-plus",
        available: "1.2.0",
        manualTarget: Boolean(manualTarget),
        targetVersion: manualTarget
      }
    }
  });

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      familyFetchCount++;
      return {
        html: `<html lang="zh-CN"><body>family-${familyFetchCount}</body></html>`,
        report: { group: "Family-A", pools: [] }
      };
    }
    if (endpoint === "artifacts/family/admin") {
      const action = body?.request?.action;
      adminActions.push(action);
      if (action === "upgrade") manualTarget = "1.2.0";
      if (action === "cancel-upgrade") manualTarget = "";
      if (action && action !== "list") revision++;
      const res = makeBook();
      if (action === "invite") res.invite = "https://family.example#code-1";
      return res;
    }
    return {};
  });

  await env.page.open();
  const familyRow = env.artList.querySelector(".art-row");
  familyRow.click();
  await flushMicrotasks();
  assert.equal(familyFetchCount, 1, "opening family preview should fetch once");

  // 1. Opening #familyDesk sends read-only "list" -> must NOT trigger extra family refresh.
  env.officeBtn.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "list");
  assert.equal(familyFetchCount, 1, "read-only list on open must not refresh family dashboard");

  // Clicking desk refresh button sends "list" -> must NOT trigger extra family refresh.
  env.desk.querySelector(".fd-refresh").click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "list");
  assert.equal(familyFetchCount, 1, "read-only list on refresh click must not refresh family dashboard");

  const editor = env.desk.querySelector(".fd-editor");
  const confirmYes = env.desk.querySelector(".fd-yes");
  const tbody = env.desk.querySelector("tbody");
  const policyForm = env.desk.querySelector(".fd-policy");

  // 2. edit (order edit) -> refreshes family dashboard.
  const editOrderBtn = tbody.querySelectorAll("button").find(b => b.textContent === "编辑订单");
  assert.ok(editOrderBtn, "expected 编辑订单 button");
  editOrderBtn.click();
  editor.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "edit");
  assert.equal(familyFetchCount, 2, "edit action must refresh active family dashboard");

  // 3. renew -> refreshes family dashboard.
  editor.dataset.action = "renew";
  editor.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "renew");
  assert.equal(familyFetchCount, 3, "renew action must refresh active family dashboard");

  // Switch to plugins mode to test invite, revoke, upgrade, cancel-upgrade, and policy.
  env.desk.close();
  env.memberSettingsBtn.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "list");
  assert.equal(familyFetchCount, 3, "reopening desk with list must not refresh family dashboard");

  // 4. invite -> refreshes family dashboard.
  const inviteBtn = tbody.querySelectorAll("button").find(b => b.textContent === "邀请");
  assert.ok(inviteBtn, "expected 邀请 button");
  inviteBtn.click();
  confirmYes.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "invite");
  assert.equal(familyFetchCount, 4, "invite action must refresh active family dashboard");

  // 5. revoke -> refreshes family dashboard.
  const revokeBtn = tbody.querySelectorAll("button").find(b => b.textContent === "撤销");
  assert.ok(revokeBtn, "expected 撤销 button");
  revokeBtn.click();
  confirmYes.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "revoke");
  assert.equal(familyFetchCount, 5, "revoke action must refresh active family dashboard");

  // 6. policy -> refreshes family dashboard.
  policyForm.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "policy");
  assert.equal(familyFetchCount, 6, "policy action must refresh active family dashboard");

  // 7. upgrade -> refreshes family dashboard.
  const upgradeBtn = tbody.querySelectorAll("button").find(b => b.textContent.startsWith("升级到"));
  assert.ok(upgradeBtn, "expected 升级到 button");
  upgradeBtn.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "upgrade");
  assert.equal(familyFetchCount, 7, "upgrade action must refresh active family dashboard");

  // 8. cancel-upgrade -> refreshes family dashboard.
  const cancelUpgradeBtn = tbody.querySelectorAll("button").find(b => b.textContent === "取消升级");
  assert.ok(cancelUpgradeBtn, "expected 取消升级 button");
  cancelUpgradeBtn.click();
  await flushMicrotasks();
  assert.equal(adminActions.at(-1), "cancel-upgrade");
  assert.equal(familyFetchCount, 8, "cancel-upgrade action must refresh active family dashboard");

  env.page.unmount();
});

test("artifacts.js perform('join') refreshes /api/artifacts once on success and skips refresh on failure", async () => {
  let joined = false;
  let artifactsCalls = 0;
  let joinShouldSucceed = false;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      artifactsCalls++;
      return {
        family: joined,
        familyJoin: true,
        familyAdmin: !joined,
        familyUploading: joined,
        artifacts: [
          { id: "art-1", title: "Weekly Report", url: "http://127.0.0.1:7863/a/art-1", versions: [{ n: 1, url: "http://127.0.0.1:7863/a/art-1" }] }
        ]
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "member@example.invalid",
        uploading: joined,
        matched: joined,
        running: true,
        desktop: true,
        cli: false,
        available: true,
        tray: true,
        slots: joined ? [{ binding: "a".repeat(64), code: "11223344", state: "active", active: true }] : []
      };
    }
    if (endpoint === "artifacts/family/join") {
      if (!joinShouldSucceed) return { joined: false };
      joined = true;
      return { joined: true, configured: true };
    }
    return {};
  });

  await env.page.open();
  assert.equal(artifactsCalls, 1);
  assert.equal(env.toolbar.hidden, false, "initial non-member without admin key sees .family-toolbar");
  assert.equal(env.manage.hidden, true);
  assert.equal(env.artList.querySelectorAll(".art-row").length, 1);
  assert.doesNotMatch(env.artList.textContent, /Family usage/);

  // Opening #artFamily for the first time (prevUploading === undefined) must NOT trigger an extra load().
  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(artifactsCalls, 1, "initial panel open must not redundantly call api('artifacts')");

  // Failed join must NOT trigger load() and must keep form editable.
  env.serverInput.value = "https://family.example";
  env.inviteInput.value = "BAD-CODE";
  env.consentInput.checked = true;
  env.form.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(artifactsCalls, 1, "failed join must not call api('artifacts')");
  assert.equal(env.inviteInput.value, "BAD-CODE", "failed join must preserve invite input");
  assert.equal(env.toolbar.hidden, false);

  // Successful join must deduplicate with check() and call api('artifacts') exactly once.
  joinShouldSucceed = true;
  env.inviteInput.value = "GOOD-CODE";
  env.consentInput.checked = true;
  env.form.onsubmit({ preventDefault() {} });
  await flushMicrotasks();

  assert.equal(artifactsCalls, 2, "successful join must refresh /api/artifacts exactly once");
  const rows = env.artList.querySelectorAll(".art-row");
  assert.equal(rows.length, 2, "builtin:family should appear alongside existing artifact");
  assert.match(rows[0].textContent, /Family usage/, "builtin:family must be prepended at top of list");
  assert.equal(env.toolbar.hidden, true, ".family-toolbar must hide after member joins");
  assert.equal(env.manage.hidden, false, "#artFamilyManage must show after member joins");

  env.page.unmount();
});

test("artifacts.js perform('stop') refreshes /api/artifacts once, removes builtin:family, and exits stale family preview", async () => {
  let uploading = true;
  let stopState = "error";
  let artifactsCalls = 0;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      artifactsCalls++;
      return {
        family: uploading,
        familyJoin: true,
        familyAdmin: !uploading,
        familyUploading: uploading,
        artifacts: [
          { id: "art-1", title: "Weekly Report", url: "http://127.0.0.1:7863/a/art-1", versions: [{ n: 1, url: "http://127.0.0.1:7863/a/art-1" }] }
        ]
      };
    }
    if (endpoint === "artifacts/family") {
      return { html: "<html><body>family</body></html>", report: { group: "G", pools: [] } };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "member@example.invalid",
        uploading,
        matched: uploading,
        running: true,
        slots: uploading ? [{ binding: "a".repeat(64), code: "11223344", state: "active", active: true }] : []
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "stop") {
      if (stopState === "stopped") uploading = false;
      return { state: stopState };
    }
    return {};
  });

  await env.page.open();
  assert.equal(artifactsCalls, 1);
  assert.equal(env.artList.querySelectorAll(".art-row").length, 2);
  assert.equal(env.toolbar.hidden, true);
  assert.equal(env.manage.hidden, false);

  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(artifactsCalls, 1);

  // Stop returning non-'stopped' state must NOT trigger load().
  env.stopBtn.click();
  await flushMicrotasks();
  assert.equal(artifactsCalls, 1, "failed stop must not trigger api('artifacts')");

  // Stop succeeding must call api('artifacts') once, remove builtin:family, and restore toolbar/manage visibility.
  stopState = "stopped";
  env.stopBtn.click();
  await flushMicrotasks();

  assert.equal(artifactsCalls, 2, "successful stop must call api('artifacts') exactly once");
  const rows = env.artList.querySelectorAll(".art-row");
  assert.equal(rows.length, 1);
  assert.doesNotMatch(env.artList.textContent, /Family usage/);
  assert.equal(env.toolbar.hidden, false);
  assert.equal(env.manage.hidden, true);

  // Also verify exiting builtin:family preview safely when load() removes family.
  uploading = true;
  await env.page.reload();
  const familyRow = env.artList.querySelector(".art-row");
  assert.match(familyRow.textContent, /Family usage/);
  familyRow.click();
  await flushMicrotasks();
  assert.equal(env.artView.hidden, false, "expected active builtin:family preview");
  assert.ok(env.artStage.querySelector("#artFrame"), "expected mounted preview iframe");

  uploading = false;
  await env.page.reload();
  assert.equal(env.artView.hidden, true, "removing builtin:family must exit stale preview");
  assert.equal(env.artList.hidden, false);
  assert.equal(env.artStage.children.length, 0);

  env.page.unmount();
});

test("artifacts.js perform('stop-slot') refreshes /api/artifacts, keeping builtin:family on non-last slot and removing on last slot", async () => {
  const bindingA = "a".repeat(64);
  const bindingB = "b".repeat(64);
  let slots = [
    { binding: bindingA, code: "11223344", state: "active", active: true },
    { binding: bindingB, code: "99aabbcc", state: "standby", active: false }
  ];
  let artifactsCalls = 0;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      artifactsCalls++;
      const hasSlots = slots.length > 0;
      return {
        family: hasSlots,
        familyJoin: true,
        familyAdmin: !hasSlots,
        familyUploading: hasSlots,
        artifacts: []
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "member@example.invalid",
        uploading: slots.length > 0,
        matched: slots.some(s => s.active),
        running: true,
        slots: [...slots]
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "stop") {
      slots = slots.filter(s => s.binding !== body.binding);
      return { state: "stopped" };
    }
    return {};
  });

  await env.page.open();
  assert.equal(artifactsCalls, 1);
  assert.match(env.artList.textContent, /Family usage/);

  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(artifactsCalls, 1);

  // Unbind first of two slots -> uploading stays true, perform() refreshes /api/artifacts once, builtin:family stays.
  env.slotsBox.querySelectorAll("button.family-slot-unbind")[0].click();
  await flushMicrotasks();
  assert.equal(artifactsCalls, 1, "first arm click must not call api('artifacts')");
  env.slotsBox.querySelectorAll("button.family-slot-unbind")[0].click();
  await flushMicrotasks();

  assert.equal(artifactsCalls, 2, "unbinding non-last slot must refresh /api/artifacts once");
  assert.match(env.artList.textContent, /Family usage/, "builtin:family must remain while another slot is bound");
  assert.equal(env.toolbar.hidden, true);
  assert.equal(env.manage.hidden, false);

  // Unbind last slot -> uploading flips true -> false, deduplicated to 1 api('artifacts') call, builtin:family removed.
  env.slotsBox.querySelectorAll("button.family-slot-unbind")[0].click();
  await flushMicrotasks();
  env.slotsBox.querySelectorAll("button.family-slot-unbind")[0].click();
  await flushMicrotasks();

  assert.equal(artifactsCalls, 3, "unbinding last slot must deduplicate /api/artifacts refresh to one call");
  assert.doesNotMatch(env.artList.textContent, /Family usage/, "builtin:family must be removed when last slot is unbound");
  assert.equal(env.toolbar.hidden, false);
  assert.equal(env.manage.hidden, true);

  env.page.unmount();
});

test("artifacts.js refreshes /api/artifacts after join/stop even if #artFamily is collapsed mid-flight, and load() failure does not block busy unlock", async () => {
  let uploading = false;
  let artifactsCalls = 0;
  let failNextArtifacts = false;
  let pendingJoin = null;
  let pendingStop = null;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      artifactsCalls++;
      if (failNextArtifacts) {
        failNextArtifacts = false;
        return Promise.reject(new Error("network down"));
      }
      return {
        family: uploading,
        familyJoin: true,
        familyAdmin: !uploading,
        familyUploading: uploading,
        artifacts: []
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "member@example.invalid",
        uploading,
        matched: uploading,
        running: true,
        slots: uploading ? [{ binding: "a".repeat(64), code: "11223344", state: "active", active: true }] : []
      };
    }
    if (endpoint === "artifacts/family/join") {
      pendingJoin = deferred();
      return pendingJoin.promise;
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "stop") {
      pendingStop = deferred();
      return pendingStop.promise;
    }
    return {};
  });

  await env.page.open();
  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(artifactsCalls, 1);

  // Start join, collapse #artFamily before join resolves.
  env.serverInput.value = "https://family.example";
  env.inviteInput.value = "CODE-1";
  env.consentInput.checked = true;
  env.form.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.ok(pendingJoin, "expected in-flight join request");

  env.join.open = false;
  env.join.ontoggle();

  uploading = true;
  pendingJoin.resolve({ joined: true, configured: true });
  await flushMicrotasks();

  assert.equal(artifactsCalls, 2, "join must still call api('artifacts') when panel was collapsed mid-flight");
  assert.match(env.artList.textContent, /Family usage/);
  assert.equal(env.toolbar.hidden, true);
  assert.equal(env.manage.hidden, false);

  // Reopen panel (check() observes uploading false -> true and syncs once), start stop, collapse mid-flight,
  // and fail /api/artifacts -> busy must still unlock and report error.
  env.join.open = true;
  await env.join.ontoggle();
  const callsBeforeStop = artifactsCalls;
  env.stopBtn.click();
  await flushMicrotasks();
  assert.ok(pendingStop, "expected in-flight stop request");

  env.join.open = false;
  env.join.ontoggle();

  uploading = false;
  failNextArtifacts = true;
  pendingStop.resolve({ state: "stopped" });
  await flushMicrotasks();

  assert.equal(artifactsCalls, callsBeforeStop + 1, "stop must still call api('artifacts') when panel was collapsed mid-flight");
  assert.equal(env.statusErrors.length, 1, "load() network failure should be reported via statusErr");
  assert.equal(env.checkBtn.disabled, false, "load() failure must not leave panel buttons disabled");

  env.page.unmount();
});

test("artifacts.js check() syncs /api/artifacts on uploading flip (poll & manual) while configure/refresh/sync without flip do not", async () => {
  let uploading = true;
  let artifactsCalls = 0;

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      artifactsCalls++;
      return {
        family: uploading,
        familyJoin: true,
        familyAdmin: !uploading,
        familyUploading: uploading,
        artifacts: []
      };
    }
    if (endpoint === "artifacts/family/manage" && body?.action === "status") {
      return {
        signedIn: true,
        activeAccount: "member@example.invalid",
        uploading,
        matched: uploading,
        running: true,
        slots: uploading ? [{ binding: "a".repeat(64), code: "11223344", state: "active", active: true }] : []
      };
    }
    if (endpoint === "artifacts/family/manage") {
      return { state: body?.action === "configure" ? "configured" : "sent" };
    }
    return {};
  });

  await env.page.open();
  assert.equal(artifactsCalls, 1);

  env.join.open = true;
  await env.join.ontoggle();
  assert.equal(artifactsCalls, 1, "first open must not call api('artifacts')");

  // Manual check with unchanged uploading -> no load()
  await env.checkBtn.onclick();
  assert.equal(artifactsCalls, 1);

  // configure / refresh / sync with unchanged uploading -> no load()
  env.configureBtn.click();
  await flushMicrotasks();
  env.refreshBtn.click();
  await flushMicrotasks();
  env.syncBtn.click();
  await flushMicrotasks();
  assert.equal(artifactsCalls, 1, "configure/refresh/sync must not trigger load() when uploading is unchanged");

  // Background poll detects uploading flip true -> false -> triggers load() once
  uploading = false;
  const pollTimer = env.timers.findLast(t => !t.cleared && t.delay === 5000);
  assert.ok(pollTimer, "expected active 5000ms poll timer");
  pollTimer.fn();
  await flushMicrotasks();

  assert.equal(artifactsCalls, 2, "background poll uploading flip true->false must trigger api('artifacts')");
  assert.doesNotMatch(env.artList.textContent, /Family usage/);
  assert.equal(env.toolbar.hidden, false);
  assert.equal(env.manage.hidden, true);

  // Manual check detects uploading flip false -> true -> triggers load() once
  uploading = true;
  await env.checkBtn.onclick();
  assert.equal(artifactsCalls, 3, "manual check uploading flip false->true must trigger api('artifacts')");
  assert.match(env.artList.textContent, /Family usage/);
  assert.equal(env.toolbar.hidden, true);
  assert.equal(env.manage.hidden, false);

  env.page.unmount();
});

test("artifacts.js load() discards stale out-of-order responses, preserves active preview/search, and ignores post-unmount responses", async () => {
  const req1 = deferred();
  const req2 = deferred();
  const req3 = deferred();
  const req4 = deferred();
  let callCount = 0;

  const art1 = {
    id: "art-1",
    title: "Report One",
    description: "Weekly metrics",
    url: "http://127.0.0.1:7863/a/art-1",
    versions: [{ n: 1, url: "http://127.0.0.1:7863/a/art-1" }]
  };

  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      callCount++;
      if (callCount === 1) return req1.promise;
      if (callCount === 2) return req2.promise;
      if (callCount === 3) return req3.promise;
      return req4.promise;
    }
    return {};
  });

  // Fire two concurrent load() calls
  const p1 = env.page.open();
  const p2 = env.page.reload();
  assert.equal(callCount, 2);

  // Newer response resolves first
  req2.resolve({
    family: true,
    familyJoin: true,
    familyAdmin: false,
    familyUploading: true,
    artifacts: [art1]
  });
  await p2;

  assert.equal(env.toolbar.hidden, true);
  assert.equal(env.manage.hidden, false);
  assert.equal(env.artList.querySelectorAll(".art-row").length, 2);

  // Set search query and open preview of art-1
  env.artQ.value = "Report";
  env.artQ.oninput({ target: env.artQ });
  const visibleRows = env.artList.querySelectorAll(".art-row");
  assert.equal(visibleRows.length, 1);
  visibleRows[0].click();
  await flushMicrotasks();

  const frameBefore = env.artStage.querySelector("#artFrame");
  assert.ok(frameBefore, "expected mounted iframe for art-1 preview");
  assert.equal(env.artView.hidden, false);

  // Older (stale) response resolves later and must be discarded
  req1.resolve({
    family: false,
    familyJoin: true,
    familyAdmin: true,
    familyUploading: false,
    artifacts: []
  });
  await p1;

  assert.equal(env.toolbar.hidden, true, "stale load() must not overwrite newer canAdmin/.family-toolbar");
  assert.equal(env.manage.hidden, false, "stale load() must not overwrite newer #artFamilyManage.hidden");
  assert.equal(env.artView.hidden, false, "stale load() must not close active preview");
  assert.strictEqual(env.artStage.querySelector("#artFrame"), frameBefore, "stale load() must not replace preview iframe");
  assert.equal(env.artQ.value, "Report", "search input must be preserved");

  // Newer load() while still previewing art-1 (still present) must keep iframe untouched and search intact
  const p3 = env.page.reload();
  req3.resolve({
    family: false,
    familyJoin: true,
    familyAdmin: true,
    familyUploading: false,
    artifacts: [art1]
  });
  await p3;

  assert.equal(env.artView.hidden, false, "valid previewed artifact must stay open");
  assert.strictEqual(env.artStage.querySelector("#artFrame"), frameBefore, "valid preview iframe must not be reloaded");
  assert.equal(env.artQ.value, "Report");

  // Post-unmount in-flight load() response (and error) must be ignored
  const p4 = env.page.reload();
  env.page.unmount();
  req4.reject(new Error("late failure after unmount"));
  await p4;
  assert.equal(env.statusErrors.length, 0, "post-unmount load() error must be ignored");
});

test("artifacts.js saveCapacity enforces canAdmin, parameter bounds, savingCapacity concurrency lock, and revision rollback", async () => {
  // 1. Non-admin (canAdmin === false) must silently ignore member-limit, capacity, and refresh-quotas messages
  const nonAdminCalls = [];
  const nonAdminEnv = bootArtifacts((endpoint, body) => {
    nonAdminCalls.push({ endpoint, body });
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: false, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      return { html: "<html><body>member</body></html>", report: { group: "晴空家庭", pools: [] } };
    }
    return {};
  });
  await nonAdminEnv.page.open();
  nonAdminEnv.artList.querySelector(".art-row").click();
  await flushMicrotasks();
  const nonAdminFrame = nonAdminEnv.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  const nonAdminWin = nonAdminFrame.contentWindow;
  const beforeNonAdminCalls = nonAdminCalls.length;
  await nonAdminEnv.dispatchWindowMessage({ origin: "null", source: nonAdminWin, data: { type: "family:member-limit", email: "a@example.invalid", quotaLimitX: 10, revision: 1 } });
  await nonAdminEnv.dispatchWindowMessage({ origin: "null", source: nonAdminWin, data: { type: "family:capacity", name: "晴空家庭", pool: "Gemini", capacityX: 50, revision: 1 } });
  await nonAdminEnv.dispatchWindowMessage({ origin: "null", source: nonAdminWin, data: { type: "family:refresh-quotas" } });
  assert.equal(nonAdminCalls.length, beforeNonAdminCalls, "non-admin must not issue admin or refresh-quotas API calls");
  assert.equal(nonAdminFrame._posted.length, 0, "non-admin write/refresh messages must be ignored");
  nonAdminEnv.page.unmount();

  // 2. Admin: parameter validation, savingCapacity lock, revision mismatch rollback, and success soft refresh
  const adminCalls = [];
  let pendingAdmin = null;
  let nextAdminResult = null;
  let reportFetchCount = 0;
  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      reportFetchCount++;
      return { html: "<html><body>admin</body></html>", report: { revision: 8, reports: [{ group: "晴空家庭", pools: [] }] } };
    }
    if (endpoint === "artifacts/family/admin") {
      adminCalls.push(body?.request);
      if (pendingAdmin) return pendingAdmin.promise;
      if (typeof nextAdminResult === "function") return nextAdminResult(body?.request);
      return nextAdminResult;
    }
    return {};
  });

  await env.page.open();
  env.artList.querySelector(".art-row").click();
  await flushMicrotasks();
  const frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  frame.dataset.loaded = "1";
  const frameWin = frame.contentWindow;
  const initialReportFetches = reportFetchCount;

  // Invalid family:member-limit payloads -> rejected locally without API call
  const invalidMemberLimits = [
    { email: "", quotaLimitX: 10, revision: 1 },
    { email: "x".repeat(81), quotaLimitX: 10, revision: 1 },
    { email: "a@b.c", quotaLimitX: -1, revision: 1 },
    { email: "a@b.c", quotaLimitX: 10001, revision: 1 },
    { email: "a@b.c", quotaLimitX: NaN, revision: 1 },
    { email: "a@b.c", quotaLimitPct: -0.1, revision: 1 },
    { email: "a@b.c", quotaLimitPct: 100.1, revision: 1 },
    { email: "a@b.c", revision: 1 },
    { email: "a@b.c", quotaLimitX: 10, cycleQuotaLimitUntil: -5, revision: 1 },
    { email: "a@b.c", quotaLimitX: 10, revision: 0 },
    { email: "a@b.c", quotaLimitX: 10, revision: 1.5 }
  ];
  for (const data of invalidMemberLimits) {
    await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:member-limit", ...data } });
    assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:member-limit-result", ok: false, email: data.email });
  }
  assert.equal(adminCalls.length, 0, "invalid member-limit payloads must not call admin API");

  // Invalid family:capacity payloads -> rejected locally without API call
  const invalidCapacities = [
    { name: "", pool: "Gemini", capacityX: 10, revision: 1 },
    { name: "g".repeat(81), pool: "Gemini", capacityX: 10, revision: 1 },
    { name: "晴空家庭", pool: "", capacityX: 10, revision: 1 },
    { name: "晴空家庭", pool: "p".repeat(17), capacityX: 10, revision: 1 },
    { name: "晴空家庭", pool: "Gemini", capacityX: -1, revision: 1 },
    { name: "晴空家庭", pool: "Gemini", capacityX: 10001, revision: 1 },
    { name: "晴空家庭", pool: "Gemini", capacityX: NaN, revision: 1 },
    { name: "晴空家庭", pool: "Gemini", capacityX: 10, revision: 0 }
  ];
  for (const data of invalidCapacities) {
    await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:capacity", ...data } });
    assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:capacity-result", ok: false });
  }
  assert.equal(adminCalls.length, 0, "invalid capacity payloads must not call admin API");

  // Concurrency lock (savingCapacity) & revision mismatch rollback
  pendingAdmin = deferred();
  const capFlight = env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:capacity", name: "晴空家庭", pool: "Gemini", capacityX: 96.5, revision: 5 }
  });
  assert.equal(adminCalls.length, 1);

  // Concurrent capacity & member-limit while first is in-flight must be rejected immediately
  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:capacity", name: "晴空家庭", pool: "Gemini", capacityX: 80, revision: 5 }
  });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:capacity-result", ok: false });

  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:member-limit", email: "alice@example.invalid", quotaLimitX: 12, revision: 5 }
  });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:member-limit-result", ok: false, email: "alice@example.invalid" });
  assert.equal(adminCalls.length, 1, "savingCapacity lock must prevent concurrent admin writes");

  // Resolve first request with stale/mismatched revision (5 instead of 6) -> rollback (ok: false, no soft refresh)
  pendingAdmin.resolve({ revision: 5 });
  await capFlight;
  pendingAdmin = null;
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:capacity-result", ok: false });
  assert.equal(reportFetchCount, initialReportFetches, "revision mismatch must not trigger soft refresh");

  // Lock released: member-limit with revision mismatch rejects, then matching revision succeeds and soft-refreshes
  nextAdminResult = { revision: 5 };
  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:member-limit", email: "alice@example.invalid", quotaLimitPct: 25, revision: 5 }
  });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:member-limit-result", ok: false, email: "alice@example.invalid" });
  assert.equal(reportFetchCount, initialReportFetches);

  nextAdminResult = { revision: 6 };
  const postedBeforeMemberOk = frame._posted.length;
  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: {
      type: "family:member-limit",
      email: "alice@example.invalid",
      quotaLimitX: 20,
      quotaLimitPct: 0,
      cycleOnly: true,
      cycleQuotaLimitUntil: 1798000000000,
      revision: 5
    }
  });
  assert.deepEqual({ ...adminCalls.at(-1) }, {
    action: "set-member-limit",
    ledgerOnly: true,
    email: "alice@example.invalid",
    revision: 5,
    quotaLimitX: 20,
    quotaLimitPct: 0,
    cycleOnly: true,
    cycleQuotaLimitUntil: 1798000000000
  });
  const memberOkMsgs = frame._posted.slice(postedBeforeMemberOk).map(x => ({ ...x.msg }));
  assert.deepEqual(memberOkMsgs[0], { type: "family:member-limit-result", ok: true, email: "alice@example.invalid" });
  assert.equal(memberOkMsgs[1]?.type, "family:report-update");
  assert.equal(memberOkMsgs[1]?.fromPoll, false);

  // Valid family:capacity with matching revision -> ok: true + forced soft refresh
  nextAdminResult = { revision: 7 };
  const postedBeforeCapOk = frame._posted.length;
  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:capacity", name: "晴空家庭", pool: "Gemini", capacityX: 96.5, revision: 6 }
  });
  assert.deepEqual({ ...adminCalls.at(-1) }, {
    action: "capacity",
    ledgerOnly: true,
    name: "晴空家庭",
    pool: "Gemini",
    capacityX: 96.5,
    revision: 6
  });
  const capOkMsgs = frame._posted.slice(postedBeforeCapOk).map(x => ({ ...x.msg }));
  assert.deepEqual(capOkMsgs[0], { type: "family:capacity-result", ok: true });
  assert.equal(capOkMsgs[1]?.type, "family:report-update");

  // Network error during capacity save -> ok: false and releases lock
  nextAdminResult = () => Promise.reject(new Error("boom"));
  await env.dispatchWindowMessage({
    origin: "null",
    source: frameWin,
    data: { type: "family:capacity", name: "晴空家庭", pool: "Gemini", capacityX: 100, revision: 7 }
  });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:capacity-result", ok: false });

  env.page.unmount();
});

test("artifacts.js family:refresh-quotas enforces re-entrancy lock, delayed 350ms soft refresh, and error recovery", async () => {
  let refreshCalls = 0;
  let reportCalls = 0;
  let refreshResponder = () => ({ ok: true, completed: true });

  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      reportCalls++;
      return { html: "<html><body>admin</body></html>", report: { revision: 3, reports: [{ group: "晴空家庭", pools: [] }] } };
    }
    if (endpoint === "artifacts/family/refresh-all-quotas") {
      refreshCalls++;
      return refreshResponder();
    }
    return {};
  });

  await env.page.open();
  env.artList.querySelector(".art-row").click();
  await flushMicrotasks();
  const frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  const frameWin = frame.contentWindow;
  const baseReportCalls = reportCalls;

  // 1. Re-entrancy lock: second message while in-flight is ignored
  const flight = deferred();
  refreshResponder = () => flight.promise;
  const p1 = env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  assert.equal(refreshCalls, 1, "refreshingQuotas lock must ignore re-entrant refresh-quotas");
  assert.equal(frame._posted.filter(m => m.msg.type === "family:refresh-quotas-status").length, 1);

  flight.resolve({ ok: true, completed: true, message: "刷新完成" });
  await p1;
  assert.equal(frame._posted.at(-1).msg.type, "family:refresh-quotas-result");
  assert.equal(frame._posted.at(-1).msg.ok, true);

  // Completed refresh schedules 350ms delayed softUpdateFamilyReport
  const delayTimer = env.timers.findLast(t => !t.cleared && t.delay === 350);
  assert.ok(delayTimer, "expected 350ms delayed soft refresh timer after completed quota refresh");
  await delayTimer.fn();
  await flushMicrotasks();
  assert.equal(reportCalls, baseReportCalls + 1);
  assert.equal(frame._posted.at(-1).msg.type, "family:report-update");

  // 2. Cooldown / async refreshing results must NOT schedule 350ms delayed refresh
  const timersBeforeCool = env.timers.length;
  refreshResponder = () => ({ ok: true, cooldown: true, cooldownSeconds: 45 });
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  assert.equal(env.timers.slice(timersBeforeCool).filter(t => t.delay === 350).length, 0, "cooldown must not schedule 350ms refresh");

  const timersBeforeAsync = env.timers.length;
  refreshResponder = () => ({ ok: true, remote: true, refreshing: true });
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  assert.equal(env.timers.slice(timersBeforeAsync).filter(t => t.delay === 350).length, 0, "async refreshing must not schedule 350ms refresh");

  // 3. API rejection posts failure result and releases lock
  refreshResponder = () => Promise.reject(new Error("network down"));
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  assert.equal(frame._posted.at(-1).msg.type, "family:refresh-quotas-result");
  assert.equal(frame._posted.at(-1).msg.ok, false);
  assert.match(frame._posted.at(-1).msg.message, /刷新失败/);

  refreshResponder = () => ({ ok: true, completed: true });
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh-quotas" } });
  assert.equal(refreshCalls, 5, "lock must be released after error");

  env.page.unmount();
});

test("artifacts.js softUpdateFamilyReport deduplicates family:poll-report, drops out-of-order responses, and posts errors", async () => {
  let familyFetchSeq = 0;
  let fetchResponder = () => ({ html: "<html><body>ok</body></html>", report: { group: "晴空家庭", pools: [] } });

  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      familyFetchSeq++;
      return fetchResponder(familyFetchSeq);
    }
    return {};
  });

  await env.page.open();
  env.artList.querySelector(".art-row").click();
  await flushMicrotasks();
  const frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  frame.dataset.loaded = "1";
  const frameWin = frame.contentWindow;
  const baseSeq = familyFetchSeq;

  // 1. Two concurrent family:poll-report messages coalesce onto a single familyPollFlight
  const poll1 = deferred();
  const force2 = deferred();
  fetchResponder = seq => (seq === baseSeq + 1 ? poll1.promise : force2.promise);

  const pollA = env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:poll-report" } });
  const pollB = env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:poll-report" } });
  assert.equal(familyFetchSeq, baseSeq + 1, "concurrent family:poll-report must share single familyPollFlight");

  // 2. Forced family:refresh increments familyReportSeq; if it resolves first, stale poll1 is discarded
  const forced = env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:refresh" } });
  assert.equal(familyFetchSeq, baseSeq + 2, "forced family:refresh must bypass familyPollFlight");

  const postedBeforeSeq = frame._posted.length;
  force2.resolve({ report: { group: "晴空家庭", pools: [{ name: "NewerPool" }] }, localStatus: { active: true } });
  await forced;
  const newerMsg = frame._posted.at(-1).msg;
  assert.equal(newerMsg.type, "family:report-update");
  assert.equal(newerMsg.payload.pools[0].name, "NewerPool");
  assert.equal(newerMsg.fromPoll, false);

  poll1.resolve({ report: { group: "晴空家庭", pools: [{ name: "StalePool" }] } });
  await Promise.all([pollA, pollB]);
  assert.equal(frame._posted.length, postedBeforeSeq + 1, "stale out-of-order poll response must be discarded by familyReportSeq");

  // 3. Error report ({ report: { error: 'denied' } }) posts family:report-update-error with denied
  fetchResponder = () => ({ report: { error: "denied" } });
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:poll-report" } });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:report-update-error", error: "denied", fromPoll: true });

  // 4. Network exception posts family:report-update-error with unavailable
  fetchResponder = () => Promise.reject(new Error("offline"));
  await env.dispatchWindowMessage({ origin: "null", source: frameWin, data: { type: "family:poll-report" } });
  assert.deepEqual({ ...frame._posted.at(-1).msg }, { type: "family:report-update-error", error: "unavailable", fromPoll: true });

  env.page.unmount();
});

test("artifacts.js #familyDesk covers connect, CRUD, order sorting/grouping/search, policy save, and authorization revoke", async () => {
  const adminCalls = [];
  let connected = false;
  let revision = 1;
  const stateBook = {
    revision,
    families: ["晴空家庭"],
    owners: { "晴空家庭": "owner@example.invalid" },
    policy: {
      intervalSeconds: 300,
      autoUpgrade: true,
      latest: { agy: "0.5.0", magpie: "1.2.0" },
      releases: { agy: ["0.5.0", "0.4.9"], magpie: ["1.2.0"] },
      selected: { agy: "", magpie: "" }
    },
    customers: [
      {
        email: "alice@example.invalid",
        salutation: "小林",
        contact: "wx-alice",
        family: "晴空家庭",
        source: "闲鱼",
        intent: "续费意向强",
        terms: [
          { start: "2026-12-01", end: "2027-01-01", fen: 9990, product: "AGY 家庭组" },
          { start: "2027-01-01", end: "2027-02-01", fen: 8800, product: "AGY 家庭组" }
        ]
      },
      {
        email: "bob@example.invalid",
        salutation: "阿澄",
        contact: "wx-bob",
        family: "晴空家庭",
        source: "微信",
        intent: "待跟进",
        terms: [
          { start: "2026-12-15", end: "2027-01-15", fen: 12000, product: "仅网页" }
        ]
      }
    ],
    access: { "alice@example.invalid": "active" },
    devices: {
      "alice@example.invalid": [
        { deviceId: "dev-1", label: "公司电脑", state: "active", client: "agy", version: "0.5.0", online: true }
      ]
    }
  };

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family/admin") {
      adminCalls.push(body);
      const req = body?.request || {};
      if (!connected) {
        if (body?.key) {
          connected = true;
          return JSON.parse(JSON.stringify(stateBook));
        }
        return { failed: true, error: "denied" };
      }
      if (req.action === "create") {
        stateBook.families.push(req.name);
        if (req.ownerEmail) stateBook.owners[req.name] = req.ownerEmail;
        stateBook.revision = ++revision;
      } else if (req.action === "family-owner") {
        stateBook.owners[req.name] = req.ownerEmail;
        stateBook.revision = ++revision;
      } else if (req.action === "delete-family") {
        stateBook.families = stateBook.families.filter(f => f !== req.name);
        delete stateBook.owners[req.name];
        stateBook.revision = ++revision;
      } else if (req.action === "add") {
        stateBook.customers.push({
          email: req.email,
          salutation: req.salutation,
          contact: req.contact,
          family: req.family,
          source: req.source,
          intent: req.intent,
          terms: [req.term]
        });
        stateBook.revision = ++revision;
      } else if (req.action === "profile") {
        const cust = stateBook.customers.find(c => c.email === req.email);
        if (cust) cust.salutation = req.salutation;
        stateBook.revision = ++revision;
      } else if (req.action === "renew") {
        const cust = stateBook.customers.find(c => c.email === req.email);
        if (cust) cust.terms.push(req.term);
        stateBook.revision = ++revision;
      } else if (req.action === "policy") {
        stateBook.policy.intervalSeconds = req.intervalSeconds;
        stateBook.policy.autoUpgrade = req.autoUpgrade;
        stateBook.policy.selected = req.selections || {};
        stateBook.revision = ++revision;
      } else if (req.action === "revoke") {
        if (req.deviceId) {
          stateBook.devices[req.email] = (stateBook.devices[req.email] || []).filter(d => d.deviceId !== req.deviceId);
        } else {
          delete stateBook.access[req.email];
          delete stateBook.devices[req.email];
        }
        stateBook.revision = ++revision;
      }
      return JSON.parse(JSON.stringify(stateBook));
    }
    return {};
  });

  // Wire tab buttons inside .fd-tabs and .fd-owner-title inside .fd-owner-editor so FakeElement queries succeed
  const tabsEl = env.desk.querySelector(".fd-tabs");
  const ordersTab = env.doc.createElement("button");
  ordersTab.setAttribute("data-mode", "orders");
  const customersTab = env.doc.createElement("button");
  customersTab.setAttribute("data-mode", "customers");
  tabsEl.append(ordersTab, customersTab);
  const ownerTitle = env.doc.createElement("span");
  ownerTitle.className = "fd-owner-title";
  env.desk.querySelector(".fd-owner-editor").append(ownerTitle);

  await env.page.open();

  // 1. Open desk while disconnected -> shows connect form; submitting clears key and loads book
  env.officeBtn.click();
  await flushMicrotasks();
  const connectForm = env.desk.querySelector(".fd-connect");
  assert.equal(connectForm.hidden, false);
  connectForm.elements.server.value = "https://usage.example.org";
  connectForm.elements.key.value = "k".repeat(64);
  connectForm.onsubmit({ preventDefault() {} });
  assert.equal(connectForm.elements.key.value, "", "connect submit must clear admin key input immediately");
  await flushMicrotasks();
  assert.equal(connectForm.hidden, true);
  assert.equal(adminCalls.at(-1).server, "https://usage.example.org");
  assert.equal(adminCalls.at(-1).key, "k".repeat(64));

  // 2. Order view sorting (priceLow / priceHigh), grouping (product), and search filtering
  const tbody = env.desk.querySelector("tbody");
  const orderSort = env.desk.querySelector(".fd-order-sort");
  const orderGroup = env.desk.querySelector(".fd-order-group");
  const searchInput = env.desk.querySelector("[type=search]");

  orderSort.value = "priceLow";
  orderSort.onchange();
  assert.match(tbody.children[0].textContent, /¥88\.00/);

  orderSort.value = "priceHigh";
  orderSort.onchange();
  assert.match(tbody.children[0].textContent, /¥120\.00/);

  orderGroup.value = "product";
  orderGroup.onchange();
  const groupRows = tbody.querySelectorAll(".fd-group-row");
  assert.equal(groupRows.length, 2);
  assert.ok(groupRows.some(r => r.textContent === "AGY 家庭组 · 2 笔"));
  assert.ok(groupRows.some(r => r.textContent === "仅网页 · 1 笔"));

  searchInput.value = "alice@example.invalid";
  searchInput.oninput();
  assert.equal(tbody.querySelectorAll(".fd-group-row").length, 1);
  assert.equal(tbody.children.length, 3, "1 group header + 2 Alice orders");
  searchInput.value = "";
  orderGroup.value = "";
  searchInput.oninput();

  // 3. Switch to customers view -> create empty family, bind owner, delete empty family
  tabsEl.onclick({ target: customersTab });
  const createForm = env.desk.querySelector(".fd-create");
  createForm.elements.group.value = "海风家庭";
  createForm.elements.ownerEmail.value = "sea@example.invalid";
  createForm.onsubmit({ preventDefault() {}, target: createForm });
  await flushMicrotasks();
  assert.deepEqual({ ...adminCalls.at(-1).request }, {
    revision: 1,
    ledgerOnly: true,
    action: "create",
    name: "海风家庭",
    ownerEmail: "sea@example.invalid"
  });

  // Update owner on 海风家庭 via .fd-families chip button
  const familyBar = env.desk.querySelector(".fd-families");
  const editOwnerBtns = familyBar.querySelectorAll("button").filter(b => b.textContent === "改主号");
  assert.ok(editOwnerBtns.length >= 2);
  editOwnerBtns[1].click();
  const ownerForm = env.desk.querySelector(".fd-owner-editor");
  assert.equal(ownerForm.dataset.family, "海风家庭");
  ownerForm.elements.ownerEmail.value = "sea2@example.invalid";
  ownerForm.onsubmit({ preventDefault() {}, target: ownerForm });
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "family-owner");
  assert.equal(adminCalls.at(-1).request.ownerEmail, "sea2@example.invalid");

  // Delete empty family 海风家庭
  const delEmptyBtn = familyBar.querySelectorAll("button").find(b => b.textContent === "删除空组");
  assert.ok(delEmptyBtn, "empty family chip must offer 删除空组 button");
  delEmptyBtn.click();
  assert.match(env.desk.querySelector(".fd-warning").textContent, /海风家庭/);
  env.desk.querySelector(".fd-yes").click();
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "delete-family");
  assert.equal(adminCalls.at(-1).request.name, "海风家庭");

  // Reset familyFilter back to all families so existing customers render
  const familyFilter = env.desk.querySelector(".fd-family-filter");
  familyFilter.dataset.value = "";
  env.desk.querySelector(".fd-refresh").click();
  await flushMicrotasks();

  // 4. Add customer, edit profile, and renew order
  env.desk.querySelector(".fd-add").click();
  const editor = env.desk.querySelector(".fd-editor");
  editor.elements.email.value = "carol@example.invalid";
  editor.elements.salutation.value = "小禾";
  editor.elements.contact.value = "wx-carol";
  editor.elements.product.value = "AGY 家庭组";
  editor.elements.price.value = "50";
  editor.elements.start.value = "2026-12-20";
  editor.elements.end.value = "2027-01-19";
  editor.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "add");
  assert.equal(adminCalls.at(-1).request.email, "carol@example.invalid");
  assert.equal(adminCalls.at(-1).request.term.fen, 5000);

  const editProfileBtn = tbody.querySelectorAll("button").find(b => b.textContent === "编辑客户");
  editProfileBtn.click();
  editor.elements.salutation.value = "小林Pro";
  editor.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "profile");
  assert.equal(adminCalls.at(-1).request.salutation, "小林Pro");

  const renewBtn = tbody.querySelectorAll("button").find(b => b.textContent === "登记续费");
  renewBtn.click();
  editor.elements.price.value = "66";
  editor.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "renew");
  assert.equal(adminCalls.at(-1).request.term.fen, 6600);

  // 5. Switch to plugins mode -> save policy & revoke single device + full authorization
  env.desk.close();
  env.memberSettingsBtn.click();
  await flushMicrotasks();

  const policyForm = env.desk.querySelector(".fd-policy");
  const intervalInput = env.desk.querySelector(".fd-interval");
  const autoUpgrade = env.desk.querySelector(".fd-auto-upgrade");
  intervalInput.value = "2";
  autoUpgrade.checked = false;
  policyForm.onsubmit({ preventDefault() {} });
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "policy");
  assert.equal(adminCalls.at(-1).request.intervalSeconds, 120);
  assert.equal(adminCalls.at(-1).request.autoUpgrade, false);
  assert.deepEqual({ ...adminCalls.at(-1).request.selections }, { agy: "", magpie: "" });

  // Single-device revoke
  const devRevokeBtn = tbody.querySelectorAll("button").find(b => b.textContent === "撤销此设备");
  assert.ok(devRevokeBtn, "expected single-device revoke button");
  devRevokeBtn.click();
  assert.match(env.desk.querySelector(".fd-warning").textContent, /公司电脑/);
  env.desk.querySelector(".fd-yes").click();
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "revoke");
  assert.equal(adminCalls.at(-1).request.email, "alice@example.invalid");
  assert.equal(adminCalls.at(-1).request.deviceId, "dev-1");

  // Full member authorization revoke
  const fullRevokeBtn = tbody.querySelectorAll("button").find(b => b.textContent === "撤销");
  assert.ok(fullRevokeBtn, "expected full member revoke button");
  fullRevokeBtn.click();
  assert.match(env.desk.querySelector(".fd-warning").textContent, /撤销全部设备/);
  env.desk.querySelector(".fd-yes").click();
  await flushMicrotasks();
  assert.equal(adminCalls.at(-1).request.action, "revoke");
  assert.equal(adminCalls.at(-1).request.email, "alice@example.invalid");
  assert.equal("deviceId" in adminCalls.at(-1).request, false);

  env.page.unmount();
});

test("artifacts.js saveCapacity passes family param, isolates per-family locks, debounces duplicates, and echoes family in status/result", async () => {
  const refreshCalls = [];
  const gates = new Map();

  const env = bootArtifacts((endpoint, body) => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      return {
        html: '<html lang="zh-CN"><body>ok</body></html>',
        report: { reports: [{ group: "Family-A", owner: "a@example.invalid", pools: [] }] }
      };
    }
    if (endpoint === "artifacts/family/refresh-all-quotas") {
      const key = body?.family || "__all__";
      refreshCalls.push({ body });
      const gate = deferred();
      gates.set(key, gate);
      return gate.promise;
    }
    return {};
  });

  await env.page.open();
  const familyRow = env.artList.querySelector(".art-row");
  assert.ok(familyRow, "expected built-in family row");
  familyRow.click();
  await flushMicrotasks();

  const frame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(frame, "expected mounted family iframe");

  const sendFromFrame = (data) => env.dispatchWindowMessage({
    origin: "null",
    source: frame.contentWindow,
    data
  });

  // 1. Trigger Family-A (with surrounding whitespace) and Family-B concurrently -> both pass through
  const pA = sendFromFrame({ type: "family:refresh-quotas", family: "  Family-A  " });
  const pADup = sendFromFrame({ type: "family:refresh-quotas", family: "Family-A" });
  const pB = sendFromFrame({ type: "family:refresh-quotas", family: "Family-B" });
  // Invalid family values (non-string or >128 chars) are rejected before hitting API
  const pBadType = sendFromFrame({ type: "family:refresh-quotas", family: 12345 });
  const pTooLong = sendFromFrame({ type: "family:refresh-quotas", family: "x".repeat(129) });
  await flushMicrotasks();

  assert.equal(refreshCalls.length, 2, "distinct families must proceed concurrently while duplicate same-family & invalid requests are blocked");
  assert.deepEqual({ ...refreshCalls[0].body }, { family: "Family-A" });
  assert.deepEqual({ ...refreshCalls[1].body }, { family: "Family-B" });

  const statusMsgs = frame._posted.filter(m => m.msg?.type === "family:refresh-quotas-status");
  assert.equal(statusMsgs.length, 2);
  assert.equal(statusMsgs[0].msg.family, "Family-A");
  assert.equal(statusMsgs[1].msg.family, "Family-B");

  // Resolve Family-A with cooldown and reject Family-B with network error -> both echo their respective family
  gates.get("Family-A").resolve({ ok: true, cooldown: true, cooldownUntil: 9999999999999, cooldownSeconds: 60 });
  gates.get("Family-B").reject(new Error("network down"));
  await Promise.all([pA, pADup, pB, pBadType, pTooLong]);

  const resultMsgs = frame._posted.filter(m => m.msg?.type === "family:refresh-quotas-result");
  assert.equal(resultMsgs.length, 2);
  assert.equal(resultMsgs[0].msg.family, "Family-A");
  assert.equal(resultMsgs[0].msg.cooldown, true);
  assert.equal(resultMsgs[1].msg.family, "Family-B");
  assert.equal(resultMsgs[1].msg.ok, false);

  // 2. Full refresh (no family field) calls API with {} and omits family in status & result
  frame._posted.length = 0;
  const pAll = sendFromFrame({ type: "family:refresh-quotas" });
  const pAllDup = sendFromFrame({ type: "family:refresh-quotas", family: "   " });
  await flushMicrotasks();
  assert.equal(refreshCalls.length, 3, "duplicate full refresh must be debounced");
  assert.deepEqual({ ...refreshCalls[2].body }, {});

  gates.get("__all__").resolve({ ok: true, refreshing: true });
  await Promise.all([pAll, pAllDup]);

  const allStatus = frame._posted.find(m => m.msg?.type === "family:refresh-quotas-status");
  const allResult = frame._posted.find(m => m.msg?.type === "family:refresh-quotas-result");
  assert.ok(allStatus && allResult);
  assert.equal("family" in allStatus.msg, false, "full refresh status must omit family");
  assert.equal("family" in allResult.msg, false, "full refresh result must omit family");

  env.page.unmount();
});

test("artifacts.js mountFrame syncs family:visibility on target.onload when tab is hidden mid-fetch and ignores stale loads", async () => {
  const pending = [];
  const env = bootArtifacts(endpoint => {
    if (endpoint === "artifacts") {
      return { family: true, familyAdmin: true, familyJoin: true, artifacts: [] };
    }
    if (endpoint === "artifacts/family") {
      const d = deferred();
      pending.push(d);
      return d.promise;
    }
    return {};
  });

  await env.page.open();
  const familyRow = env.artList.querySelector(".art-row");
  assert.ok(familyRow, "expected built-in family row");

  // 1. User opens family preview, then switches tabs (leave + main.hidden = true) before api("artifacts/family") resolves
  familyRow.click();
  assert.equal(pending.length, 1);
  env.page.leave();
  env.main.hidden = true;

  pending[0].resolve({
    html: '<html lang="zh-CN"><body>mounted-while-hidden</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();

  const hiddenFrame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(hiddenFrame, "expected mounted iframe");
  assert.equal(typeof hiddenFrame.onload, "function", "mountFrame must wire target.onload before srcdoc loads");

  // Simulate iframe load completing while tab is still hidden -> immediately syncs visible: false
  hiddenFrame.onload();
  assert.deepEqual(
    { ...hiddenFrame._posted.at(-1)?.msg },
    { type: "family:visibility", visible: false },
    "onload while main.hidden === true must post family:visibility visible: false"
  );

  // 2. Normal visible mount -> onload posts visible: true
  env.artBar.querySelector(".art-back").click();
  env.main.hidden = false;
  familyRow.click();
  assert.equal(pending.length, 2);
  pending[1].resolve({
    html: '<html lang="zh-CN"><body>mounted-visible</body></html>',
    report: { group: "晴空家庭", pools: [] }
  });
  await flushMicrotasks();

  const visibleFrame = env.artStage.querySelector("#artFrame[sandbox][srcdoc]");
  assert.ok(visibleFrame);
  visibleFrame.onload();
  assert.deepEqual(
    { ...visibleFrame._posted.at(-1)?.msg },
    { type: "family:visibility", visible: true },
    "onload while main.hidden === false must post family:visibility visible: true"
  );

  // 3. Stale onload after closePreview must not post anything
  const staleOnload = visibleFrame.onload;
  const postedCountBeforeClose = visibleFrame._posted.length;
  env.artBar.querySelector(".art-back").click();
  staleOnload();
  assert.equal(visibleFrame._posted.length, postedCountBeforeClose, "stale onload after closePreview must be ignored");

  env.page.unmount();
});
