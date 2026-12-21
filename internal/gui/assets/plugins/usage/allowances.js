// The Overview's current balances and estimates. The account meters, actions
// and Table view still use the readings and controls owned by app.js.
const allowanceDay = 864e5;
const allowancePositive = (n) => Number.isFinite(n) && n > 0;
const allowanceNumber = (n, digits = 2) => new Intl.NumberFormat(intlLang(), { maximumFractionDigits: digits }).format(n);
const allowanceUnitOf = (s) => {
  const unit = String(s || "").trim().toLowerCase();
  if (/^(credits?|积分|積分|点数|點數)$/.test(unit)) return "credits";
  if (/^points?$/.test(unit)) return "points";
  if (/^tokens?$/.test(unit)) return "tokens";
  if (/^(usd|\$)$/.test(unit)) return "usd";
  return "";
};
const allowanceCompact = (n) => {
  for (const [factor, suffix] of [[1e9, "B"], [1e6, "M"], [1e3, "K"]]) {
    if (n >= factor) return allowanceNumber(n / factor) + suffix;
  }
  return allowanceNumber(n);
};
const allowanceAmount = (n, unit) => unit === "usd" ? "$" + allowanceCompact(n) :
  t(unit === "tokens" ? "{n} tokens" : "{n} credits", { n: allowanceCompact(n) });
const allowancePercent = (n) => allowanceNumber(100 * n) + "%";
const allowanceLeft = (w) => 1 - Math.max(0, Math.min(100, w.used)) / 100;
const allowanceAdd = (map, k, n) => map.set(k, (map.get(k) || 0) + n);
const allowanceReset = (q, w, now) => Date.parse(w.resetsAt) ||
  (w.resetSecs > 0 ? (Date.parse(q.readAt || q.asOf) || now) + w.resetSecs * 1000 : 0);
const allowanceTerms = ["Within 24 hours", "Within 7 days", "Within 30 days", "Within 1 year", "Permanent", "Expiry unknown"];
const allowanceTicks = (ms) => BigInt(ms) * 1000000n;
// Date.parse rounds to milliseconds. Preserve the remaining RFC 3339
// digits so two distinct instants never share an expiry key.
function allowanceExpiryKey(date) {
  const ms = Date.parse(date);
  if (!Number.isFinite(ms)) return null;
  const fraction = String(date).match(/T\d{2}:\d{2}:\d{2}\.(\d+)/)?.[1] || "";
  return allowanceTicks(ms) + BigInt(fraction.padEnd(9, "0").slice(3, 9));
}
const allowanceDaysTo = (key, now) => Number(key - allowanceTicks(now)) / (1e6 * allowanceDay);
const allowanceBand = (key, now) => key === "permanent" ? 4 : key === "unknown" ? 5 :
  [1, 7, 30, 365].findIndex((days) => allowanceDaysTo(key, now) <= days);


function allowanceWallet(q, now) {
  if (q.error) return null;
  const windows = (q.windows || []).filter((w) => !w.text && !w.unlimited && !w.family &&
    ["credits", "points"].includes(allowanceUnitOf(w.unit)) && (Number.isFinite(w.balance) || Number.isFinite(w.limit)));
  const total = windows.find((w) => /^(total (credits|points)|[总總]积分|總積分)$/i.test(w.name));
  const parent = total || windows.find((w) => !w.aside) || windows[0];
  const text = String(q.balance || "").match(/^\s*([\d,.]+)\s*(credits?|points?|积分|積分|点数|點數)\s*$/i);
  if (!parent && !text) return null;
  const unit = allowanceUnitOf(parent?.unit || text[2]);
  const leftOf = (w) => Math.max(0, Number.isFinite(w.balance) ? w.balance :
    w.limit - (Number.isFinite(w.amount) ? w.amount : w.limit * (1 - allowanceLeft(w))));
  const count = parent ? leftOf(parent) : Number(text[1].replaceAll(",", ""));
  if (!Number.isFinite(count)) return null;
  const batches = new Map();
  const nowKey = allowanceTicks(now);
  const resetKey = (w) => allowanceExpiryKey(w.resetsAt) ?? allowanceTicks(allowanceReset(q, w, now));
  const reset = parent ? resetKey(parent) : 0n;
  if (reset && reset <= nowKey && !Number.isFinite(parent.balance) && !parent.outlasts && !parent.creditBatches?.length) return null;
  let expired = 0;
  for (const batch of parent?.creditBatches || []) {
    if (!allowancePositive(batch.left)) continue;
    const key = batch.permanent === true ? "permanent" : (allowanceExpiryKey(batch.expiresAt) ?? "unknown");
    if (typeof key === "bigint" && key <= nowKey) expired += batch.left;
    else allowanceAdd(batches, key, batch.left);
  }
  // The wallet may list a subset of grants. Keep every listed grant and
  // reconcile only the unassigned remainder against the wallet reading.
  let remainder = count - expired - [...batches.values()].reduce((a, b) => a + b, 0);
  const hints = new Map();
  const hint = (at, amount) => {
    if (at != null && at > nowKey && allowancePositive(amount)) allowanceAdd(hints, at, amount);
  };
  if (parent && remainder > 0) {
    for (const w of windows) {
      if (w === parent || (!total && !w.aside) || allowanceUnitOf(w.unit) !== unit) continue;
      const expiry = resetKey(w);
      if (expiry && expiry <= nowKey) continue;
      const left = leftOf(w), early = Math.min(left, w.runsOut || 0);
      hint(allowanceExpiryKey(w.runsOutAt), early);
      hint(expiry, left - early);
    }
    const early = allowanceExpiryKey(parent.runsOutAt);
    if (early != null && early > nowKey) hints.set(early, Math.max(hints.get(early) || 0, parent.runsOut || 0));
    if (reset > nowKey) {
      const resets = Math.max(0, count - (parent.outlasts || 0));
      const earlier = [...hints].reduce((sum, [at, n]) => sum + (at < reset ? n : 0), 0);
      hints.set(reset, Math.max(hints.get(reset) || 0, resets - earlier));
    }
  }
  for (const [at, n] of [...hints].sort(([a], [b]) => allowanceExpiryOrder(a, b))) {
    const available = Math.min(remainder, n - (batches.get(at) || 0));
    if (available > 0) { allowanceAdd(batches, at, available); remainder -= available; }
  }
  if (remainder > 1e-10) allowanceAdd(batches, "unknown", remainder);
  const totalCount = [...batches.values()].reduce((a, b) => a + b, 0);
  return { unit, batches, count: totalCount, capacity: Math.max(totalCount, count, parent?.limit || 0) };
}

function allowanceAccountRate(q) {
  const exchange = q.creditExchange, value = q.creditValue;
  if (allowancePositive(exchange?.usd) && allowancePositive(exchange.pricedCredits)) {
    return { usd: exchange.usd, credits: exchange.pricedCredits };
  }
  if (!allowancePositive(value?.usdPerCredit)) return null;
  const credits = allowancePositive(value.sampleCredits) ? value.sampleCredits : 1;
  return { usd: value.usdPerCredit * credits, credits };
}

function allowanceWallets(cards, now) {
  const accounts = new Map(), rates = new Map();
  for (const q of cards) {
    const wallet = allowanceWallet(q, now);
    if (!wallet) continue;
    const group = JSON.stringify([q.provider, q.from || "", q.plan?.trim().toLowerCase(), wallet.unit]);
    const rate = allowanceAccountRate(q);
    const own = !!(q.creditExchange || q.creditValue);
    accounts.set(q, { ...wallet, group, rate, own });
    if (rate && q.plan) {
      const agg = rates.get(group) || { usd: 0, credits: 0 };
      agg.usd += rate.usd;
      agg.credits += rate.credits;
      rates.set(group, agg);
    }
  }
  for (const wallet of accounts.values()) {
    const evidence = wallet.rate || (!wallet.own && rates.get(wallet.group));
    wallet.usdPerCredit = evidence ? evidence.usd / evidence.credits : null;
  }
  return accounts;
}

function allowanceDuration(w) {
  if (w.period > 0) return w.period;
  if (/(?:^|·\s*)(5\s*(h|hours?)|five hours)$/i.test(w.name)) return 18000;
  if (/(?:^|·\s*)(7\s*(d|days?)|weekly|week)$/i.test(w.name)) return 604800;
  return 0;
}

