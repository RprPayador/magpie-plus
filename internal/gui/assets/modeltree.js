// Group routes in the order the surface offers them. Routes without a
// model identity remain individual choices.
function modelRouteGroups(routes, describe) {
  const groups = new Map();
  for (const route of routes) {
    const { id, modelKey, name, maker } = describe(route);
    const key = modelKey ? 'model:' + modelKey : 'route:' + id;
    let group = groups.get(key);
    if (!group) groups.set(key, group = { id: key, modelKey, name, maker, routes: [] });
    group.maker ||= maker;
    group.routes.push(route);
  }
  return [...groups.values()];
}

function modelWords(query) {
  return query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean);
}

function modelMatch(words, ...fields) {
  const text = fields.join(' ').toLocaleLowerCase();
  return words.every((word) => text.includes(word));
}

function modelDisclosure(name, open, change) {
  const button = el('button', 'pm-tree-toggle');
  button.type = 'button';
  button.setAttribute('aria-label', t(open ? 'Collapse' : 'Expand') + ' · ' + name);
  button.setAttribute('aria-expanded', String(open));
  button.append(svg(open ? CHEV : CHEV_R, 12, 1.7));
  button.onclick = (e) => { e.stopPropagation(); change(button); };
  return button;
}

function modelCheck(button, count, total, tick) {
  const state = count === total ? 'true' : count ? 'mixed' : 'false';
  button.setAttribute('aria-checked', state);
  button.classList.toggle('on', state === 'true');
  button.classList.toggle('mixed', state === 'mixed');
  tick.replaceChildren(...(state === 'true' ? [svg(CHECK, 12, 1.9)] : state === 'mixed' ? ['−'] : []));
}

// The agent picker uses its existing cursor, selection, and route rows.
function foldModelOptions(items, pick, query) {
  const groups = modelRouteGroups(items, (o) => ({ id: o.value, modelKey: o.modelKey, name: o.modelName || (o.label || o.value).split(" · ")[0], maker: o.maker }));
  pick.openTrees ||= new Map();
  return groups.flatMap(({ modelKey, name, maker, routes }) => {
    if (!modelKey) return routes;
    const open = !!query || (pick.openTrees.get(modelKey) ?? routes.some((o) => o.value === pick.field.value));
    return [{ tree: true, modelKey, name, maker, open, n: routes.length, group: routes[0].group },
      ...(open ? routes.map((o) => ({ ...o, inTree: true })) : [])];
  });
}

function toggleModelOption(o) {
  pick.openTrees.set(o.modelKey, !o.open);
  filter((x) => x.tree && x.modelKey === o.modelKey);
}

function modelOptionRow(o, i) {
  const li = el('li', 'tree' + (i === pick.cursor ? ' sel' : ''));
  li.dataset.i = i;
  li.setAttribute('role', 'button');
  li.setAttribute('aria-expanded', String(o.open));
  const words = el('span', 'option-words');
  words.append(el('span', 'v', o.name), el('span', 'n', t('{n} routes', { n: o.n })));
  li.append(icon(o.maker || 'generic'), words, svg(o.open ? CHEV : CHEV_R, 12, 1.7));
  li.onmousemove = () => { if (pick.cursor !== i) { pick.cursor = i; renderList(); } };
  li.onmousedown = (e) => e.preventDefault();
  li.onclick = (e) => { e.stopPropagation(); toggleModelOption(o); };
  return li;
}

// Decorate already-wired menu items, leaving their exact values and the
// menu's persistence, arrow keys and search flow in charge of selection.
function menuModelTrees(opts, items, selected, selectGroup) {
  const itemOf = new Map(opts.map((o, i) => [o, items[i]]));
  return modelRouteGroups(opts.filter((o) => o.modelKey), (o) => ({ id: o.v, modelKey: o.modelKey, name: o.modelName, maker: o.maker })).map((group) => {
    const { name, maker, routes } = group;
    const rows = routes.map((o) => itemOf.get(o));
    const line = el('div', 'model-choice-line');
    const head = el('button', 'pm-item pm-model-tree');
    head.type = 'button';
    head.setAttribute('role', selectGroup ? 'menuitemcheckbox' : 'menuitem');
    const tick = el('span', 'pm-tick');
    head.append(tick, icon(maker || 'generic'), el('span', 'pm-name', name));
    let open = routes.some(selected), query = [];
    const draw = () => {
      const showing = open || query.length > 0;
      const matching = routes.map((o) => modelMatch(query, name, o.name, o.find, o.v));
      line.hidden = !matching.some(Boolean);
      rows.forEach((row, i) => { row.hidden = !showing || !matching[i]; });
      if (selectGroup) modelCheck(head, routes.filter(selected).length, routes.length, tick);
      head.setAttribute('aria-expanded', String(showing));
      const disclosure = modelDisclosure(name, showing, () => { open = !showing; draw(); line.firstChild.focus(NO_SCROLL); });
      line.replaceChildren(disclosure, head);
    };
    head.onclick = (e) => { e.stopPropagation(); if (selectGroup) selectGroup(routes); else open = !open; draw(); };
    hoverFocus(head);
    rows[0].before(line);
    line.after(...rows);
    for (const row of rows) row.classList.add('pm-model-route');
    draw();
    return { draw, search(words) { query = words; draw(); } };
  });
}
