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
  return { unit, batches, count: [...batches.values()].reduce((a, b) => a + b, 0) };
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
  if (/^(5\s*(h|hours?)|five hours)$/i.test(w.name)) return 18000;
  if (/^(7\s*(d|days?)|weekly|week)$/i.test(w.name)) return 604800;
  return 0;
}

function allowanceLimits(q, now) {
  const pools = new Map(), seen = new Set();
  for (const w of q.windows || []) {
    if (w.text || w.lane || w.unlimited || w.modelsOff || !Number.isFinite(w.used) ||
        w.aside && !isPool(w) || w.balance != null) continue;
    const reset = allowanceReset(q, w, now);
    if (reset && reset <= now) continue;
    const scope = w.pool ? "pool:" + w.pool : w.family ? "family:" + w.family : w.modelScope ? "models:" + w.modelScope : "";
    // Detail rows for pool members describe the same window; the pool's
    // own readings take precedence when both describe the same period.
    const duration = allowanceDuration(w);
    if (w.pool && w.family && q.windows.some((v) => isPool(v) && v.pool === w.pool && allowanceDuration(v) === duration)) continue;
    const key = JSON.stringify([scope, w.modelScope, scope && duration && !w.group ? duration : w.name, w.unit, duration, reset]);
    if (seen.has(key)) continue;
    seen.add(key);
    if (!pools.has(scope)) pools.set(scope, []);
    const left = allowanceLeft(w);
    const cost = w.holds?.priced && allowancePositive(w.holds.cost) ? w.holds.cost * left : null;
    pools.get(scope).push({ w, left, cost, duration, reset });
  }
  return pools;
}

function allowanceSubscription(q, now) {
  if (q.error) return null;
  const pools = allowanceLimits(q, now);
  if (![...pools.values()].some((rows) => rows.some((r) => r.cost != null || r.duration === 604800))) return null;
  const groups = [];
  const globallyDry = pools.get("")?.some((r) => !r.left || r.w.heldBy);
  for (const [scope, rows] of pools) {
    const week = rows.find((r) => r.duration === 604800), burst = rows.find((r) => r.duration === 18000);
    const dry = globallyDry || rows.some((r) => !r.left || r.w.heldBy);
    // Value the weekly capacity if available. A short-window estimate
    // measures a different amount of work and cannot price the whole week.
    const capacity = (week || rows.find((r) => r.cost != null))?.cost ?? null;
    groups.push({ scope, rows, week, burst, spendable: dry ? 0 : capacity });
  }
  return groups;
}

function allowanceTrack(fraction, overlay) {
  const track = el("div", "allowance-track");
  const main = el("span", "allowance-track-main");
  main.style.width = `${fraction * 100}%`;
  track.append(main);
  if (overlay != null) {
    const short = el("span", "allowance-track-short");
    short.style.width = `${overlay * 100}%`;
    track.append(short);
  }
  track.setAttribute("aria-hidden", "true");
  return track;
}

function allowanceLine(label, value, cls = "") {
  const line = el("div", "allowance-line " + cls);
  line.append(el("span", "", label), el("strong", "allowance-value", value));
  return line;
}

function allowanceLimitView(group) {
  const section = el("div", "allowance-limit");
  const scope = group.rows[0].w.pool || group.rows[0].w.family;
  if (scope) section.append(el("strong", "", scope));
  if (group.week) section.append(allowanceTrack(group.week.left, group.burst?.left));
  for (const { w, left, cost, reset } of group.rows) {
    const percent = allowancePercent(left);
    const label = winName(w);
    const value = cost != null ? `${percent} · ${cost > 0 ? "≈" : ""}${allowanceAmount(cost, "usd")}` : percent;
    const line = allowanceLine(label, value, "allowance-window");
    line.dataset.window = w.name;
    if (reset) {
      const time = new Date(reset);
      const caption = el("time", "", t("Resets {date}", { date: time.toLocaleString(intlLang(), { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }) }));
      caption.dateTime = time.toISOString();
      line.append(caption);
    }
    section.append(line);
  }
  return section;
}

const allowanceExpiryOrder = (a, b) => a === b ? 0 : typeof a === "bigint" ? (typeof b === "bigint" && a > b ? 1 : -1) :
  typeof b === "bigint" ? 1 : a === "permanent" ? -1 : 1;