function allowanceLimits(q, now) {
  const eligible = [], familyNames = new Set(), poolStats = new Map();
  for (const w of q.windows || []) {
    if (w.text || w.lane || w.unlimited || w.modelsOff || w.notReadSince || !Number.isFinite(w.used) ||
        w.aside && !isPool(w) || w.balance != null) continue;
    const reset = allowanceReset(q, w, now);
    if (reset && reset <= now) continue;
    const duration = allowanceDuration(w);
    eligible.push({ w, duration, reset });
    if (w.family) {
      const name = String(w.name || "").trim().toLowerCase();
      if (name) familyNames.add(name);
    }
    if (isPool(w) && !w.group) {
      let st = poolStats.get(w.pool);
      if (!st) poolStats.set(w.pool, st = { periodic: 0, zero: 0, mirrors: 0 });
      if (duration > 0) st.periodic++;
      else st.zero++;
    }
  }
  for (const { w, duration } of eligible) {
    if (isPool(w) && !w.group && duration === 0 && familyNames.has(String(w.name || "").trim().toLowerCase())) {
      const st = poolStats.get(w.pool);
      if (st) st.mirrors++;
    }
  }
  const hasFamily = familyNames.size > 0;
  // Drop non-periodic pool rows that merely mirror per-model family rows
  // already on the card (e.g. Antigravity's "All" group listing every model).
  const isRedundantPool = (w, duration) => {
    if (!isPool(w) || duration > 0 || w.group) return false;
    if (familyNames.has(String(w.name || "").trim().toLowerCase())) return true;
    const st = poolStats.get(w.pool);
    return !!st && st.periodic === 0 && (st.mirrors > 0 || (/^(all|all models)$/i.test(w.pool) && st.zero > 1 && hasFamily));
  };
  const pools = new Map(), seen = new Set(), collapsed = new Map();
  for (const { w, duration, reset } of eligible) {
    if (isRedundantPool(w, duration)) continue;
    const scope = w.pool ? "pool:" + w.pool : w.family ? "family:" + w.family : w.modelScope ? "models:" + w.modelScope : "";
    // Detail rows for pool members describe the same window; the pool's
    // own readings take precedence when both describe the same period.
    if (w.pool && w.family && eligible.some((v) => isPool(v.w) && v.w.pool === w.pool && !isRedundantPool(v.w, v.duration) && v.duration === duration)) continue;
    const left = allowanceLeft(w);
    const fullCost = w.holds?.priced && allowancePositive(w.holds.cost) ? w.holds.cost : 0;
    const cost = fullCost > 0 ? fullCost * left : null;
    // Collapse per-model rows inside a family or non-periodic pool scope into
    // one tightest summary row instead of expanding dozens of individual models.
    const collapse = !w.group && (scope.startsWith("family:") || (scope.startsWith("pool:") && duration === 0));
    if (collapse) {
      const ck = JSON.stringify([scope, duration, w.unit || ""]);
      const prev = collapsed.get(ck);
      if (prev) {
        prev.count++;
        const worse = left < prev.left || (left === prev.left && !!w.heldBy && !prev.w.heldBy) ||
          (left === prev.left && !!reset && (!prev.reset || reset < prev.reset));
        if (worse) {
          prev.w = w;
          prev.left = left;
        }
        if (reset && (!prev.reset || reset < prev.reset)) prev.reset = reset;
        if (fullCost > prev.fullCost) {
          prev.fullCost = fullCost;
          prev.cost = fullCost * prev.left;
        } else if (prev.fullCost > 0) {
          prev.cost = prev.fullCost * prev.left;
        }
        continue;
      }
      if (!pools.has(scope)) pools.set(scope, []);
      const row = { w, left, cost, fullCost, duration, reset, count: 1 };
      collapsed.set(ck, row);
      pools.get(scope).push(row);
      continue;
    }
    const key = JSON.stringify([scope, w.modelScope, scope && duration && !w.group ? duration : w.name, w.unit, duration, reset]);
    if (seen.has(key)) continue;
    seen.add(key);
    if (!pools.has(scope)) pools.set(scope, []);
    pools.get(scope).push({ w, left, cost, fullCost, duration, reset });
  }
  for (const row of collapsed.values()) {
    if (row.count > 1) {
      const label = row.duration === 18000 ? "5 hours" : row.duration === 604800 ? "7 days" : (row.w.pool || row.w.family || row.w.name);
      if (label && row.w.name !== label) row.w = { ...row.w, name: label };
    }
    delete row.count;
  }
  return pools;
}

function allowanceSubscription(q, now) {
  if (q.error) return null;
  const pools = allowanceLimits(q, now);
  const limits = q.allowanceWindows ? allowanceLimits({ ...q, windows: q.allowanceWindows }, now) : pools;
  if (![...limits.values()].some((rows) => rows.some((r) => r.cost != null || r.duration === 604800 || r.duration === 18000))) return null;
  const groups = [];
  const blocked = (r) => !r.left || r.w.heldBy;
  const globalLimit = limits.get("")?.find(blocked);
  for (const [scope, rows] of pools) {
    const week = rows.find((r) => r.duration === 604800), burst = rows.find((r) => r.duration === 18000);
    const limit = globalLimit || (limits.get(scope) || rows).find(blocked);
    const dry = !!limit;
    const reason = limit && (!q.windows.includes(limit.w) ? t("Hidden limit reached") :
      t(!limit.left ? "{window} exhausted" : "{window} restricted", { window: winName(limit.w) }));
    // Value the weekly capacity if available. A short-window estimate
    // measures a different amount of work and cannot price the whole week.
    const weeklyBar = !!(week && burst) || (/(?:^|\/)(codex|chatgpt-api)$/.test(q.provider) && !!(week || burst));
    const weekBasis = weeklyBar && (week || limits.get(scope)?.find((row) => row.duration === 604800));
    let capacity = (week || rows.find((r) => r.cost != null))?.cost ?? null;
    if (weeklyBar && !week) {
      capacity = burst?.cost != null && weekBasis?.cost != null ? Math.min(burst.cost, weekBasis.cost) : null;
    }
    groups.push({ scope, rows, week, burst, weeklyBar, weekBasis, dry, reason, remaining: capacity });
  }
  return groups;
}

