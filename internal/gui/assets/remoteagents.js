// Agents on other computers (#8318, phase 1): who called this gateway from
// another computer in the last 30 days, by device, each agent under its
// gateway key with the model it last used and when it was last seen
// (/api/agents/remote, from the usage log). A caller that is no agent (a
// script, a service) is read-only. Nothing here changes anything on
// another computer. app.js imports this once the Agents page is drawn in
// the window or a browser (remoteAgentsAt), and the Gateway page when a
// gateway with no agents of its own hides the Agents page; it weighs
// nothing on the core.

let remoteSeen = null, remoteAt = 0, remoteAsk = null;
let remoteFolded = new Set();
let remoteAuxOpen = new Set();
let remoteAliases = {};
let remoteEditing = "";
try {
  remoteFolded = new Set(JSON.parse(localStorage.getItem("magpie.remoteAgentsFolded") || "[]"));
} catch {}
try {
  remoteAuxOpen = new Set(JSON.parse(localStorage.getItem("magpie.remoteAuxOpen") || "[]"));
} catch {}
try {
  const saved = JSON.parse(localStorage.getItem("magpie.remoteDeviceAliases") || "{}");
  if (saved && typeof saved === "object" && !Array.isArray(saved)) remoteAliases = saved;
} catch {}
const REMOTE_EVERY = 30e3;

const REMOTE_CLIENT_APPS = new Set([
  "operit", "lobehub", "flowdown", "bob",
  "cherry-studio", "cherrystudio", "chatbox",
  "kelivo", "rikka-hub", "rikkahub",
]);

const REMOTE_LIBRARIES = new Set([
  "curl", "wget", "httpie", "postmanruntime", "insomnia",
  "bun", "node", "deno", "node-fetch", "undici", "axios", "got", "ky",
  "python", "python-httpx", "httpx", "python-requests", "requests",
  "python-urllib", "urllib3", "aiohttp",
  "go-http-client", "go-resty", "resty", "okhttp", "java", "java-http-client",
  "apache-httpclient", "reactor-netty", "ruby", "faraday", "rest-client",
  "guzzlehttp", "dart", "reqwest", "libcurl",
  "openai", "asyncopenai", "anthropic", "asyncanthropic", "ai-sdk", "google-genai-sdk",
]);

function saveRemoteSet(key, set) {
  try { localStorage.setItem(key, JSON.stringify([...set])); } catch {}
}

function saveRemoteAliases() {
  try { localStorage.setItem("magpie.remoteDeviceAliases", JSON.stringify(remoteAliases)); } catch {}
}

function deviceAliasKeys(key, rows, label, rawName) {
  const keys = [];
  const add = (k) => {
    if (k && !keys.includes(k)) keys.push(k);
  };
  const computerId = key.startsWith("id:") ? key.slice(3) : (rows.find((c) => c.computer)?.computer || "");
  add(key);
  if (computerId) {
    add("id:" + computerId);
    add("computer:" + computerId);
    if (computerId.length > 8) {
      add("id:" + computerId.slice(0, 8));
      add("computer:" + computerId.slice(0, 8));
    }
  }
  for (const c of rows) {
    if (c.label) add("label:" + c.label);
  }
  for (const c of rows) {
    if (c.via) add("via:" + c.via);
  }
  if (rawName) add("name:" + rawName);
  if (label) add("name:" + label);
  for (const c of rows) {
    if (c.device) add("name:" + c.device);
  }
  for (const c of rows) {
    if (c.label) add(c.label);
  }
  for (const c of rows) {
    if (c.via) add(c.via);
  }
  if (label) add(label);
  if (rawName) add(rawName);
  return keys;
}

function lookupAlias(map, keys) {
  if (!map || typeof map !== "object") return null;
  for (const k of keys) {
    if (typeof map[k] === "string" && map[k].trim()) {
      return { key: k, name: map[k].trim() };
    }
  }
  return null;
}

function matchedAliasKeys(map, keys) {
  if (!map || typeof map !== "object") return [];
  return keys.filter((k) => typeof map[k] === "string" && map[k].trim());
}