function allowanceExpiryView(batches, unit, now) {
  const total = [...batches.values()].reduce((a, b) => a + b, 0);
  if (!total) return [];
  const byBand = new Map();
  for (const [key, n] of batches) {
    // A dated grant beyond the one-year scale still expires; keep it in
    // the time-based tier and give it its actual date in the breakdown.
    const band = allowanceBand(key, now);
    allowanceAdd(byBand, band === -1 ? 3 : band, n);
  }
  const legend = el("div", "allowance-legend");
  for (const [band, n] of [...byBand].sort(([a], [b]) => a - b)) {
    if (n < .005 && 100 * n / total < .005) continue;
    const row = allowanceLine(t(allowanceTerms[band]), `${allowanceAmount(n, unit)} · ${allowancePercent(n / total)}`);
    row.dataset.band = band;
    if (band === 3 && [...batches.keys()].some((key) => typeof key === "bigint" && allowanceDaysTo(key, now) > 365)) {
      row.firstChild.textContent = t("Dated expiry");
    }
    legend.append(row);
  }
  const dates = [...batches].filter(([key]) => typeof key === "bigint").sort(([a], [b]) => allowanceExpiryOrder(a, b));
  const expiry = el("details", "allowance-expiry");
  expiry.append(el("summary", "", t("Expiry breakdown")));
  for (const [key, n] of [...batches].sort(([a], [b]) => allowanceExpiryOrder(a, b))) {
    if (n < .005 && 100 * n / total < .005) continue;
    const instant = typeof key === "bigint" ? new Date(Number(key / 1000000n)) : null;
    const label = instant ? instant.toLocaleString(intlLang()) : t(allowanceTerms[allowanceBand(key, now)]);
    const line = allowanceLine(label, allowanceAmount(n, unit));
    if (instant) {
      const time = el("time", "", label);
      const fraction = String(key % 1000000000n).padStart(9, "0");
      time.dateTime = instant.toISOString().replace(/\.\d+Z$/, "." + fraction + "Z");
      time.title = time.dateTime;
      line.firstChild.replaceWith(time);
    }
    line.dataset.expiry = key;
    expiry.append(line);
  }
  return [legend, allowanceDecay(dates, total, batches.get("unknown") || 0, now), expiry];
}

