// Work › Artifacts (docs/subsystems/artifacts.md): the pages agents made
// with Magpie Artifacts (`magpie mcp artifacts`), newest first. A row
// opens the page inside Magpie's own window (at the gateway's address
// with its embed token so the full viewer shell runs, or at the page's
// own address in a remote browser), with a toolbar to switch versions,
// refresh, copy the link, or open in the external browser. Its menu also
// opens in the browser, opens an earlier version, copies the link,
// installs it as an app (the page opens with #install, which asks the
// browser), shares it on usemagpie.ai (or stops sharing it), or deletes
// it with every version. The library plugin adds the page (client.js),
// since the library is what gives agents the server; this file is loaded
// before it.
function artifactsPage() {
  let main = null, list = [], q = "", loaded = false, makers = null;
  // active: { id, version } while previewing an artifact in-app (version 0 = newest)
  let active = null, frameURL = "";
  const family = { id: "builtin:family", versions: [] };
  let canJoin = false, canAdmin = false, locked = false;
  let loadSeq = 0;
  let savingCapacity = false;
  let capacityBound = false, keydownBound = false, themeObserver = null, headObserver = null, familyPollCleanup = null, familyRelang = null;
  const onKeydown = (e) => {
    if (e.key !== "Escape" || !active || !main || main.hidden) return;
    if (document.querySelector("dialog[open], .row-menu, .proto-menu")) return;
    closePreview();
  };
  let setup = new URLSearchParams(location.search).get("family") === "setup";
  const DOC = "M4.5 2.5h5l3 3v8h-8zM9.5 2.5v3h3M6.5 8.5h4M6.5 11h3";
  const BIN = "M3 4.5h10M6.5 4.5V3h3v1.5M4.5 4.5l.6 8.5h5.8l.6-8.5M7 7v4M9 7v4";
  const LINK = "M6.75 9.25l2.5-2.5M7.5 4.5l1-1a2.5 2.5 0 013.5 3.5l-1 1M8.5 11.5l-1 1A2.5 2.5 0 014 9l1-1";
  const UNLINK = LINK + "M3 3l10 10";
  const APP = "M4.5 2.5h7a2 2 0 012 2v7a2 2 0 01-2 2h-7a2 2 0 01-2-2v-7a2 2 0 012-2zM8 5.5v5M6 8.5l2 2 2-2";
  const BACK = "M10 3.5L5.5 8l4.5 4.5";
  const RELOAD = "M13.5 8a5.5 5.5 0 1 1-1.6-3.9M13.5 2.5v3h-3";
  const OUT = "M9.5 3.5h3v3M12.5 3.5L7.5 8.5M11 9.5v3H3.5V5h3";
  const CHEV_DOWN = "M4.5 6.25L8 9.75l3.5-3.5";
  const openExternal = (url) => api("open", { url }).catch(statusErr);
  // The browser UI on another computer (`magpie web` behind a proxy, in a
  // container) opens a page at its own address: the gateway's is
  // 127.0.0.1 there, and the page's port hands /a/ to the gateway
  // (clientPrefixes in oneport.go), which serves it as a shared copy.
  // A localhost browser may instead have only a forwarded Web port.
  // When the configured artifact base names this origin, use it too;
  // other local browsers keep the gateway's full runtime.
  const at = (u) => {
    if (!web || !u) return u;
    try {
      const base = window.bootPrefs?.artifactWebBase;
      if (!remotePage && (!base || new URL(base).origin !== location.origin)) return u;
      const x = new URL(u); return location.origin + x.pathname + x.search + x.hash;
    } catch { return u; }
  };
  const here = (a) => {
    const url = at(a.url);
    return { ...a, url, embed: url === a.url ? a.embed : "", versions: (a.versions || []).map((v) => ({ ...v, url: at(v.url) })) };
  };

  // who made a version: its agent, or the page itself (artifact.publish)
  const by = (v) => (v.agent === "page" ? t("Saved from the page") : v.agentName || v.agent);

  const activeItem = () => (active ? list.find((x) => x.id === active.id) || null : null);
  const activeVersion = (a) => {
    if (!a) return null;
    if (active && active.version > 0) return a.versions.find((v) => v.n === active.version) || a.versions[0] || null;
    return a.versions[0] || null;
  };
  const activeCleanURL = (a) => {
    if (!a) return "";
    if (active && active.version > 0) return activeVersion(a)?.url || a.url;
    return a.url;
  };
  // previewSrc adds the local embed token so the gateway serves the viewer
  // shell inside Magpie's window frame (enabling comments, files, mcp, etc.).
  // Remote browsers skip it and load the read-only page at location.origin.
  function previewSrc(a) {
    const clean = activeCleanURL(a);
    if (!clean || remotePage || !a.embed) return clean;
    try {
      const u = new URL(clean);
      u.searchParams.set("_magpie_embed", a.embed);
      return u.toString();
    } catch { return clean; }
  }

  function openPreview(a, version = 0) {
    if (!a) return;
    const latest = a.versions[0]?.n || 0;
    const pinned = version > 0 && version !== latest ? version : 0;
    active = { id: a.id, version: pinned };
    draw();
    mountFrame(a, true);
  }

  function closePreview() {
    if (!active) return;
    frameMountSeq++;
    lastAppearance = "";
    active = null;
    frameURL = "";
    const stage = main?.querySelector("#artStage");
    if (stage) stage.replaceChildren();
    draw();
  }

  const MAX_FAMILY_NAME_LEN = 128;
  const REFRESH_ALL_TARGET = "__all__";
  const refreshingTargets = new Set();
  let familyPollFlight = null;
  let familyReportSeq = 0;
  let frameMountSeq = 0;
  let lastAppearance = "";
  const appearanceKey = (a) => `${a.theme}|${a.contrast}|${a.colorblind}`;

  const isValidFamilyReport = (r) =>
    !!r && typeof r === "object" && !r.error && (Array.isArray(r.reports) || Array.isArray(r.pools));

  function softUpdateFamilyReport(frame, opts = {}) {
    const { force = false, fromPoll = true } = opts;
    if (!frame || !frame.isConnected || activeItem() !== family) return Promise.resolve("skipped");
    if (!force && fromPoll && familyPollFlight) return familyPollFlight;
    const seq = ++familyReportSeq;
    const task = (async () => {
      try {
        const page = await api("artifacts/family");
        if (!frame.isConnected || activeItem() !== family || seq < familyReportSeq) return "stale";
        if (isValidFamilyReport(page?.report)) {
          frame.dataset.hasError = "";
          frame.contentWindow?.postMessage({
            type: "family:report-update",
            payload: page.report,
            localStatus: page.localStatus || null,
            fromPoll,
          }, "*");
          return "ok";
        }
        const errCode = page?.report?.error || "unavailable";
        frame.contentWindow?.postMessage({
          type: "family:report-update-error",
          error: errCode,
          fromPoll,
        }, "*");
        return errCode === "denied" ? "denied" : "error";
      } catch {
        if (frame.isConnected && activeItem() === family && seq >= familyReportSeq) {
          frame.contentWindow?.postMessage({
            type: "family:report-update-error",
            error: "unavailable",
            fromPoll,
          }, "*");
        }
        return "error";
      }
    })();
    if (fromPoll) {
      familyPollFlight = task;
      task.finally(() => { if (familyPollFlight === task) familyPollFlight = null; });
    }
    return task;
  }

  const MAX_FAMILY_COPY_LEN = 4096;

  function hostExecCopy(text) {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    ta.style.pointerEvents = "none";
    document.body.append(ta);
    ta.focus({ preventScroll: true });
    ta.select();
    try { ta.setSelectionRange(0, text.length); } catch {}
    let ok = false;
    try { ok = Boolean(document.execCommand("copy")); } catch { ok = false; }
    ta.remove();
    return ok;
  }

  function notifyFamilyVisibility(visible) {
    if (!main?.isConnected || activeItem() !== family) return;
    const frame = main.querySelector("#artStage > #artFrame[sandbox][srcdoc]");
    frame?.contentWindow?.postMessage({ type: "family:visibility", visible: Boolean(visible) }, "*");
  }

  async function saveCapacity(event) {
    if (!main?.isConnected || event.origin !== "null" || activeItem() !== family) return;
    const frame = main.querySelector("#artStage > #artFrame[sandbox][srcdoc]");
    if (!frame || frame.contentWindow !== event.source) return;
    if (main.hidden) {
      if (event.data?.type === "family:poll-report") {
        frame.contentWindow?.postMessage({ type: "family:visibility", visible: false }, "*");
      }
      return;
    }
    if (event.data?.type === "family:copy") {
      const { id, text } = event.data;
      const reply = (ok) => {
        if (frame.isConnected && activeItem() === family) {
          frame.contentWindow?.postMessage({ type: "family:copy-result", id, ok: Boolean(ok) }, "*");
        }
      };
      if (typeof text !== "string" || !text || text.length > MAX_FAMILY_COPY_LEN) {
        reply(false);
        return;
      }
      let ok = false;
      if (navigator.clipboard?.writeText) {
        try {
          await navigator.clipboard.writeText(text);
          ok = true;
        } catch {
          ok = false;
        }
      }
      if (!ok) ok = hostExecCopy(text);
      reply(ok);
      return;
    }
    if (event.data?.type === "family:refresh") {
      if (frame.dataset.loaded === "1" && frame.dataset.hasError !== "1") {
        await softUpdateFamilyReport(frame, { force: true, fromPoll: false });
      } else {
        mountFrame(family, true);
      }
      return;
    }
    if (event.data?.type === "family:poll-report") {
      await softUpdateFamilyReport(frame, { force: false, fromPoll: true });
      return;
    }
    if (event.data?.type === "family:refresh-quotas" && canAdmin) {
      const rawFamily = event.data.family;
      let reqFamily = "";
      if (rawFamily !== undefined && rawFamily !== null && rawFamily !== "") {
        if (typeof rawFamily !== "string") return;
        reqFamily = rawFamily.trim();
        if (reqFamily.length > MAX_FAMILY_NAME_LEN) return;
      }
      const targetKey = reqFamily || REFRESH_ALL_TARGET;
      if (refreshingTargets.has(targetKey)) return;
      refreshingTargets.add(targetKey);
      const statusMsg = {
        type: "family:refresh-quotas-status",
        state: "running",
        message: reqFamily
          ? `正在触发 ${reqFamily} 的 VPS 美区官方 AGY 额度刷新…`
          : "正在触发 VPS 美区官方 AGY 额度刷新…",
      };
      if (reqFamily) statusMsg.family = reqFamily;
      frame.contentWindow?.postMessage(statusMsg, "*");
      try {
        const result = await api("artifacts/family/refresh-all-quotas", reqFamily ? { family: reqFamily } : {});
        const resMsg = { type: "family:refresh-quotas-result", ...(result || { ok: false }) };
        if (reqFamily) resMsg.family = reqFamily;
        frame.contentWindow?.postMessage(resMsg, "*");
        if (result?.ok && (result.completed || (!result.remote && !result.cooldown && !result.refreshing)) && frame.isConnected && activeItem() === family) {
          setTimeout(() => {
            if (!frame.isConnected || activeItem() !== family) return;
            softUpdateFamilyReport(frame, { force: true, fromPoll: false });
          }, 350);
        }
      } catch {
        const errMsg = {
          type: "family:refresh-quotas-result",
          ok: false,
          message: "刷新失败，请检查服务连接后重试",
        };
        if (reqFamily) errMsg.family = reqFamily;
        frame.contentWindow?.postMessage(errMsg, "*");
      } finally {
        refreshingTargets.delete(targetKey);
      }
      return;
    }
    if (event.data?.type === "family:member-limit" && canAdmin) {
      const {email, quotaLimitX, quotaLimitPct, cycleOnly, cycleQuotaLimitUntil, revision} = event.data;
      const reject = () => frame.contentWindow?.postMessage({type: "family:member-limit-result", ok: false, email}, "*");
      const validX = quotaLimitX === undefined || (Number.isFinite(quotaLimitX) && quotaLimitX >= 0 && quotaLimitX <= 10000);
      const validPct = quotaLimitPct === undefined || (Number.isFinite(quotaLimitPct) && quotaLimitPct >= 0 && quotaLimitPct <= 100);
      const validUntil = cycleQuotaLimitUntil === undefined || (Number.isSafeInteger(cycleQuotaLimitUntil) && cycleQuotaLimitUntil >= 0);
      if (savingCapacity || typeof email !== "string" || !email || email.length > 80 ||
          !validX || !validPct || !validUntil || (quotaLimitX === undefined && quotaLimitPct === undefined) ||
          !Number.isSafeInteger(revision) || revision < 1) return reject();
      savingCapacity = true;
      try {
        const reqBody = {action: "set-member-limit", ledgerOnly: true, email, revision};
        if (quotaLimitX !== undefined) reqBody.quotaLimitX = quotaLimitX;
        if (quotaLimitPct !== undefined) reqBody.quotaLimitPct = quotaLimitPct;
        if (cycleOnly === true) reqBody.cycleOnly = true;
        if (cycleQuotaLimitUntil !== undefined && cycleQuotaLimitUntil > 0) reqBody.cycleQuotaLimitUntil = cycleQuotaLimitUntil;
        const result = await api("artifacts/family/admin", {request: reqBody});
        if (result?.revision !== revision + 1) return reject();
        frame.contentWindow?.postMessage({type: "family:member-limit-result", ok: true, email}, "*");
        await softUpdateFamilyReport(frame, { force: true, fromPoll: false });
      } catch {
        reject();
      } finally {
        savingCapacity = false;
      }
      return;
    }
    if (event.data?.type !== "family:capacity" || !canAdmin) return;
    const {name, pool, capacityX, revision} = event.data;
    const reject = () => frame.contentWindow?.postMessage({type: "family:capacity-result", ok: false}, "*");
    if (savingCapacity || typeof name !== "string" || !name || name.length > 80 ||
        typeof pool !== "string" || !pool || pool.length > 16 ||
        !Number.isFinite(capacityX) || capacityX < 0 || capacityX > 10000 ||
        !Number.isSafeInteger(revision) || revision < 1) return reject();
    savingCapacity = true;
    try {
      const result = await api("artifacts/family/admin", {
        request: {action: "capacity", ledgerOnly: true, name, pool, capacityX, revision},
      });
      if (result?.revision !== revision + 1) return reject();
      frame.contentWindow?.postMessage({type: "family:capacity-result", ok: true}, "*");
      await softUpdateFamilyReport(frame, { force: true, fromPoll: false });
    } catch {
      reject();
    } finally {
      savingCapacity = false;
    }
  }

  function hostContrast() {
    const attr = document.documentElement.dataset.contrast;
    if (attr === "more" || attr === "normal") return attr;
    const pref = typeof state !== "undefined" ? state?.settings?.contrast : "";
    if (pref === "more" || pref === "normal") return pref;
    const style = document.getElementById("lookCSS");
    if (!style) return "";
    const css = style.textContent || "";
    if (css.includes("outline-width: 3px")) {
      return css.includes("@media (prefers-contrast: more)") ? "" : "more";
    }
    return "normal";
  }

  function familyAppearance() {
    const root = document.documentElement;
    return {
      theme: root.dataset.theme || "",
      contrast: hostContrast(),
      colorblind: root.dataset.colorblind === "1" ? "1" : "",
    };
  }

  // mountFrame replaces the <iframe> node so navigating or refreshing never
  // pushes entries onto the window's history and always reloads cross-origin.
  function mountFrame(a, force) {
    if (!main || !a) return;
    const stage = main.querySelector("#artStage");
    if (!stage) return;
    const src = previewSrc(a);
    if (!force && src === frameURL && stage.querySelector("iframe.art-frame")) return;
    const mountSeq = ++frameMountSeq;
    if (a === family) {
      const existing = stage.querySelector("#artFrame[sandbox][srcdoc]");
      if (force && existing && existing.dataset.loaded === "1" && existing.dataset.hasError !== "1") {
        stage.classList.add("loading");
        softUpdateFamilyReport(existing, { force: true, fromPoll: false }).finally(() => {
          if (mountSeq === frameMountSeq) stage.classList.remove("loading");
        });
        return;
      }
      frameURL = src;
      const bar = el("div", "art-loadbar");
      const f = el("iframe", "art-frame");
      f.id = "artFrame";
      f.title = a.title || t("Artifacts");
      f.setAttribute("sandbox", "allow-scripts");
      f.setAttribute("referrerpolicy", "no-referrer");
      stage.classList.add("loading");
      if (!existing) stage.replaceChildren(bar, f);
      api("artifacts/family").then((page) => {
        if (mountSeq !== frameMountSeq || !stage.isConnected || activeItem() !== family) return;
        if (!page?.html) throw new Error();
        const hasValid = isValidFamilyReport(page?.report);
        if (existing && !hasValid && existing.dataset.loaded === "1" && existing.dataset.hasError !== "1") {
          existing.contentWindow?.postMessage({
            type: "family:report-update-error",
            error: page?.report?.error || "unavailable",
            fromPoll: false,
          }, "*");
          return;
        }
        const target = existing || f;
        target.dataset.hasError = hasValid ? "" : "1";
        target.dataset.loaded = "1";
        const appearance = familyAppearance();
        const { theme, contrast, colorblind } = appearance;
        lastAppearance = appearanceKey(appearance);
        const rootAttrs = [
          theme === "dark" || theme === "light" ? `data-theme="${theme}"` : "",
          contrast === "more" || contrast === "normal" ? `data-contrast="${contrast}"` : "",
          colorblind === "1" ? 'data-colorblind="1"' : "",
        ].filter(Boolean).join(" ");
        target.onload = () => {
          if (mountSeq !== frameMountSeq || !target.isConnected || !main?.isConnected || activeItem() !== family) return;
          target.contentWindow?.postMessage({ type: "family:visibility", visible: !main.hidden }, "*");
        };
        target.srcdoc = rootAttrs
          ? page.html.replace('<html lang="zh-CN">', `<html lang="zh-CN" ${rootAttrs}>`)
          : page.html;
        if (!existing) stage.replaceChildren(bar, target);
      }).catch(() => {
        if (mountSeq !== frameMountSeq || !stage.isConnected || activeItem() !== family) return;
        if (existing && existing.dataset.loaded === "1" && existing.dataset.hasError !== "1") {
          existing.contentWindow?.postMessage({
            type: "family:report-update-error",
            error: "unavailable",
            fromPoll: false,
          }, "*");
          return;
        }
        stage.replaceChildren(el("div", "empty-state", t("Family report unavailable. Check viewing access and refresh.")));
      }).finally(() => {
        if (mountSeq === frameMountSeq) stage.classList.remove("loading");
      });
      return;
    }
    frameURL = src;
    const bar = el("div", "art-loadbar");
    const f = el("iframe", "art-frame");
    f.id = "artFrame";
    f.title = a.title || t("Artifacts");
    f.setAttribute("allow", "autoplay; clipboard-write; fullscreen; microphone");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.onload = () => { if (mountSeq === frameMountSeq) stage.classList.remove("loading"); };
    f.onerror = () => { if (mountSeq === frameMountSeq) stage.classList.remove("loading"); };
    stage.classList.add("loading");
    f.src = src;
    stage.replaceChildren(bar, f);
  }

  async function refreshPreview() {
    const a = activeItem();
    if (!a) return;
    mountFrame(a, true);
    await load();
  }

  function shareActs(a) {
    if (a.shared) return [
      { name: "Open shared page", icon: LINK, sep: true, run: () => openShared(a) },
      { name: "Copy shared link", icon: COPY_ICON, run: () => copy(a.shared, t("Shared link")) },
      { name: "Stop sharing", icon: UNLINK, run: () => unshare(a) },
    ];
    return [{ name: "Share…", icon: LINK, sep: true, run: () => share(a) }];
  }

  function row(a) {
    const v = a.versions[0] || {};
    const r = el("div", "row art-row");
    r.dataset.id = a.id;
    r.tabIndex = 0;
    r.setAttribute("role", "button");
    r.title = a.description || a.title;
    const who = el("div", "who");
    const sub = a === family ? [a.description] : [by(v), ago(a.updated)];
    if (a.versions.length > 1) sub.push(t("{n} versions", { n: a.versions.length }));
    if (a.shared) sub.push(t("Shared"));
    who.append(el("div", "name", a.title), el("div", "sub", sub.filter(Boolean).join(" · ")));
    const ic = el("span", "art-ic");
    ic.append(svg(DOC, 16, 1.4));
    const more = el("button", "copy art-more");
    more.type = "button";
    more.title = t("More");
    more.setAttribute("aria-label", t("More"));
    menuOpener(more);
    more.append(svg(DOTS, 14, 2));
    more.onclick = (e) => {
      e.stopPropagation();
      if (more.classList.contains("open")) return closeAgentMenu();
      const acts = [
        { name: "Open in browser", icon: OUT, run: () => openExternal(a.url) },
        { name: "Copy link", icon: COPY_ICON, run: () => copy(a.url, t("Link")) },
      ];
      if (a.versions.length > 1) acts.push({ name: "Earlier versions", icon: DOC, run: () => versions(a, more) });
      acts.push({ name: "Install as app", icon: APP, run: () => openExternal(a.url + "#install") });
      acts.push(...shareActs(a));
      acts.push({ name: "Delete", icon: BIN, sep: true, run: () => remove(a) });
      openRowMenu(more, acts);
    };
    r.onclick = () => openPreview(a, 0);
    r.onkeydown = (e) => { if (e.key === "Enter" && e.target === r) openPreview(a, 0); };
    r.append(ic, who);
    if (a !== family) r.append(more);
    return r;
  }

  // every version, newest first, each previewed in-app at its own address
  function versions(a, anchor, curN = "") {
    const opts = a.versions.map((v) => ({
      v: String(v.n),
      literalName: true,
      name: t("Version {n}", { n: v.n }) + (v.label ? " · " + v.label : ""),
      note: [by(v), stamp(v.at)].filter(Boolean).join(" · "),
    }));
    openProtoMenu(anchor, opts, curN ? String(curN) : "", (val) => openPreview(a, Number(val)), "Versions");
  }

  function drawToolbar(a) {
    const bar = main.querySelector("#artBar");
    if (!bar) return;
    const v = activeVersion(a) || {};
    const curN = v.n || 1;
    const cleanURL = activeCleanURL(a);

    const back = el("button", "text art-back");
    back.type = "button";
    back.title = t("Back");
    back.setAttribute("aria-label", t("Back"));
    back.append(svg(BACK, 14, 1.6), el("span", "", t("Back")));
    back.onclick = () => closePreview();

    const meta = el("div", "art-meta");
    const title = el("span", "art-title", a.title);
    title.title = a.description ? a.title + " — " + a.description : a.title;
    meta.append(title);

    const verLabel = t("Version {n}", { n: curN });
    if (a.versions.length > 1) {
      const ver = el("button", "art-ver pick");
      ver.type = "button";
      ver.title = v.label ? verLabel + " · " + v.label : t("Versions");
      ver.setAttribute("aria-haspopup", "menu");
      ver.append(el("span", "", verLabel), svg(CHEV_DOWN, 12, 1.6));
      ver.onclick = (e) => { e.stopPropagation(); versions(a, ver, curN); };
      meta.append(ver);
    } else if (a !== family) {
      const ver = el("span", "art-ver quiet", verLabel);
      if (v.label) ver.title = v.label;
      meta.append(ver);
    }

    const acts = el("div", "art-acts");

    const reloadBtn = el("button", "copy art-btn art-refresh");
    reloadBtn.type = "button";
    reloadBtn.title = t("Refresh");
    reloadBtn.setAttribute("aria-label", t("Refresh"));
    reloadBtn.append(svg(RELOAD, 14, 1.5));
    reloadBtn.onclick = () => refreshPreview();

    const copyBtn = el("button", "copy art-btn art-copy");
    copyBtn.type = "button";
    copyBtn.title = t("Copy link");
    copyBtn.setAttribute("aria-label", t("Copy link"));
    copyBtn.append(svg(COPY_ICON, 14, 1.4));
    copyBtn.onclick = () => copy(cleanURL, t("Link"));

    const ext = el("button", "text art-ext");
    ext.type = "button";
    ext.title = t("Open in browser");
    ext.setAttribute("aria-label", t("Open in browser"));
    ext.append(svg(OUT, 14, 1.5), el("span", "", t("Open in browser")));
    ext.onclick = () => openExternal(cleanURL);

    const more = el("button", "copy art-btn art-viewmore");
    more.type = "button";
    more.title = t("More");
    more.setAttribute("aria-label", t("More"));
    menuOpener(more);
    more.append(svg(DOTS, 14, 2));
    more.onclick = (e) => {
      e.stopPropagation();
      if (more.classList.contains("open")) return closeAgentMenu();
      const items = [
        { name: "Install as app", icon: APP, run: () => openExternal(a.url + "#install") },
        ...shareActs(a),
        { name: "Delete", icon: BIN, sep: true, run: () => remove(a) },
      ];
      openRowMenu(more, items);
    };

    acts.append(reloadBtn);
    if (a !== family) acts.append(copyBtn, ext, more);
    bar.replaceChildren(back, meta, acts);
  }

  // anyone with the link opens it, on usemagpie.ai; the agent's next
  // versions show there too
  async function share(a) {
    const before = document.querySelector("dialog.action-confirm");
    const asked = confirmAction(t("Share {name}?", { name: a.title }), t("Anyone with its link can open it, on usemagpie.ai. Each new version shows there too, until you stop sharing."), t("Share"));
    // sharing loses nothing, so its button isn't the red one; done here, as
    // app.js has no room for a confirmAction that says so (core_budget_test)
    const mine = document.querySelector("dialog.action-confirm");
    if (mine !== before) mine?.querySelector(".danger-fill")?.classList.remove("danger-fill");
    if (!await asked) return;
    status(t("Sharing {name}…", { name: a.title }));
    try {
      const r = await api("artifacts/share", { id: a.id });
      a.shared = r.url;
      draw();
      await copy(r.url, t("Shared link"));
    } catch (e) { statusErr(e); }
  }

  // the shared page as its owner sees it there: a one-time code that
  // usemagpie.ai trades for a key this browser keeps (site/live.js)
  async function openShared(a) {
    try {
      const r = await api("artifacts/owner-link", { id: a.id });
      await openExternal(r.url);
    } catch (e) { statusErr(e); }
  }

  async function unshare(a) {
    if (!await confirmAction(t("Stop sharing {name}?", { name: a.title }), t("Its shared link stops working. It stays on this computer."), t("Stop sharing"))) return;
    try {
      await api("artifacts/unshare", { id: a.id });
      a.shared = "";
      draw();
      status(t("{name} isn't shared any more", { name: a.title }), "ok");
    } catch (e) { statusErr(e); }
  }

  async function remove(a) {
    const said = a.shared ? t("Its link and its shared link stop working, with every version it has.") : t("Its link stops working, with every version it has.");
    if (!await confirmAction(t("Delete {name}?", { name: a.title }), said, t("Delete"))) return;
    try {
      await api("artifacts/delete", { id: a.id });
      list = list.filter((x) => x.id !== a.id);
      if (active?.id === a.id) {
        frameMountSeq++;
        lastAppearance = "";
        active = null;
        frameURL = "";
        main?.querySelector("#artStage")?.replaceChildren();
      }
      draw();
      status(t("{name} deleted", { name: a.title }), "ok");
    } catch (e) { statusErr(e); }
  }

  function draw() {
    if (!main) return;
    family.title = t("Family usage");
    family.description = t("Shared weekly AGY usage");
    const head = main.querySelector(".art-head");
    const box = main.querySelector("#artList");
    const view = main.querySelector("#artView");
    const cur = activeItem();
    if (active && !cur) {
      frameMountSeq++;
      lastAppearance = "";
      active = null;
      frameURL = "";
      main.querySelector("#artStage")?.replaceChildren();
    }
    const previewing = !!cur;
    main.classList.toggle("art-previewing", previewing);
    view.hidden = !previewing;
    box.hidden = previewing;
    head.hidden = previewing || list.length < 8;
    const join = main.querySelector("#artFamily");
    join.hidden = previewing || !canJoin;
    main.querySelector(".family-toolbar").hidden = !canAdmin || (previewing && cur !== family);
    main.querySelector("#familyMemberSettings").hidden = !canAdmin || cur !== family;
    const syncBtn = main.querySelector("#familySyncOrca");
    if (syncBtn) syncBtn.hidden = !(canJoin && canAdmin && cur === family);
    main.querySelector("#familyLocked").hidden = !locked || previewing;
    if (join.hidden) {
      join.open = false;
      join.querySelector("form").reset();
    }
    if (previewing) {
      drawToolbar(cur);
      return;
    }
    const words = q.trim().toLocaleLowerCase();
    const shown = words ? list.filter((a) => (a.title + " " + (a.description || "")).toLocaleLowerCase().includes(words)) : list;
    if (!loaded) return;
    if (!list.length) {
      box.replaceChildren(empty());
      return;
    }
    if (!shown.length) {
      box.replaceChildren(el("div", "empty-state", t("Nothing matches")));
      return;
    }
    box.replaceChildren(...shown.map(row));
  }

  // With none yet, the page says what one is and how to get one: a few
  // things to ask an agent for, each copied with a click, and which agents
  // can make one, or where to give them the server (the owner, 11-24: the
  // empty page told no one what it was for).
  const ASKS = ["Make a one-page report of this week's git commits, with a chart", "Draw this project's architecture as a diagram", "Make a small Pomodoro timer I can use"];
  // names joined as the GUI's language joins a list ("A、B和C")
  const listed = (names) => { try { return new Intl.ListFormat(intlLang(), { type: "conjunction" }).format(names); } catch { return names.join(", "); } };
  function empty() {
    const e = el("div", "empty-state art-empty");
    e.append(el("b", "", t("No artifacts yet")), el("span", "", t("Ask an agent for a page instead of text: a report, a chart, a prototype or a small tool. It's kept here with every version, to open or share.")));
    const asks = el("div", "art-asks");
    for (const k of ASKS) {
      const b = el("button", "art-ask", t(k));
      b.type = "button";
      b.append(svg(COPY_ICON, 13, 1.4));
      b.title = t("Copy");
      // the glyph alone turns to a check a moment: flashCopied is for a
      // button that is only its glyph, and wiped the words (owner, 11-24)
      b.onclick = async () => {
        await copy(t(k), t("Prompt"));
        b.lastChild.replaceWith(svg(CHECK, 13, 1.7));
        clearTimeout(b.copiedT);
        b.copiedT = setTimeout(() => b.lastChild.replaceWith(svg(COPY_ICON, 13, 1.4)), 1200);
      };
      asks.append(b);
    }
    e.append(asks);
    if (makers) {
      const who = el("div", "art-who");
      const go = el("button", "link", makers.length ? t("Manage") : t("Turn it on in the Library"));
      go.type = "button";
      go.onclick = async () => { if (await window.show("library") !== false) magpie.call("library", "server", "magpie-artifacts"); };
      // a few by name; more as a count, the names on hover (25 filled
      // three lines, owner 11-24)
      if (makers.length > 3) {
        const n = el("span", "", t("{n} agents can make one", { n: makers.length }));
        n.title = listed(makers);
        who.append(n, " · ");
      } else if (makers.length) who.append(t("Agents that can make one: {names}", { names: listed(makers) }), " · ");
      else who.append(t("No agent can make one yet."), " ");
      who.append(go);
      e.append(who);
    }
    return e;
  }

  async function load() {
    const seq = ++loadSeq;
    try {
      const r = await api("artifacts");
      if (seq !== loadSeq || !main?.isConnected) return;
      canJoin = r?.familyJoin === true;
      canAdmin = r?.familyAdmin === true;
      locked = r?.familyLocked === true;
      main.querySelector("#artFamilyManage").hidden = !r?.familyUploading;
      list = (r?.artifacts || []).map(here);
      if (r?.family === true) list.unshift(family);
      makers = Array.isArray(r?.agents) ? r.agents : null;
      loaded = true;
      draw();
      if (setup && canJoin) {
        setup = false;
        main.querySelector("#artFamily").open = true;
      }
    } catch (e) {
      if (seq === loadSeq && main?.isConnected) statusErr(e);
    }
  }

  function familyOffice() {
    const dialog = main.querySelector("#familyDesk");
    const find = selector => dialog.querySelector(selector);
    const editor = find(".fd-editor");
    const fields = editor.elements;
    const connection = find(".fd-connect");
    const notice = find("[role=status]");
    const ticket = find(".fd-ticket");
    const search = find("[type=search]");
    const familyFilter = find(".fd-family-filter");
    const editorFamily = find(".fd-edit-family");
    const intervalInput = find(".fd-interval");
    const autoUpgrade = find(".fd-auto-upgrade");
    const releasePickers = find(".fd-release-pickers");
    const unassigned = "\u0001";
    const sheet = find(".fd-sheet");
    const confirmation = find(".fd-confirm");
    const filters = find(".fd-order-filters");
    const orderSort = find(".fd-order-sort");
    const orderGroup = find(".fd-order-group");
    const orderProduct = find(".fd-order-product");
    const orderStatus = find(".fd-order-status");
    const customerGroup = find(".fd-customer-group");
    let mode = "orders";
    let book, pending, busy = false;
    const dateText = date => date.toISOString().slice(0, 10);
    const today = () => dateText(new Date(Date.now() - new Date().getTimezoneOffset() * 60000));
    const advance = (start, days) => dateText(new Date(Date.parse(start) + days * 86400000));
    const yuan = fen => "¥" + (fen / 100).toFixed(2);
    const latest = customer => customer.terms.at(-1);
    const button = (label, click, cls = "") => {
      const control = el("button", cls, label);
      control.type = "button";
      control.onclick = click;
      return control;
    };
    const badge = (text, cls = "") => el("span", "fd-badge " + cls, text);
    const daysBetween = (start, end) => {
      const value = Math.round((Date.parse(end) - Date.parse(start)) / 86400000);
      return Number.isFinite(value) ? value : 0;
    };
    const stamp = at => at ? new Date(at).toLocaleString("zh-CN", {month:"2-digit", day:"2-digit", hour:"2-digit", minute:"2-digit"}) : "";
    const shortDateTime = at => {
      if (!at) return "";
      const dt = new Date(at);
      const pad2 = n => String(n).padStart(2, "0");
      return `${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())} ${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
    };
    const toDateTimeLocal = ms => {
      if (!(ms > 0)) return "";
      const dt = new Date(ms);
      if (Number.isNaN(dt.getTime())) return "";
      const pad2 = n => String(n).padStart(2, "0");
      return `${dt.getFullYear()}-${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())}T${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
    };
    const fromDateTimeLocal = raw => {
      const s = String(raw || "").trim();
      if (!s) return 0;
      const ms = Date.parse(s);
      return Number.isFinite(ms) && ms > 0 ? ms : 0;
    };
    const ttlLabel = mins => {
      const m = Number(mins) || 15;
      return m >= 60 && m % 60 === 0 ? `${m / 60} 小时` : `${m} 分钟`;
    };
    const clientName = client => ({agy:"AGY", magpie:"Magpie", "magpie-plus":"Magpie Plus"})[client] || client;
    function pluginState(plugin) {
      const states = {
        sent: ["已同步", "fd-ok"],
        syncing: ["同步中", "fd-info"],
        waiting: ["等待首次同步", "fd-info"],
        quota: ["等待额度读数", "fd-info"],
        "quota:no_exe": ["缺少 agy.exe", "fd-warn"],
        "quota:timeout": ["额度读取超时（检查代理）", "fd-warn"],
        "quota:exec_err": ["agy usage 执行失败", "fd-warn"],
        "quota:parse_err": ["额度输出解析失败", "fd-warn"],
        "quota:email_mismatch": ["AGY 账号与授权不符", "fd-warn"],
        "quota:no_reset": ["暂无活跃周周期", "fd-info"],
        evidence: ["等待可核验记录", "fd-info"],
        identity: ["账号不匹配", "fd-warn"],
        integrity: ["完整性校验未通过", "fd-warn"],
        refresh: ["额度刷新失败", "fd-warn"],
        storage: ["本地存储异常", "fd-warn"],
        "view-only": ["仅查看", "fd-muted"],
        offline: ["离线", "fd-muted"],
        "update-failed": ["升级失败，稍后重试", "fd-warn"],
        "proxy-env-blocked": ["反代环境阻断", "fd-danger-badge"],
        rejected: ["上报被拒收", "fd-warn"],
      };
      if (states[plugin.state]) return states[plugin.state];
      if (typeof plugin.state === "string" && plugin.state.startsWith("quota:")) return states.quota;
      return [plugin.state || "未知", "fd-muted"];
    }
    function familyPicker(picker, choices, value, change) {
      const summary = picker.querySelector("summary");
      const options = picker.querySelector("div");
      const selected = choices.find(([key]) => key === value) || choices[0];
      const select = ([key, label]) => {
        picker.dataset.value = key;
        summary.textContent = label;
        picker.open = false;
      };
      select(selected);
      options.replaceChildren(...choices.map(choice => button(choice[1], () => {
        select(choice);
        summary.focus({preventScroll:true});
        change();
      })));
    }
    function drawPolicy() {
      const policy = book.policy || {intervalSeconds:300, autoUpgrade:true, releases:{}, selected:{}};
      intervalInput.value = Math.max(1, Math.round((policy.intervalSeconds || 300) / 60));
      autoUpgrade.checked = policy.autoUpgrade !== false;
      releasePickers.replaceChildren();
      for (const client of ["agy", "magpie"]) {
        const row = el("div", "fd-release-row");
        row.append(el("span", "", client === "agy" ? "AGY 插件版本" : "Magpie 插件版本"));
        const picker = document.createElement("details");
        picker.className = "fd-picker fd-release-picker";
        picker.dataset.client = client;
        picker.append(el("summary"), document.createElement("div"));
        const latestRelease = policy.latest?.[client];
        const choices = [["", latestRelease ? `最新已发布版本（${latestRelease}）` : "最新已发布版本"]];
        for (const version of policy.releases?.[client] || []) choices.push([version, version]);
        familyPicker(picker, choices, policy.selected?.[client] || "", () => {});
        row.append(picker);
        releasePickers.append(row);
      }
    }
    function edit(customer, action, order) {
      editor.reset();
      confirmation.hidden = true;
      ticket.hidden = true;
      editor.hidden = false;
      editor.dataset.action = action;
      const term = order || customer && latest(customer);
      editor.dataset.orderStart = order?.start || "";
      const profile = action === "profile";
      editor.querySelectorAll(".fd-term-field input").forEach(input => { input.disabled = profile; });
      editor.querySelectorAll(".fd-term-field").forEach(label => { label.hidden = profile; });
      editor.querySelectorAll(".fd-profile-field").forEach(label => { label.hidden = !(profile || action === "add"); });
      editor.querySelectorAll(".fd-private-field").forEach(label => { label.hidden ||= mode === "plugins"; });
      find(".fd-waive").hidden = mode !== "plugins";
      const memberAutoField = find(".fd-member-auto-field");
      if (memberAutoField) memberAutoField.hidden = !(profile || action === "add");
      fields.email.readOnly = !!customer;
      fields.email.value = customer?.email || "";
      familyPicker(editorFamily, [["","未分组"], ...book.families.map(name => [name,name])],
        customer ? customer.family || "" : familyFilter.dataset.value === unassigned ? "" : familyFilter.dataset.value, () => {
          find(".fd-move").hidden = action === "add" || editorFamily.dataset.value === editor.dataset.originalFamily;
        });
      editor.dataset.originalFamily = customer?.family || "";
      fields.salutation.value = customer?.salutation || "";
      fields.contact.value = customer?.contact || "";
      fields.alias.value = customer?.alias || "";
      fields.viewOnly.checked = customer?.viewOnly ?? false;
      if (fields.autoUpgrade) {
        const globalAuto = book?.policy?.autoUpgrade !== false;
        const effectiveAuto = typeof customer?.autoUpgrade === "boolean" ? customer.autoUpgrade : globalAuto;
        fields.autoUpgrade.checked = effectiveAuto;
        editor.dataset.initialAutoUpgrade = effectiveAuto ? "1" : "0";
      }
      if (fields.quotaLimitVal && fields.quotaLimitUnit) {
        if (customer?.quotaLimitX > 0) {
          fields.quotaLimitUnit.value = "x";
          fields.quotaLimitVal.value = String(customer.quotaLimitX);
        } else if (customer?.quotaLimitPct > 0) {
          fields.quotaLimitUnit.value = "pct";
          fields.quotaLimitVal.value = String(customer.quotaLimitPct);
        } else {
          fields.quotaLimitUnit.value = "x";
          fields.quotaLimitVal.value = "";
        }
      }
      fields.product.value = term?.product || "";
      fields.product.required = true;
      find(".fd-move").hidden = true;
      fields.source.value = customer?.source || "闲鱼";
      const intent = customer?.intent;
      fields.intent.value = Array.from(fields.intent).some(option => option.value === intent) ? intent : "待跟进";
      fields.note.value = customer?.note || "";
      fields.price.value = term ? (term.fen / 100).toFixed(2) : "";
      fields.start.value = action === "renew" ? term.end : term?.start || today();
      if (fields.startAt) fields.startAt.value = action !== "renew" && term?.startAt > 0 ? toDateTimeLocal(term.startAt) : "";
      fields.days.value = term ? daysBetween(term.start, term.end) : 30;
      fields.end.value = advance(fields.start.value, Number(fields.days.value));
      find(".fd-title").textContent = {add:"新增客户与订单", edit:"编辑订单", renew:"登记续费", profile:"编辑客户"}[action];
      const history = find(".fd-history");
      history.hidden = mode === "plugins";
      history.replaceChildren();
      history.append(el("span", "fd-history-title", "历史订单"));
      if (!customer?.terms?.length) history.append(el("div", "fd-history-empty", "还没有订单记录。"));
      for (const item of [...(customer?.terms || [])].reverse()) {
        const line = el("div", "fd-history-row");
        line.append(el("b", "", item.product || "产品待补录"));
        const exactSuffix = item.startAt > 0 ? `（自 ${shortDateTime(item.startAt)}）` : "";
        line.append(el("span", "", `${item.start}${exactSuffix} → ${item.end} · ${daysBetween(item.start, item.end)} 天`));
        line.append(el("strong", "", yuan(item.fen)));
        history.append(line);
      }
      setNotice("");
      editor.scrollIntoView({block: "nearest"});
      (profile ? fields.salutation : customer ? fields.price : fields.email).focus();
    }
    function updateConfirmWarning() {
      if (!pending || !book) return;
      if (pending.action === "invite") {
        const modeVal = dialog.querySelector('input[name="fdInviteMode"]:checked')?.value || "add_device";
        const ttlMin = Number(dialog.querySelector('input[name="fdInviteTTL"]:checked')?.value || 15);
        const allowNative = Boolean(find(".fd-allow-native-remote")?.checked);
        const modeText = modeVal === "replace"
          ? "将撤销该成员全部已有设备并重新签发"
          : "保留已有活跃设备，新增 1 台设备（单人最多 5 台）";
        const nativeText = allowNative ? "；已允许原版 Magpie / 远程原生客户端接入" : "";
        find(".fd-warning").textContent = `${pending.email} · 家庭 ${pending.family || ""}。${modeText}，邀请码 ${ttlLabel(ttlMin)}内有效${nativeText}。`;
      } else if (pending.action === "revoke" && pending.deviceId) {
        find(".fd-warning").textContent = `${pending.email} · 撤销设备「${pending.deviceLabel || pending.deviceId}」（${pending.deviceId}），该成员其余设备及历史用量保留。`;
      } else if (pending.action === "revoke") {
        find(".fd-warning").textContent = `${pending.email} · 撤销全部设备的家庭查看和上报权限，已记录的用量和订单保留。`;
      }
    }
    function confirmAction(customer, action, device = null) {
      pending = {action, email:customer.email, family:customer.family};
      if (device?.deviceId) {
        pending.deviceId = device.deviceId;
        pending.deviceLabel = device.label || device.deviceId;
      }
      editor.hidden = ticket.hidden = true;
      confirmation.hidden = false;
      const isInvite = action === "invite";
      find(".fd-history-opt").hidden = !isInvite || customer.viewOnly;
      find(".fd-allow-history").checked = isInvite && !customer.viewOnly;
      const inviteOpts = find(".fd-invite-opts");
      if (inviteOpts) {
        inviteOpts.hidden = !isInvite;
        if (isInvite) {
          const devices = book?.devices?.[customer.email] || [];
          const hasActive = devices.some(d => d.state === "active") || book?.access?.[customer.email] === "active";
          const defaultMode = hasActive ? "add_device" : "replace";
          const modeRadio = dialog.querySelector(`input[name="fdInviteMode"][value="${defaultMode}"]`);
          if (modeRadio) modeRadio.checked = true;
          const ttlRadio = dialog.querySelector('input[name="fdInviteTTL"][value="15"]');
          if (ttlRadio) ttlRadio.checked = true;
          const labelInput = find(".fd-device-label");
          if (labelInput) labelInput.value = "";
          const nativeInput = find(".fd-allow-native-remote");
          if (nativeInput) nativeInput.checked = false;
        }
      }
      updateConfirmWarning();
      find(".fd-yes").textContent = isInvite ? "已核验，生成邀请" : (device ? "确认撤销此设备" : "确认撤销");
      confirmation.scrollIntoView({block:"nearest"});
    }
    function render() {
      if (!book) return;
      const day = today();
      const soon = advance(day, 7);
      const selected = familyFilter.dataset.value;
      const query = search.value.trim().toLowerCase();
      const matches = values => values.join(" ").toLowerCase().includes(query);
      const rows = (book.customers || []).filter(customer =>
        (!selected || selected === unassigned && !customer.family || customer.family === selected) &&
        (mode === "orders" || matches([customer.email,customer.salutation,customer.contact,customer.alias,customer.family,customer.source,customer.intent,customer.note]))
      ).sort((left,right) => (latest(left)?.end || "").localeCompare(latest(right)?.end || ""));
      const table = find("tbody");
      const totals = find(".fd-totals");
      const familyBar = find(".fd-families");
      const pluginMode = mode === "plugins";
      filters.hidden = mode !== "orders";
      customerGroup.closest("label").hidden = mode !== "customers";
      find(".fd-policy").hidden = !pluginMode;
      find(".fd-tabs").hidden = pluginMode;
      for (const tab of find(".fd-tabs").querySelectorAll("button[data-mode]")) tab.setAttribute("aria-pressed", String(tab.dataset.mode === mode));
      find(".fd-new-family").hidden = mode !== "customers";
      find(".fd-add").hidden = pluginMode;
      find(".fd-footnote").hidden = mode !== "orders";
      find(".fd-name").textContent = pluginMode ? "成员与同步设置" : "客户台账";
      totals.replaceChildren();
      table.replaceChildren();
      familyBar.replaceChildren();
      familyBar.hidden = mode !== "customers" || !(book.families?.length);
      if (!familyBar.hidden) {
        const counts = new Map();
        for (const c of book.customers || []) if (c.family) counts.set(c.family, (counts.get(c.family) || 0) + 1);
        for (const fam of book.families) {
          const count = counts.get(fam) || 0;
          const owner = book.owners?.[fam] || "";
          const chip = el("div", "fd-fam-chip");
          const info = el("div", "fd-fam-info");
          info.append(el("b", "", fam), el("small", "", `${count} 位 · ${owner ? "主号 " + owner : "未绑主号"}`));
          const acts = el("div", "fd-fam-acts");
          acts.append(button(owner ? "改主号" : "绑主号", () => {
            const ownerForm = find(".fd-owner-editor");
            ownerForm.hidden = false;
            ownerForm.dataset.family = fam;
            ownerForm.querySelector(".fd-owner-title").textContent = `绑定「${fam}」主号邮箱`;
            ownerForm.elements.ownerEmail.value = owner;
            editor.hidden = confirmation.hidden = ticket.hidden = true;
            ownerForm.scrollIntoView({block: "nearest"});
            ownerForm.elements.ownerEmail.focus();
          }, "fd-mini"));
          if (count === 0) {
            acts.append(button("删除空组", () => {
              pending = {action: "delete-family", name: fam};
              editor.hidden = ticket.hidden = find(".fd-owner-editor").hidden = true;
              confirmation.hidden = false;
              find(".fd-history-opt").hidden = true;
              if (find(".fd-invite-opts")) find(".fd-invite-opts").hidden = true;
              find(".fd-warning").textContent = `确认删除空家庭组「${fam}」？此操作不可撤销。`;
              find(".fd-yes").textContent = "确认删除";
              confirmation.scrollIntoView({block: "nearest"});
            }, "fd-mini fd-danger"));
          }
          chip.append(info, acts);
          familyBar.append(chip);
        }
      }
      const headings = mode === "orders" ? ["客户","家庭","购买产品","开始日期","到期日","金额","状态","操作"] :
        pluginMode ? ["成员","家庭","授权 / 插件","操作"] : ["客户","家庭","联系方式","来源","续费意向","现有订单","操作"];
      find("thead tr").replaceChildren(...headings.map(label => el("th","",label)));
      const orderState = term => term.end <= day ? "已到期" : term.start > day ? "未开始" : term.end <= soon ? "即将到期" : "有效";
      const name = customer => customer.salutation || customer.alias || customer.email;
      const groupName = customer => customer.family || "未分组";
      const productName = term => term.product || "产品待补录";
      const allOrders = rows.flatMap(customer => customer.terms.map(term => ({customer,term})));
      const orders = allOrders.filter(({customer,term}) =>
        (!orderProduct.value || productName(term) === orderProduct.value) &&
        (!orderStatus.value || orderState(term) === orderStatus.value) &&
        matches([name(customer),customer.email,customer.contact,customer.family,customer.source,term.product,term.start,term.end])
      );
      const orderBy = {
        newest:(left,right)=>right.term.start.localeCompare(left.term.start),
        oldest:(left,right)=>left.term.start.localeCompare(right.term.start),
        expiry:(left,right)=>left.term.end.localeCompare(right.term.end),
        priceHigh:(left,right)=>right.term.fen-left.term.fen,
        priceLow:(left,right)=>left.term.fen-right.term.fen,
        customer:(left,right)=>name(left.customer).localeCompare(name(right.customer),"zh-CN"),
      };
      const grouping = mode === "orders" ?
        {family:({customer})=>groupName(customer), product:({term})=>productName(term),
          month:({term})=>term.start.slice(0,7), status:({term})=>orderState(term), customer:({customer})=>name(customer) === customer.email ? name(customer) : `${name(customer)} · ${customer.email}`}[orderGroup.value] :
        mode === "customers" && customerGroup.checked ? ({customer})=>groupName(customer) : null;
      const entries = mode === "orders" ? orders.sort(orderBy[orderSort.value]) : rows
        .filter(customer => !pluginMode || customer.family).map(customer=>({customer}));
      const groups = new Map();
      for (const entry of entries) {
        const key = grouping ? grouping(entry) : "";
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(entry);
      }
      for (const [label,items] of groups) {
        if (label) {
          const row = el("tr","fd-group-row");
          const title = el("th","",`${label} · ${items.length} ${mode === "orders" ? "笔" : "位"}`);
          title.colSpan = headings.length;
          row.append(title);
          table.append(row);
        }
        for (const {customer,term} of items) {
          const {email, source, intent, terms} = customer;
          const row = el("tr");
        const cell = (value, detail, cls = "") => {
          const item = el("td", cls, value);
          if (detail) item.append(el("small","",detail));
          row.append(item);
          return item;
        };
        const customerCell = cell("", "", "fd-customer");
        customerCell.append(el("b", "", name(customer)));
        if (name(customer) !== email) customerCell.append(el("small", "", email));
        const effSince = book.effectiveUsageSince?.[email] || customer.usageSince || 0;
        if (customer.quotaLimitX > 0 || customer.quotaLimitPct > 0 || effSince > 0) {
          const limWrap = el("div", "fd-tags");
          if (customer.quotaLimitX > 0 || customer.quotaLimitPct > 0) {
            const limLabel = customer.quotaLimitX > 0
              ? `上限 ${+customer.quotaLimitX.toFixed(2)}×`
              : `上限 ${+customer.quotaLimitPct.toFixed(1)}%`;
            limWrap.append(el("span", "fd-tag fd-limit-tag", limLabel));
          }
          if (effSince > 0) {
            const tag = el("span", "fd-tag", `用量自 ${shortDateTime(effSince)} 起计`);
            tag.title = customer.usageSince > 0 && customer.usageSince >= effSince
              ? "手动设置的防串账起算时间（更早分桶自动忽略）"
              : "根据订单开始时间自动生效的防串账起算时间（更早分桶自动忽略）";
            limWrap.append(tag);
          }
          customerCell.append(limWrap);
        }
        cell("").append(badge(groupName(customer), customer.family ? "fd-family" : "fd-muted"));
        if (mode === "orders") {
          cell(productName(term));
          const startDetail = term.startAt > 0
            ? `自 ${shortDateTime(term.startAt)} · ${daysBetween(term.start, term.end)} 天`
            : `${daysBetween(term.start, term.end)} 天`;
          cell(term.start, startDetail);
          cell(term.end);
          cell(yuan(term.fen));
          const status = orderState(term);
          const statusClass = status === "有效" ? "fd-ok" : status === "未开始" ? "fd-info" : "fd-warn";
          cell("").append(badge(status, statusClass));
          cell("").append(button("编辑订单",()=>edit(customer,"edit",term)));
          table.append(row);
          continue;
        }
        if (!pluginMode) {
          if (customer.note) customerCell.append(el("small","",customer.note));
          cell(customer.contact || "—");
          cell(source);
          cell(intent);
          const active = terms.find(item => item.start <= day && day < item.end) || latest(customer);
          cell(productName(active), `${active.end} 到期 · ${terms.length} 笔订单`);
          const actions = el("div","fd-action-wrap");
          actions.append(button("编辑客户",()=>edit(customer,"profile")),button("登记续费",()=>edit(customer,"renew")));
          cell("").append(actions);
          table.append(row);
          continue;
        }
        const plugin = book.clients?.[email];
        const devices = book.devices?.[email] || [];
        const access = cell("", "", "fd-access");
        const accessState = !customer.family ? ["未分组", "fd-muted"] : customer.viewOnly ? ["无需上报", "fd-muted"] :
          ({active:["已授权", "fd-ok"], pending:["待兑换", "fd-info"], expired:["已失效", "fd-warn"]})[book.access?.[email]] || ["未授权", "fd-muted"];
        const accessHead = el("div", "fd-cell-head");
        accessHead.append(badge(accessState[0], accessState[1]));
        const globalAuto = book.policy?.autoUpgrade !== false;
        const memberEffectiveAuto = typeof book.effectiveAutoUpgrade?.[email] === "boolean"
          ? book.effectiveAutoUpgrade[email]
          : (typeof customer.autoUpgrade === "boolean" ? customer.autoUpgrade : globalAuto);
        if (customer.autoUpgrade === false) {
          const b = badge("已关闭静默升级", "fd-warn");
          b.title = "已为该成员关闭插件静默自动升级（仅手动下发升级时生效）";
          accessHead.append(b);
        } else if (!globalAuto && customer.autoUpgrade === true) {
          const b = badge("单独开启静默升级", "fd-info");
          b.title = "全局自动升级已关闭，但已为该成员单独开启静默自动升级";
          accessHead.append(b);
        }
        const activeDevN = devices.filter(d => d.state === "active").length;
        const pendingDevN = devices.filter(d => d.state === "pending").length;
        if (activeDevN > 0) accessHead.append(badge(`${activeDevN} 台活跃`, activeDevN > 1 ? "fd-info" : "fd-muted"));
        if (pendingDevN > 0 && activeDevN > 0) accessHead.append(badge(`${pendingDevN} 待兑换`, "fd-info"));
        if (customer.viewOnly && !customer.family) accessHead.append(badge("无需上报", "fd-muted"));
        access.append(accessHead);
        const integrityBadge = (item) => {
          if (!item?.integrityStatus) return null;
          if (item.integrityStatus === "tampered") {
            const b = badge("疑似篡改/非官方版本", "fd-danger-badge");
            const cnt = item.integrityRejectCount > 0 ? ` · 已 403 拦截 ${item.integrityRejectCount} 次` : "";
            b.title = `${item.integrityReason || "客户端未通过官方哈希或签名校验"}${cnt}`;
            return b;
          }
          if (item.integrityStatus === "legacy") {
            const b = badge("旧版待升级", "fd-warn");
            b.title = item.integrityReason || "旧版未启用哈希校验，建议升级到官方 0.4.6+";
            return b;
          }
          if (item.integrityStatus === "verified") {
            const b = badge("官方校验", "fd-ok");
            b.title = item.integrityHash ? `已通过官方签名与 SHA-256 校验 (${item.integrityHash.slice(0, 12)}…)` : "已通过官方签名与 SHA-256 校验";
            return b;
          }
          return null;
        };
        const isBlockingAudit = (tag) => typeof tag === "string" && (tag.startsWith("endpoint-override:") || tag.startsWith("hosts-hijack:"));
        const formatAuditTag = (entry) => {
          const raw = typeof entry === "string" ? entry.trim() : "";
          if (!raw) return "";
          const idx = raw.indexOf(":");
          const prefix = idx > 0 ? raw.slice(0, idx) : raw;
          const detail = idx > 0 ? raw.slice(idx + 1).trim() : "";
          if (prefix === "endpoint-override") return detail ? `端点覆盖 ${detail}` : "端点覆盖";
          if (prefix === "hosts-hijack") return detail ? `Hosts 劫持 ${detail}` : "Hosts 劫持";
          if (prefix === "custom-ca") return detail ? `自定义 CA ${detail}` : "自定义 CA";
          if (prefix === "proxy-env") return detail ? `代理环境变量 ${detail}` : "代理环境变量";
          if (prefix === "wininet-proxy") return detail ? `系统代理 ${detail}` : "系统代理";
          if (prefix === "env-signin") return detail ? `环境变量登录 ${detail}` : "环境变量登录";
          return raw;
        };
        const auditBadge = (item) => {
          const tags = Array.isArray(item?.audit) ? item.audit.map(t => typeof t === "string" ? t.trim() : "").filter(Boolean) : [];
          if (!tags.length) return null;
          const blocking = tags.filter(isBlockingAudit);
          const b = blocking.length > 0
            ? badge(`传输阻断 (${tags.length})`, "fd-danger-badge")
            : badge(`传输风险 (${tags.length})`, "fd-warn");
          b.title = `传输风险摘要：\n${tags.map(formatAuditTag).join("\n")}`;
          return b;
        };
        const auditDetailText = (item) => {
          const tags = Array.isArray(item?.audit) ? item.audit.map(t => typeof t === "string" ? t.trim() : "").filter(Boolean) : [];
          if (!tags.length) return "";
          const formatted = tags.map(formatAuditTag);
          const preview = formatted.slice(0, 3).join(", ");
          return formatted.length > 3 ? `传输风险: ${preview} 等 ${formatted.length} 项` : `传输风险: ${preview}`;
        };
        if (devices.length > 0) {
          const devList = el("div", "fd-device-list");
          for (const dev of devices) {
            const devRow = el("div", "fd-device-item");
            const devMain = el("div", "fd-device-main");
            const devTop = el("div", "fd-plugin-line");
            devTop.append(el("span", "fd-plugin-name", dev.label || (dev.deviceId === "default" ? "默认设备" : dev.deviceId)));
            if (dev.state === "pending") {
              devTop.append(badge("待兑换", "fd-info"));
            } else if (dev.state === "expired") {
              devTop.append(badge("已失效", "fd-warn"));
            } else if (dev.client) {
              devTop.append(el("span", "fd-version", `${clientName(dev.client)}${dev.version ? " v" + dev.version : ""}`));
              const [lbl, cls] = pluginState({state: dev.clientState || (dev.online ? "sent" : "offline")});
              devTop.append(badge(lbl, cls));
            } else {
              devTop.append(badge("已绑定", "fd-ok"));
            }
            const ib = integrityBadge(dev);
            if (ib) devTop.append(ib);
            const ab = auditBadge(dev);
            if (ab) devTop.append(ab);
            devMain.append(devTop);
            const sub = [];
            if (dev.integrityStatus === "tampered" && dev.integrityReason) sub.push(`校验拦截: ${dev.integrityReason}`);
            const devAuditText = auditDetailText(dev);
            if (devAuditText) sub.push(devAuditText);
            if (dev.state === "pending" && dev.expiresAt) sub.push("有效至 " + stamp(dev.expiresAt));
            else if (dev.lastSeen) sub.push("最近 " + stamp(dev.lastSeen));
            if (dev.manualTarget && dev.targetVersion) sub.push(`手动升级到 v${dev.targetVersion}`);
            else if (dev.upgradePending && dev.targetVersion) sub.push(`待升级到 v${dev.targetVersion}`);
            if (sub.length) devMain.append(el("small", "", sub.join(" · ")));
            devRow.append(devMain);
            if (dev.state === "active" || dev.state === "pending") {
              devRow.append(button("撤销此设备", () => confirmAction(customer, "revoke", dev), "fd-mini fd-danger fd-dev-revoke"));
            }
            devList.append(devRow);
          }
          access.append(devList);
        } else if (plugin?.client) {
          const line = el("div", "fd-plugin-line");
          line.append(el("span", "fd-plugin-name", clientName(plugin.client)));
          if (plugin.version) line.append(el("span", "fd-version", "v" + plugin.version));
          const [label, cls] = pluginState(plugin);
          line.append(badge(label, cls));
          const ib = integrityBadge(plugin);
          if (ib) line.append(ib);
          const ab = auditBadge(plugin);
          if (ab) line.append(ab);
          access.append(line);
          const details = [];
          if (plugin.integrityStatus === "tampered" && plugin.integrityReason) details.push(`校验拦截: ${plugin.integrityReason}`);
          const pluginAuditText = auditDetailText(plugin);
          if (pluginAuditText) details.push(pluginAuditText);
          if (plugin.lastSeen) details.push("最近 " + stamp(plugin.lastSeen));
          if (plugin.manualTarget && plugin.targetVersion) details.push(`手动升级到 v${plugin.targetVersion}`);
          else if (plugin.upgradePending && plugin.targetVersion) details.push(`待升级到 v${plugin.targetVersion}`);
          if (details.length) access.append(el("small", "", details.join(" · ")));
        } else if (customer.family) {
          access.append(el("small", "", customer.viewOnly ? "不要求安装插件" : "尚未收到插件状态"));
        }
        const controls = cell("");
        const actions = el("div", "fd-action-wrap");
        const autoLabel = el("label", "fd-member-auto-toggle");
        const autoInput = document.createElement("input");
        autoInput.type = "checkbox";
        autoInput.className = "fd-member-auto-upgrade";
        autoInput.checked = memberEffectiveAuto;
        autoInput.title = memberEffectiveAuto
          ? "已开启插件静默自动升级；取消勾选可仅对该成员关闭"
          : "已关闭插件静默自动升级；勾选可为该成员重新开启";
        autoInput.onchange = async () => {
          const prevChecked = !autoInput.checked;
          const nextChecked = autoInput.checked;
          const payload = { action: "set-member-auto-upgrade", email };
          if (nextChecked) {
            if (globalAuto) payload.clearAutoUpgrade = true;
            else payload.autoUpgrade = true;
          } else {
            if (!globalAuto) payload.clearAutoUpgrade = true;
            else payload.autoUpgrade = false;
          }
          const ok = await send(payload);
          if (!ok) autoInput.checked = prevChecked;
        };
        autoLabel.append(autoInput, el("span", "", "静默升级"));
        actions.append(autoLabel);
        actions.append(button("上报权限",()=>edit(customer,"profile")));
        if (customer.family) actions.append(button(customer.viewOnly ? "查看邀请" : "邀请",()=>confirmAction(customer,"invite")));
        if (book.access?.[email]) actions.append(button("撤销",()=>confirmAction(customer,"revoke")));
        if (plugin?.manualTarget || plugin?.available) {
          const target = plugin.manualTarget ? plugin.targetVersion : plugin.available;
          actions.append(button(plugin.manualTarget ? "取消升级" : `升级到 ${target}`, () => send({
            action: plugin.manualTarget ? "cancel-upgrade" : "upgrade",
            email,
            client: plugin.client,
            version: plugin.manualTarget ? undefined : plugin.available,
          }), "fd-mini"));
        }
        controls.append(actions);
        table.append(row);
        }
      }
      const metrics = mode === "orders" ? [["订单",orders.length],["客户",new Set(orders.map(({customer})=>customer.email)).size],
        ["7 天内到期",orders.filter(({term})=>orderState(term)==="即将到期").length],["订单金额",yuan(orders.reduce((sum,{term})=>sum+term.fen,0))]] :
        mode === "customers" ? [["客户",rows.length],["已分组",rows.filter(customer=>customer.family).length],["未分组",rows.filter(customer=>!customer.family).length]] : [];
      for (const [label,value] of metrics) {
        const metric = el("div","fd-metric");
        metric.append(el("small","",label),el("strong","",String(value)));
        totals.append(metric);
      }
      const empty = find(".fd-empty");
      empty.hidden = !!entries.length;
      empty.textContent = entries.length || book.customers?.length ? "没有匹配的记录。" : "还没有客户或订单。";
    }
    function setNotice(text, tone = "") {
      notice.textContent = text || "";
      notice.dataset.tone = tone;
      if (tone === "error") {
        notice.style.color = "var(--red, #d93025)";
        notice.style.background = "color-mix(in srgb, var(--red, #d93025) 10%, transparent)";
        notice.style.borderBottom = "1px solid color-mix(in srgb, var(--red, #d93025) 28%, transparent)";
        notice.style.padding = "10px clamp(16px, 2vw, 26px)";
        notice.style.fontWeight = "500";
        notice.scrollIntoView({block: "nearest"});
      } else {
        notice.style.color = "";
        notice.style.background = "";
        notice.style.borderBottom = "";
        notice.style.padding = "";
        notice.style.fontWeight = "";
      }
    }
    async function send(request, auth = {}) {
      if (busy) return false;
      busy = true;
      find(".fd-body").inert = true;
      setNotice("正在连接…");
      const email = request.email;
      try {
        const result = await api("artifacts/family/admin", {request:{revision:book?.revision || 0,ledgerOnly:true,...request},...auth});
        if (!dialog.open) return;
        if (!result || result.failed) {
          const err = new Error(typeof result?.message === "string" ? result.message : "");
          err.code = typeof result?.error === "string" ? result.error : "";
          throw err;
        }
        if (!Array.isArray(result.families)) {
          result.families = result.name ? [result.name] : [];
          for (const customer of result.customers || []) customer.family = result.name;
        }
        book = result;
        const selectedProduct = orderProduct.value;
        const products = [...new Set((book.customers || []).flatMap(customer => customer.terms.map(term => term.product || "产品待补录")))].sort();
        orderProduct.replaceChildren(new Option("所有产品",""), ...products.map(product => new Option(product,product)));
        if (products.includes(selectedProduct)) orderProduct.value = selectedProduct;
        connection.hidden = true;
        editor.hidden = confirmation.hidden = ticket.hidden = find(".fd-owner-editor").hidden = true;
        familyPicker(familyFilter, [["","所有家庭"],[unassigned,"未分组"], ...book.families.map(name => [name,name])],
          request.action === "create" ? request.name : familyFilter.dataset.value, render);
        find(".fd-create").hidden = true;
        sheet.hidden = false;
        find(".fd-add").disabled = false;
        search.disabled = false;
        find(".fd-name").textContent = "客户台账";
        setNotice(request.action === "list" ? "" : "已保存");
        drawPolicy();
        if (book.invite) {
          const ttlTxt = ttlLabel(book.ttlMinutes || request.ttlMinutes || 15);
          const devTxt = book.deviceLabel ? `（${book.deviceLabel}）` : "";
          find(".fd-code").value = book.invite;
          const ticketSub = find(".fd-ticket-head small");
          if (ticketSub) ticketSub.textContent = `请单独发给对应客户${devTxt}，${ttlTxt}内有效；兑换后会自动开始同步。`;
          delete book.invite;
          ticket.hidden = false;
          setNotice(`请将整串邀请单独发给 ${email}${devTxt}，${ttlTxt}内有效。`);
          ticket.scrollIntoView({block: "nearest"});
        } else find(".fd-code").value = "";
        render();
        if (auth.key) load();
        if (activeItem() === family && ["create","add","edit","renew","delete-family","family-owner","profile","set-member-limit","set-member-auto-upgrade","invite","revoke","policy","upgrade","cancel-upgrade"].includes(request.action)) mountFrame(family, true);
        return true;
      } catch (err) {
        if (!book && canJoin) connection.hidden = false;
        const fallback = book
          ? "操作失败。请检查重复名称、邮箱、周期重叠或连接状态，刷新后重试。"
          : !canJoin
            ? "家庭统计服务暂不可用，请稍后刷新。"
            : auth.key
              ? "连接失败，请检查服务地址和管理密钥。"
              : "首次使用请连接家庭统计服务。管理密钥仅限管理员。";
        const errText = err?.message || fallback;
        const useErrorTone = !!(book || auth.key || !canJoin || (err?.code && err.code !== "denied"));
        if (book) render();
        setNotice(errText, useErrorTone ? "error" : "");
        return false;
      } finally {
        busy = false;
        find(".fd-body").inert = false;
      }
    }
    function open(nextMode) {
      if (busy) return;
      mode = nextMode;
      find(".fd-name").textContent = mode === "plugins" ? "成员与同步设置" : "客户台账";
      dialog.showModal();
      send({action:"list"});
    }
    main.querySelector("#familyOffice").onclick = () => open("orders");
    main.querySelector("#familyMemberSettings").onclick = () => open("plugins");
    const syncOrcaBtn = main.querySelector("#familySyncOrca");
    if (syncOrcaBtn) syncOrcaBtn.onclick = async () => {
      syncOrcaBtn.disabled = true;
      const orig = syncOrcaBtn.textContent;
      syncOrcaBtn.textContent = "同步中…";
      try {
        const res = await api("artifacts/family/sync-orca-quotas", {});
        if (res?.ok) {
          status(`已同步 ${res.synced || 0} 条本机 Orca 额度快照`, "ok");
          if (activeItem() === family) mountFrame(family, true);
        } else {
          status("同步本机 Orca 额度失败，请检查管理隧道连接", "err");
        }
      } catch (e) { statusErr(e); }
      finally { syncOrcaBtn.disabled = false; syncOrcaBtn.textContent = orig; }
    };
    find(".fd-tabs").onclick = event => {
      const tab = event.target.closest("button[data-mode]");
      if (!tab) return;
      mode = tab.dataset.mode;
      editor.hidden = true;
      render();
    };
    for (const field of [orderSort,orderGroup,orderProduct,orderStatus,customerGroup]) field.onchange = render;
    function closeTopSublayer() {
      const openPicker = dialog.querySelector("details.fd-picker[open]");
      if (openPicker) {
        openPicker.open = false;
        openPicker.querySelector("summary")?.focus({preventScroll: true});
        return true;
      }
      if (!confirmation.hidden) {
        confirmation.hidden = true;
        pending = null;
        return true;
      }
      if (!editor.hidden) {
        editor.hidden = true;
        return true;
      }
      const ownerForm = find(".fd-owner-editor");
      if (ownerForm && !ownerForm.hidden) {
        ownerForm.hidden = true;
        return true;
      }
      const createForm = find(".fd-create");
      if (createForm && !createForm.hidden) {
        createForm.hidden = true;
        return true;
      }
      if (!ticket.hidden) {
        ticket.hidden = true;
        return true;
      }
      return false;
    }
    find(".fd-close").onclick = () => dialog.close();
    dialog.addEventListener("cancel", event => {
      if (busy) {
        event.preventDefault();
        return;
      }
      if (closeTopSublayer()) {
        event.preventDefault();
      }
    });
    dialog.addEventListener("click", event => {
      if (event.target !== dialog || busy) return;
      const rect = dialog.getBoundingClientRect();
      const inside = event.clientX >= rect.left && event.clientX <= rect.right &&
        event.clientY >= rect.top && event.clientY <= rect.bottom;
      if (inside) return;
      if (!closeTopSublayer()) dialog.close();
    });
    dialog.onclose = () => {
      book = pending = null;
      setNotice("");
      dialog.querySelectorAll("form").forEach(form => form.reset());
      for (const node of [sheet,editor,connection,ticket,confirmation,find(".fd-create"),find(".fd-owner-editor")]) node.hidden = true;
      for (const selector of ["tbody",".fd-history",".fd-totals",".fd-families",".fd-name",".fd-warning",".fd-release-pickers","[role=status]"]) find(selector).replaceChildren();
      search.value = familyFilter.dataset.value = find(".fd-code").value = "";
      familyFilter.open = editorFamily.open = false;
      find(".fd-add").disabled = true;
      search.disabled = true;
    };
    connection.onsubmit = event => {
      event.preventDefault();
      const key = connection.elements.key.value.trim();
      connection.elements.key.value = "";
      send({action:"list"},{server:connection.elements.server.value.trim(),key});
    };
    find(".fd-create").onsubmit = event => {
      event.preventDefault();
      const ownerEmail = event.target.elements.ownerEmail?.value.trim();
      send({action:"create",name:event.target.elements.group.value.trim(),...(ownerEmail ? {ownerEmail} : {})});
    };
    find(".fd-owner-editor").onsubmit = event => {
      event.preventDefault();
      send({action:"family-owner",name:event.target.dataset.family,ownerEmail:event.target.elements.ownerEmail.value.trim()});
    };
    find(".fd-owner-cancel").onclick = () => { find(".fd-owner-editor").hidden = true; };
    find(".fd-new-family").onclick = () => {
      const create = find(".fd-create");
      create.hidden = !create.hidden;
      if (!create.hidden) {
        create.scrollIntoView({block: "nearest"});
        create.elements.group.focus();
      }
    };
    find(".fd-add").onclick = () => edit(null,"add");
    find(".fd-refresh").onclick = () => send({action:"list"});
    find(".fd-policy").onsubmit = event => {
      event.preventDefault();
      if (!intervalInput.reportValidity()) return;
      const selections = {};
      releasePickers.querySelectorAll(".fd-release-picker").forEach(picker => {
        selections[picker.dataset.client] = picker.dataset.value;
      });
      send({
        action: "policy",
        intervalSeconds: Math.round(Number(intervalInput.value) * 60),
        autoUpgrade: autoUpgrade.checked,
        selections,
      });
    };
    find(".fd-cancel").onclick = () => { editor.hidden = true; };
    find(".fd-no").onclick = () => { confirmation.hidden = true; };
    confirmation.onchange = event => {
      if (event.target?.name === "fdInviteMode" || event.target?.name === "fdInviteTTL" || event.target?.classList?.contains("fd-allow-native-remote")) updateConfirmWarning();
    };
    find(".fd-yes").onclick = () => {
      const req = {action: pending.action};
      if (pending.name) req.name = pending.name;
      if (pending.email) req.email = pending.email;
      if (pending.deviceId) req.deviceId = pending.deviceId;
      if (pending.action === "invite") {
        req.history = !find(".fd-history-opt").hidden && find(".fd-allow-history").checked;
        const modeVal = dialog.querySelector('input[name="fdInviteMode"]:checked')?.value || "add_device";
        const ttlMin = Number(dialog.querySelector('input[name="fdInviteTTL"]:checked')?.value || 15);
        const devLabel = find(".fd-device-label")?.value.trim() || "";
        req.mode = modeVal;
        if (devLabel) req.deviceLabel = devLabel;
        if (ttlMin && ttlMin !== 15) req.ttlMinutes = ttlMin;
        if (find(".fd-allow-native-remote")?.checked) req.allowNativeRemote = true;
      }
      send(req);
    };
    find(".fd-copy").onclick = async () => {
      const code = find(".fd-code");
      code.focus({ preventScroll: true });
      code.select();
      let ok = false;
      if (navigator.clipboard?.writeText) {
        try {
          await navigator.clipboard.writeText(code.value);
          ok = true;
        } catch {
          ok = false;
        }
      }
      if (!ok) {
        code.focus({ preventScroll: true });
        code.select();
        try { ok = Boolean(document.execCommand("copy")); } catch { ok = false; }
      }
      if (ok) {
        setNotice("已复制邀请，请单独发送给对应客户。");
      } else {
        code.focus({ preventScroll: true });
        code.select();
        setNotice("复制失败，已选中邀请内容，请按 Ctrl+C 复制。", "error");
      }
    };
    search.oninput = render;
    fields.start.onchange = fields.days.oninput = () => {
      if (fields.start.value && fields.days.validity.valid) fields.end.value = advance(fields.start.value,Number(fields.days.value));
    };
    fields.end.onchange = () => {
      if (fields.start.value && fields.end.value) fields.days.value = daysBetween(fields.start.value,fields.end.value);
    };
    editor.onsubmit = event => {
      event.preventDefault();
      const rawLim = fields.quotaLimitVal ? fields.quotaLimitVal.value.trim() : "";
      const limNum = rawLim === "" ? 0 : Number(rawLim);
      const limUnit = fields.quotaLimitUnit ? fields.quotaLimitUnit.value : "x";
      const quotaLimitX = limNum > 0 && limUnit === "x" ? limNum : 0;
      const quotaLimitPct = limNum > 0 && limUnit === "pct" ? Math.min(100, limNum) : 0;
      const action = editor.dataset.action;
      const startAtVal = fields.startAt && !fields.startAt.disabled ? fromDateTimeLocal(fields.startAt.value) : 0;
      const termPayload = {start:fields.start.value,end:fields.end.value,fen:Math.round(Number(fields.price.value)*100),product:fields.product.value.trim()};
      if (startAtVal > 0) termPayload.startAt = startAtVal;
      const reqPayload = {action,email:fields.email.value.trim(),source:fields.source.value.trim(),intent:fields.intent.value,
        family:editorFamily.dataset.value,alias:fields.alias.value.trim(),viewOnly:fields.viewOnly.checked,
        quotaLimitX, quotaLimitPct,
        salutation:fields.salutation.value.trim(),contact:fields.contact.value.trim(),orderStart:editor.dataset.orderStart,
        note:fields.note.value.trim(),term:termPayload};
      if (fields.autoUpgrade && !find(".fd-member-auto-field")?.hidden) {
        const nextAuto = fields.autoUpgrade.checked;
        const initAuto = editor.dataset.initialAutoUpgrade === "1";
        const globalAuto = book?.policy?.autoUpgrade !== false;
        if (nextAuto !== initAuto || (action === "add" && nextAuto !== globalAuto)) {
          if (nextAuto === globalAuto) reqPayload.clearAutoUpgrade = true;
          else reqPayload.autoUpgrade = nextAuto;
        }
      }
      if (action !== "profile") reqPayload.startAt = startAtVal;
      send(reqPayload);
    };
  }

  return {
    key: "artifacts",
    title: "Artifacts",
    html: `
  <div class="family-toolbar" hidden>
    <button class="art-ask" id="familyOffice" type="button">客户台账</button>
    <button class="art-ask" id="familyMemberSettings" type="button" hidden>成员与同步设置</button>
    <button class="art-ask" id="familySyncOrca" type="button" hidden>同步本机 Orca 额度</button>
  </div>
  <div id="familyLocked" hidden>家庭组用量和客户台账仅限管理员通过已配置的加密线路访问。请检查本机网络后刷新此页。</div>
  <dialog id="familyDesk">
    <header>
      <h2 class="fd-name"></h2>
      <button type="button" class="fd-close">关闭</button>
    </header>
    <div role="status"></div>
    <div class="fd-body">
      <form class="fd-connect fd-connect-card" autocomplete="off" hidden>
        <strong>连接家庭统计服务</strong>
        <small>填写服务地址和管理密钥。密钥只保存在本机，用于维护客户台账、同步设置和成员插件升级。</small>
        <label>服务地址<input name="server" type="url" placeholder="https://usage.example.org" required></label>
        <label>管理密钥<input name="key" type="password" required minlength="64" maxlength="64" autocomplete="off"></label>
        <button class="primary" type="submit">连接管理服务</button>
      </form>
      <form class="fd-create" autocomplete="off" hidden>
        <div class="fd-create-row">
          <label>家庭名称<input name="group" required maxlength="24" placeholder="例如：晴空家庭"></label>
          <label>主号邮箱（可选）<input name="ownerEmail" type="email" maxlength="80" placeholder="用于自动同步本机 Orca 剩余额度"></label>
          <button class="primary" type="submit">创建家庭组</button>
        </div>
      </form>
      <form class="fd-owner-editor fd-create" autocomplete="off" hidden>
        <div class="fd-create-row">
          <label><span class="fd-owner-title">绑定主号邮箱</span><input name="ownerEmail" type="email" maxlength="80" placeholder="留空保存可解除绑定"></label>
          <button type="button" class="fd-owner-cancel">取消</button>
          <button class="primary" type="submit">保存主号</button>
        </div>
      </form>
      <section class="fd-ticket" hidden>
        <div class="fd-ticket-head"><strong>邀请码已生成</strong><small>请单独发给对应客户，15 分钟内有效；兑换后会自动开始同步。</small></div>
        <div class="fd-ticket-row"><input class="fd-code" readonly aria-label="完整邀请"><button type="button" class="fd-copy">复制邀请</button></div>
      </section>
      <section class="fd-confirm" hidden>
        <span class="fd-warning"></span>
        <div class="fd-invite-opts" hidden>
          <fieldset class="fd-invite-pills">
            <legend>签发方式</legend>
            <label><input type="radio" name="fdInviteMode" value="add_device" checked>新增设备邀请（保留原设备）</label>
            <label><input type="radio" name="fdInviteMode" value="replace">替换全部设备</label>
          </fieldset>
          <label class="fd-device-label-wrap"><span>设备备注（可选）</span><input type="text" class="fd-device-label" maxlength="40" placeholder="公司电脑 / 笔记本"></label>
          <fieldset class="fd-invite-pills">
            <legend>邀请码有效期</legend>
            <label><input type="radio" name="fdInviteTTL" value="15" checked>15 分钟</label>
            <label><input type="radio" name="fdInviteTTL" value="60">1 小时</label>
            <label><input type="radio" name="fdInviteTTL" value="720">12 小时</label>
            <label><input type="radio" name="fdInviteTTL" value="1440">24 小时</label>
            <label><input type="radio" name="fdInviteTTL" value="4320">72 小时</label>
          </fieldset>
          <label class="fd-native-remote-opt"><input type="checkbox" class="fd-allow-native-remote"><span>允许原版 Magpie / 远程原生客户端接入<small class="fd-opt-hint">默认不勾选（用于 agy-usage 插件或本机直连）；仅给原版 Magpie 1.2.6 / 远程 magpie-plus 成员发码时勾选</small></span></label>
        </div>
        <label class="fd-history-opt" hidden><input type="checkbox" class="fd-allow-history">自动补报当前周期内、过去 7 天可核验的记录（换绑已有旧订阅消费的账号请勿勾选）</label>
        <div class="fd-confirm-actions"><button type="button" class="fd-no">取消</button><button type="button" class="fd-yes primary"></button></div>
      </section>
      <form class="fd-editor" hidden autocomplete="off">
        <div class="fd-editor-head"><strong class="fd-title"></strong></div>
        <div class="fd-grid">
          <label>AGY 账号邮箱<input type="email" name="email" required maxlength="80" placeholder="name@example.com"></label>
          <div class="fd-picker-label fd-profile-field">家庭<details class="fd-picker fd-edit-family"><summary aria-label="选择家庭">未分组</summary><div></div></details></div>
          <p class="fd-move" hidden>调整家庭会使旧邀请和授权失效。保存后可为新家庭重新邀请。</p>
          <label class="fd-profile-field fd-private-field">客户称呼<input name="salutation" maxlength="40"></label>
          <label class="fd-profile-field fd-private-field">联系方式<input name="contact" maxlength="120" placeholder="微信、电话或其他联系方式"></label>
          <label class="fd-profile-field">组内显示名<input name="alias" maxlength="24" placeholder="留空则显示成员编号"></label>
          <div class="fd-profile-field fd-limit-field">
            <span class="fd-limit-label">软上限标记（仅提示不拦截）</span>
            <div class="fd-limit-row">
              <input type="number" name="quotaLimitVal" min="0" max="10000" step="any" placeholder="留空不限">
              <div class="fd-limit-units" role="radiogroup" aria-label="上限单位">
                <label><input type="radio" name="quotaLimitUnit" value="x" checked>× 倍数</label>
                <label><input type="radio" name="quotaLimitUnit" value="pct">% 整窗</label>
              </div>
            </div>
          </div>
          <label class="fd-term-field">购买产品<input name="product" maxlength="26" required list="fdProducts" placeholder="例如：AGY 家庭组"></label>
          <datalist id="fdProducts"><option>AGY 独享</option><option>AGY 家庭组</option><option>仅网页</option><option>自用</option></datalist>
          <label class="fd-waive fd-profile-field" hidden><input type="checkbox" name="viewOnly"><span>无需上报用量</span></label>
          <label class="fd-waive fd-member-auto-field fd-profile-field" hidden><input type="checkbox" name="autoUpgrade" checked><span>允许插件静默自动升级<small>默认开启；关闭后该成员不会自动静默升级插件，仍可随时手动下发升级。</small></span></label>
          <label class="fd-profile-field fd-private-field">客户来源<input name="source" list="fdSources" required maxlength="24"></label>
          <datalist id="fdSources"><option>闲鱼</option><option>小红书</option><option>微信</option><option>朋友推荐</option></datalist>
          <label class="fd-term-field">本期价格（元）<input type="number" name="price" min="0" max="1000000" step="0.01" required></label>
          <label class="fd-term-field">开始日期<input name="start" type="date" required></label>
          <label class="fd-term-field">服务开始时间（精确到分钟，可选，用于防入组前串账）<input name="startAt" type="datetime-local"></label>
          <label class="fd-term-field">周期（天）<input name="days" type="number" min="1" max="36500" required></label>
          <label class="fd-term-field">到期日（不含当天）<input name="end" type="date" required></label>
          <fieldset class="fd-intent fd-profile-field fd-private-field">
            <legend>续费意向</legend>
            <label><input type="radio" name="intent" value="待跟进" checked>待跟进</label>
            <label><input type="radio" name="intent" value="愿意续费">愿意续费</label>
            <label><input type="radio" name="intent" value="考虑中">考虑中</label>
            <label><input type="radio" name="intent" value="不续费">不续费</label>
            <label><input type="radio" name="intent" value="自用">自用</label>
          </fieldset>
          <label class="fd-note fd-profile-field fd-private-field">备注<input name="note" maxlength="300"></label>
        </div>
        <div class="fd-history"></div>
        <div class="fd-editor-actions"><button type="button" class="fd-cancel">取消</button><button class="primary" type="submit">保存</button></div>
      </form>
      <section class="fd-sheet" hidden>
        <nav class="fd-tabs" aria-label="台账视图">
          <button type="button" data-mode="orders" aria-pressed="true">订单视图</button>
          <button type="button" data-mode="customers" aria-pressed="false">客户视图</button>
        </nav>
        <div class="fd-totals"></div>
        <div class="fd-families" hidden></div>
        <form class="fd-policy">
          <div class="fd-policy-head"><strong>自动同步与插件升级</strong><small>成员插件会按这里的间隔自动上报用量汇总，聊天和项目文件不会上传。默认自动升级，也可以为单个成员手动下发升级。</small></div>
          <div class="fd-policy-controls">
            <label><span>同步间隔（分钟）</span><input class="fd-interval" type="number" min="1" max="60" step="1" required></label>
            <label class="fd-switch"><input class="fd-auto-upgrade" type="checkbox"><span>自动升级成员插件<small>打开后，成员端自动安装所选发布版本。</small></span></label>
            <div class="fd-release-pickers"></div>
            <button type="submit" class="fd-save-policy primary">保存同步设置</button>
          </div>
        </form>
        <div class="fd-tools">
          <details class="fd-picker fd-family-filter"><summary aria-label="按家庭筛选">所有家庭</summary><div></div></details>
          <input type="search" aria-label="搜索台账" placeholder="搜索客户、联系方式或产品">
          <label class="fd-group-toggle"><input class="fd-customer-group" type="checkbox" checked>按家庭分组</label>
          <div class="fd-tool-actions">
            <button type="button" class="fd-refresh">刷新</button>
            <button type="button" class="fd-new-family">新建家庭</button>
            <button type="button" class="fd-add primary" disabled>新增客户</button>
          </div>
        </div>
        <div class="fd-order-filters">
          <label>产品<select class="fd-order-product"><option value="">所有产品</option></select></label>
          <label>状态<select class="fd-order-status"><option value="">所有状态</option><option>有效</option><option>即将到期</option><option>已到期</option><option>未开始</option></select></label>
          <label>分组<select class="fd-order-group"><option value="">不分组</option><option value="family">家庭</option><option value="product">产品</option><option value="month">开始月份</option><option value="status">状态</option><option value="customer">客户</option></select></label>
          <label>排序<select class="fd-order-sort"><option value="newest">开始日期最近</option><option value="oldest">开始日期最早</option><option value="expiry">到期日最近</option><option value="priceHigh">金额从高到低</option><option value="priceLow">金额从低到高</option><option value="customer">客户名称</option></select></label>
        </div>
        <div class="fd-scroll">
          <table>
            <thead><tr></tr></thead>
            <tbody></tbody>
          </table>
        </div>
        <p class="fd-empty">还没有客户。点击「新增客户」登记客户、购买产品和订单。</p>
        <small class="fd-footnote">订单金额按当前筛选结果合计。</small>
      </section>
    </div>
  </dialog>
  <details class="art-family" id="artFamily" hidden>
    <summary data-t>Join family usage</summary>
    <div class="family-card">
    <div class="family-account">
      <strong id="familyIdentity"></strong>
      <button type="button" class="art-ask" id="familyCheck" data-t>Check account</button>
    </div>
    <p data-t>Only the verified account's weekly AGY totals and allowance go to the family server. Chats and model requests stay on their original route.</p>
    <form autocomplete="off" id="familyInvite">
      <label><span data-t>Paste the full invitation</span>
        <input name="invite" type="password" required maxlength="2048" spellcheck="false" autocomplete="off" placeholder="Invitation code" aria-label="Invitation code" data-tp>
      </label>
      <label><span data-t>Verify the family server address</span>
        <input name="server" type="url" required spellcheck="false" autocomplete="off" placeholder="Family server" aria-label="Family server" data-tp>
      </label>
    </form>
    <div id="familySources">
      <strong data-t>Allow local session reading</strong>
      <label><input type="checkbox" name="desktop">Antigravity <span data-t>Desktop</span></label>
      <label><input type="checkbox" name="cli">Antigravity CLI · Orca</label>
      <p id="familyGateway" hidden data-t>Without either permission, only eligible local gateway usage can be counted.</p>
      <p data-t>Permissions already granted can be changed in Settings → Privacy.</p>
      <label hidden><input type="checkbox" name="tray"><span data-t>Start Magpie in the tray when I sign in to Windows</span></label>
      <p id="familyOther" hidden data-t>Check Open at login in Settings. This installation cannot take over the existing startup entry.</p>
      <p data-t>Keep Magpie in the tray to sync when AGY starts or exits. Quitting Magpie stops tracking. Offline usage is retried automatically.</p>
    </div>
     <div id="familyConsent">
       <label><input type="checkbox" name="consent" required form="familyInvite"><span data-t>I agree to share verified AGY usage with this family server.</span></label>
       <button class="art-ask" form="familyInvite" type="submit" disabled data-t>Enable uploads</button>
     </div>
    <div id="artFamilyManage" hidden>
      <div id="familyInactive" hidden data-t>Automatic sync is paused. Check that this Magpie is running the local gateway.</div>
      <div id="familyProgress"></div>
      <div id="familySlots" class="family-slots" hidden></div>
      <button class="art-ask" type="button" data-action="configure" data-t>Save permissions</button>
      <button class="art-ask" type="button" data-action="refresh" data-t>Refresh AGY allowance once and sync</button>
      <button class="art-ask" type="button" data-action="sync" data-t>Sync usage now</button>
      <button class="art-ask" type="button" data-action="renew" data-t>Use a new invitation</button>
      <details>
        <summary data-t>Stop uploads</summary>
        <p data-t>Stopping removes the local upload key. A new invitation is required to rejoin.</p>
        <p data-t>Tray startup and local read permissions are separate settings.</p>
        <button class="art-ask" type="button" data-action="stop" data-t>Confirm stop</button>
      </details>
    </div>
    <span role="status"></span>
    </div>
  </details>
  <div class="art-head" hidden><input class="sess-filter" id="artQ" type="search" spellcheck="false" autocomplete="off" placeholder="Find an artifact" aria-label="Find an artifact" data-tp></div>
  <div class="list art-list" id="artList"></div>
  <section class="art-view" id="artView" hidden>
    <div class="art-bar" id="artBar"></div>
    <div class="art-stage" id="artStage"></div>
  </section>
`,
    mount(m) {
      main = m;
      if (!capacityBound) {
        window.addEventListener("message", saveCapacity);
        capacityBound = true;
      }
      if (themeObserver) {
        themeObserver.disconnect();
        themeObserver = null;
      }
      if (headObserver) {
        headObserver.disconnect();
        headObserver = null;
      }
      if (typeof MutationObserver === "function") {
        lastAppearance = "";
        const syncAppearance = () => {
          if (!main?.isConnected || main.hidden || activeItem() !== family) {
            lastAppearance = "";
            return;
          }
          const next = familyAppearance();
          const key = appearanceKey(next);
          if (key === lastAppearance) return;
          lastAppearance = key;
          const frame = main.querySelector("#artStage > #artFrame[sandbox][srcdoc]");
          frame?.contentWindow?.postMessage({ type: "family:theme", ...next }, "*");
        };
        themeObserver = new MutationObserver(syncAppearance);
        themeObserver.observe(document.documentElement, {
          attributes: true,
          attributeFilter: ["data-theme", "data-contrast", "data-colorblind"],
        });
        if (document.head) {
          headObserver = new MutationObserver(syncAppearance);
          headObserver.observe(document.head, {
            childList: true,
            subtree: true,
            characterData: true,
          });
        }
      }
      familyOffice();
      const join = main.querySelector("#artFamily");
      const form = join.querySelector("form");
      const {server, invite, consent} = form.elements;
      const submit = join.querySelector("[type=submit]");
      const sources = join.querySelector("#familySources");
      const desktop = sources.querySelector("[name=desktop]");
      const cli = sources.querySelector("[name=cli]");
      const tray = sources.querySelector("[name=tray]");
      function showScope() {
        join.querySelector("#familyGateway").hidden = desktop.checked || cli.checked;
      }
      sources.onchange = showScope;
      invite.oninput = () => {
        const [address, code, extra] = invite.value.trim().split("#");
        if (code && extra === undefined && /^[a-f0-9]{80}(?:\.[A-Za-z0-9_-]{1,1400})?$/.test(code)) {
          server.value = address;
          invite.value = code;
        }
      };
      form.oninput = () => { consent.checked = false; };
      const message = join.querySelector("[role=status]");
      const manage = join.querySelector("#artFamilyManage");
      const identity = join.querySelector("#familyIdentity");
      const progress = join.querySelector("#familyProgress");
      const slotsBox = join.querySelector("#familySlots");
      const states = {
        sent: () => t("The server received the weekly snapshot."),
        syncing: () => t("Syncing usage…"),
        waiting: () => t("Waiting for the first sync."),
        quota: () => t("Refresh the AGY allowance in Usage, then sync again."),
        "quota:no_exe": () => t("AGY CLI not found. Install or configure AGY CLI to read allowance."),
        "quota:timeout": () => t("Reading AGY allowance timed out. Magpie will retry."),
        "quota:exec_err": () => t("Failed to run AGY CLI for allowance. Check AGY installation."),
        "quota:parse_err": () => t("Could not parse AGY allowance output. Update AGY CLI and retry."),
        "quota:email_mismatch": () => t("AGY allowance account does not match the bound account."),
        "quota:no_reset": () => t("AGY allowance reset time unavailable. Refresh allowance and retry."),
        evidence: () => t("Waiting for verifiable usage records."),
        identity: () => t("Check the current AGY account and invitation validity."),
        denied: () => t("Check the current AGY account and invitation validity."),
        expired: () => t("Authorization expired. Ask the family admin for a new invitation."),
        rejected: () => t("Server rejected the upload. Check authorization or client status."),
        "proxy-env-blocked": () => t("Blocked by proxy environment variables. Check local proxy settings."),
        integrity: () => t("Client integrity check failed. Reinstall or update the plugin."),
        refresh: () => t("Could not refresh the AGY allowance. Try again in Usage."),
        storage: () => t("Local authorization data is invalid. Join the family again."),
        "view-only": () => t("This member does not need to report usage."),
        offline: () => t("Network unavailable. Magpie will retry while running."),
        "update-failed": () => t("Plugin upgrade failed. Magpie will retry later."),
        busy: () => t("Syncing. Please wait."),
        stopped: () => t("Uploads stopped on this device."),
        configured: () => t("Permissions saved."),
        unavailable: () => t("Sync failed. Magpie will retry while running."),
      };
      function resolveSyncState(state) {
        if (!state) return "";
        if (Object.prototype.hasOwnProperty.call(states, state)) return states[state]();
        if (String(state).startsWith("quota:")) return states.quota();
        return "";
      }
      const slotStateLabels = {
        active: () => t("Uploading now"),
        standby: () => t("Standby slot"),
        expired: () => t("Permit expired"),
        revoked: () => t("Permit invalid"),
      };
      let status, timer, revision = 0, busy = false, renewing = false, armedUnbind = "", pollWanted = false;
      function pushLocalStatus(info) {
        if (!main?.isConnected || activeItem() !== family) return;
        const frame = main.querySelector("#artStage > #artFrame[sandbox][srcdoc]");
        frame?.contentWindow?.postMessage({ type: "family:local-status", localStatus: info || null }, "*");
      }
      function stopPoll() {
        pollWanted = false;
        if (timer != null) clearTimeout(timer);
        timer = null;
      }
      function schedulePoll() {
        if (timer != null) clearTimeout(timer);
        timer = null;
        if (!pollWanted || !main?.isConnected || main.hidden || !join.open || manage.hidden) return;
        if (document.hidden) return;
        timer = setTimeout(() => {
          timer = null;
          if (!pollWanted || !main?.isConnected || main.hidden || !join.open || manage.hidden) return;
          if (document.hidden) return;
          check(false);
        }, 5000);
      }
      if (familyPollCleanup) {
        familyPollCleanup();
        familyPollCleanup = null;
      }
      const onFamilyVisibilityChange = () => {
        if (document.hidden) {
          if (timer != null) clearTimeout(timer);
          timer = null;
          return;
        }
        if (pollWanted && main?.isConnected && !main.hidden && join.open && !manage.hidden && !busy) {
          check(false);
        }
      };
      document.addEventListener("visibilitychange", onFamilyVisibilityChange);
      familyPollCleanup = () => {
        stopPoll();
        ++revision;
        document.removeEventListener("visibilitychange", onFamilyVisibilityChange);
      };
      function renderSlots(info) {
        const list = Array.isArray(info?.slots) ? info.slots : [];
        slotsBox.hidden = list.length === 0;
        if (!list.length) {
          armedUnbind = "";
          slotsBox.replaceChildren();
          return;
        }
        if (armedUnbind && !list.some((s) => s.binding === armedUnbind)) {
          armedUnbind = "";
        }
        let head = slotsBox.querySelector(".family-slots-head");
        const headText = t("Bound upload accounts ({n})", { n: list.length });
        if (!head) {
          head = el("div", "family-slots-head", headText);
          slotsBox.prepend(head);
        } else if (head.textContent !== headText) {
          head.textContent = headText;
        }
        const existingRows = new Map();
        for (const child of [...slotsBox.children]) {
          if (child.classList?.contains("family-slot-row") && child.dataset?.binding) {
            existingRows.set(child.dataset.binding, child);
          }
        }
        const seen = new Set();
        const orderedRows = [];
        for (let i = 0; i < list.length; i++) {
          const slot = list[i];
          const binding = String(slot.binding || slot.code || i);
          seen.add(binding);
          let row = existingRows.get(binding);
          let badge, badgeLabel, tag, who, srv, meta, btn;
          if (!row) {
            row = el("div", "family-slot-row");
            row.dataset.binding = binding;
            const mainCol = el("div", "family-slot-main");
            const top = el("div", "family-slot-top");
            badge = el("span", "family-slot-badge");
            const dot = el("span", "family-slot-dot");
            badgeLabel = el("span", "family-slot-label");
            badge.append(dot, badgeLabel);
            tag = el("code", "family-slot-code");
            who = el("span", "family-slot-who");
            srv = el("span", "family-slot-server");
            top.append(badge, tag, who, srv);
            meta = el("div", "family-slot-meta");
            mainCol.append(top, meta);
            btn = el("button", "art-ask family-slot-unbind");
            btn.type = "button";
            btn.dataset.action = "stop-slot";
            btn.dataset.binding = slot.binding || "";
            row.append(mainCol, btn);
          } else {
            badge = row.querySelector(".family-slot-badge");
            badgeLabel = row.querySelector(".family-slot-label");
            tag = row.querySelector(".family-slot-code");
            who = row.querySelector(".family-slot-who");
            srv = row.querySelector(".family-slot-server");
            meta = row.querySelector(".family-slot-meta");
            btn = row.querySelector(".family-slot-unbind");
          }
          const slotState = slot.state || "standby";
          if (row.dataset.state !== slotState) row.dataset.state = slotState;
          const badgeClass = "family-slot-badge family-slot-" + slotState;
          if (badge.className !== badgeClass) badge.className = badgeClass;
          const labelText = (slotStateLabels[slotState] || slotStateLabels.standby)();
          if (badgeLabel.textContent !== labelText) badgeLabel.textContent = labelText;
          const tagText = "#" + String(slot.code || slot.binding || "").slice(0, 8);
          if (tag.textContent !== tagText) tag.textContent = tagText;
          const whoText = slot.active && info.activeAccount ? info.activeAccount : "";
          who.hidden = !whoText;
          if (who.textContent !== whoText) who.textContent = whoText;
          let host = "";
          if (slot.server) {
            host = slot.server;
            try { host = new URL(slot.server).host || slot.server; } catch {}
          }
          srv.hidden = !host;
          if (srv.textContent !== host) srv.textContent = host;
          const metaParts = [];
          if (slot.until > 0) {
            metaParts.push(t("Expires {date}", { date: new Date(slot.until).toLocaleDateString() }));
          }
          const syncLabel = resolveSyncState(slot.sync?.state);
          if (slot.sync?.sent) {
            metaParts.push(t("Last sent") + " " + new Date(slot.sync.sent).toLocaleString());
            if (slot.sync?.state && slot.sync.state !== "sent" && syncLabel) {
              metaParts.push(syncLabel);
            }
          } else if (syncLabel) {
            metaParts.push(syncLabel);
          }
          const metaText = metaParts.join(" · ");
          meta.hidden = !metaText;
          if (meta.textContent !== metaText) meta.textContent = metaText;
          if (btn.dataset.binding !== (slot.binding || "")) btn.dataset.binding = slot.binding || "";
          const armed = !!slot.binding && armedUnbind === slot.binding;
          const btnText = armed ? t("Confirm unbind") : t("Unbind slot");
          if (btn.textContent !== btnText) btn.textContent = btnText;
          if (armed) {
            if (btn.dataset.armed !== "1") btn.dataset.armed = "1";
          } else if (btn.dataset.armed) {
            delete btn.dataset.armed;
          }
          orderedRows.push(row);
        }
        for (const [b, oldRow] of existingRows) {
          if (!seen.has(b)) oldRow.remove();
        }
        for (let i = 0; i < orderedRows.length; i++) {
          const row = orderedRows[i];
          const currentAtSlot = slotsBox.children[i + 1];
          if (currentAtSlot !== row) {
            if (currentAtSlot) slotsBox.insertBefore(row, currentAtSlot);
            else slotsBox.append(row);
          }
        }
      }
      function showInvite(show) {
        form.hidden = join.querySelector("#familyConsent").hidden = !show;
        form.reset();
      }
      function options() {
        const result = {desktop: desktop.checked && !desktop.disabled, cli: cli.checked && !cli.disabled};
        if (status?.available && tray.checked !== status.tray) result.tray = tray.checked;
        return result;
      }
      function renderFamilyStatus(info) {
        if (!info) return "";
        const acctSuffix = info.activeAccount ? " · " + info.activeAccount : "";
        identity.textContent = !info.signedIn ? t("Sign in to AGY and allow account discovery in Settings → Privacy.") :
          !info.uploading ? t("AGY signed in. Your invitation will verify this account.") + acctSuffix :
          info.matched ? t("AGY account verified") + acctSuffix :
          t("Active AGY account is not bound on this device; uploads are paused.") + acctSuffix;
        renderSlots(info);
        const last = info.sync?.sent ? " · " + t("Last sent") + " " + new Date(info.sync.sent).toLocaleString() : "";
        const text = resolveSyncState(info.sync?.state) || t("Waiting for the first sync.");
        progress.textContent = text + last;
        progress.hidden = !info.matched && !(info.uploading && info.sync?.state === "identity");
        return text;
      }
      familyRelang = () => {
        for (const node of join.querySelectorAll("[data-t]")) {
          if (node.dataset.en === undefined) node.dataset.en = node.textContent;
          const text = t(node.dataset.en);
          if (node.textContent !== text) node.textContent = text;
        }
        for (const node of join.querySelectorAll("[data-tp]")) {
          if (node.dataset.enPlaceholder === undefined) {
            node.dataset.enPlaceholder = node.placeholder || node.getAttribute("placeholder") || "";
          }
          const placeholder = t(node.dataset.enPlaceholder);
          if (node.placeholder !== placeholder) node.placeholder = placeholder;
          if (node.getAttribute("aria-label") !== null) {
            if (node.dataset.enAriaLabel === undefined) {
              node.dataset.enAriaLabel = node.getAttribute("aria-label") || "";
            }
            const label = t(node.dataset.enAriaLabel);
            if (node.getAttribute("aria-label") !== label) node.setAttribute("aria-label", label);
          }
        }
        if (join.open && status) renderFamilyStatus(status);
      };
      async function check(reset) {
        const current = ++revision;
        clearTimeout(timer);
        timer = null;
        if (!join.open || busy) return false;
        let refreshed = false;
        try {
          const info = await api("artifacts/family/manage", {action:"status"});
          if (current !== revision || !join.open) return false;
          const prevUploading = status?.uploading;
          if (reset || status?.uploading !== info.uploading) {
            renewing = false;
            armedUnbind = "";
            showInvite(!info.uploading);
            desktop.checked = desktop.disabled = info.desktop;
            cli.checked = cli.disabled = info.cli;
            showScope();
            tray.checked = !!info.tray;
            tray.parentElement.hidden = !info.available;
            join.querySelector("#familyOther").hidden = info.available !== false;
          }
          status = info;
          const text = renderFamilyStatus(info);
          pushLocalStatus(info);
          join.querySelector("#familyInactive").hidden = info.running !== false;
          submit.disabled = !info.signedIn;
          manage.hidden = !info.uploading;
          if (message.textContent === text || message.textContent === identity.textContent) message.textContent = "";
          refreshed = prevUploading !== undefined && prevUploading !== info.uploading;
        } catch {
          if (current === revision) {
            identity.textContent = t("Action failed. Check the connection and retry.");
            submit.disabled = true;
          }
        } finally {
          if (current === revision && join.open && !manage.hidden) {
            pollWanted = true;
            schedulePoll();
          } else if (current === revision) {
            stopPoll();
          }
        }
        if (refreshed) await load();
        return refreshed;
      }
      join.querySelector("#familyCheck").onclick = () => check(false);
      join.ontoggle = () => {
        if (join.open) return check(true);
        ++revision;
        stopPoll();
        armedUnbind = "";
        form.reset();
        manage.querySelector("details").open = false;
        message.textContent = "";
        submit.disabled = true;
      };
      async function perform(action, targetBinding = "") {
        if (busy) return;
        if (action === "renew") {
          renewing = !renewing;
          showInvite(renewing);
          return;
        }
        if (action === "stop-slot") {
          if (!targetBinding) return;
          if (armedUnbind !== targetBinding) {
            armedUnbind = targetBinding;
            if (status) renderSlots(status);
            return;
          }
          armedUnbind = "";
        }
        busy = true;
        ++revision;
        clearTimeout(timer);
        timer = null;
        join.querySelectorAll("button").forEach(button => { button.disabled = true; });
        message.textContent = "";
        let reset = false;
        let needRefresh = false;
        try {
          if (action === "join") {
            const payload = { server: server.value.trim(), invite: invite.value.trim(), consent: consent.checked, options: options() };
            const result = await api("artifacts/family/join", payload);
            if (!result?.joined) throw new Error();
            invite.value = "";
            consent.checked = false;
            reset = true;
            needRefresh = true;
            message.textContent = result.configured ? t("Uploads enabled for the verified AGY account.") :
              t("Invitation redeemed. Check account and permissions, then save again.");
          } else if (action === "stop-slot") {
            const result = await api("artifacts/family/manage", {action: "stop", binding: targetBinding});
            if (result?.state !== "stopped") throw new Error("stop-slot failed");
            reset = true;
            needRefresh = true;
            message.textContent = t("Account slot unbound.");
          } else {
            const result = await api("artifacts/family/manage", action === "configure" ? {action, options: options()} : {action});
            reset = action === "configure" || action === "stop";
            if (action === "stop") {
              manage.hidden = true;
              manage.querySelector("details").open = false;
              showInvite(true);
              if (result?.state === "stopped") needRefresh = true;
            }
            const text = resolveSyncState(result?.state) || t("Action failed. Check the connection and retry.");
            if (action === "refresh" || action === "sync") {
              progress.textContent = text;
              progress.hidden = false;
            } else {
              message.textContent = text;
            }
          }
        } catch {
          message.textContent = action === "join" ? t("Check the server, invitation and current AGY account.") :
            t("Action failed. Check the connection and retry.");
        } finally {
          busy = false;
          join.querySelectorAll("button").forEach(button => { button.disabled = false; });
          submit.disabled = true;
          const refreshed = await check(reset);
          if (needRefresh && !refreshed) await load();
        }
      }
      manage.onclick = event => {
        const btn = event.target.closest("button");
        const action = btn?.dataset.action;
        if (action) perform(action, btn.dataset.binding || "");
      };
      form.onsubmit = event => {
        event.preventDefault();
        if (consent.checked && !submit.disabled) perform("join");
      };
      main.querySelector("#artQ").oninput = (e) => { q = e.target.value; draw(); };
      if (!keydownBound) {
        document.addEventListener("keydown", onKeydown);
        keydownBound = true;
      }
    },
    unmount() {
      ++loadSeq;
      frameMountSeq++;
      lastAppearance = "";
      if (themeObserver) {
        themeObserver.disconnect();
        themeObserver = null;
      }
      if (headObserver) {
        headObserver.disconnect();
        headObserver = null;
      }
      if (capacityBound) {
        window.removeEventListener("message", saveCapacity);
        capacityBound = false;
      }
      if (familyPollCleanup) {
        familyPollCleanup();
        familyPollCleanup = null;
      }
      familyRelang = null;
      if (keydownBound) {
        document.removeEventListener("keydown", onKeydown);
        keydownBound = false;
      }
    },
    leave() { notifyFamilyVisibility(false); },
    open() {
      if (main && !main.hidden) notifyFamilyVisibility(true);
      return load();
    },
    refresh() { return load(); },
    reload() { return load(); },
    relang() {
      draw();
      familyRelang?.();
    },
  };
}
