const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const {test} = require("node:test");
const {chromium, webkit} = require("playwright");

const minute = 60_000;
const hour = 60 * minute;
const now = Date.parse("2026-12-19T16:38:00+08:00");
const start = now - 112 * hour - 38 * minute;
const reset = start + 168 * hour;
const local = {server:"https://family.test", state:"sent", scope:{cli:true}, sent:now - 2 * minute, intervalSeconds:300, version:"0.3.4"};
const models = ["gemini-4-neon", "gemini-4-carbon", "claude-opus-5-5", "gemini-4-hydrogen"];
const usage = (pool, input, output, cache) => ({pool, input, output, cache, at:local.sent, unpriced:0, incomplete:false});
const report = {
  group:"晴空家庭", now, uploadAllowed:true,
  pools:[
    {name:"Gemini", reset, read:local.sent, used:37.25},
    {name:"Claude & GPT", reset:reset+12*hour, read:local.sent, used:82.5}
  ],
  members:[
    {name:"小林", you:true, usage:[usage("Gemini", 12.49, 15.81, 1.55), usage("Claude & GPT", 6.33, 5.66, 2)]},
    {name:"阿澄", usage:[usage("Gemini", 7.84, 6.35, 2.12), {...usage("Claude & GPT", 10.52, 3.75, .18), incomplete:true}]},
    {name:"子墨", usage:[usage("Gemini", 3.50, 1.35, 1)]},
    {name:"予安", viewOnly:true, usage:[]}
  ]
};
const bucket = (at, model, input, output, cache, requests) => ({at, model, input, output, cache, requests, usd:(input*2+output*12+cache*.2)/1e6});
const cycle = (buckets, partial=false) => ({pool:"Gemini", start, reset, partial, buckets});

function sample() {
  const personal = [cycle([]), {pool:"Claude & GPT", start:start+12*hour, reset:reset+12*hour, partial:true, buckets:[]}];
  for (let at=start; at<=now; at+=5*minute) {
    const index = (at-start)/(5*minute);
    const pool = index%7 === 0 ? 1 : 0;
    if (at < personal[pool].start || index%288 < 76 || index%11 < 4) continue;
    const count = Math.round((1 + Math.cos(index/9)) * (1 + Math.sin(index/48)) * 3);
    if (count) personal[pool].buckets.push(bucket(at, models[pool ? 2 : index%6 < 3 ? 0 : index%6 < 5 ? 1 : 3], count*712, count*215, count*(index%400+1289), count));
  }
  return {local, report, personal};
}

async function openPanel(context, engine, initial) {
  const browser = await (engine === "webkit" ? webkit : chromium).launch({headless:true});
  context.after(() => browser.close());
  const page = await browser.newPage({viewport:{width:1080, height:920}, colorScheme:"light", timezoneId:"Asia/Shanghai", offline:true});
  page.setDefaultTimeout(3500);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("request", request => errors.push(request.url()));
  context.after(() => assert.deepEqual(errors, []));
  await page.setContent(`<style>*{border:0;margin:0}iframe{width:100%;display:block}</style><iframe sandbox="allow-scripts"></iframe>`);
  await page.evaluate(({html, initial}) => {
    window.data = initial;
    window.actions = [];
    const panel = document.querySelector("iframe");
    addEventListener("message", event => {
      const {method, params, id} = event.data;
      if (method === "ui/notifications/size-changed") panel.height = params.height;
      if (method === "tools/call") actions.push(params);
      if (id == null) return;
      const result = method === "ui/initialize" ? {} : {structuredContent:window.data};
      panel.contentWindow.postMessage({jsonrpc:"2.0", id, result}, "*");
    });
    panel.srcdoc = html;
  }, {html:await fs.readFile(path.join(__dirname, "panel.html"), "utf8"), initial});
  const frame = page.frameLocator("iframe");
  const find = selector => frame.locator(selector);
  const button = name => frame.getByRole("button", {name, exact:true});
  const next = data => page.evaluate(data => window.data = data, data);
  const refresh = async data => {
    await next(data);
    await find("#refresh").click();
    await find("#refresh:enabled").waitFor();
  };
  async function capture(name, width, colorScheme) {
    await page.setViewportSize({width, height:920});
    await page.emulateMedia({colorScheme});
    const size = await find("body").evaluate(async body => {
      await document.fonts.ready;
      await new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)));
      return [body.scrollWidth, body.clientWidth];
    });
    assert.equal(size[0], size[1], `${name} at ${width}px fits without horizontal scrolling`);
    assert.deepEqual(errors, []);
    if (process.env.ARTIFACT_DIR) {
      await fs.mkdir(process.env.ARTIFACT_DIR, {recursive:true});
      await page.locator("iframe").screenshot({path:path.join(process.env.ARTIFACT_DIR, `${engine}-${name}.png`)});
    }
  }
  await find("#state").filter({hasNotText:/正在/}).waitFor({state:"attached"});
  return {page, find, button, next, refresh, capture};
}

