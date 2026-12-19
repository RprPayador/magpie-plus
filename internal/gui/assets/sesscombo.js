// sesscombo.js: openSessCombo, a filter's menu with a search field over
// it: thousands of folders open at once, as only the first matches are
// drawn, and a few letters of a name or path find the one wanted.
// sessPick (app.js) imports it at the first press, so the core scripts
// don't carry it.
{
  const SESS_COMBO_MAX = 150;
  window.openSessCombo = (anchor, all, opts, value, choose, head) => {
    closeProtoMenu();
    const box = el("div", "pop proto-menu sess-menu");
    box.setAttribute("role", "menu");
    const top = el("div", "sc-top");
    const q = el("input", "sc-q");
    q.type = "search";
    q.placeholder = t("Search {n}…", { n: fmtN(opts.length) });
    q.setAttribute("aria-label", t(head));
    q.autocomplete = "off";
    q.spellcheck = false;
    top.append(el("div", "pm-head", t(head)), q);
    const list = el("div", "sc-list");
    box.append(top, list);
    let items = [];
    const iconed = opts.some((o) => o.icon || o.children?.some((c) => c.icon));
    const opened = new Map();
    const item = (o) => {
      const b = el("button", "pm-item" + (o.v === value ? " on" : ""));
      b.type = "button";
      b.setAttribute("role", "menuitemradio");
      b.setAttribute("aria-checked", o.v === value);
      const tick = el("span", "pm-tick");
      if (o.v === value) tick.append(svg(CHECK, 12, 1.9));
      const words = el("span", "pm-words");
      words.append(el("span", "pm-name", o.name), el("span", "pm-note", o.note));
      b.title = o.find || o.v;
      b.classList.toggle("pm-model-tree", !!o.children?.length);
      b.classList.toggle("pm-model-route", !!o.route);
      // a menu of agents shows each one's icon; "All" keeps the room blank
      b.append(tick, ...(iconed ? [o.icon ? icon(o.icon) : el("span", "ic")] : []), words);
      b.onclick = (e) => { e.stopPropagation(); closeProtoMenu(); choose(o.v); };
      hoverFocus(b);
      return b;
    };
    const draw = (focused) => {
      const words = modelWords(q.value);
      const contains = (o) => o.v === value || o.children?.some((c) => c.v === value);
      const hit = opts.flatMap((o) => {
        const children = o.children?.filter((c) => modelMatch(words, o.name, c.name, c.find, c.v));
        return children?.length || modelMatch(words, o.name, o.find, o.v) ? [{ ...o, children }] : [];
      });
      const shown = hit.slice(0, SESS_COMBO_MAX);
      const cur = !words.length && value && !shown.some(contains) && hit.find(contains);
      const nodes = [...(words.length ? [] : [{ v: "", name: t(all), note: "" }]), ...(cur ? [cur] : []), ...shown];
      list.replaceChildren();
      items = [];
      for (const o of nodes) {
        const button = item(o);
        if (o.children?.length) {
          const line = el("div", "model-choice-line");
          const open = words.length > 0 || (opened.get(o.v) ?? o.children.some(contains));
          const arrow = modelDisclosure(o.name, open, () => { opened.set(o.v, !open); draw(o.v); });
          line.append(arrow, button);
          list.append(line);
          items.push(button, arrow);
          if (focused === o.v) arrow.focus(NO_SCROLL);
          if (open) for (const c of o.children) { const child = item(c); items.push(child); list.append(child); }
        } else { items.push(button); list.append(button); }
      }
      bareTicks(box, items);
      if (!hit.length) list.append(el("div", "sc-none", t("No match")));
      else if (hit.length > shown.length) list.append(el("div", "sc-more", t("{n} more — type to narrow", { n: fmtN(hit.length - shown.length) })));
    };
    draw();
    q.oninput = () => { draw(); box.scrollTop = 0; };
    document.body.append(box);
    placeMenu(box, anchor);
    anchor.classList.add("open");
    const scroll = (e) => { if (scrollCloses(box, e)) closeProtoMenu(); };
    const keys = (e) => {
      const i = items.indexOf(document.activeElement);
      if ((e.key === "ArrowDown" || e.key === "ArrowUp") && items.length) {
        stepFocus(e, items, i);
      } else if (e.key === "Enter" && document.activeElement === q) {
        e.preventDefault();
        const o = items[0];
        if (o) o.click();
      } else if (i >= 0 && e.key.length === 1 && !e.metaKey && !e.ctrlKey && !e.altKey) {
        // typing on a row goes on in the search
        q.focus(NO_SCROLL);
      }
    };
    holdMenu(box, anchor, keys, scroll);
    if (typeFirst()) q.focus(NO_SCROLL);
  };
}
