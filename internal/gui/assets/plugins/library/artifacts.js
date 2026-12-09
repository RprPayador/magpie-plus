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
  const at = (u) => {
    if (!remotePage || !u) return u;
    try { const x = new URL(u); return location.origin + x.pathname + x.search + x.hash; } catch { return u; }
  };
  const here = (a) => ({ ...a, url: at(a.url), versions: (a.versions || []).map((v) => ({ ...v, url: at(v.url) })) });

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
    active = null;
    frameURL = "";
    const stage = main?.querySelector("#artStage");
    if (stage) stage.replaceChildren();
    draw();
  }

  // mountFrame replaces the <iframe> node so navigating or refreshing never
  // pushes entries onto the window's history and always reloads cross-origin.
  function mountFrame(a, force) {
    if (!main || !a) return;
    const stage = main.querySelector("#artStage");
    if (!stage) return;
    const src = previewSrc(a);
    if (!force && src === frameURL && stage.querySelector("iframe.art-frame")) return;
    frameURL = src;
    const bar = el("div", "art-loadbar");
    const f = el("iframe", "art-frame");
    f.id = "artFrame";
    f.title = a.title || t("Artifacts");
    f.setAttribute("allow", "autoplay; clipboard-write; fullscreen; microphone");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.onload = () => stage.classList.remove("loading");
    f.onerror = () => stage.classList.remove("loading");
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
    const sub = [by(v), ago(a.updated)];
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
    r.append(ic, who, more);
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
    } else {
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

    acts.append(reloadBtn, copyBtn, ext, more);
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
    const head = main.querySelector(".art-head");
    const box = main.querySelector("#artList");
    const view = main.querySelector("#artView");
    const cur = activeItem();
    if (active && !cur) {
      active = null;
      frameURL = "";
      main.querySelector("#artStage")?.replaceChildren();
    }
    const previewing = !!cur;
    main.classList.toggle("art-previewing", previewing);
    view.hidden = !previewing;
    box.hidden = previewing;
    head.hidden = previewing || list.length < 8;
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
    try {
      const r = await api("artifacts");
      list = (r?.artifacts || []).map(here);
      makers = Array.isArray(r?.agents) ? r.agents : null;
      loaded = true;
      draw();
    } catch (e) { statusErr(e); }
  }

  return {
    key: "artifacts",
    title: "Artifacts",
    html: `
  <div class="art-head" hidden><input class="sess-filter" id="artQ" type="search" spellcheck="false" autocomplete="off" placeholder="Find an artifact" aria-label="Find an artifact" data-tp></div>
  <div class="list art-list" id="artList"></div>
  <section class="art-view" id="artView" hidden>
    <div class="art-bar" id="artBar"></div>
    <div class="art-stage" id="artStage"></div>
  </section>
`,
    mount(m) {
      main = m;
      main.querySelector("#artQ").oninput = (e) => { q = e.target.value; draw(); };
      document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || !active || !main || main.hidden) return;
        if (document.querySelector("dialog[open], .row-menu, .proto-menu")) return;
        closePreview();
      });
    },
    open() { return load(); },
    refresh() { return load(); },
    reload() { return load(); },
    relang() { draw(); },
  };
}