function persistRemoteAlias(saveKey, nextName, clearKeys, candidateKeys) {
  const body = { key: saveKey, name: nextName };
  if (clearKeys.length) body.clearKeys = clearKeys;
  return Promise.resolve()
    .then(() => api("agents/remote/rename", body))
    .then((res) => {
      if (res && typeof res === "object" && res.aliases && typeof res.aliases === "object" && !Array.isArray(res.aliases)) {
        if (remoteSeen && typeof remoteSeen === "object") {
          remoteSeen = {
            ...remoteSeen,
            aliases: { ...res.aliases },
            agents: Array.isArray(remoteSeen.agents)
              ? remoteSeen.agents.map((row) => {
                  if (!row || !("deviceLabel" in row)) return row;
                  const nextRow = { ...row };
                  delete nextRow.deviceLabel;
                  return nextRow;
                })
              : remoteSeen.agents,
          };
        }
        // Server now owns the alias; drop any redundant localStorage fallback
        // for this device so future server clears are not resurrected locally.
        for (const k of candidateKeys) delete remoteAliases[k];
        saveRemoteAliases();
        if (remoteSeen) {
          for (const s of document.querySelectorAll(".remote-agents")) paintRemote(s, remoteSeen);
        }
      }
    }, () => {
      // Keep the local optimistic alias in localStorage when offline or on an older server.
    });
}

// the section after anchor: drawn from the last answer, asked again at
// most every 30s; none while no other computer has called
window.remoteAgents = function (anchor) {
  if (!anchor?.isConnected) return;
  let sec = anchor.nextElementSibling;
  if (!sec?.classList.contains("remote-agents")) {
    sec = el("section", "remote-agents");
    sec.hidden = true;
    anchor.after(sec);
  }
  if (remoteSeen) paintRemote(sec, remoteSeen);
  if (remoteAsk || Date.now() - remoteAt < REMOTE_EVERY) return;
  remoteAt = Date.now();
  remoteAsk = api("agents/remote")
    .then((r) => { remoteSeen = r && typeof r === "object" ? r : {}; }, () => {})
    .finally(() => {
      remoteAsk = null;
      if (remoteSeen) for (const s of document.querySelectorAll(".remote-agents")) paintRemote(s, remoteSeen);
    });
};

// the computer a caller is on, as its calls say: a labeled computer,
// another magpie's name, a client a proxy here passed on, else the name
// found for its address
const remoteDevice = (c) => {
  if (c.computer && c.label) return c.label;
  if (c.via) return c.via;
  if (c.label) return c.label;
  if (c.fwd) return t("{client} via {proxy}", { client: c.fwd, proxy: c.addr });
  return c.device || c.addr;
};

const isLoopbackSource = (s) => {
  const v = String(s || "").trim().toLowerCase();
  return v === "127.0.0.1" || v === "::1" || v === "localhost";
};

function canonicalRemoteRow(c) {
  const raw = String(c.agent || "").trim();
  const product = raw.split("/")[0].toLowerCase();
  if (product === "orca_desktop") {
    return {
      ...c,
      agent: "orca",
      name: "Orca",
      icon: c.icon || "orca",
      readOnly: false,
      kind: "agent",
      auxiliary: false,
    };
  }
  return c;
}

function isAuxiliaryCaller(c) {
  if (typeof c.auxiliary === "boolean") return c.auxiliary;
  if (c.kind === "utility") return true;
  if (c.kind === "agent" || c.kind === "client") return false;
  const id = String(c.agent || "").trim().toLowerCase();
  if (!id || id === "other" || id === "memory" || id === "magpie" || id.startsWith("magpie-")) return true;
  if (id === "curl" || REMOTE_LIBRARIES.has(id) || id.startsWith("python")) return true;
  if (id === "mozilla" || id.startsWith("mozilla/")) return true;
  if (REMOTE_CLIENT_APPS.has(id)) return false;
  if (c.readOnly) return true;
  if (c.keyName && id === String(c.keyName).trim().toLowerCase()) return true;
  return false;
}

function mergeRemoteRow(a, b) {
  const ta = Date.parse(a.last || "") || 0;
  const tb = Date.parse(b.last || "") || 0;
  const newer = tb > ta ? b : a;
  const older = tb > ta ? a : b;
  const readOnly = Boolean(a.readOnly) && Boolean(b.readOnly);
  const auxiliary = isAuxiliaryCaller(a) && isAuxiliaryCaller(b);
  return {
    ...older,
    ...newer,
    computer: newer.computer || older.computer || "",
    label: newer.label || older.label || "",
    via: newer.via || older.via || "",
    name: (!newer.readOnly && newer.name) || (!older.readOnly && older.name) || newer.name || older.name || newer.agent,
    icon: newer.icon || older.icon || "",
    model: newer.model || older.model || "",
    provider: newer.model ? (newer.provider || older.provider || "") : (older.provider || newer.provider || ""),
    readOnly,
    auxiliary,
    kind: auxiliary ? "utility" : (newer.kind && newer.kind !== "utility" ? newer.kind : (older.kind && older.kind !== "utility" ? older.kind : (readOnly ? "client" : "agent"))),
    calls: (Number(a.calls) || 0) + (Number(b.calls) || 0),
  };
}

