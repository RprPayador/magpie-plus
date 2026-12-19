export function showAgentModels(a, anchor, { models, ordered, only, own, ownHidden, joins, left, tierRows, tierRowsHidden, disabledRules }) {
  // one turned off for agents on the Gateway page stays as it is here,
  // as one the agent is set to does
  for (const m of models) if (m.off) m.inUse = 1;
  if (!anchor.isConnected) return;
  const box = el("div", "pop am-pop");
  box.setAttribute("role", "dialog");
  box.setAttribute("aria-label", t("{agent}'s model list", { agent: a.name }));
  const head = el("div", "am-head");
  // by provider, or by maker as a provider's editor has its models
  // (elis_pina on X), kept for the next time
  let byMaker = !!window.makerGroups && kept("agentModelsBy", "") === "maker";
  const segBy = el("div", "am-by"), byP = el("button", "", t("By provider")), byM = el("button", "", t("By maker"));
  byP.type = byM.type = "button";
  segBy.append(byP, byM);
  segBy.hidden = !window.makerGroups;
  const ht = el("div", "am-ht");
  ht.append(el("div", "am-t", t("{agent}'s model list", { agent: a.name })), segBy);
  head.append(ht,
    el("div", "am-d", t("Models turned off don't show in {agent}'s model picker; other agents can still use them.", { agent: a.name })));
  // the models the agent reaches itself, not through magpie, shown in its
  // picker beside magpie's or left out (MizuIro-H, #1642): not in the list
  // below, which is magpie's catalog, so a switch of their own
  const ownBox = el("label", "am-own");
  const ownSay = el("span", "", t("Show {agent}'s own models", { agent: a.name }));
  const ownSw = libSwitch("use-credits", !ownHidden, ownSay.textContent);
  ownBox.title = t("The models {agent} reaches itself, not through magpie. Off: its model picker offers magpie's alone; the one it is set to stays", { agent: a.name });
  ownBox.append(ownSw, ownSay);
  if (own) head.append(ownBox);
  if (tierRows && window.amTiers) head.append(window.amTiers(a, tierRowsHidden, () => me, () => disarm()));
  const tools = el("div", "am-tools");
  const search = el("label", "am-search");
  search.innerHTML = '<svg viewBox="0 0 16 16" width="12" height="12"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="m10.5 10.5 3 3" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>';
  const q = el("input");
  q.type = "text";
  q.spellcheck = false;
  q.autocomplete = "off";
  q.placeholder = t("Search models");
  search.append(q);
  const seg = el("div", "am-seg");
  const segAll = el("button", "on", t("All")), segOn = el("button", "", t("Shown")), segOrder = el("button", "", t("Order"));
  segAll.type = segOn.type = segOrder.type = "button";
  seg.append(segAll, segOn, segOrder);
  tools.append(search, seg);
  const list = el("div", "am-list");
  const foot = el("div", "am-foot");
  // every one at once, the model in use aside
  const hideAll = el("button", "am-reset am-hide", t("Hide all"));
  const reset = el("button", "am-reset", t("Show all"));
  hideAll.type = reset.type = "button";
  const unorder = el("button", "am-reset", t("Default order"));
  unorder.type = "button";
  const footNote = el("span", "");
  // whether a model that comes later is shown, or stays off until ticked:
  // the agent's own switch, not every agent's (nianlee-official, #1337)
  const onlyBox = el("label", "am-only");
  const onlySay = el("span", "", t("Only models I pick"));
  const onlySw = libSwitch("use-credits", only, onlySay.textContent);
  onlyBox.title = t("Off: new models are shown. On: only the models ticked here are shown, and a model added later, of any provider, stays off until you tick it");
  onlyBox.append(onlySw, onlySay);
  // only with Only models I pick on: shown every model, an agent has a
  // provider's picks already (agentjoin.js)
  const joinBox = window.amJoin?.(a, joins, () => me, () => disarm()) || el("i");
  joinBox.hidden = !only;
  // takes back a first click on Hide all or Show all (twice, below)
  let disarm = () => {};
  foot.append(onlyBox, el("span", "sp"), hideAll, el("span", "am-dot", "·"), reset, joinBox);
  // groups by provider or maker, routing groups first, each the newest
  // first unless dragged (agentGroups, modelorder.js); a long one starts
  // folded, unless the agent is set to a model in it
  const groups = [];
  const regroup = () => groups.splice(0, groups.length, ...self.agentGroups?.(models, byMaker, ordered) || [{ name: "", models }]);
  const gname = (g) => g.label || (g.name === ROUTING_GROUPS ? t(g.name) : g.name);
  regroup();
  // folding is for telling providers (or makers) apart: routing groups
  // don't count, so a group switched on never folds away the one
  // provider's models (shiqi_40904 on Discord); once a way of grouping
  const shut = new Set(), folded = new Set();
  const fold = () => {
    if (folded.has(byMaker)) return;
    folded.add(byMaker);
    const n = groups.filter((g) => !g.routes).length;
    for (const g of groups) if (n > 1 && g.models.length > 8 && !g.models.some((m) => m.inUse)) shut.add(g.name);
  };
  fold();
  // with a few providers, a rail of them down the left: one picked shows
  // its models alone, so a long list is one click away rather than a
  // scroll down past the others (蓝猫 on Discord); a search looks in all
  let railed = false, pick = "";
  const to = (n) => { pick = n; q.value = ""; list.scrollTop = 0; draw(); }, lo = self.amLeft?.(left, a.name, to, disabledRules);
  const rail = el("div", "am-rail"), body = el("div", "am-body");
  const lay = () => {
    railed = groups.length + left.length > 2 && innerWidth >= 600;
    box.classList.toggle("railed", railed);
    if (railed) body.replaceChildren(rail, list);
    box.replaceChildren(head, tools, railed ? body : list, foot);
  };
  lay();
  const drawRail = () => {
    if (!railed) return;
    const top = rail.scrollTop;
    rail.replaceChildren();
    // each provider ticked, cleared or part ticked at its right: a click
    // ticks every model of it, or clears them, without picking it first
    // (coolAndyHe on X: one or two providers, not every one); all
    // providers' tick is the foot's Show all or Hide all, asked twice
    const item = (name, label, lead, ms, flip) => {
      const on = ms.filter((m) => !m.hidden).length;
      const free = ms.filter((m) => !m.inUse);
      const full = free.every((m) => !m.hidden);
      const row = el("div", "am-rr");
      const b = el("button", "am-ri" + (pick === name ? " on" : ""));
      b.type = "button";
      b.setAttribute("aria-pressed", String(pick === name));
      b.append(lead, el("span", "rn", label), el("span", "c", `${on}/${ms.length}`));
      b.title = label;
      b.onclick = () => to(name);
      const k = el("button", "am-rk" + (on === ms.length ? " on" : on ? " part" : ""));
      k.type = "button";
      k.setAttribute("role", "checkbox");
      k.setAttribute("aria-checked", on === ms.length ? "true" : on ? "mixed" : "false");
      k.title = full ? t("Hide all") : t("Show all");
      k.setAttribute("aria-label", `${label}: ${k.title}`);
      k.disabled = !free.length;
      if (on === ms.length) k.append(svg("m3.5 8.5 3 3 6-7", 10, 2));
      else if (on) k.append(svg("M4 8h8", 10, 2));
      k.onclick = () => flip(full, free);
      row.append(b, k);
      rail.append(row);
    };
    const all = el("span", "ic");
    all.append(svg("M3 4.5h10M3 8h10M3 11.5h10", 14, 1.5));
    item("", t(byMaker ? "All makers" : "All providers"), all, models, (full) => (full ? hideAll : reset).click());
    for (const g of groups) {
      item(g.name, gname(g), g.routes ? svg(FAN, 14, 1.5) : icon(g.icon || "generic"), g.models, (full, free) => {
        for (const m of free) { m.hidden = full; if (full) held.add(m.id); }
        save();
        draw();
      });
    }
    if (!byMaker) lo?.rail(rail, pick);
    rail.scrollTop = top;
  };
  // under "Shown", one just turned off stays until the view changes
  let onlyShown = false, held = new Set();
  // under "Order", the models shown, as the agent lists them
  let ordering = false;

  const me = agentModels = { a, anchor, box, saving: Promise.resolve(), changed: false };
  const save = () => {
    me.changed = true;
    // one its visibility kept, ticked, has the agent shown its provider
    // (or its group): the provider's others are listed from then on, off
    // until ticked (whysugarsweet on X)
    const widen = models.filter((m) => m.kept && !m.hidden).map((m) => m.id);
    for (const w of models.filter((m) => m.kept && !m.hidden)) {
      for (const m of models) if (m.kept && (m === w || w.group !== ROUTING_GROUPS && m.group === w.group)) m.kept = false;
    }
    const hidden = models.filter((m) => m.hidden).map((m) => m.id);
    me.hidden = new Set(hidden);
    // by whose they are, as the state counts them, for a connected row's chips
    const by = [];
    for (const m of models) {
      if (m.hidden) continue;
      let g = by.find((x) => x.name === m.group);
      if (!g) by.push(g = m.group === ROUTING_GROUPS ? { name: m.group, icons: m.icons, n: 0 } : { name: m.group, icon: m.icon, n: 0 });
      g.n++;
    }
    const names = models.filter((m) => !m.hidden).slice(0, 3).map((m) => m.name);
    const listed = models.filter((m) => !m.kept).length;
    // a kept one is off and not listed: it counts in neither
    const count = { shown: models.length - hidden.length, listed, by, names };
    me.count = a.models = count;
    // the line under the name counts them, a menu's button names them; an
    // opened row is drawn again
    if (me.anchor.classList.contains("ag-models")) fillModelsEntry(me.anchor, a);
    else if (me.anchor.classList.contains("ag-menu")) {
      fillMenuButton(me.anchor, a);
      const row = me.anchor.closest(".row.agent");
      for (const said of row?.querySelectorAll(".ag-st.on .ag-st-t, .ag-conn-said") || []) said.textContent = connectSaid(a);
      row?.querySelector(".ag-sum .vt")?.replaceChildren(menuSaid(count));
    } else renderAgents();
    // shown only its picks, the ones ticked are what is sent: a model that
    // came since the list was opened isn't among them, so it stays off
    const body = only ? { shown: models.filter((m) => !m.hidden).map((m) => m.id) } : { hidden };
    if (widen.length) body.widen = widen;
    me.saving = me.saving.then(() => api("agent-models/" + encodeURIComponent(a.id), body))
      .then((r) => {
        if (!widen.length || !r?.models) return;
        const still = new Map(r.models.map((m) => [m.id, !!m.kept]));
        for (const m of models) if (still.has(m.id)) m.kept = still.get(m.id);
      })
      .catch(statusErr);
  };
  onlySw.onclick = (e) => {
    e.preventDefault();
    disarm();
    only = !only;
    onlySw.classList.toggle("on", only);
    onlySw.setAttribute("aria-checked", String(only));
    joinBox.hidden = !only;
    stand();
    me.changed = true;
    // the models shown stay as they are, so the list drawn needs nothing
    // new; what comes back is the same, but for one added meanwhile
    const want = only;
    me.saving = me.saving.then(() => api("agent-models/" + encodeURIComponent(a.id), { only: want }))
      .catch((err) => {
        statusErr(err);
        if (only !== want) return;
        only = !want;
        onlySw.classList.toggle("on", only);
        onlySw.setAttribute("aria-checked", String(only));
        joinBox.hidden = !only;
        if (box.isConnected) stand();
      });
  };
  ownSw.onclick = (e) => {
    e.preventDefault();
    disarm();
    ownHidden = !ownHidden;
    ownSw.classList.toggle("on", !ownHidden);
    ownSw.setAttribute("aria-checked", String(!ownHidden));
    me.changed = true;
    me.ownHidden = ownHidden;
    const want = ownHidden;
    me.saving = me.saving.then(() => api("agent-models/" + encodeURIComponent(a.id), { ownHidden: want }))
      .catch((err) => {
        statusErr(err);
        if (ownHidden !== want) return;
        me.ownHidden = ownHidden = !want;
        ownSw.classList.toggle("on", !ownHidden);
        ownSw.setAttribute("aria-checked", String(!ownHidden));
      });
  };
  // the shown models as the agent lists them: as dragged, or, before any
  // drag, Codex's own (a ChatGPT account's) ahead of magpie's, as its
  // /model has them
  const inOrder = () => {
    const shown = models.filter((m) => !m.hidden);
    return ordered ? shown : [...shown.filter((m) => m.own), ...shown.filter((m) => !m.own)];
  };
  const saveOrder = (ids) => {
    me.changed = true;
    me.saving = me.saving.then(() => api("agent-models/" + encodeURIComponent(a.id), { order: ids }))
      .catch(statusErr);
    return me.saving;
  };
  const moveTo = (id, to) => {
    const shown = inOrder();
    const from = shown.findIndex((m) => m.id === id);
    to = Math.max(0, Math.min(shown.length - 1, to));
    if (from < 0 || to === from) return false;
    shown.splice(to, 0, ...shown.splice(from, 1));
    // the hidden where the server puts them, each after the last of its
    // provider's shown (orderJoin in modelorder.js), so one ticked next
    // stands where the agent will list it; the groups keep the new order
    models.splice(0, models.length, ...(window.orderJoin || ((s, r) => [...s, ...r]))(shown, models.filter((m) => m.hidden)));
    for (const g of groups) g.models.sort((x, y) => models.indexOf(x) - models.indexOf(y));
    ordered = true;
    saveOrder(shown.map((m) => m.id));
    return true;
  };
  const drawOrder = () => {
    const top = list.scrollTop;
    list.replaceChildren();
    const body = el("div", "am-rows am-order");
    body.setAttribute("role", "list");
    const shown = inOrder();
    shown.forEach((m, i) => {
      const r = el("div", "am-mr am-or");
      r.tabIndex = 0;
      r.dataset.id = m.id;
      r.setAttribute("role", "listitem");
      r.title = t("Drag to move · Alt+↑/↓ from the keyboard");
      const lg = m.group === ROUTING_GROUPS || m.route ? svg(FAN, 14, 1.5) : icon(m.logo || m.icon || "generic");
      lg.classList.add("lg");
      r.append(el("span", "grip"), el("span", "ix", String(i + 1)), lg, el("span", "n", m.name),
        el("span", "x", m.group === ROUTING_GROUPS ? t(m.group) : m.route ? t(ROUTING_GROUPS) + " · " + m.group : m.runBy ? m.runBy + " · " + m.group : m.group));
      r.onkeydown = (e) => {
        if (!e.altKey || (e.key !== "ArrowUp" && e.key !== "ArrowDown")) return;
        e.preventDefault();
        if (!moveTo(m.id, i + (e.key === "ArrowUp" ? -1 : 1))) return;
        draw();
        list.querySelector(`.am-or[data-id="${CSS.escape(m.id)}"]`)?.focus(NO_SCROLL);
      };
      r.onpointerdown = (e) => dragRows(e, r, r, body, [...body.children], (to) => { moveTo(m.id, to); draw(); });
      body.append(r);
    });
    list.append(body);
    if (!shown.length) list.append(el("div", "am-none", t("No matches.")));
    list.scrollTop = top;
    unorder.disabled = !ordered;
  };
  const openTrees = new Map();
  const draw = () => {
    if (ordering) return drawOrder();
    const top = list.scrollTop;
    list.replaceChildren();
    const words = modelWords(q.value);
    drawRail();
    const scoped = groups.filter((g) => !pick || words.length || g.name === pick);
    const eligible = (g, m) => !onlyShown || !m.hidden || held.has(m.id);
    const visible = scoped.flatMap((g) => g.models.filter((m) => eligible(g, m) && modelMatch(words, m.modelName, m.name, m.id, gname(g), m.group)));
    const visibleSet = new Set(visible);
    const trees = new Map(modelRouteGroups(visible, (m) => ({ ...m, name: m.modelName || m.name })).filter((g) => g.modelKey).map((g) => [g.modelKey, g]));
    const drawn = new Set();
    for (const g of scoped) {
      const rows = g.models.filter((m) => visibleSet.has(m) && !drawn.has(m.modelKey));
      if (!rows.length) continue;
      const on = g.models.filter((m) => !m.hidden).length;
      const folded = !words.length && !pick && shut.has(g.name);
      const sec = el("section", "am-g" + (folded ? " shut" : "") + (g.routes ? " routes" : ""));
      const gh = el("div", "am-gh");
      const fold = el("button", "am-fold");
      fold.type = "button";
      fold.setAttribute("aria-expanded", String(!folded));
      const tw = el("span", "tw");
      tw.append(svg(CHEV, 10, 1.7));
      fold.append(tw, g.routes ? svg(FAN, 14, 1.5) : icon(g.icon || "generic"),
        el("span", "gn", gname(g)), el("span", "c", `${on} / ${g.models.length}`));
      fold.onclick = () => { shut.has(g.name) ? shut.delete(g.name) : shut.add(g.name); draw(); };
      const free = g.models.filter((m) => !m.inUse);
      const allOn = free.every((m) => !m.hidden);
      const all = el("button", "am-all", allOn ? t("Hide all") : t("Show all"));
      all.type = "button";
      all.hidden = !free.length;
      all.onclick = () => {
        for (const m of free) { m.hidden = allOn; if (allOn) held.add(m.id); }
        save();
        draw();
      };
      gh.append(fold, all);
      sec.append(gh);
      if (!folded) {
        const body = el("div", "am-rows");
        const addRoute = (m, child = false) => {
          const r = el("button", "am-mr" + (m.hidden ? " off" : "") + (m.inUse ? " lock" : ""));
          r.type = "button";
          r.setAttribute("role", "menuitemcheckbox");
          r.setAttribute("aria-checked", String(!m.hidden));
          r.title = m.off ? t("Turned off for agents on the Gateway page") : m.inUse ? t("{agent} is set to it, so it stays", { agent: a.name }) : m.id;
          const n = el("span", "n", m.name);
          if (m.inUse && !m.off) n.append(el("span", "am-tag", t("Current")));
          const ck = el("span", "ck");
          if (!m.hidden) ck.append(svg("m3.5 8.5 3 3 6-7", 12, 1.9));
          // a routing group: its providers' icons stacked, as everywhere
          // else, a lone one in a disc like them; a model: its maker's
          // logo, or an empty slot, so the names line up
          const route = child ? !!m.icons?.length : g.routes;
          let lg;
          if (child) lg = icon(m.icon || "generic");
          else if (route && m.icons?.length > 1) lg = stackIcon(m.icons);
          else if (route && m.icons?.length) {
            const d = el("span", "disc");
            d.append(icon(m.icons[0] || "generic"));
            lg = el("span", "ic-stack");
            lg.append(d);
          } else lg = g.label ? icon(m.icon || "generic") : m.logo && !route ? icon(m.logo) : el("span", "ic");
          if (route && !m.icons?.length) lg.append(svg(FAN, 14, 1.5));
          lg.classList.add("lg");
          // by maker, a row says whose it is: its provider's logo and name
          r.classList.toggle("tree-route", child);
          r.append(lg, n, ...(g.label || child ? [el("span", "x am-pv am-via", m.group)] : []), el("span", "x", ctxShort(m.context)));
          if (m.kept && !m.inUse) lo?.kept(r);
          r.append(ck);
          if (m.inUse) r.setAttribute("aria-disabled", "true");
          else r.onclick = () => {
            m.hidden = !m.hidden;
            if (m.hidden) held.add(m.id);
            save();
            draw();
          };
          body.append(r);
        };
        for (const m of rows) {
          const tree = trees.get(m.modelKey);
          if (!tree) { addRoute(m); continue; }
          if (drawn.has(m.modelKey)) continue;
          drawn.add(m.modelKey);
          const open = words.length > 0 || (openTrees.get(m.modelKey) ?? tree.routes.some((r) => r.inUse && !r.off));
          const line = el("div", "model-choice-line am-tree-line");
          const head = el("button", "am-mr am-tree" + (open ? " open" : ""));
          head.type = "button";
          head.setAttribute("role", "menuitemcheckbox");
          const tick = el("span", "ck");
          const count = tree.routes.filter((r) => !r.hidden).length;
          const mutable = tree.routes.filter((r) => !r.inUse);
          modelCheck(head, count, tree.routes.length, tick);
          head.setAttribute("aria-disabled", String(!mutable.length));
          head.append(icon(tree.maker || "generic"), el("span", "n", tree.name), el("span", "x", t("{n} routes", { n: tree.routes.length })), tick);
          head.onclick = () => {
            if (!mutable.length) return;
            const hide = mutable.every((r) => !r.hidden);
            for (const r of mutable) { r.hidden = hide; if (hide) held.add(r.id); }
            save(); draw();
            list.querySelector('[data-model-key="' + CSS.escape(m.modelKey) + '"] .am-tree')?.focus(NO_SCROLL);
          };
          line.dataset.modelKey = m.modelKey;
          line.append(modelDisclosure(tree.name, open, () => {
            openTrees.set(m.modelKey, !open);
            draw();
            list.querySelector('[data-model-key="' + CSS.escape(m.modelKey) + '"] .pm-tree-toggle')?.focus(NO_SCROLL);
          }), head);
          body.append(line);
          if (open) for (const route of tree.routes) addRoute(route, true);
        }
        sec.append(body);
      }
      list.append(sec);
    }
    if (!onlyShown) lo?.list(list, pick, q.value.trim().toLowerCase());
    if (!list.childNodes.length) list.append(el("div", "am-none", t("No matches.")));
    list.scrollTop = top;
    // anything else done in the list takes back a first click there
    disarm();
    reset.disabled = !models.some((m) => m.hidden);
    hideAll.disabled = !models.some((m) => !m.hidden && !m.inUse);
  };
  q.oninput = () => { list.scrollTop = 0; draw(); };
  const view = (shown, order = false) => {
    onlyShown = shown;
    ordering = order;
    held = new Set();
    segAll.classList.toggle("on", !shown && !order);
    segOn.classList.toggle("on", shown && !order);
    segOrder.classList.toggle("on", order);
    // ordering is of the whole list: no search, no provider picked, and the
    // foot puts magpie's own order back rather than showing or hiding
    box.classList.toggle("ordering", order);
    // Codex's /model, in WSL too, lists them as handed (#855); another
    // agent is handed them in it, and one that sorts its own menu may sort
    // them again
    footNote.textContent = !order ? ""
      : kindOf(a) === "codex" ? t("Drag to put them in the order {agent} lists them; new models join their provider", { agent: a.name })
      : t("Drag to put them in the order magpie hands them to {agent}; new models join their provider", { agent: a.name });
    if (order) foot.replaceChildren(footNote, el("span", "sp"), unorder);
    else foot.replaceChildren(onlyBox, el("span", "sp"), hideAll, el("span", "am-dot", "·"), reset, joinBox);
    list.scrollTop = 0;
    draw();
  };
  const by = (maker) => {
    if (maker === byMaker) return;
    byMaker = maker;
    keep("agentModelsBy", maker ? "maker" : "");
    mark();
    regroup();
    fold();
    pick = "";
    lay();
    place();
    list.scrollTop = 0;
    draw();
    stand();
  };
  const mark = () => { byP.classList.toggle("on", !byMaker); byM.classList.toggle("on", byMaker); };
  mark();
  byP.onclick = () => by(false);
  byM.onclick = () => by(true);
  segAll.onclick = () => view(false);
  segOn.onclick = () => view(true);
  segOrder.onclick = () => view(false, true);
  unorder.onclick = async () => {
    unorder.disabled = true;
    const r = await saveOrder([]);
    ordered = false;
    // magpie's own order, as the list comes back
    if (r?.models) {
      const was = new Map(models.map((m) => [m.id, m]));
      models.splice(0, models.length, ...r.models.map((m) => was.get(m.id) || m));
      regroup();
    }
    draw();
  };
  // every model of every provider at once is a lot to pick again by hand,
  // and with one provider picked on the left it read as that one's (#920):
  // a first click says how many, of every provider, and a second does it
  const twice = (b, armed, go) => {
    b.onclick = () => {
      if (!b.dataset.armed) {
        disarm();
        b.dataset.armed = "1";
        b.textContent = armed();
        onlyBox.hidden = true;
        b._t = setTimeout(disarm, 4000);
        return;
      }
      disarm();
      go();
      save();
      draw();
    };
  };
  disarm = () => {
    for (const [b, label] of [[hideAll, t("Hide all")], [reset, t("Show all")]]) {
      clearTimeout(b._t);
      if (!b.dataset.armed) continue;
      delete b.dataset.armed;
      b.textContent = label;
    }
    onlyBox.hidden = false;
  };
  twice(reset, () => t("Show {n} hidden, of every provider? Click again", { n: models.filter((m) => m.hidden).length }), () => {
    for (const m of models) m.hidden = false;
  });
  twice(hideAll, () => t("Hide {n}, of every provider? Click again", { n: models.filter((m) => !m.inUse && !m.hidden).length }), () => {
    for (const m of models) if (!m.inUse && !m.hidden) { m.hidden = true; held.add(m.id); }
  });
  draw();

  document.body.append(box);
  const pad = 8;
  // its width, the rail's room or not, again when the grouping changes it
  function place() {
    const r = me.anchor.getBoundingClientRect(), w = Math.min(railed ? 580 : 380, innerWidth - pad * 2);
    box.style.width = w + "px";
    const x = Math.max(pad, Math.min(r.left - 10, innerWidth - w - pad));
    box.style.left = x + "px";
    box.style.setProperty("--ox", Math.max(18, Math.min(w - 18, r.left + Math.min(r.width, 60) / 2 - x)) + "px");
  }
  place();
  // Measure with the whole window available, including after the phone's
  // keyboard goes away. Keep a short list by Pick. If neither side fits
  // the controls and about five rows, let the list span Pick (#10185).
  const stand = () => {
    const r = me.anchor.getBoundingClientRect(), top = popTop(pad);
    const below = innerHeight - r.bottom - 8 - pad, above = r.top - 8 - top;
    const room = Math.max(0, innerHeight - pad - top), max = Math.min(560, room);
    box.style.maxHeight = max + "px";
    const height = box.offsetHeight;
    const across = Math.max(above, below) < height - Math.max(0, list.offsetHeight - 150);
    const up = !across && height > below && above > below;
    box.classList.toggle("up", up);
    box.classList.toggle("across", across);
    box.style.bottom = up ? innerHeight - r.top + 8 + "px" : "";
    box.style.top = up ? "" : (across ? top + (room - max) / 2 : r.bottom + 8) + "px";
    if (!across) box.style.maxHeight = Math.min(max, up ? above : below) + "px";
  };
  stand();
  anchor.classList.add("open");
  me.outside = (e) => { if (!box.contains(e.target) && !me.anchor.contains(e.target)) closeAgentModels(); };
  // on a touch screen a resize, or the window scrolled, is a keyboard
  // coming or going (holdMenu): the list stays, placed again
  me.scrolled = (e) => keyboardMoved(e) ? me.anchor.isConnected && stand() : scrollCloses(box, e) && closeAgentModels();
  me.resized = () => touchScreen() && me.anchor.isConnected ? (place(), stand()) : closeAgentModels();
  document.addEventListener("mousedown", me.outside, true);
  document.addEventListener("scroll", me.scrolled, true);
  addEventListener("resize", me.resized);
  if (typeFirst()) q.focus(NO_SCROLL);
}
