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
    if (a === family) {
      f.setAttribute("sandbox", "allow-scripts");
      f.setAttribute("referrerpolicy", "no-referrer");
      stage.classList.add("loading");
      stage.replaceChildren(bar, f);
      api("artifacts/family").then((page) => {
        if (f.parentNode !== stage) return;
        if (!page?.html) throw new Error();
        f.srcdoc = page.html;
      }).catch(() => {
        if (f.parentNode === stage) stage.replaceChildren(el("div", "empty-state", t("Family report unavailable. Check viewing access and refresh.")));
      }).finally(() => {
        if (!stage.querySelector("iframe") || f.parentNode === stage) stage.classList.remove("loading");
      });
      return;
    }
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
    main.querySelector("#familyOffice").hidden = !canAdmin || (previewing && cur !== family);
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
    try {
      const r = await api("artifacts");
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
    } catch (e) { statusErr(e); }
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
    let book, pending, busy = false;
    const dateText = date => date.toISOString().slice(0, 10);
    const today = () => dateText(new Date(Date.now() - new Date().getTimezoneOffset() * 60000));
    const advance = (start, days) => dateText(new Date(Date.parse(start) + days * 86400000));
    const duration = term => (Date.parse(term.end) - Date.parse(term.start)) / 86400000;
    const yuan = fen => "¥" + (fen / 100).toFixed(2);
    const latest = customer => customer.terms.at(-1);
    const button = (label, click) => {
      const control = el("button", "", label);
      control.type = "button";
      control.onclick = click;
      return control;
    };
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
        row.append(el("span", "", t("{app} plugin version", {app: client === "agy" ? "AGY" : "Magpie"})));
        const picker = document.createElement("details");
        picker.className = "fd-picker fd-release-picker";
        picker.dataset.client = client;
        picker.append(el("summary"), document.createElement("div"));
        const choices = [["", t("Latest published version")]];
        for (const version of policy.releases?.[client] || []) choices.push([version, version]);
        familyPicker(picker, choices, policy.selected?.[client] || "", () => {});
        row.append(picker);
        releasePickers.append(row);
      }
    }
    function edit(customer, action) {
      editor.reset();
      confirmation.hidden = true;
      ticket.hidden = true;
      editor.hidden = false;
      editor.dataset.action = action;
      const term = customer && latest(customer);
      fields.email.readOnly = !!customer;
      fields.email.value = customer?.email || "";
      familyPicker(editorFamily, [["","未分组"], ...book.families.map(name => [name,name])],
        customer ? customer.family || "" : familyFilter.dataset.value, () => {
          find(".fd-move").hidden = action === "add" || editorFamily.dataset.value === editor.dataset.originalFamily;
        });
      editor.dataset.originalFamily = customer?.family || "";
      fields.alias.value = customer?.alias || "";
      fields.viewOnly.checked = customer?.viewOnly ?? false;
      fields.product.value = term?.product || "";
      fields.product.required = action !== "edit" || !!term?.product;
      find(".fd-move").hidden = true;
      fields.source.value = customer?.source || "闲鱼";
      const intent = customer?.intent;
      fields.intent.value = action === "renew" ? "待跟进" : Array.from(fields.intent).some(option => option.value === intent) ? intent : "待跟进";
      fields.note.value = customer?.note || "";
      fields.price.value = term ? (term.fen / 100).toFixed(2) : "";
      fields.start.value = action === "renew" ? term.end : term?.start || today();
      fields.days.value = term ? duration(term) : 30;
      fields.end.value = advance(fields.start.value, Number(fields.days.value));
      find(".fd-title").textContent = {add:"新增客户", edit:"编辑客户", renew:"登记续费"}[action];
      const history = find(".fd-history");
      history.replaceChildren();
      for (const item of customer?.terms || []) history.append(el("div", "", `${item.product || "产品待补录"} · ${item.start} → ${item.end} · ${duration(item)} 天 · ${yuan(item.fen)}`));
      notice.textContent = "";
      (customer ? fields.price : fields.email).focus();
    }
    function confirmAction(customer, action) {
      pending = {action, email:customer.email};
      editor.hidden = ticket.hidden = true;
      confirmation.hidden = false;
      find(".fd-history-opt").hidden = action !== "invite" || customer.viewOnly;
      find(".fd-allow-history").checked = action === "invite" && !customer.viewOnly;
      find(".fd-warning").textContent = customer.email + (action === "invite"
        ? " · 家庭 " + customer.family + "。签发会替换原授权，邀请码 15 分钟内有效。"
        : " · 撤销家庭查看和上报权限，已记录的用量和订单保留。");
      find(".fd-yes").textContent = action === "invite" ? "已核验，生成邀请" : "确认撤销";
      confirmation.scrollIntoView({block:"nearest"});
    }
    function render() {
      const day = today();
      const soon = advance(day, 7);
      const selected = familyFilter.dataset.value;
      const rows = (book.customers || []).filter(customer =>
        (!selected || selected === unassigned && !customer.family || customer.family === selected) &&
        [customer.email,customer.alias,customer.family,customer.source,customer.intent,customer.note,...customer.terms.map(item => item.product)].join(" ").toLowerCase().includes(search.value.trim().toLowerCase())
      ).sort((left,right) => latest(left).end.localeCompare(latest(right).end));
      const table = find("tbody");
      const totals = find(".fd-totals");
      totals.replaceChildren();
      table.replaceChildren();
      let amount = 0, expiring = 0, activeCount = 0;
      for (const customer of rows) {
        const {email,source,intent,terms} = customer;
        const term = latest(customer);
        const active = terms.find(item => item.start <= day && day < item.end);
        activeCount += Number(!!active);
        amount += terms.reduce((sum,item) => sum + item.fen,0);
        if (active && active.end <= soon && !terms.some(item => item.start === active.end)) expiring++;
        const row = el("tr");
        const cell = (value, detail) => {
          const item = el("td","",value);
          if (detail) item.append(el("small","",detail));
          row.append(item);
          return item;
        };
        cell(customer.alias || email, customer.alias ? email + " · " + source : source);
        cell(customer.family || "未分组");
        cell(term.product || "待补录", `${yuan(term.fen)} · ${terms.length} 笔订单`);
        cell(term.start, `${duration(term)} 天`);
        const status = term.end <= day ? "已到期" : term.start > day ? "未开始" : term.end <= soon ? "即将到期" : "有效";
        cell(term.end,term.start > day && active ? `现有周期至 ${active.end}` : status).classList.toggle("fd-due",status.includes("到期"));
        cell(intent);
        const used = book.usage[email];
        const plugin = book.clients?.[email];
        const state = !customer.family ? "未分组" : customer.viewOnly ? "无需上报" : ({active:"已授权",pending:"待兑换",expired:"已失效"})[book.access[email]] || "未授权";
        const usageCell = cell(used == null ? "—" : "$" + used.toFixed(2),state);
        if (book.reported?.[email]) usageCell.append(el("small","",new Date(book.reported[email]).toLocaleString("zh-CN") + (book.incomplete?.[email] ? " · 部分覆盖" : "")));
        if (book.until[email]) usageCell.append(el("small","", "授权至 " + new Date(book.until[email]).toLocaleDateString("zh-CN")));
        if (plugin?.client) {
          const app = plugin.client === "agy" ? "AGY" : "Magpie";
          const details = [app + " " + plugin.version, new Date(plugin.lastSeen).toLocaleString()];
          if (plugin.state === "offline") details.push(t("Offline"));
          if (plugin.state === "update-failed") details.push(t("Plugin update will retry"));
          if (plugin.upgradePending) details.push(t("Update to {tag} pending", {tag: plugin.targetVersion}));
          usageCell.append(el("small", "", details.join(" · ")));
        }
        const controls = cell("");
        controls.append(button("编辑",()=>edit(customer,"edit")),button("续费",()=>edit(customer,"renew")));
        if (customer.family) controls.append(button(customer.viewOnly ? "查看邀请" : "邀请",()=>confirmAction(customer,"invite")));
        if (book.access[email]) controls.append(button("撤销",()=>confirmAction(customer,"revoke")));
        if (plugin?.manualTarget || plugin?.available) {
          controls.append(button(plugin.manualTarget ? t("Cancel requested update") : t("Update to {tag}", {tag:plugin.available}), () => send({
            action: plugin.manualTarget ? "cancel-upgrade" : "upgrade",
            email,
            client: plugin.client,
            version: plugin.manualTarget ? undefined : plugin.available,
          })));
        }
        table.append(row);
      }
      for (const [label,value] of [["客户",rows.length],["有效订阅",activeCount],["7 天内到期",expiring],["累计订单金额",yuan(amount)]]) {
        const metric = el("div","",label);
        metric.append(el("strong","",String(value)));
        totals.append(metric);
      }
      const empty = find(".fd-empty");
      empty.hidden = !!rows.length;
      empty.textContent = book.customers?.length ? "没有匹配的客户。" : "还没有客户。可先登记客户和订单，再分配家庭。";
    }
    async function send(request, auth = {}) {
      if (busy) return;
      busy = true;
      find(".fd-body").inert = true;
      notice.textContent = "正在连接…";
      const email = request.email;
      try {
        const result = await api("artifacts/family/admin", {request:{revision:book?.revision || 0,...request},...auth});
        if (!dialog.open) return;
        if (!result || result.failed) throw new Error();
        if (!Array.isArray(result.families)) {
          result.families = result.name ? [result.name] : [];
          for (const customer of result.customers || []) customer.family = result.name;
        }
        book = result;
        connection.hidden = true;
        editor.hidden = confirmation.hidden = ticket.hidden = true;
        familyPicker(familyFilter, [["","所有家庭"],[unassigned,"未分组"], ...book.families.map(name => [name,name])],
          request.action === "create" ? request.name : familyFilter.dataset.value, render);
        find(".fd-create").hidden = true;
        sheet.hidden = false;
        find(".fd-add").disabled = false;
        search.disabled = false;
        find(".fd-name").textContent = "客户台账";
        notice.textContent = request.action === "list" ? "" : "已保存";
        drawPolicy();
        if (book.invite) {
          find(".fd-code").value = book.invite;
          delete book.invite;
          ticket.hidden = false;
          notice.textContent = `请将整串邀请单独发给 ${email}，15 分钟内有效。`;
        } else find(".fd-code").value = "";
        render();
        if (auth.key) load();
        if (activeItem() === family && (request.action === "create" || request.action === "add")) mountFrame(family, true);
      } catch {
        if (!book && canJoin) connection.hidden = false;
        notice.textContent = book ? "操作失败。请检查重复名称、邮箱、周期重叠或连接状态，刷新后重试。" : !canJoin ? "家庭统计服务暂不可用，请稍后刷新。" : auth.key ? "连接失败，请检查服务地址和管理密钥。" : "首次使用请连接家庭统计服务。管理密钥仅限管理员。";
      } finally {
        busy = false;
        find(".fd-body").inert = false;
      }
    }
    main.querySelector("#familyOffice").onclick = () => {
      if (busy) return;
      dialog.showModal();
      send({action:"list"});
    };
    find(".fd-close").onclick = () => dialog.close();
    dialog.onclose = () => {
      book = pending = null;
      dialog.querySelectorAll("form").forEach(form => form.reset());
      for (const node of [sheet,editor,connection,ticket,confirmation,find(".fd-create")]) node.hidden = true;
      for (const selector of ["tbody",".fd-history",".fd-totals",".fd-name",".fd-warning","[role=status]"]) find(selector).replaceChildren();
      search.value = familyFilter.dataset.value = find(".fd-code").value = "";
      familyFilter.open = editorFamily.open = false;
    };
    connection.onsubmit = event => {
      event.preventDefault();
      const key = connection.elements.key.value.trim();
      connection.elements.key.value = "";
      send({action:"list"},{server:connection.elements.server.value.trim(),key});
    };
    find(".fd-create").onsubmit = event => {
      event.preventDefault();
      send({action:"create",name:event.target.elements.group.value.trim()});
    };
    find(".fd-new-family").onclick = () => {
      const create = find(".fd-create");
      create.hidden = !create.hidden;
      if (!create.hidden) create.elements.group.focus();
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
    find(".fd-yes").onclick = () => send({...pending, history:!find(".fd-history-opt").hidden && find(".fd-allow-history").checked});
    find(".fd-copy").onclick = async () => {
      const code = find(".fd-code");
      code.select();
      try { await navigator.clipboard.writeText(code.value); notice.textContent = "已复制邀请，请单独发送给对应客户。"; }
      catch { notice.textContent = "已选中，请按 Ctrl+C 复制。"; }
    };
    search.oninput = render;
    fields.start.onchange = fields.days.oninput = () => {
      if (fields.start.value && fields.days.validity.valid) fields.end.value = advance(fields.start.value,Number(fields.days.value));
    };
    fields.end.onchange = () => {
      if (fields.start.value && fields.end.value) fields.days.value = duration({start:fields.start.value,end:fields.end.value});
    };
    editor.onsubmit = event => {
      event.preventDefault();
      send({action:editor.dataset.action,email:fields.email.value.trim(),source:fields.source.value.trim(),intent:fields.intent.value,
        family:editorFamily.dataset.value,alias:fields.alias.value.trim(),viewOnly:fields.viewOnly.checked,
        note:fields.note.value.trim(),term:{start:fields.start.value,end:fields.end.value,fen:Math.round(Number(fields.price.value)*100),product:fields.product.value.trim()}});
    };
  }

  return {
    key: "artifacts",
    title: "Artifacts",
    html: `
  <button class="art-ask" id="familyOffice" type="button" hidden>家庭管理 · 客户台账</button>
  <div id="familyLocked" hidden>家庭组用量和客户台账仅限管理员通过已配置的加密线路访问。请检查本机网络后刷新此页。</div>
  <dialog id="familyDesk">
    <header><div><small>AGY　/　家庭管理</small><h2 class="fd-name"></h2></div><button class="fd-close">关闭</button></header>
    <div role="status"></div>
    <div class="fd-body">
      <form class="fd-connect" autocomplete="off" hidden>
        <label>服务地址<input name="server" type="url" placeholder="https://usage.example.org" required></label>
        <label>管理密钥<input name="key" type="password" required minlength="64" maxlength="64" autocomplete="off"></label>
        <button class="primary">连接管理服务</button>
      </form>
      <form class="fd-create" hidden><label>家庭名称<input name="group" required maxlength="24"></label><button class="primary">创建家庭组</button></form>
      <section class="fd-ticket" hidden><input class="fd-code" readonly aria-label="完整邀请"><button class="fd-copy">复制邀请</button></section>
      <section class="fd-confirm" hidden><span class="fd-warning"></span><label class="fd-history-opt" hidden><input type="checkbox" class="fd-allow-history">自动补报当前周期内、过去 7 天可核验的记录</label><button class="fd-no">取消</button><button class="fd-yes primary"></button></section>
      <form class="fd-editor" hidden autocomplete="off">
        <strong class="fd-title"></strong>
        <label>AGY 账号邮箱<input type="email" name="email" required maxlength="80"></label>
        <div class="fd-picker-label">家庭<details class="fd-picker fd-edit-family"><summary aria-label="选择家庭">未分组</summary><div></div></details></div>
        <p class="fd-move" hidden>调整家庭会使旧邀请和授权失效。保存后可为新家庭重新邀请。</p>
        <label>组内显示名<input name="alias" maxlength="24" placeholder="留空则显示成员编号"></label>
        <label>购买产品<input name="product" maxlength="26" required list="fdProducts"></label>
        <datalist id="fdProducts"><option>AGY 独享</option><option>AGY 家庭组</option><option>仅网页</option><option>自用</option></datalist>
        <label class="fd-waive"><input type="checkbox" name="viewOnly">无需上报用量</label>
        <label>客户来源<input name="source" list="fdSources" required maxlength="24"></label>
        <datalist id="fdSources"><option>闲鱼</option><option>小红书</option><option>微信</option><option>朋友推荐</option></datalist>
        <label>本期价格（元）<input type="number" name="price" min="0" max="1000000" step="0.01" required></label>
        <label>开始日期<input name="start" type="date" required></label>
        <label>周期（天）<input name="days" type="number" min="1" max="36500" required></label>
        <label>到期日（不含当天）<input name="end" type="date" required></label>
        <fieldset class="fd-intent">
          <legend>续费意向</legend>
          <label><input type="radio" name="intent" value="待跟进" checked>待跟进</label>
          <label><input type="radio" name="intent" value="愿意续费">愿意续费</label>
          <label><input type="radio" name="intent" value="考虑中">考虑中</label>
          <label><input type="radio" name="intent" value="不续费">不续费</label>
          <label><input type="radio" name="intent" value="自用">自用</label>
        </fieldset>
        <label>备注<input name="note" maxlength="300"></label>
        <div class="fd-history"></div>
        <div><button type="button" class="fd-cancel">取消</button> <button class="primary">保存</button></div>
      </form>
      <section class="fd-sheet" hidden>
        <div class="fd-totals"></div>
         <form class="fd-policy">
            <div class="fd-policy-head"><strong data-t>Family sync and updates</strong><small data-t>Member plugins send usage totals automatically. Chats and project files stay on the member’s device.</small></div>
           <div class="fd-policy-controls">
             <label><span data-t>Sync interval (minutes)</span><input class="fd-interval" type="number" min="1" max="60" step="1" required></label>
             <label><input class="fd-auto-upgrade" type="checkbox"><span data-t>Update member plugins automatically</span></label>
             <div class="fd-release-pickers"></div>
             <button type="submit" class="fd-save-policy primary" data-t>Save sync settings</button>
           </div>
         </form>
        <div class="fd-tools"><details class="fd-picker fd-family-filter"><summary aria-label="按家庭筛选">所有家庭</summary><div></div></details><input type="search" placeholder="搜索客户或产品"><button class="fd-refresh">刷新</button><button class="fd-new-family">新建家庭</button><button class="fd-add primary">新增客户</button></div>
         <div class="fd-scroll"><table><thead><tr><th>账号 / 来源</th><th>家庭</th><th>产品 / 最近一笔</th><th>开始 / 周期</th><th>到期日</th><th>续费意向</th><th>本周 API 等值 / 插件</th><th>操作</th></tr></thead><tbody></tbody></table></div>
        <p class="fd-empty">没有匹配客户。点击「新增客户」登记 AGY 邮箱。</p>
        <small>按最近一笔订单展示，金额合计包含历次续费。订阅日期仅供跟进，授权独立管理，离组请撤销。用量为已上报的 API 美元估值。</small>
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
      const states = {
        sent: t("The server received the weekly snapshot."),
        quota: t("Refresh the AGY allowance in Usage, then sync again."),
        denied: t("Check the current AGY account and invitation validity."),
        stopped: t("Uploads stopped on this device."),
        configured: t("Permissions saved."),
        syncing: t("Syncing usage…"),
        unavailable: t("Sync failed. Magpie will retry while running."),
      };
      let status, timer, revision = 0, busy = false, renewing = false;
      function showInvite(show) {
        form.hidden = join.querySelector("#familyConsent").hidden = !show;
        form.reset();
      }
      function options() {
        const result = {desktop: desktop.checked && !desktop.disabled, cli: cli.checked && !cli.disabled};
        if (status?.available && tray.checked !== status.tray) result.tray = tray.checked;
        return result;
      }
      async function check(reset) {
        const current = ++revision;
        clearTimeout(timer);
        if (!join.open || busy) return;
        try {
          const info = await api("artifacts/family/manage", {action:"status"});
          if (current !== revision || !join.open) return;
          identity.textContent = !info.signedIn ? t("Sign in to AGY and allow account discovery in Settings → Privacy.") :
            !info.uploading ? t("AGY signed in. Your invitation will verify this account.") :
            info.matched ? t("AGY account verified") : states.denied;
          if (reset || status?.uploading !== info.uploading) {
            renewing = false;
            showInvite(!info.uploading);
            desktop.checked = desktop.disabled = info.desktop;
            cli.checked = cli.disabled = info.cli;
            showScope();
            tray.checked = !!info.tray;
            tray.parentElement.hidden = !info.available;
            join.querySelector("#familyOther").hidden = info.available !== false;
          }
          status = info;
          join.querySelector("#familyInactive").hidden = info.running !== false;
          submit.disabled = !info.signedIn;
          manage.hidden = !info.uploading;
          const last = info.sync?.sent ? " · " + t("Last sent") + " " + new Date(info.sync.sent).toLocaleString() : "";
          const text = states[info.sync?.state] || t("Waiting for the first sync.");
          progress.textContent = text + last;
          progress.hidden = !info.matched;
          if (message.textContent === text || message.textContent === identity.textContent) message.textContent = "";
        } catch {
          if (current === revision) {
            identity.textContent = t("Action failed. Check the connection and retry.");
            submit.disabled = true;
          }
        } finally {
          if (current === revision && join.open && !manage.hidden) {
            timer = setTimeout(() => {
              if (main.isConnected && !main.hidden && !document.hidden) check(false);
            }, 5000);
          }
        }
      }
      join.querySelector("#familyCheck").onclick = () => check(false);
      join.ontoggle = () => {
        if (join.open) return check(true);
        ++revision;
        clearTimeout(timer);
        form.reset();
        manage.querySelector("details").open = false;
        message.textContent = "";
        submit.disabled = true;
      };
      async function perform(action) {
        if (busy) return;
        if (action === "renew") {
          renewing = !renewing;
          showInvite(renewing);
          return;
        }
        busy = true;
        ++revision;
        clearTimeout(timer);
        join.querySelectorAll("button").forEach(button => { button.disabled = true; });
        message.textContent = "";
        let reset = false;
        try {
          if (action === "join") {
            const payload = { server: server.value.trim(), invite: invite.value.trim(), consent: consent.checked, options: options() };
            invite.value = "";
            consent.checked = false;
            const result = await api("artifacts/family/join", payload);
            if (!result?.joined) throw new Error();
            reset = true;
            message.textContent = result.configured ? t("Uploads enabled for the verified AGY account.") :
              t("Invitation redeemed. Check account and permissions, then save again.");
          } else {
            const result = await api("artifacts/family/manage", action === "configure" ? {action, options: options()} : {action});
            reset = action === "configure" || action === "stop";
            if (action === "stop") {
              manage.hidden = true;
              manage.querySelector("details").open = false;
              showInvite(true);
            }
            const text = states[result?.state] || t("Action failed. Check the connection and retry.");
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
          await check(reset);
        }
      }
      manage.onclick = event => {
        const action = event.target.closest("button")?.dataset.action;
        if (action) perform(action);
      };
      form.onsubmit = event => {
        event.preventDefault();
        if (consent.checked && !submit.disabled) perform("join");
      };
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