function allowanceDecay(dates, total, unknown, now) {
  const graph = el("div", "allowance-decay");
  const ns = "http://www.w3.org/2000/svg", width = 300, floor = 68;
  const chart = document.createElementNS(ns, "svg"), start = 38, endX = 290;
  chart.setAttribute("viewBox", `0 0 ${width} 88`);
  chart.setAttribute("role", "img");
  chart.setAttribute("aria-label", t("Projected balance from known expiry dates"));
  graph.append(chart);
  const draw = (tag, attrs, text) => {
    const node = document.createElementNS(ns, tag);
    for (const [name, value] of Object.entries(attrs)) node.setAttribute(name, value);
    if (text != null) node.textContent = text;
    chart.append(node);
    return node;
  };
  const days = (at) => allowanceDaysTo(at, now);
  const end = Math.max(32, (dates.length ? days(dates.at(-1)[0]) : 0) * 1.08);
  const x = (d) => start + (endX - start) * Math.log1p(d) / Math.log1p(end);
  const y = (n) => floor - 62 * Math.max(0, n) / total;
  for (const n of [total, total / 2, 0]) {
    const at = y(n);
    draw("path", { d: `M${start} ${at}H${endX}`, class: "allowance-axis" });
    draw("text", { x: start - 4, y: at + 3, "text-anchor": "end" }, allowanceCompact(n));
  }
  let lastLabel = -Infinity;
  for (const day of [0, 1, 2, 4, 8, 16, 31]) {
    const at = x(day);
    if (at - lastLabel < 25) continue;
    lastLabel = at;
    draw("text", { x: at, y: 82, "text-anchor": "middle" }, day ? t("{n}d", { n: day }) : "0");
  }
  let balance = total - unknown, path = `M${start} ${y(balance)}`;
  for (const [date, n] of dates) {
    const at = x(days(date));
    path += `H${at}V${y(balance -= n)}`;
  }
  path += `H${endX}`;
  if (dates.length) draw("path", { d: path + `V${floor}H${start}Z`, class: "allowance-decay-area" });
  if (total > unknown) draw("path", { d: path, class: "allowance-decay-line" });
  if (unknown) {
    draw("circle", { cx: start, cy: y(total), r: 3, class: "allowance-decay-unknown" });
    graph.append(el("small", "", t("Unknown expiry is included in today's balance only")));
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

function allowanceCreditView(wallets, now) {
  const { count, usd, unpriced } = allowanceWalletTotal(wallets);
  const requested = kept("allowanceUnit", "usd"), reference = allowanceReference();
  const convert = !unpriced && usd != null && requested !== "credits" && (requested !== "tokens" || reference);
  const unit = convert ? requested : "credits";
  const factor = unit === "tokens" ? 1e6 / reference.usdPerMillion : 1;
  const batches = new Map();
  for (const wallet of wallets) {
    const rate = unit === "credits" ? 1 : (wallet.usdPerCredit || 0) * factor;
    for (const [key, n] of wallet.batches) allowanceAdd(batches, key, n * rate);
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
  if (amount > 0) parts.push(...allowanceExpiryView(batches, unit, now));
  return parts;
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

function renderAllowanceCard(card, subs, wallets, now) {
  const credits = subs.map((q) => wallets.get(q)).filter(Boolean);
  const groups = subs.flatMap((q) => (allowanceSubscription(q, now) || []).map((group) => ({ q, group })));
  const cash = subs.map((q) => allowanceCash(q, now)).filter((n) => n != null);
  if (!credits.length && !groups.length && !cash.length && !subs.some((q) => q.checkinBy || q.checkins)) return;
  card.classList.add("allowance-card");
  const summary = el("div", "allowance-summary");
  if (credits.length) summary.append(...allowanceCreditView(credits, now));
  if (cash.length) summary.append(allowanceLine(t("Remaining allowance"), allowanceAmount(cash.reduce((a, b) => a + b, 0), "usd"), "allowance-lead"));
  if (groups.length) {
    const known = groups.filter(({ group }) => group.spendable != null);
    const total = known.reduce((sum, { group }) => sum + group.spendable, 0);
    if (known.length) {
      summary.append(allowanceLine(t("Spendable subscription value"), (total > 0 ? "≈" : "") + allowanceAmount(total, "usd"), "allowance-lead allowance-spendable"));
      if (known.length !== groups.length) summary.append(el("small", "allowance-note", t("Some limits have no valuation")));
    }
    for (const { q, group } of groups) {
      const part = allowanceLimitView(group);
      if (subs.length > 1 && q.user) {
        const who = el("div", "allowance-account-name");
        who.append(...quotaWho(q));
        part.prepend(who);
      }
      summary.append(part);
    }
  }
  if (summary.childElementCount) card.append(summary);
  const combined = new Map();
  for (const { q, group } of groups) {
    if (!group.week || !group.burst) continue;
    if (!combined.has(q)) combined.set(q, new Set());
    combined.get(q).add(group.week.w);
    combined.get(q).add(group.burst.w);
  }
  return combined;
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

// The quota view and direction controls belong to the Usage page.
function renderAllowanceControls(cards) {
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
const allowanceReference = () => allowanceReferences?.find((r) => r.model === kept("allowanceReference", "")) || allowanceReferences?.[0];
const allowancePrice = (n) => n == null ? "—" : "$" + allowanceNumber(n, 7);

function allowanceReadComparison() {
  if (!allowanceReferenceRead) {
    allowanceReferenceRead = api("usage/credit-equivalence").then((r) => {
      allowanceReferences = (r?.references || []).filter((ref) => allowancePositive(ref.usdPerMillion));
      if (kept("allowanceUnit", "") === "tokens") renderQuotas();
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

function allowanceModelDetails(id, reference, walletCards) {
  const details = el("details", "allowance-model-details");
  const body = el("div", "allowance-model-list");
  details.open = allowanceOpenModels.has(id);
  details.append(el("summary", "", t("Model prices")), body);
  const load = async () => {
    if (body.childElementCount) return;
    // A provider can have several rates. Get the converted prices for each
    // account with its own sample, so the expanded prices keep that scope.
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
        const converted = q || model.creditMultiplier === 0 ? model.usdPerMillion : null;
        const shown = converted == null ? "—" : t("{price} / 1M tokens", { price: allowancePrice(converted) });
        const relative = reference && converted != null ? ` · ${allowanceNumber(converted / reference.usdPerMillion, 3)}×` : "";
        body.append(allowanceLine(model.model, `${allowanceNumber(model.creditMultiplier, 3)}× · ${shown}${relative}`));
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
    if (p.id && !p.off) byProvider.set(p.id, { name: p.name || p.id, cards: [] });
  }
  const disabled = new Set((providers?.providers || allowanceProviders || []).filter((p) => p.off).map((p) => p.id));
  for (const q of cards) {
    if (!q.provider || disabled.has(q.provider)) continue;
    if (!byProvider.has(q.provider)) byProvider.set(q.provider, { name: quotaName(q), cards: [] });
    byProvider.get(q.provider).cards.push(q);
  }
  const unit = kept("allowanceUnit", "credits"), reference = allowanceReference();
  const title = el("h3", "", t("Normalized allowance comparison"));
  const units = el("div", "allowance-units");
  for (const [id, label] of [["credits", "Credits"], ["tokens", "Tokens"], ["usd", "USD"]]) {
    const button = el("button", "text", t(label));
    button.type = "button";
    button.setAttribute("aria-pressed", String(unit === id));
    button.onclick = () => {
      keep("allowanceUnit", id);
      renderQuotas();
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
    const limits = p.cards.flatMap((q) => allowanceSubscription(q, now) || []);
    const spendable = limits.map((g) => g.spendable).filter((n) => n != null);
    const unknown = p.cards.some((q) => q.error) || total.unpriced || spendable.length < limits.length;
    const values = [...cash, ...spendable];
    if (total.usd != null && wallets.length) values.push(total.usd);
    const usd = values.length ? values.reduce((a, b) => a + b, 0) : unknown ? null : 0;
    const amount = unit === "credits" ? total.count : unit === "usd" ? usd : usd === 0 ? 0 : usd != null && factor != null ? usd * factor : null;
    return { id, p, wallets, amount, rate, factor, partial: unknown && values.length > 0 };
  });
  const max = rows.reduce((n, row) => Math.max(n, row.amount || 0), 0);
  const body = table.createTBody();
  for (const { id, p, wallets, amount, rate, factor, partial } of rows) {
    const tr = body.insertRow();
    tr.dataset.provider = id;
    const name = el("th", "", p.name);
    name.scope = "row";
    if (wallets.length) name.append(allowanceModelDetails(id, reference, p.cards));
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