function domKeyId(prefix, key) {
  return prefix + [...key].map((ch) => ch.charCodeAt(0).toString(16)).join("");
}

function pencilGlyph() {
  if (typeof document !== "undefined" && typeof document.createElementNS === "function") {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.4");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    const p1 = document.createElementNS(ns, "path");
    p1.setAttribute("d", "M11.5 2.5a1.414 1.414 0 0 1 2 2L5.5 12.5 2.5 13.5l1-3 8-8z");
    svg.append(p1);
    return svg;
  }
  return el("span", "ra-pencil-glyph", "✎");
}

function paintRemote(sec, r) {
  const raw = Array.isArray(r.agents) ? r.agents.map(canonicalRemoteRow) : [];
  const sortedRaw = [...raw].sort((a, b) => (Date.parse(b.last || "") || 0) - (Date.parse(a.last || "") || 0));
  const knownByName = new Map();
  const knownByFwd = new Map();
  const knownLabels = new Map();
  for (const c of sortedRaw) {
    if (!c.computer) continue;
    const key = "id:" + c.computer;
    for (const source of [c.label, c.via, c.device && c.device !== c.fwd ? c.device : ""]) {
      if (source && !isLoopbackSource(source) && !knownByName.has(source)) {
        knownByName.set(source, key);
      }
    }
    if (c.fwd && !isLoopbackSource(c.fwd) && !knownByFwd.has(c.fwd)) {
      knownByFwd.set(c.fwd, key);
    }
    const label = c.label || c.via || (c.device && !isLoopbackSource(c.device) ? c.device : "");
    if (label && (!knownLabels.has(key) || (c.label && !knownLabels.get(key).explicit))) {
      knownLabels.set(key, { name: label, explicit: !!c.label });
    }
  }
  const deviceKey = (c) => {
    if (c.computer) return "id:" + c.computer;
    if (c.label) {
      if (!isLoopbackSource(c.label) && knownByName.has(c.label)) return knownByName.get(c.label);
      return "label:" + c.label;
    }
    if (c.via) {
      // A forwarded gateway whose hostname is "localhost" (e.g. a Linux chroot)
      // stays its own device card instead of being absorbed by another host's IP.
      if (!isLoopbackSource(c.via) && knownByName.has(c.via)) return knownByName.get(c.via);
      return "via:" + c.via;
    }
    if (c.device && !isLoopbackSource(c.device) && knownByName.has(c.device)) return knownByName.get(c.device);
    if (c.fwd && !isLoopbackSource(c.fwd) && knownByFwd.has(c.fwd)) return knownByFwd.get(c.fwd);
    return "name:" + remoteDevice(c);
  };
  const serverAliases = r && r.aliases && typeof r.aliases === "object" && !Array.isArray(r.aliases) ? r.aliases : null;
  // the words change with the language, the minute, fold/aux/alias/edit state, and rows
  const said = JSON.stringify([
    intlLang(),
    Math.floor(Date.now() / 60e3),
    r.unknown || "",
    [...remoteFolded].sort(),
    [...remoteAuxOpen].sort(),
    serverAliases || {},
    remoteAliases,
    remoteEditing,
    sortedRaw,
  ]);
  if (sec._said === said) return;
  sec._said = said;
  sec.hidden = !sortedRaw.length && !r.unknown;
  if (sec.hidden) { sec.replaceChildren(); return; }
  const head = el("div", "row-head");
  head.append(el("span", "label", t("Other computers")));
  const out = [head];
  if (r.unknown) {
    out.push(el("p", "usage-note", t("Couldn't read the usage log")));
    sec.replaceChildren(...out);
    return;
  }
  // by device, the one called from last first; each its own card
  const devices = new Map();
  const unique = new Map();
  for (const c of sortedRaw) {
    const d = deviceKey(c);
    const identity = [d, (c.agent || c.name || "").toLowerCase(), c.keyId || c.keyName || ""].join("\x00");
    const previous = unique.get(identity);
    unique.set(identity, { device: d, row: previous ? mergeRemoteRow(previous.row, c) : c });
  }
  for (const { device: d, row: c } of [...unique.values()].sort((a, b) => (Date.parse(b.row.last || "") || 0) - (Date.parse(a.row.last || "") || 0))) {
    if (!devices.has(d)) devices.set(d, []);
    devices.get(d).push(c);
  }
  const labels = new Map(), names = new Map();
  for (const [key, rows] of devices) {
    const first = rows[0];
    const labeled = rows.find((c) => c.computer && (c.label || c.via));
    const name = knownLabels.get(key)?.name || labeled?.label || labeled?.via || remoteDevice(first);
    labels.set(key, name);
    names.set(name, (names.get(name) || 0) + 1);
  }
  let focusInput = null;
  for (const [key, rows] of devices) {
    const label = labels.get(key);
    const computerId = key.startsWith("id:") ? key.slice(3) : rows[0].computer || "";
    const rawName = names.get(label) > 1 && computerId ? `${label} · ${computerId.slice(0, 8)}` : label;
    const candidateKeys = deviceAliasKeys(key, rows, label, rawName);
    const serverMatch = lookupAlias(serverAliases, candidateKeys);
    const rowDeviceLabel = rows
      .map((c) => (typeof c.deviceLabel === "string" ? c.deviceLabel.trim() : ""))
      .find((v) => v && v !== rawName) || "";
    const localMatch = lookupAlias(remoteAliases, candidateKeys);
    const alias = serverMatch?.name || rowDeviceLabel || localMatch?.name || "";
    const displayName = alias || rawName;
    const legacyFoldKey = key + "\x00" + rawName;
    const folded = remoteFolded.has(key) || remoteFolded.has(legacyFoldKey);
    const dev = el("div", "ra-device");
    dev.dataset.deviceKey = key;
    const cardId = domKeyId("ra-", key);
    const dHead = el("div", "ra-device-head");

    if (remoteEditing === key) {
      const form = el("div", "ra-device-edit");
      const inp = el("input", "ra-device-input");
      inp.type = "text";
      inp.maxLength = 64;
      inp.value = alias;
      inp.placeholder = t("Leave blank to use {name}", { name: rawName });
      inp.setAttribute("aria-label", t("Rename {computer}", { computer: rawName }));
      const commit = () => {
        const next = String(inp.value || "").trim().replace(/\s+/g, " ");
        const clearing = !next || next === rawName;
        const matchedServer = matchedAliasKeys(serverAliases, candidateKeys);
        const saveKey = serverMatch?.key || key;
        const clearKeys = matchedServer.filter((k) => k !== saveKey);
        for (const k of candidateKeys) delete remoteAliases[k];
        if (!clearing) remoteAliases[saveKey] = next;
        saveRemoteAliases();
        if (remoteSeen && typeof remoteSeen === "object") {
          const nextAliases = serverAliases ? { ...serverAliases } : null;
          if (nextAliases) {
            for (const k of matchedServer) delete nextAliases[k];
            if (clearing) delete nextAliases[saveKey];
            else nextAliases[saveKey] = next;
          }
          const nextAgents = Array.isArray(remoteSeen.agents)
            ? remoteSeen.agents.map((row) => {
                if (!row || deviceKey(canonicalRemoteRow(row)) !== key) return row;
                const nextRow = { ...row };
                if (clearing) delete nextRow.deviceLabel;
                else nextRow.deviceLabel = next;
                return nextRow;
              })
            : remoteSeen.agents;
          remoteSeen = {
            ...remoteSeen,
            ...(nextAliases ? { aliases: nextAliases } : {}),
            agents: nextAgents,
          };
        }
        remoteEditing = "";
        paintRemote(sec, remoteSeen || r);
        persistRemoteAlias(saveKey, clearing ? "" : next, clearKeys, candidateKeys);
      };
      const cancel = () => {
        remoteEditing = "";
        paintRemote(sec, remoteSeen || r);
      };
      inp.onkeydown = (e) => {
        if (e.key === "Enter") { e.preventDefault?.(); commit(); }
        else if (e.key === "Escape") { e.preventDefault?.(); cancel(); }
      };
      const saveBtn = el("button", "text action primary", t("Save"));
      saveBtn.type = "button";
      saveBtn.onclick = commit;
      const cancelBtn = el("button", "text action", t("Cancel"));
      cancelBtn.type = "button";
      cancelBtn.onclick = cancel;
      form.append(inp, saveBtn, cancelBtn);
      dHead.append(form);
      focusInput = inp;
    } else {
      const h = el("button", "ra-device-name", displayName);
      h.type = "button";
      h.setAttribute("aria-expanded", String(!folded));
      h.setAttribute("aria-label", folded ? t("Show agents on {computer}", { computer: displayName }) : t("Hide agents on {computer}", { computer: displayName }));
      h.setAttribute("aria-controls", cardId);
      const addr = rows.find((c) => c.addr && c.addr !== rawName && !isLoopbackSource(c.addr))?.addr
        || rows.find((c) => c.fwd && c.fwd !== rawName)?.fwd
        || (rows[0].addr && rows[0].addr !== rawName ? rows[0].addr : "");
      if (alias) h.title = addr && addr !== rawName ? `${rawName} · ${addr}` : rawName;
      else if (addr && addr !== rawName) h.title = addr;
      h.onclick = () => {
        if (remoteFolded.has(key) || remoteFolded.has(legacyFoldKey)) {
          remoteFolded.delete(key);
          remoteFolded.delete(legacyFoldKey);
        } else {
          remoteFolded.add(key);
        }
        saveRemoteSet("magpie.remoteAgentsFolded", remoteFolded);
        paintRemote(sec, remoteSeen || r);
      };
      dHead.append(h);
      if (alias) {
        const origin = el("span", "ra-device-origin", rawName);
        if (addr && addr !== rawName) origin.title = addr;
        dHead.append(origin);
      }
      const renameBtn = el("button", "ra-device-rename");
      renameBtn.type = "button";
      renameBtn.setAttribute("aria-label", t("Rename {computer}", { computer: displayName }));
      renameBtn.title = t("Rename {computer}", { computer: displayName });
      renameBtn.append(pencilGlyph());
      renameBtn.onclick = () => {
        remoteEditing = key;
        paintRemote(sec, remoteSeen || r);
      };
      dHead.append(renameBtn);
    }

    const card = el("div", "list");
    card.id = cardId;
    card.hidden = folded;
    const primary = rows.filter((c) => !isAuxiliaryCaller(c));
    const aux = rows.filter((c) => isAuxiliaryCaller(c));
    if (primary.length === 0) {
      // Fallback: if a device only has utility/read-only callers, show them
      // directly instead of hiding the whole card behind a secondary toggle.
      for (const c of aux) card.append(remoteRow(c));
    } else {
      for (const c of primary) card.append(remoteRow(c));
      if (aux.length > 0) {
        const auxOpen = remoteAuxOpen.has(key);
        const auxId = domKeyId("ra-aux-", key);
        const auxBtn = el("button", "ra-aux-toggle", t("Other callers · {n}", { n: aux.length }));
        auxBtn.type = "button";
        auxBtn.setAttribute("aria-expanded", String(auxOpen));
        auxBtn.setAttribute("aria-controls", auxId);
        auxBtn.onclick = () => {
          if (remoteAuxOpen.has(key)) remoteAuxOpen.delete(key);
          else remoteAuxOpen.add(key);
          saveRemoteSet("magpie.remoteAuxOpen", remoteAuxOpen);
          paintRemote(sec, remoteSeen || r);
        };
        const auxList = el("div", "ra-aux-list");
        auxList.id = auxId;
        auxList.hidden = !auxOpen;
        for (const c of aux) auxList.append(remoteRow(c));
        card.append(auxBtn, auxList);
      }
    }
    dev.append(dHead, card);
    out.push(dev);
  }
  sec.replaceChildren(...out);
  if (focusInput) {
    focusInput.focus?.();
    focusInput.select?.();
  }
}

function remoteRow(c) {
  const row = el("div", "row ra-row");
  row.dataset.agent = c.agent || "";
  if (c.readOnly) row.dataset.readonly = "";
  if (isAuxiliaryCaller(c)) row.dataset.auxiliary = "";
  row.append(icon(c.icon || "generic"));
  const who = el("div", "who");
  who.append(el("div", "name", c.name || c.agent));
  const sub = [c.readOnly ? t("Read only") : "", c.keyName || "", c.model || ""].filter(Boolean);
  if (sub.length) {
    const s = el("div", "sub", sub.join(" · "));
    if (c.model && c.provider) s.title = c.provider + "/" + c.model;
    who.append(s);
  }
  const seen = el("span", "ra-seen", ago(c.last));
  seen.title = stamp(c.last);
  row.append(who, seen);
  return row;
}