function allowanceMedian(values) {
  const sorted = values.filter(allowancePositive).sort((first, second) => first - second);
  if (!sorted.length) return 0;
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

function allowanceValueSubscriptions(subs, now) {
  const entries = subs.flatMap((q) => (allowanceSubscription(q, now) || []).map((group) => ({ q, group })));
  const plans = new Map();
  const key = ({ q, group }) => JSON.stringify([q.provider, q.from || "", String(q.plan || "").trim().toLowerCase(), group.scope]);
  for (const entry of entries) {
    const { week, burst } = entry.group;
    if (!allowancePositive(week?.fullCost)) continue;
    const id = key(entry);
    if (!plans.has(id)) plans.set(id, { full: [], ratios: [] });
    const plan = plans.get(id);
    plan.full.push(week.fullCost);
    if (allowancePositive(burst?.fullCost)) plan.ratios.push(burst.fullCost / week.fullCost);
  }
  for (const entry of entries) {
    const { week, burst } = entry.group;
    if (!week || week.cost != null) continue;
    const plan = plans.get(key(entry));
    if (!plan) continue;
    const ratio = allowanceMedian(plan.ratios);
    const full = ratio && burst?.fullCost ? burst.fullCost / ratio : allowanceMedian(plan.full);
    if (!allowancePositive(full)) continue;
    week.fullCost = full;
    week.cost = full * week.left;
    week.estimated = true;
    entry.group.remaining = week.cost;
  }
  return entries;
}

const allowanceUnitPref = () => {
  const unit = kept("allowanceUnit", "credits");
  return ["credits", "tokens", "usd"].includes(unit) ? unit : "credits";
};
const setAllowanceUnit = (unit) => {
  if (!["credits", "tokens", "usd"].includes(unit) || unit === allowanceUnitPref()) return;
  keep("allowanceUnit", unit);
  if (unit === "tokens") allowanceReadComparison();
  renderQuotas();
};
let allowanceOpen;
const allowanceDetailsOpen = (id) => (allowanceOpen ??= new Set(kept("allowanceDetailsOpen", []))).has(id);
function setAllowanceDetailsOpen(id, open) {
  if (open === allowanceDetailsOpen(id)) return false;
  if (open) allowanceOpen.add(id); else allowanceOpen.delete(id);
  keep("allowanceDetailsOpen", [...allowanceOpen]);
  renderQuotas();
  return true;
}
addEventListener("storage", (e) => {
  if (e.key === "magpie.allowanceUnit") {
    if (allowanceUnitPref() === "tokens") allowanceReadComparison();
    renderQuotas();
    return;
  }
  if (e.key !== "magpie.allowanceDetailsOpen") return;
  allowanceOpen = new Set(kept("allowanceDetailsOpen", []));
  renderQuotas();
});

function allowanceSeriesClass(node, series) {
  if (series < 6) node.classList.add(`allowance-series-${series}`);
  else node.style.setProperty("--account-series", `hsl(${Math.round(series * 137.508) % 360} 48% 50%)`);
}

function allowanceTrack(fraction, overlay) {
  const track = el("div", "allowance-track");
  const main = el("span", "allowance-track-main");
  main.style.width = `${Math.max(0, Math.min(100, fraction * 100))}%`;
  track.append(main);
  if (overlay != null) {
    const short = el("span", "allowance-track-short");
    short.style.width = `${Math.max(0, Math.min(100, overlay * 100))}%`;
    track.append(short);
  }
  track.setAttribute("aria-hidden", "true");
  return track;
}

function allowanceBandOf(key, now) {
  const band = allowanceBand(key, now);
  return band === -1 ? 3 : band;
}

function allowanceBandTotals(batches, now) {
  const byBand = new Map();
  for (const [key, n] of batches) {
    if (n > 0) allowanceAdd(byBand, allowanceBandOf(key, now), n);
  }
  return byBand;
}

function allowanceSegmentedTrack(byBand, denom) {
  const track = el("div", "allowance-track allowance-segmented");
  if (denom > 0) {
    for (const [band, n] of [...byBand].sort(([a], [b]) => a - b)) {
      if (!(n > 0)) continue;
      const part = el("i", "allowance-tone-" + band);
      part.dataset.band = String(band);
      part.style.width = `${Math.max(0, Math.min(100, 100 * n / denom))}%`;
      track.append(part);
    }
  }
  track.setAttribute("aria-hidden", "true");
  return track;
}

function allowanceLine(label, value, cls = "") {
  const line = el("div", "allowance-line " + cls);
  line.append(el("span", "", label), el("strong", "allowance-value", value));
  return line;
}

function allowanceSubscriptionSpendable(week, burst) {
  if (!week || !burst || !(burst.left > 0) || !(week.left > 0)) return 0;
  const burstCap = burst.cost > 0 && week.fullCost > 0 ? burst.cost / week.fullCost : 0.15 * burst.left;
  return Math.max(0, Math.min(week.left, burstCap));
}

function allowanceWeeklyScale(groups, accountCount) {
  if (!groups.some((group) => group.weeklyBar)) return null;
  if (groups.length !== accountCount || !groups.every((group) => group.weekBasis)) return { missing: true };
  const weeksPriced = groups.every(({ weekBasis }) => weekBasis.fullCost > 0);
  const tokensAvailable = groups.every(({ weekBasis, burst }) =>
    allowancePositive(weekBasis.w.holds?.tokens) && (!burst || allowancePositive(burst.w.holds?.tokens)));
  const priced = weeksPriced && (!tokensAvailable || groups.every(({ burst }) => !burst || burst.fullCost > 0));
  const capacity = (row) => priced ? row.fullCost : row.w.holds?.tokens;
  const measured = groups.every((group) => allowancePositive(capacity(group.weekBasis)));
  if (!measured && groups.length > 1) return { missing: true };
  let total = 0, available = 0, used = 0, restricted = 0, short = 0;
  let shortKnown = true, shortTotal = 0, shortUsed = 0, shortReserve = 0;
  const allShort = measured && groups.every(({ burst }) => burst && allowancePositive(capacity(burst)));
  for (const { weekBasis, burst, dry } of groups) {
    const full = measured ? capacity(weekBasis) : 1;
    const balance = full * weekBasis.left;
    total += full;
    used += full - balance;
    if (allShort) {
      shortTotal += capacity(burst);
      shortUsed += capacity(burst) * (1 - burst.left);
    }
    if (dry) {
      restricted += balance;
      if (allShort) shortReserve += capacity(burst) * burst.left;
      continue;
    }
    available += balance;
    if (!burst || !measured || !allowancePositive(capacity(burst))) shortKnown = false;
    else {
      const remaining = capacity(burst) * burst.left;
      short += Math.min(balance, remaining);
      shortReserve += Math.max(0, remaining - balance);
    }
  }
  return {
    totalCost: weeksPriced ? groups.reduce((sum, { weekBasis }) => sum + weekBasis.fullCost, 0) : null,
    left: (available + restricted) / total, used: used / total, restricted: restricted / total,
    short: shortKnown ? short / total : null,
    shortCost: shortKnown && priced ? short : null,
    window: allShort ? {
      left: short / shortTotal, used: shortUsed / shortTotal,
      restricted: shortReserve / shortTotal, reserve: priced ? shortReserve : 0,
    } : null,
  };
}

function allowanceSubscriptionBar(group) {
  const track = el("div", "allowance-track allowance-segmented");
  track.setAttribute("aria-hidden", "true");
  if (group.dry && !group.week) return track;
  const { week, burst } = group;
  const scale = group.scale || (group.weeklyBar && allowanceWeeklyScale([group], 1));
  if (scale?.missing) return track;
  if (week && burst) {
    const spendable = scale ? scale.short ?? 0 : allowanceSubscriptionSpendable(week, burst);
    const reserve = Math.max(0, week.left - spendable);
    const bPart = el("i", "allowance-tone-0 allowance-track-short");
    bPart.dataset.part = "burst";
    bPart.style.width = `${Math.max(0, Math.min(100, spendable * 100))}%`;
    if (!(spendable > 0)) bPart.hidden = true;
    track.append(bPart);
    if (reserve > 0) {
      const wPart = el("i", "allowance-tone-1 allowance-track-main");
      wPart.dataset.part = "week";
      wPart.style.width = `${Math.max(0, Math.min(100, reserve * 100))}%`;
      track.append(wPart);
    }
  } else {
    const primary = week || group.rows[0];
    const tone = week ? 1 : burst ? 0 : 2;
    const part = el("i", "allowance-tone-" + tone);
    const share = scale && !week && burst ? scale.short : primary?.left;
    part.style.width = `${Math.max(0, Math.min(100, (share || 0) * 100))}%`;
    if (share > 0) track.append(part);
  }
  return track;
}

function allowanceUSDText(usd) {
  const ref = allowanceUnitPref() === "tokens" ? allowanceReference() : null;
  if (ref) {
    const tokens = usd * 1e6 / ref.usdPerMillion;
    return `${tokens > 0 ? "≈" : ""}${allowanceAmount(tokens, "tokens")}`;
  }
  return `${usd > 0 ? "≈" : ""}${allowanceAmount(usd, "usd")}`;
}

function allowanceLimitView(group, scopeLabel) {
  const section = el("div", "allowance-limit");
  const primary = group.week || group.rows[0];
  const barFrac = primary ? primary.left : 0;
  if (scopeLabel) {
    const head = el("div", "allowance-limit-head");
    const share = !group.week && group.burst && group.scale?.short != null ? group.scale.short : barFrac;
    head.append(el("strong", "", scopeLabel));
    if (!group.scale?.missing) head.append(el("strong", "allowance-value", allowancePercent(share)));
    section.append(head);
  }
  const { scale } = group;
  if (scale?.missing || (scale && group.burst && scale.short == null)) {
    section.append(el("small", "allowance-note", t("Not enough data to compare full allowances")));
  } else if (scale && group.week) {
    const basis = [t("Full 7-day allowance across accounts")];
    if (scale.totalCost != null) basis.push(allowanceUSDText(scale.totalCost));
    section.append(el("small", "allowance-note", basis.join(" · ")));
  }
  if (!scale?.missing) section.append(allowanceSubscriptionBar(group));
  const legend = el("div", "allowance-legend");
  const rows = group.week && group.burst ? [group.burst, group.week, ...group.rows.filter((r) => r !== group.week && r !== group.burst)] : group.rows;
  for (const { w, left, cost, reset, used, reserve, restricted } of rows) {
    const item = el("span", "allowance-legend-item");
    item.dataset.window = w.name;
    const tone = w === group.burst?.w ? 0 : w === group.week?.w ? 1 : 2;
    const scaledShort = scale?.short != null && w === group.burst?.w;
    const share = scaledShort ? scale.short : left;
    const amount = scaledShort ? scale.shortCost : cost;
    const local = scale?.missing || (scale && scale.short == null && w === group.burst?.w);
    const value = scale && !local && (scaledShort || w === group.week?.w) ? allowancePercent(share) :
      (local ? t("This window") + " " : "") + allowancePercent(share) + " " + t("Available");
    const parts = [winName(w), value];
    if (amount != null && (!scaledShort || amount > 0)) parts.push(allowanceUSDText(amount));
    const text = el("span", "allowance-reading");
    text.append(el("strong", "", parts.join(" · ")));
    const split = [t("Used") + " " + allowancePercent(used)];
    if (scaledShort) split.unshift(t("{n} of weekly capacity", { n: allowancePercent(share) }));
    if (restricted > 0) split.push(t("Restricted share") + " " + allowancePercent(restricted) + (reserve > 0 ? " " + allowanceUSDText(reserve) : ""));
    text.append(el("small", "", split.join(" · ")));
    if (reset) {
      const time = new Date(reset);
      const caption = el("time", "", t("Resets {date}", { date: time.toLocaleString(intlLang(), { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }) }));
      caption.dateTime = time.toISOString();
      text.append(caption);
    }
    item.append(el("i", "allowance-tone-" + tone), text);
    legend.append(item);
  }
  section.append(legend);
  if (group.reasons.length) section.append(el("small", "allowance-blocked", group.reasons.join(" · ")));
  return section;
}

function allowanceAggregateSubscriptions(items, accountCount) {
  const byScope = new Map();
  for (const { q, group } of items) {
    let agg = byScope.get(group.scope);
    if (!agg) {
      agg = { scope: group.scope, label: group.rows[0].w.pool || group.rows[0].w.family || "", count: 0, accounts: [] };
      byScope.set(group.scope, agg);
    }
    agg.count++;
    agg.accounts.push({ q, group });
  }
  return [...byScope.values()].map((agg) => {
    const byWindow = new Map();
    for (const { group } of agg.accounts) {
      for (const r of group.rows) {
        const k = r.duration || r.w.name;
        let w = byWindow.get(k);
        if (!w) {
          w = { w: r.w, leftSum: 0, usedSum: 0, restricted: 0, readings: 0, count: 0, reserve: 0, costSum: 0, fullCostSum: 0, allPriced: true, priced: false, duration: r.duration, reset: r.reset };
          byWindow.set(k, w);
        }
        if (r.reset && (!w.reset || r.reset < w.reset)) w.reset = r.reset;
        w.readings++;
        w.usedSum += 1 - r.left;
        if (group.dry) {
          w.restricted += r.left;
          if (r.cost > 0) w.reserve += r.cost;
          continue;
        }
        w.count++;
        w.leftSum += r.left;
        if (r.cost != null) { w.costSum += r.cost; w.fullCostSum += r.fullCost || 0; w.priced = true; }
        else w.allPriced = false;
      }
    }
    const rows = [...byWindow.values()].map((w) => ({
      // Every account spent in a window reads as spent, never as unknown.
      w: w.w, left: w.leftSum / w.readings, used: w.usedSum / w.readings, reserve: w.reserve,
      restricted: w.restricted / w.readings,
      cost: w.priced ? w.costSum : null,
      fullCost: w.priced && w.allPriced ? w.fullCostSum : 0, duration: w.duration, reset: w.reset,
    }));
    const week = rows.find((row) => row.duration === 604800);
    const burst = rows.find((row) => row.duration === 18000);
    const scale = allowanceWeeklyScale(agg.accounts.map(({ group }) => group), agg.scope ? agg.count : accountCount);
    if (week && scale && !scale.missing) {
      week.left = scale.left;
      week.used = scale.used;
      week.restricted = scale.restricted;
      if (scale.totalCost != null) week.cost = scale.totalCost * scale.left;
    }
    if (burst && scale?.window) {
      burst.left = scale.window.left;
      burst.used = scale.window.used;
      burst.restricted = scale.window.restricted;
      burst.reserve = scale.window.reserve;
    }
    const reasons = agg.accounts.map(({ group }) => group.reason).filter(Boolean);
    const labels = [...new Set(reasons)];
    if (agg.count > 1 && reasons.length) labels.unshift(t("{n}/{total} accounts restricted", { n: reasons.length, total: agg.count }));
    return {
      scope: agg.scope, label: agg.label, rows,
      reasons: labels,
      week, burst, scale,
    };
  });
}

const allowanceExpiryOrder = (a, b) => a === b ? 0 : typeof a === "bigint" ? (typeof b === "bigint" && a > b ? 1 : -1) :
  typeof b === "bigint" ? 1 : a === "permanent" ? -1 : 1;

function allowanceExpiryView(batches, unit, now, open, accountSeries) {
  const total = [...batches.values()].reduce((a, b) => a + b, 0);
  const byBand = allowanceBandTotals(batches, now);
  const parts = [allowanceSegmentedTrack(byBand, total)];
  if (!(total > 0)) return parts;
  const legend = el("div", "allowance-legend");
  const hasBeyondYear = [...batches.keys()].some((key) => typeof key === "bigint" && allowanceDaysTo(key, now) > 365);
  for (const [band, n] of [...byBand].sort(([a], [b]) => a - b)) {
    if (n < .005 && 100 * n / total < .005) continue;
    const label = band === 3 && hasBeyondYear ? t("Dated expiry") : t(allowanceTerms[band]);
    const item = el("span", "allowance-legend-item");
    item.dataset.band = String(band);
    item.append(el("i", "allowance-tone-" + band), `${label} · ${allowanceAmount(n, unit)} · ${allowancePercent(n / total)}`);
    legend.append(item);
  }
  if (legend.childElementCount) parts.push(legend);
  const dates = [...batches].filter(([key]) => typeof key === "bigint").sort(([a], [b]) => allowanceExpiryOrder(a, b));
  const curve = allowanceDecay(dates, total, batches.get("unknown") || 0, now, open ? accountSeries : [], unit);
  if (curve) parts.push(curve);
  if (open && batches.size) {
    const expiry = el("details", "allowance-expiry");
    let count = 0;
    for (const [key, n] of [...batches].sort(([a], [b]) => allowanceExpiryOrder(a, b))) {
      if (n < .005 && 100 * n / total < .005) continue;
      count++;
      const instant = typeof key === "bigint" ? new Date(Number(key / 1000000n)) : null;
      const label = instant ? instant.toLocaleString(intlLang()) : t(allowanceTerms[allowanceBandOf(key, now)]);
      const line = allowanceLine(label, allowanceAmount(n, unit));
      if (instant) {
        const time = el("time", "", label);
        const fraction = String(key % 1000000000n).padStart(9, "0");
        time.dateTime = instant.toISOString().replace(/\.\d+Z$/, "." + fraction + "Z");
        time.title = time.dateTime;
        line.firstChild.replaceWith(time);
      }
      line.dataset.expiry = String(key);
      expiry.append(line);
    }
    if (count) {
      expiry.prepend(el("summary", "", t("Credit expiry details ({n})", { n: count })));
      parts.push(expiry);
    }
  }
  return parts;
}

function allowanceDecay(dates, total, unknown, now, accountSeries = [], unit = "credits") {
  if (!(total > 0)) return null;
  const knownTotal = Math.max(0, total - unknown);
  if (!dates.length && !knownTotal && !unknown) return null;
  const graph = el("div", "allowance-decay");
  const ns = "http://www.w3.org/2000/svg", width = 300, floor = 68;
  const chart = document.createElementNS(ns, "svg"), start = 38, endX = 290;
  chart.setAttribute("viewBox", `0 0 ${width} 88`);
  chart.setAttribute("role", "img");
  const stacked = accountSeries.filter((a) => a.known > 0);
  chart.setAttribute("aria-label", t(stacked.length ? "Projected remaining balance by account" : "Projected balance from known expiry dates"));
  graph.append(chart);
  const draw = (tag, attrs, text, parent = chart) => {
    const node = document.createElementNS(ns, tag);
    for (const [name, value] of Object.entries(attrs)) node.setAttribute(name, value);
    if (text != null) node.textContent = text;
    parent.append(node);
    return node;
  };
  const days = (at) => allowanceDaysTo(at, now);
  const lastDay = dates.length ? days(dates.at(-1)[0]) : 0;
  const horizonTarget = Math.max(45, lastDay * 1.15);
  const end = [45, 60, 90, 120, 180, 365, 540, 730].find((d) => d >= horizonTarget) ?? Math.ceil(lastDay * 1.15);
  const x = (d) => start + (endX - start) * Math.log1p(Math.max(0, d)) / Math.log1p(end);
  const y = (n) => floor - 62 * Math.max(0, Math.min(total, n)) / total;
  for (const n of [total, total / 2, 0]) {
    const at = y(n);
    draw("path", { d: `M${start} ${at}H${endX}`, class: "allowance-axis" });
    draw("text", { x: start - 4, y: at + 3, "text-anchor": "end" }, (unit === "usd" ? "$" : "") + allowanceCompact(n));
  }
  const tickCandidates = [0, 1, 7, 30, 90, 180, 365, end];
  let lastLabel = -Infinity;
  for (const day of tickCandidates) {
    if (day > end) continue;
    const at = x(day);
    if (day !== end && endX - at < 36) continue;
    if (at - lastLabel < 34) continue;
    lastLabel = at;
    draw("text", { x: at, y: 82, "text-anchor": day === 0 ? "start" : day === end ? "end" : "middle" }, day ? t("{n}d", { n: day }) : t("Now"));
  }
  const xs = dates.map(([date]) => x(days(date)));
  const stepPath = (levels) => {
    let d = `M${start} ${y(levels[0])}`;
    for (let i = 0; i < xs.length; i++) d += `H${xs[i]}V${y(levels[i + 1])}`;
    return d + `H${endX}`;
  };
  const stepRevPath = (levels) => {
    let d = `L${endX} ${y(levels[xs.length])}`;
    for (let i = xs.length - 1; i >= 0; i--) d += `H${xs[i]}V${y(levels[i])}`;
    return d + `H${start}`;
  };
  const levelsOf = (batches, known) => {
    const lv = [known];
    let cur = known;
    for (const [date] of dates) {
      cur = Math.max(0, cur - (batches.get(date) || 0));
      lv.push(cur);
    }
    return lv;
  };
  const totalLevels = [knownTotal];
  let curTotal = knownTotal;
  for (const [, n] of dates) {
    curTotal = Math.max(0, curTotal - n);
    totalLevels.push(curTotal);
  }
  const totalPath = stepPath(totalLevels);
  if (stacked.length) {
    let lower = totalLevels.map(() => 0);
    for (const acct of stacked) {
      const acctLevels = levelsOf(acct.batches, acct.known);
      const upper = lower.map((v, i) => v + acctLevels[i]);
      const group = draw("g", {});
      allowanceSeriesClass(group, acct.series);
      const upperPath = stepPath(upper);
      const layer = draw("path", { d: upperPath + stepRevPath(lower) + "Z", class: "allowance-decay-layer" }, null, group);
      draw("title", {}, `${acct.name} · ${t("Now")} · ${allowanceAmount(acct.known, unit)}`, layer);
      draw("path", { d: upperPath, class: "allowance-decay-edge" }, null, group);
      lower = upper;
    }
  } else if (dates.length) {
    draw("path", { d: totalPath + `V${floor}H${start}Z`, class: "allowance-decay-area" });
  }
  if (knownTotal > 0) draw("path", { d: totalPath, class: "allowance-decay-line" });
  if (unknown > 0) {
    const unknownPath = stepPath(totalLevels.map((v) => v + unknown));
    draw("path", { d: unknownPath, class: "allowance-decay-unknown-line" });
    draw("circle", { cx: start, cy: y(total), r: 3, class: "allowance-decay-unknown" });
    graph.append(el("small", "", t("Dashed line includes credits with unknown expiry")));
  }
  return graph;
}

function allowanceWalletTotal(wallets) {
  const units = new Set(wallets.map((w) => w.unit));
  const count = units.size <= 1 ? wallets.reduce((sum, w) => sum + w.count, 0) : null;
  const priced = wallets.filter((w) => w.usdPerCredit != null);
  const unpriced = wallets.some((w) => w.count > 0 && w.usdPerCredit == null);
  const usd = priced.length || count === 0 ? priced.reduce((sum, w) => sum + w.count * w.usdPerCredit, 0) : null;
  return { count, usd, unpriced, priced };
}

function allowanceAccountLabel(q) {
  return q.alias || q.seat || q.user || quotaName(q);
}

function allowanceCreditView(subs, walletMap, now, open) {
  const wallets = subs.map((q) => walletMap.get(q)).filter(Boolean);
  const { count, usd, unpriced } = allowanceWalletTotal(wallets);
  const requested = allowanceUnitPref(), reference = allowanceReference();
  if (requested === "tokens" && !reference) allowanceReadComparison();
  const convert = !unpriced && usd != null && requested !== "credits" && (requested !== "tokens" || reference);
  const unit = convert ? requested : "credits";
  const factor = unit === "tokens" ? 1e6 / reference.usdPerMillion : 1;
  const batches = new Map();
  const accountSeries = [];
  for (let i = 0; i < subs.length; i++) {
    const q = subs[i], wallet = walletMap.get(q);
    if (!wallet) continue;
    const rate = unit === "credits" ? 1 : (wallet.usdPerCredit || 0) * factor;
    const acctBatches = new Map();
    let acctTotal = 0, acctUnknown = 0;
    for (const [key, n] of wallet.batches) {
      const scaled = n * rate;
      allowanceAdd(batches, key, scaled);
      allowanceAdd(acctBatches, key, scaled);
      acctTotal += scaled;
      if (key === "unknown") acctUnknown += scaled;
    }
    accountSeries.push({ q, series: i, name: allowanceAccountLabel(q), batches: acctBatches, total: acctTotal, known: Math.max(0, acctTotal - acctUnknown) });
  }
  const amount = unit === "credits" ? count : usd * factor;
  const title = t({ credits: "Remaining credits", usd: "Remaining allowance", tokens: "Remaining tokens" }[unit]);
  const value = amount == null ? "—" : (unit !== "credits" && amount > 0 ? "≈" : "") + allowanceAmount(amount, unit);
  const head = allowanceLine(title, value, "allowance-lead");
  head.dataset.unit = unit;
  const parts = [head];
  if (unpriced && usd > 0 && requested !== "credits") {
    parts.push(el("small", "allowance-note", t("Partial valuation: {amount}", { amount: "≈" + allowanceAmount(usd, "usd") })));
  }
  parts.push(...allowanceExpiryView(batches, unit, now, open, accountSeries));
  return { parts, unit, factor };
}

function allowanceCash(q, now) {
  if (q.error) return null;
  const text = String(q.balance || "").match(/^\s*(?:\$\s*([\d,.]+)|([\d,.]+)\s*USD)\s*$/i);
  if (text) {
    const n = Number((text[1] || text[2]).replaceAll(",", ""));
    if (Number.isFinite(n)) return n;
  }
  const wallet = q.windows?.find((w) => !w.aside && allowanceUnitOf(w.unit) === "usd" &&
    (Number.isFinite(w.balance) || Number.isFinite(w.limit) && Number.isFinite(w.used)));
  if (!wallet || wallet.balance == null && allowanceReset(q, wallet, now) > 0 && allowanceReset(q, wallet, now) <= now) return null;
  return wallet.balance ?? Math.max(0, wallet.limit - (wallet.amount ?? wallet.limit * wallet.used / 100));
}

function allowanceAccountRow(q, series, wallet, subGroups, unit, factor, now) {
  const entry = el("div", "allowance-account");
  const who = el("div", "subscription-account");
  who.dataset.card = trayCardID(q);
  const dot = el("i", "allowance-account-dot");
  allowanceSeriesClass(dot, series);
  who.append(dot);
  if (q.user) who.append(...quotaWho(q));
  else who.append(el("span", "user", allowanceAccountLabel(q)));
  if (typeof q.proxyEnabled === "boolean" && typeof proxyToggleBtn === "function") who.append(proxyToggleBtn(q));
  const ciToday = typeof wbToday === "function" ? wbToday() : "";
  const ciDone = q.checkin?.day === ciToday && ["claimed", "done"].includes(q.checkin.outcome) && !q.checkin.again;
  if (!q.from && (q.checkinKey || q.checkins || q.checkinBy)) {
    if (ciDone) {
      who.append(el("span", "allowance-checkin-status", t("Checked in today") + (q.checkin.credit ? " +" + q.checkin.credit : "")));
    } else {
      const btn = el("button", "text allowance-checkin", t("Check in"));
      btn.type = "button";
      btn.onclick = async (e) => {
        e.stopPropagation();
        btn.disabled = true;
        try {
          if (q.checkinKey) {
            if (!window.ciNowSend) await import("../../checkinnow.js");
            await ciNowSend({ key: q.checkinKey, user: q.user }, q.checkinBy || "", () => {});
          } else {
            const by = q.checkinBy || "";
            const vendor = by.startsWith("plugin:") ? pluginCheckin(by.slice(7), q.name || by.slice(7)) : CHECKINS[by] || CHECKINS[""];
            const rs = await api("usage/" + vendor.api, vendor.plugin ? { provider: vendor.plugin } : {});
            const said = checkinPressSaid(rs);
            status(said.text, said.bad ? "err" : "ok");
          }
        } catch (err) {
          statusErr(err);
        } finally {
          btn.disabled = false;
          loadQuotas();
        }
      };
      who.append(btn);
    }
  } else if (q.from && ciDone) {
    who.append(el("span", "allowance-checkin-status", t("Checked in today") + (q.checkin.credit ? " +" + q.checkin.credit : "")));
  }
  entry.append(who);
  if (wallet) {
    const rate = unit === "credits" ? 1 : (wallet.usdPerCredit != null ? wallet.usdPerCredit * factor : null);
    const useUnit = rate != null ? unit : "credits";
    const scale = rate != null ? rate : 1;
    const scaledBatches = new Map();
    for (const [k, n] of wallet.batches) allowanceAdd(scaledBatches, k, n * scale);
    const amount = wallet.count * scale;
    const denom = Math.max(amount, wallet.capacity * scale);
    const byBand = allowanceBandTotals(scaledBatches, now);
    const valText = (useUnit !== "credits" && amount > 0 ? "≈" : "") + allowanceAmount(amount, useUnit);
    who.append(el("strong", "allowance-account-value", valText));
    const track = allowanceSegmentedTrack(byBand, denom);
    track.removeAttribute("aria-hidden");
    track.setAttribute("role", "img");
    const tipParts = [valText, ...[...byBand].sort(([a], [b]) => a - b).map(([b, n]) => `${t(allowanceTerms[b])} · ${allowanceAmount(n, useUnit)}`)];
    track.title = tipParts.join("\n");
    track.setAttribute("aria-label", track.title);
    entry.append(track);
  } else if (subGroups?.length) {
    for (const group of subGroups) {
      const main = group.week || group.rows[0];
      const label = group.reason || (group.rows.length > 1 ? winName(main.w) : "");
      const scale = group.weeklyBar && group.burst && allowanceWeeklyScale([group], 1);
      const valueText = !group.week && scale?.short != null ? t("{n} of weekly capacity", { n: allowancePercent(scale.short) }) :
        allowancePercent(group.dry ? 0 : main.left) + " " + t("Available");
      const parts = group.week && group.weeklyBar ? [allowancePercent(main.left)] : [label, valueText];
      if (group.remaining != null) parts.push(allowanceUSDText(group.remaining));
      const value = el("strong", "allowance-account-value", parts.filter(Boolean).join(" · "));
      if (group.week?.estimated) value.title = t("Estimated from the same plan's other accounts");
      if (subGroups.length === 1) who.append(value);
      else entry.append(el("span", "", main.w.pool || main.w.family || main.w.modelScope || ""), value);
      entry.append(allowanceSubscriptionBar(scale ? { ...group, scale } : group));
      const readings = group.rows.map((reading) => {
        if (reading === group.burst && scale?.short != null) {
          return `${winName(reading.w)} ${t("{n} of weekly capacity", { n: allowancePercent(scale.short) })}`;
        }
        const state = group.dry && reading.left > 0 ? t("Restricted share") : t("Left");
        return `${winName(reading.w)} ${state} ${allowancePercent(reading.left)}`;
      });
      if (group.week?.estimated) readings.push(t("Estimated from the same plan's other accounts"));
      if (group.weeklyBar && group.reason) readings.unshift(group.reason);
      entry.append(el("small", "allowance-note", readings.join(" · ")));
    }
  } else {
    const cash = allowanceCash(q, now);
    who.append(el("strong", "allowance-account-value", cash != null ? allowanceAmount(cash, "usd") : "—"));
    if (q.error) entry.append(el("small", "allowance-note", q.error));
    else entry.append(allowanceSegmentedTrack(new Map(), 0));
  }
  return entry;
}

function allowanceCheckinSummaryRow(subs) {
  if (typeof checkinRow !== "function") return null;
  const ciSubs = subs.filter((q) => q.checkins || q.checkinBy || q.checkinKey || q.checkin);
  if (!ciSubs.length) return null;
  const today = wbToday();
  const isDone = (q) => q.checkin?.day === today && (q.checkin.outcome === "claimed" || q.checkin.outcome === "done") && !q.checkin.again;
  const isFailed = (q) => q.checkin?.day === today && !isDone(q) && !q.checkin.again && !["inactive", "ineligible", "own-app", "captcha"].includes(q.checkin.outcome);
  const localSubs = ciSubs.filter((q) => !q.from);
  const rep = localSubs.find((q) => !isDone(q) && typeof checkinDue === "function" && checkinDue({ ...q, checkins: true, checkinOff: false }, today)) ||
    localSubs.find((q) => !isDone(q)) || localSubs[0] || ciSubs.find((q) => q.checkin) || ciSubs[0];
  const row = checkinRow(rep, !rep.from, subs);
  if (ciSubs.length <= 1) return row;
  let done = 0, failed = 0, credits = 0, unavailable = 0;
  const lines = [];
  for (const q of ciSubs) {
    const who = allowanceAccountLabel(q);
    if (isDone(q)) {
      done++;
      credits += q.checkin.credit || 0;
      lines.push(`${who}: ${t("Checked in today")}${q.checkin.credit ? " +" + q.checkin.credit : ""}`);
    } else if (isFailed(q)) {
      failed++;
      lines.push(`${who}: ${t("Check-in failed")}${q.checkin.msg ? " · " + q.checkin.msg : ""}`);
    } else if (q.checkin?.day === today && ["inactive", "ineligible", "own-app", "captcha"].includes(q.checkin.outcome)) {
      unavailable++;
      lines.push(`${who}: ${q.checkin.outcome}`);
    } else {
      lines.push(`${who}: ${t("Not checked in yet today")}`);
    }
  }
  const total = ciSubs.length;
  const pending = Math.max(0, total - done - failed - unavailable);
  const parts = [t("Checked in {done}/{total}", { done, total })];
  if (credits > 0) parts.push("+" + allowanceCompact(credits));
  if (failed > 0) parts.push(t("{n} failed", { n: failed }));
  if (pending > 0) parts.push(t("{n} pending", { n: pending }));
  const state = done === total ? "ok" : failed > 0 ? "bad" : pending > 0 ? "wait" : "none";
  row.dataset.state = state;
  const say = row.querySelector(".ci-say");
  if (say) {
    const dot = say.querySelector(".ci-dot");
    if (dot) dot.className = "ci-dot" + (state !== "none" ? " " + state : "");
    const span = say.querySelector("span");
    if (span) span.textContent = parts.join(" · ");
    say.title = lines.join("\n");
  }
  const nowBtn = row.querySelector(".ci-now");
  const rem = localSubs.filter((q) => !isDone(q)).length;
  if (nowBtn && rem > 0) nowBtn.textContent = `${t("Check in now")} (${rem})`;
  return row;
}

function renderAllowanceCard(card, subs, wallets, now) {
  if (subs[0]?.spend) return false;
  const credits = subs.map((q) => wallets.get(q)).filter(Boolean);
  const subByAccount = new Map();
  const groups = allowanceValueSubscriptions(subs, now);
  for (const { q, group } of groups) {
    if (!subByAccount.has(q)) subByAccount.set(q, []);
    subByAccount.get(q).push(group);
  }
  const cash = subs.map((q) => allowanceCash(q, now)).filter((n) => n != null);
  const hasCheckin = subs.some((q) => q.checkinBy || q.checkins || q.checkinKey || (q.from && q.checkin));
  if (!credits.length && !groups.length && !cash.length && !hasCheckin) return false;
  const id = subs[0].provider, open = allowanceDetailsOpen(id);
  card.classList.add("allowance-card");
  const summary = el("div", "allowance-summary");
  let creditUnit = "credits", creditFactor = 1;
  if (credits.length) {
    const view = allowanceCreditView(subs, wallets, now, open);
    creditUnit = view.unit;
    creditFactor = view.factor;
    summary.append(...view.parts);
  }
  if (cash.length && !credits.length) {
    const totalCash = cash.reduce((a, b) => a + b, 0);
    summary.append(allowanceLine(t("Remaining allowance"), allowanceAmount(totalCash, "usd"), "allowance-lead"));
    summary.append(allowanceSegmentedTrack(totalCash > 0 ? new Map([[2, totalCash]]) : new Map(), totalCash));
  }
  if (groups.length) {
    const known = groups.filter(({ group }) => group.remaining != null);
    const total = known.reduce((sum, { group }) => sum + group.remaining, 0);
    if (known.length) {
      summary.append(allowanceLine(t("Remaining subscription value"), allowanceUSDText(total), "allowance-lead allowance-spendable"));
      if (known.length !== groups.length || subByAccount.size !== subs.length) summary.append(el("small", "allowance-note", t("Some limits have no valuation")));
    }
    const aggregated = allowanceAggregateSubscriptions(groups, subs.length);
    for (const group of aggregated) {
      summary.append(allowanceLimitView(group, aggregated.length > 1 ? group.label : ""));
    }
  }
  const ciRow = allowanceCheckinSummaryRow(subs);
  if (ciRow) summary.append(ciRow);
  const actions = el("div", "allowance-actions");
  const detailsBtn = el("button", "text allowance-details", t(open ? "Hide account details" : "Show account details ({n})", { n: subs.length }));
  detailsBtn.type = "button";
  detailsBtn.setAttribute("aria-expanded", String(open));
  detailsBtn.append(svg(CHEV, 11, 1.6));
  detailsBtn.onclick = () => {
    setAllowanceDetailsOpen(id, !open);
    document.querySelector(`.subscription-card[data-provider="${CSS.escape(id)}"] .allowance-details`)?.focus(NO_SCROLL);
  };
  actions.append(detailsBtn);
  const refresh = el("button", "icon allowance-refresh");
  refresh.type = "button";
  refresh.title = t("Refresh allowances");
  refresh.setAttribute("aria-label", refresh.title);
  refresh.append(svg("M13.5 8a5.5 5.5 0 1 1-1.6-3.9M13.5 2.5v3h-3", 12, 1.6));
  refresh.onclick = async () => {
    if (refresh.getAttribute("aria-busy") === "true") return;
    refresh.setAttribute("aria-busy", "true");
    try { await loadQuotas(true); } finally { refresh.removeAttribute("aria-busy"); }
    if (document.activeElement === document.body) {
      document.querySelector(`.subscription-card[data-provider="${CSS.escape(id)}"] .allowance-refresh`)?.focus(NO_SCROLL);
    }
  };
  actions.append(refresh);
  summary.append(actions);
  if (open) {
    const list = el("div", "allowance-accounts");
    for (let i = 0; i < subs.length; i++) {
      const q = subs[i];
      list.append(allowanceAccountRow(q, i, wallets.get(q), subByAccount.get(q), creditUnit, creditFactor, now));
    }
    summary.append(list);
  }
  card.append(summary);
  return true;
}

function checkinDiagnostic(q, row, msg) {
  if (!msg || !/qoder/i.test(q.provider + " " + q.checkinBy) ||
      !/device[\s_-]*runtime|runtime.{0,100}device/i.test(q.checkin.msg)) return msg;
  const raw = q.checkin.msg;
  const details = el("details", "ci-diagnostic");
  details.append(el("summary", "", t("Check-in diagnostic")), el("div", "ci-raw", raw));
  row.append(details);
  row.dataset.diagnostic = "";
  return " · " + t("Device runtime is unavailable");
}

// The quota unit, view and direction controls belong to the Usage page.
function renderAllowanceControls(cards) {
  const units = $("#quotaUnit");
  if (units) {
    units.hidden = !cards?.length;
    if (!units.hidden) {
      const cur = allowanceUnitPref();
      units.replaceChildren(...[["credits", "Credits"], ["tokens", "Tokens"], ["usd", "USD"]].map(([id, name]) => {
        const b = el("button", "opt" + (id === cur ? " on" : ""), t(name));
        b.type = "button";
        b.setAttribute("aria-pressed", String(id === cur));
        b.onclick = () => {
          setAllowanceUnit(id);
          $("#quotaUnit .on")?.focus(NO_SCROLL);
        };
        return b;
      }));
      slide(units, "quotaUnit");
    }
  }
  const refBtn = $("#quotaRef");
  if (refBtn) {
    const showRef = !!cards?.length && allowanceUnitPref() === "tokens";
    refBtn.hidden = !showRef;
    if (showRef) {
      if (!allowanceReferences) allowanceReadComparison();
      const ref = allowanceReference();
      const modelLabel = (r) => (r.name || r.model) + " · " + t("{price} / 1M tokens", { price: allowancePrice(r.usdPerMillion) });
      refBtn.disabled = !ref;
      refBtn.textContent = ref ? t("As {model}", { model: ref.name || ref.model }) : t("Reference model");
      refBtn.title = ref ? `${modelLabel(ref)}\n${t("Official API mix: 95% cache read, 4.5% uncached input, 0.5% output")}` : t("Reference model");
      refBtn.setAttribute("aria-haspopup", "menu");
      refBtn.setAttribute("aria-expanded", "false");
      refBtn.onclick = () => {
        if (!allowanceReferences?.length || !ref) return;
        if (refBtn.classList.contains("open")) return closeProtoMenu();
        const options = allowanceReferences.map((r) => ({ v: r.model, name: modelLabel(r), literalName: true }));
        openProtoMenu(refBtn, options, ref.model, (id) => {
          keep("allowanceReference", id);
          renderQuotas();
          $("#quotaRef")?.focus(NO_SCROLL);
        }, "Reference model", "sess-menu");
      };
    }
  }
  const pick = $("#quotaMode");
  pick.hidden = !quotas?.some((q) => !q.error && q.windows?.length);
  if (!pick.hidden) {
    pick.replaceChildren();
    for (const [left, name] of [[false, "Used"], [true, "Left"]]) {
      const b = el("button", "opt" + (left === quotaLeft ? " on" : ""), t(name));
      b.title = t(left ? "Show how much of each window is left" : "Show how much of each window is used");
      b.onclick = () => { if (left !== quotaLeft) setQuotaLeft(left); };
      pick.append(b);
    }
    slide(pick, "quotaMode");
  }
  const views = $("#quotaView");
  views.hidden = !cards?.length;
  if (!views.hidden) {
    views.replaceChildren(...[["cards", "Cards"], ["table", "Table"]].map(([v, name]) => {
      const b = el("button", "opt" + (v === quotaView ? " on" : ""), t(name));
      b.onclick = () => { if (v !== quotaView) { quotaView = v; keep("quotaView", v); renderQuotas(); } };
      return b;
    }));
    slide(views, "quotaView");
  }
}

let allowanceReferences, allowanceReferenceRead, allowanceProviders, allowanceProviderRead;
const allowanceOpenModels = new Set(), allowanceModelReads = new Map();
const allowanceReference = () => allowanceReferences?.find((r) => r.model === kept("allowanceReference", "")) ||
  allowanceReferences?.find((r) => /^deepseek-v4[.-]1-flash$/i.test(r.model)) || allowanceReferences?.[0];
const allowancePrice = (n) => n == null ? "—" : "$" + allowanceNumber(n, 7);

function allowanceReadComparison() {
  if (!allowanceReferenceRead) {
    allowanceReferenceRead = api("usage/credit-equivalence").then((r) => {
      allowanceReferences = (r?.references || []).filter((ref) => allowancePositive(ref.usdPerMillion));
      if (allowanceUnitPref() === "tokens") renderQuotas();
      else renderAllowanceComparison();
    }, () => { allowanceReferenceRead = null; });
  }
  if (!providers && !allowanceProviderRead) {
    allowanceProviderRead = api("providers").then((r) => {
      allowanceProviders = r?.providers || [];
      renderAllowanceComparison();
    }, () => { allowanceProviderRead = null; });
  }
}

function allowanceRenderModelRow(model, reference, calibratedAllowed) {
  const calibrated = calibratedAllowed || model.creditMultiplier === 0 ? model.usdPerMillion : null;
  const mult = model.creditMultiplier === 0 ? `${t("Free")} · 0×` : `${allowanceNumber(model.creditMultiplier, 3)}×`;
  const parts = [mult];
  if (calibrated != null) {
    parts.push((calibrated > 0 ? "≈" : "") + t("{price} / 1M tokens", { price: allowancePrice(calibrated) }));
    if (reference && calibrated > 0) parts.push(t("{n}× ref", { n: allowanceNumber(calibrated / reference.usdPerMillion, 3) }));
  } else if (model.officialUsdPerMillion != null) {
    parts.push(t("Official {price} / 1M", { price: allowancePrice(model.officialUsdPerMillion) }));
  }
  const row = allowanceLine(model.name || model.model, parts.join(" · "));
  if (model.name && model.name !== model.model) row.firstChild.title = model.model;
  return row;
}

function allowanceModelDetails(id, reference, walletCards) {
  const details = el("details", "allowance-model-details");
  const body = el("div", "allowance-model-list");
  details.open = allowanceOpenModels.has(id);
  const syncedCards = walletCards.filter((q) => q.creditModels?.length);
  const summaryText = syncedCards.length ? t("Model multipliers ({n})", { n: syncedCards[0].creditModels.length }) : t("Model prices");
  details.append(el("summary", "", summaryText), body);
  const load = async () => {
    if (body.childElementCount) return;
    if (syncedCards.length) {
      // Group synced accounts by distinct rate table, preferring calibrated entries
      // when sibling accounts share the exact same model multipliers.
      const ordered = [...syncedCards].sort((a, b) =>
        (b.creditModels.some((m) => m.usdPerMillion != null) ? 1 : 0) - (a.creditModels.some((m) => m.usdPerMillion != null) ? 1 : 0));
      const distinct = [], seen = new Set();
      for (const q of ordered) {
        const sig = q.creditModels.map((m) => `${m.model}:${m.creditMultiplier}`).join(",");
        if (seen.has(sig)) continue;
        seen.add(sig);
        distinct.push(q);
      }
      for (const q of distinct) {
        if (q.user && distinct.length > 1) body.append(...quotaWho(q));
        for (const model of q.creditModels) {
          body.append(allowanceRenderModelRow(model, reference, true));
        }
      }
      if (!body.childElementCount) body.append(el("small", "allowance-note", t("No model rates available")));
      return;
    }
    // Fallback for local/mocked cards without inline creditModels.
    const accounts = walletCards.filter((q) => q.creditValue?.baseUSDPerMillion > 0);
    const reads = accounts.length ? accounts : [null];
    const results = await Promise.all(reads.map((q) => {
      const params = new URLSearchParams({ provider: id, reference: reference?.model || "" });
      if (q?.user) params.set("account", q.user);
      const key = params.toString();
      if (!allowanceModelReads.has(key)) {
        allowanceModelReads.set(key, api("usage/credit-equivalence?" + key).catch(() => { allowanceModelReads.delete(key); return null; }));
      }
      return allowanceModelReads.get(key);
    }));
    if (!details.isConnected || body.childElementCount) return;
    for (const [i, result] of results.entries()) {
      const q = reads[i];
      if (q?.user && reads.length > 1) body.append(...quotaWho(q));
      for (const model of result?.models || []) {
        body.append(allowanceRenderModelRow(model, reference, !!q));
      }
    }
    if (!body.childElementCount) body.append(el("small", "allowance-note", t("No model rates available")));
  };
  details.ontoggle = () => {
    if (details.open) { allowanceOpenModels.add(id); load(); }
    else allowanceOpenModels.delete(id);
  };
  if (details.open) load();
  return details;
}

function renderAllowanceComparison() {
  const host = $("#quotaComparison");
  if (!host || !quotas || view !== "usage" || usageTab !== "usage") return;
  const cards = overviewCards(withSpendCards(quotas));
  const byProvider = new Map();
  for (const p of providers?.providers || allowanceProviders || []) {
    if (!p.id || p.off) continue;
    if (p.preset === "remote-magpie" && cards.some((q) => q.provider?.startsWith(p.id + "/"))) continue;
    byProvider.set(p.id, { name: p.name || p.id, cards: [] });
  }
  const disabled = new Set((providers?.providers || allowanceProviders || []).filter((p) => p.off).map((p) => p.id));
  for (const q of cards) {
    if (!q.provider || disabled.has(q.provider)) continue;
    if (!byProvider.has(q.provider)) byProvider.set(q.provider, { name: quotaName(q), cards: [] });
    byProvider.get(q.provider).cards.push(q);
  }
  const unit = allowanceUnitPref(), reference = allowanceReference();
  const title = el("h3", "", t("Normalized allowance comparison"));
  const units = el("div", "allowance-units");
  for (const [id, label] of [["credits", "Credits"], ["tokens", "Tokens"], ["usd", "USD"]]) {
    const button = el("button", "text", t(label));
    button.type = "button";
    button.setAttribute("aria-pressed", String(unit === id));
    button.onclick = () => {
      setAllowanceUnit(id);
      $("#quotaComparison .allowance-units")?.children[["credits", "tokens", "usd"].indexOf(id)]?.focus();
    };
    units.append(button);
  }
  const heading = el("div", "allowance-section-head");
  heading.append(title, units);
  const label = el("div", "allowance-reference", t("Reference model"));
  const picker = el("button", "sess-pick allowance-model-pick");
  const modelName = (r) => (r.name || r.model) + " · " + t("{price} / 1M tokens", { price: allowancePrice(r.usdPerMillion) });
  picker.type = "button";
  picker.disabled = !reference;
  picker.textContent = reference ? modelName(reference) : "—";
  picker.setAttribute("aria-haspopup", "menu");
  picker.setAttribute("aria-expanded", "false");
  picker.onclick = () => {
    if (picker.classList.contains("open")) return closeProtoMenu();
    const options = allowanceReferences.map((r) => ({ v: r.model, name: modelName(r), literalName: true }));
    openProtoMenu(picker, options, reference.model, (id) => {
      keep("allowanceReference", id);
      renderQuotas();
      $("#quotaComparison .allowance-model-pick")?.focus();
    }, "Reference model", "sess-menu");
  };
  label.append(picker, el("small", "", t("Official API mix: 95% cache read, 4.5% uncached input, 0.5% output")));
  const table = el("table", "allowance-table");
  table.setAttribute("aria-label", title.textContent);
  const header = table.createTHead().insertRow();
  for (const text of ["Provider", "Balance", "USD / credit", "Tokens / credit", "Relative balance"]) header.append(el("th", "", t(text)));
  const now = Date.now(), walletMap = allowanceWallets(cards, now);
  const rows = [...byProvider].map(([id, p]) => {
    const wallets = p.cards.map((q) => walletMap.get(q)).filter(Boolean);
    const total = allowanceWalletTotal(wallets);
    const pricedCredits = total.priced.reduce((sum, w) => sum + w.count, 0);
    const zeroRates = new Set(total.priced.map((w) => w.usdPerCredit));
    const rate = pricedCredits > 0 ? total.usd / pricedCredits : zeroRates.size === 1 ? [...zeroRates][0] : null;
    const factor = reference ? 1e6 / reference.usdPerMillion : null;
    const cash = p.cards.map((q) => allowanceCash(q, now)).filter((n) => n != null);
    const limits = allowanceValueSubscriptions(p.cards, now);
    const spendable = limits.map(({ group }) => group.remaining).filter((n) => n != null);
    const unknown = p.cards.some((q) => q.error) || total.unpriced || spendable.length < limits.length;
    const values = [...cash, ...spendable];
    if (total.usd != null && wallets.length) values.push(total.usd);
    const usd = values.length ? values.reduce((a, b) => a + b, 0) : unknown ? null : 0;
    const amount = unit === "credits" ? (wallets.length ? total.count : null) : unit === "usd" ? usd : usd === 0 ? 0 : usd != null && factor != null ? usd * factor : null;
    return { id, p, wallets, amount, rate, factor, partial: unknown && values.length > 0 };
  });
  const max = rows.reduce((n, row) => Math.max(n, row.amount || 0), 0);
  const body = table.createTBody();
  for (const { id, p, wallets, amount, rate, factor, partial } of rows) {
    const tr = body.insertRow();
    tr.dataset.provider = id;
    const name = el("th", "", p.name);
    name.scope = "row";
    if (wallets.length || p.cards.some((q) => q.creditModels?.length)) name.append(allowanceModelDetails(id, reference, p.cards));
    tr.append(name);
    const balance = amount == null ? "—" : allowanceAmount(amount, unit);
    tr.insertCell().textContent = partial && unit !== "credits" ? t("{amount} (partial)", { amount: balance }) : balance;
    tr.insertCell().textContent = allowancePrice(rate);
    tr.insertCell().textContent = rate != null && factor != null ? allowanceCompact(rate * factor) : "—";
    const relative = tr.insertCell();
    const share = amount != null && max ? amount / max : 0;
    if (amount != null) {
      relative.append(allowanceTrack(share), el("small", "", allowancePercent(share)));
    } else relative.textContent = "—";
  }
  host.replaceChildren(heading, label, table);
  host.hidden = false;
  allowanceReadComparison();
}

const allowanceSpendPeriods = [["last:24h", "24 hours"], ["today", "Today"], ["7d", "7 days"], ["30d", "30 days"], ["all", "All"]];
let allowanceSpendRequest;

async function renderAllowanceSpend(force = false) {
  const host = $("#quotaSpend");
  if (!host || view !== "usage" || usageTab !== "usage") return;
  const picked = kept("allowanceSpendPeriod", "last:24h");
  const range = periodDays(picked);
  const period = range || allowanceSpendPeriods.some(([id]) => id === picked) ? picked : "last:24h";
  const key = period + usageZoneQ() + "|" + intlLang();
  if (!force && allowanceSpendRequest?.key === key && Date.now() - allowanceSpendRequest.at < 60e3) return;
  const rows = el("div", "credit-consumption-rows");
  rows.setAttribute("aria-live", "polite");
  const filters = el("div", "allowance-units");
  const choose = (p) => { keep("allowanceSpendPeriod", p); renderAllowanceSpend(); };
  for (const [id, text] of [...allowanceSpendPeriods, ["custom", "Custom range"]]) {
    const button = el("button", "text", id === "custom" && range ? rangeName(range) : t(text));
    button.type = "button";
    button.setAttribute("aria-pressed", String(id === period || id === "custom" && !!range));
    button.onclick = () => id === "custom" ? openRangeMenu(button, range, 0, (from, to) => choose(from + ".." + to)) : choose(id);
    filters.append(button);
  }
  const refresh = el("button", "text", t("Refresh now"));
  refresh.type = "button";
  refresh.onclick = () => renderAllowanceSpend(true);
  filters.append(refresh);
  const head = el("div", "allowance-section-head");
  head.append(el("h3", "", t("Credit spend")), filters);
  host.replaceChildren(head, rows);
  host.hidden = false;
  const request = { key, at: Date.now() };
  allowanceSpendRequest = request;
  try {
    const summary = await api("usage?period=" + encodeURIComponent(period) + usageZoneQ());
    if (allowanceSpendRequest !== request || !host.contains(rows)) return;
    const suppliers = (summary.creditSuppliers || []).filter((g) => g.credited > 0 || g.credits > 0).sort((a, b) => b.credits - a.credits);
    if (!suppliers.length) rows.append(el("small", "allowance-note", t("No credit charges recorded in this period")));
    for (const g of suppliers) {
      const row = allowanceLine(g.name || g.provider || g.id, allowanceAmount(g.credits || 0, "credits"), "credit-consumption-row");
      row.firstChild.append(el("small", "", t("{n} charged calls", { n: allowanceCompact(g.credited || 0) })));
      rows.append(row);
    }
  } catch {
    if (allowanceSpendRequest === request) {
      allowanceSpendRequest = null;
      rows.append(el("small", "allowance-note", t("Could not read credit charges")));
    }
  }
}