for (const engine of process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"]) {
  test(`${engine} personal totals, five-minute buckets, filters and gaps`, async context => {
    const current = now - 3*minute;
    const personal = [cycle([
      bucket(start-1, "old", 8000, 1, 1, 1),
      bucket(start, models[0], 10, 20, 30, 4),
      bucket(now-73*minute, models[0], 11, 21, 31, 5),
      bucket(current, models[0], 12, 22, 32, 6),
      bucket(current, models[1], 13, 23, 33, 7),
      bucket(now+1, "future", 8000, 1, 1, 1),
      bucket(reset, "next", 8000, 1, 1, 1)
    ], true)];
    const data = {local, report, personal};
    const {find, button, refresh, capture} = await openPanel(context, engine, data);
    assert.match(await find("main").innerText(), /我的用量/, "shows personal usage in the panel");
    const totals = () => find("#totals strong").allInnerTexts();
    assert.deepEqual(await totals(), ["258","46","86","126","22"]);
    assert.match(await find("#personal").innerText(), /部分覆盖/);
    await button("1 小时").click();
    assert.deepEqual(await totals(), ["135","25","45","65","13"]);
    const last = find("#bars > :last-child");
    await last.hover();
    const tip = find('[role="tooltip"]');
    await tip.waitFor();
    assert.match(await tip.innerText(), /16:35/);
    for (const exact of ["135","25","45","65","13", models[0], models[1]]) assert.ok((await tip.innerText()).includes(exact));
    await find("#bars > :first-child").hover();
    assert.match(await tip.innerText(), /无记录/);
    await find("#bars").press("End");
    assert.match(await tip.innerText(), /16:35/);
    await find("#bars").press("Escape");
    assert.ok(await tip.isHidden());
    await find("#models button").filter({hasText:models[0]}).click();
    assert.deepEqual(await totals(), ["66","12","22","32","6"]);
    assert.equal(await button("清除模型筛选").innerText(), models[0]);
    await button("请求数").click();
    await refresh(data);
    assert.deepEqual(await totals(), ["66","12","22","32","6"]);
    await button("清除模型筛选").click();
    assert.deepEqual(await totals(), ["135","25","45","65","13"]);
    await button("6 小时").click();
    assert.deepEqual(await totals(), ["198","36","66","96","18"]);
    await refresh({...data, personal:[cycle([personal[0].buckets[1]])]});
    assert.match(await find("#personal").innerText(), /所选时段/);
    await button("本周期").click();
    assert.deepEqual(await totals(), ["60","10","20","30","4"]);
    await capture("sparse", 320, "light");
  });

  test(`${engine} family quotas, pool selection, chart and responsive layouts`, async context => {
    const data = sample();
    const {find, button, capture, refresh} = await openPanel(context, engine, data);
    assert.match(await find("#pools").innerText(), /62.75%/);
    assert.match(await find("#pools").innerText(), /17.5%/);
    assert.match(await find("#members").innerText(), /\$43.84/);
    assert.match(await find("#members").innerText(), /无需上报/);
    assert.match(await find("header").innerText(), /每 5 分钟自动同步/);
    await capture("desktop", 1080, "light");
    await find("#models button").first().hover();
    assert.ok(await find("#bars .dim").count());
    await find("#group").hover();
    assert.equal(await find("#bars .dim").count(), 0);
    await capture("sidebar", 360, "dark");
    await button("24 小时").click();
    await button("按类型").click();
    await capture("types", 420, "light");
    await find("#bars > :has(i)").first().hover();
    assert.match(await find("#tip").innerText(), /非缓存输入.*输出含思考.*缓存读取/s);
    await button("Gemini").click();
    assert.doesNotMatch(await find("#models").innerText(), /claude/);
    await button("请求数").click();
    await capture("requests", 280, "dark");
    await find("#models button").first().click();
    await capture("filtered", 320, "light");
    await button("清除模型筛选").click();
    await button("全部").click();
    await button("按模型").click();
    await capture("wide", 930, "dark");
    await find("#bars > :has(i)").nth(2).hover();
    await find('[role=tooltip]').waitFor();
    assert.match(await find('[role=tooltip]').innerText(), /Token/);
    await capture("hover", 930, "dark");
    await refresh({local, report, limits:{Gemini:{reset, estimate:100, capacityX:20}}});
    assert.match(await find("#pools").innerText(), /整窗 20×/);
    assert.match(await find("#pools").innerText(), /剩余 12.55×/);
    assert.match(await find("#pools").innerText(), /\$100\.00/);
    assert.match(await find("#pools").innerText(), /\$62\.75/);
    await refresh({local, report, limits:{Gemini:{reset, capacityX:20}}});
    assert.match(await find("#pools").innerText(), /本地估算/);
    assert.match(await find("#pools").innerText(), /\$80\.13/);
    assert.match(await find("#pools").innerText(), /\$50\.28/);
    await refresh({local, report});
    assert.match(await find("#pools").innerText(), /本地估算/);
    await refresh({local, report, limits:{Gemini:{reset:reset-1, estimate:100, capacityX:20}}});
    assert.doesNotMatch(await find(".pool").first().innerText(), /整窗|约余/);
  });

  test(`${engine} pools start independently and honor host theme and read-only membership`, async context => {
    const second = {...cycle([]), pool:"Claude & GPT", start:start+12*hour, reset:reset+12*hour};
    second.buckets = [
      bucket(start, models[2], 9999, 0, 0, 1),
      bucket(second.start, models[2], 2, 3, 4, 2)
    ];
    const data = {
      local:{...local,state:"view-only",scope:{}},
      report:{...report,uploadAllowed:false},
      personal:[cycle([bucket(start, models[0], 1, 2, 3, 1)]),second]
    };
    const {page, find, button, refresh, capture} = await openPanel(context, engine, data);
    assert.match(await find("header").innerText(), /仅查看/);
    const total = () => find("#totals strong").first().innerText();
    assert.equal(await total(), "15");
    await button("Claude & GPT").click();
    assert.equal(await total(), "9");
    await button("Gemini").click();
    assert.equal(await total(), "6");
    await button("全部").click();
    await page.evaluate(() => {
      document.querySelector("iframe").contentWindow.postMessage({
        jsonrpc:"2.0",method:"ui/notifications/host-context-changed",params:{theme:"dark"}
      }, "*");
    });
    await find("html[style*='dark']").waitFor({state:"attached"});
    const expired = {...report.pools[1],reset:now,estimate:90};
    await refresh({...data,report:{...data.report,pools:[expired],members:[{name:"小林",usage:[{...usage("Gemini",0,0,0),unpriced:1}]}]}});
    assert.doesNotMatch(await find("#family").innerText(), /17\.5%|\$90|\$0\.00/);
    await capture("read-only", 390, "light");
  });

  test(`${engine} absent, incomplete and expired data never invent usage`, async context => {
    const {find, refresh, capture} = await openPanel(context, engine, {local, report});
    assert.match(await find("#personal").innerText(), /暂无/);
    assert.equal(await find("#bars > *").count(), 0);
    const missing = {...report, pools:[{name:"Gemini", reset}], members:[
      {name:"<img src=x>", usage:[{pool:"Gemini", at:now, input:9, unpriced:2}]},
      {name:"很长的昵称".repeat(8), usage:null}
    ]};
    await refresh({local, report:missing, personal:[cycle([{at:now, model:"bad", input:1, requests:1}]), {...cycle([]), reset:now}]});
    assert.doesNotMatch(await find("main").innerText(), /NaN|\$0\.00|100%|Invalid Date/);
    assert.equal(await find("#members img").count(), 0);
    assert.equal(await find("#totals strong:visible").count(), 0);
    await capture("empty", 320, "light");
    await refresh({local, report:missing, personal:[{...cycle([bucket(now-5*minute,"previous",1,2,3,4)]),reset:now}]});
    assert.doesNotMatch(await find("main").innerText(), /previous/);
    await refresh({local, reportState:"identity"});
    assert.ok(await find("#setup").isVisible());
    assert.ok(await find("#personal").isHidden());
    assert.ok(await find("#members").isHidden());
  });

  test(`${engine} join starts through the host, refresh is read-only, leave requires consent`, async context => {
    const off = {local:{state:"off"}};
    const {page, find, next, capture} = await openPanel(context, engine, off);
    const invite = "https://family.test/#" + "c".repeat(80);
    await find("#invite").fill(invite);
    assert.equal(await find("#address").innerText(), "服务地址 https://family.test/");
    await capture("join", 360, "light");
    await next(sample());
    await find("#join").click();
    await find("#membership").waitFor();
    assert.equal(await find("#invite").inputValue(), "");
    await find("#refresh").click();
    await find("#leave").click();
    await find("#leaveNo").click();
    assert.ok(await find("#leaveConfirm").isHidden());
    await find("#leave").click();
    await next(off);
    await find("#leaveYes").click();
    await find("#setup").waitFor();
    assert.ok(await find("#personal").isHidden());
    await next({local:{state:"invite"}});
    await find("#invite").fill("invalid");
    await find("#invite").press("Enter");
    await find("#state").filter({hasText:"邀请无效"}).waitFor();
    assert.equal(await find("#invite").inputValue(), "");
    const actions = await page.evaluate(() => window.actions);
    assert.ok(actions.every(action => action.name === "family_panel_action"));
    assert.deepEqual(actions.map(action => action.arguments), [{op:"status"}, {op:"join",invite}, {op:"status"}, {op:"leave",consent:true}, {op:"join",invite:"invalid"}]);
  });
}
