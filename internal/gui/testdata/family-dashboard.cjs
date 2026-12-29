const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

function fixture() {
  const hour = 3600000, now = Date.UTC(2026,11,19,10), reset = now + 54*hour;
  const price = (input,output,cache) => ({input,output,cache,unpriced:0});
  const member = (name,model,amount) => ({
    name,at:now-120000,coverage:"complete",...amount,models:[{model,...amount}]
  });
  const members = [
    member("小林","claude-opus-4-6",price(10,32,4)),
    member("阿澄","gpt-5.4",price(7,16,2)),
    member("小禾","claude-sonnet-4-6",price(5,8,1))
  ];
  const intervals = [2,3,1,5,8,6,2,4,3,6,5,7,10,4,3,3].map((observedX,index) => ({
    start:now-(16-index)*hour, end:now-(15-index)*hour, observedX,
    explainedX:index===12 ? 3 : observedX, unknownX:index===12 ? 7 : 0,
    status:index===12 ? "review" : "ok",usd:(index===12 ? 3 : observedX)*1.25
  }));
  const pool = {
    name:"Claude & GPT",start:reset-168*hour,reset,read:now,used:60,estimate:141.67,atRead:85,
    total:price(22,56,7),members,coverage:"complete",
    observations:[4,7,8,14,19,25,26,27,28,36,42,45,47,52,54,60].map((used,index)=>({
      at:now-(15-index)*hour,used,usd:index===7 ? null : used*85/60
    })),
    history:[54,76,39,48].map((output,index)=>({
      start:reset-(index+2)*168*hour,end:reset-(index+1)*168*hour,...price(2,output,1)
    })),
    audit:{
      capacityX:120,observedX:72,explainedX:65,unknownX:7,status:"review",samples:16,
      members:members.map(({name},index)=>({name,estimatedX:[35,20,10][index]})),
      rates:[{model:"claude-opus-4-6",usdPerX:1.314,samples:8}],intervals,
      signals:[{kind:"gap",detail:"该时段的额度变化超过已上报用量。"}]
    }
  };
  const limited = {
    ...pool,name:"Gemini",used:0,atRead:null,observations:[],estimate:undefined,total:price(0,0,0),reason:"coverage",coverage:"partial",
    members:[{name:"小禾",at:0,coverage:"waiting",...price(0,0,0)}],history:[],
    audit:{status:"limited",samples:0}
  };
  const second = {
    ...pool,used:34.5,estimate:undefined,reason:"coverage",coverage:"partial",total:price(12,26,4),
    observations:[{at:now-7*hour,used:5,usd:null},{at:now-6*hour,used:12,usd:11},{at:now-hour,used:26,usd:28},{at:now,used:34.5,usd:42}],
    members:[member("阿澄","gpt-5.4",price(7,16,2)),{name:"阿远",at:now,coverage:"partial",...price(5,10,2),incomplete:true}],
    audit:{status:"learning",capacityX:80,samples:2}
  };
  return {revision:17,reports:[
    {group:"晴空家庭",now,pools:[pool,limited]},
    {group:"海风家庭",now,pools:[second]},
    {group:"山间小屋",now,pools:[],setup:"members"}
  ]};
}

async function dashboard(page,frame,snapshot) {
  const data = fixture();
  const template = fs.readFileSync(path.join(__dirname,"../family.html"),"utf8");
  const report = "**/api/artifacts/family", write = report+"/admin";
  const refresh = () => page.locator("#artView .art-refresh").click();
  const requests = [];
  await page.route(report,route=>route.fulfill({json:{html:template.replace("__REPORT__",()=>JSON.stringify(data).replaceAll("<","\\u003c"))}}));
  await page.route(write,route=>{
    const {request} = route.request().postDataJSON();
    requests.push(request);
    if (requests.length===1) return route.fulfill({json:{failed:true}});
    const pool = data.reports.find(item=>item.group===request.name)?.pools.find(item=>item.name===request.pool);
    if (!pool || request.action!=="capacity" || request.revision!==data.revision) return route.fulfill({status:400});
    pool.audit.capacityX = request.capacityX || undefined;
    return route.fulfill({json:{revision:++data.revision,families:data.reports.map(item=>item.group)}});
  });
  const family = name => frame.getByRole("region",{name,exact:true});
  const first = family("晴空家庭"), second = family("海风家庭");
  const button = (target,name) => target.getByRole("button",{name,exact:true});
  const fit = async () => {
    assert(await frame.locator("body").evaluate(body=>body.scrollWidth<=innerWidth));
    assert.deepEqual(await frame.locator("section,article,button,summary").evaluateAll(nodes=>nodes
      .filter(node=>node.scrollWidth>node.clientWidth+1).map(node=>node.className)),[]);
    assert.doesNotMatch(await frame.locator("body").innerText(),/NaN|Infinity|undefined|1970|contact-fixture/);
    const badSvgs = await frame.locator(".chart-stage svg, .heartbeat-svg, .mem-tl-stage svg").evaluateAll(svgs=>svgs.map(svg=>{
      const rect = svg.getBoundingClientRect();
      const vb = (svg.getAttribute("viewBox")||"").trim().split(/\s+/).map(Number);
      if (rect.width <= 0 || rect.height <= 0) return null;
      const par = svg.getAttribute("preserveAspectRatio");
      const ratio = (vb[2]/vb[3]) / (rect.width/rect.height);
      return (par === "none" || Math.abs(ratio - 1) > 0.04) ? {par, vb, w:rect.width, h:rect.height, ratio} : null;
    }).filter(Boolean));
    assert.deepEqual(badSvgs, []);
  };
  try {
    await refresh();
    await frame.locator(".exec-ribbon").waitFor();
    assert.equal(await page.locator("#artFrame").getAttribute("sandbox"),"allow-scripts");
    assert.equal(await frame.locator("section.family").count(),3);
    await family("山间小屋").getByText(/待添加成员|暂无成员/).first().waitFor();
    assert.match(await first.innerText(),/120×[\s\S]*48×/);
    assert.match(await first.innerText(),/35×/);
    assert.match(await second.innerText(),/≥ \$121\.74/);
    assert.match(await second.innerText(),/本地估算/);
    const trend = first.locator(".trend").first();
    await button(first,"额度走势").click();
    assert.match(await trend.innerText(),/官方已用比例/);
    const chart = trend.getByRole("slider");
    await chart.press("Home");
    assert.match(await chart.getAttribute("aria-valuetext"),/4%/);
    await chart.press("End");
    assert.match(await chart.getAttribute("aria-valuetext"),/60%/);
    await button(first,"累计金额").click();
    assert.match(await trend.innerText(),/累计已计价/);
    assert((await trend.locator("path").count())>=2);
    await button(first,"历史周账").click();
    assert.equal(await trend.getByRole("button",{name:/已计价/}).count(),4);
    await trend.getByRole("button",{name:/\$79\.00/}).focus();
    await frame.locator("#chartTipLayer").getByText(/已计价\s+\$79\.00/).waitFor();
    await button(first,"双轴").click();
    assert.match(await first.innerText(),/claude-opus-4-6/);
    assert.match(await second.innerText(),/未分类/);
    assert.doesNotMatch(await second.innerText(),/小林|35×/);
    await fit();
    await snapshot("admin");
    await page.setViewportSize({width:1440,height:1570});
    await snapshot("admin-all");
    await page.setViewportSize({width:1440,height:1000});
    await first.getByRole("button",{name:/反代一致性核查/}).click();
    await first.getByText(/该时段的额度变化/).waitFor();
    await first.getByText(/可能产生异常差额/).waitFor();
    assert.match(await first.innerText(),/1\.314/);
    await first.locator(".drawer-body").evaluate(element=>element.scrollIntoView());
    await snapshot("admin-audit");
    await first.getByRole("button",{name:/反代一致性核查/}).click();
    await frame.locator("header").evaluate(()=>window.scrollTo(0,0));
    const theme = await page.evaluate(()=>document.documentElement.dataset.theme);
    await page.evaluate(()=>document.documentElement.dataset.theme="dark");
    await page.emulateMedia({colorScheme:"dark"});
    await page.setViewportSize({width:1150,height:960});
    await fit();
    assert(await first.evaluate(node=>Number(getComputedStyle(node).backgroundColor.match(/\d+/)[0])<120));
    await snapshot("admin-dark");
    await page.setViewportSize({width:390,height:880});
    await fit();
    await snapshot("admin-dark-narrow");
    await page.evaluate(value=>{
      if (value) document.documentElement.dataset.theme = value;
      else delete document.documentElement.dataset.theme;
    },theme);
    await page.emulateMedia({colorScheme:"light"});
    assert(await first.evaluate(node=>Number(getComputedStyle(node).backgroundColor.match(/\d+/)[0])>200));
    await snapshot("admin-narrow");
    await first.getByRole("button",{name:/反代一致性核查/}).click();
    await first.locator(".drawer-body").evaluate(element=>element.scrollIntoView());
    await fit();
    assert(await first.getByRole("table",{name:"采样时段明细"}).evaluate(node=>node.parentElement.scrollWidth<=node.parentElement.clientWidth+1));
    await snapshot("admin-narrow-audit");
    await first.getByRole("button",{name:/反代一致性核查/}).click();
    await frame.locator("header").evaluate(()=>window.scrollTo(0,0));
    await page.setViewportSize({width:1440,height:1000});
    await button(first,"Gemini").click();
    assert.match(await first.innerText(),/待上报/);
    assert.doesNotMatch(await first.innerText(),/120×|0×|小林/);
    assert.match(await second.innerText(),/80×/);
    await snapshot("admin-single");
    const edit = () => button(first,"设置整窗倍数").click();
    await edit();
    const input = first.getByLabel("整窗倍数",{exact:true});
    const save = button(first,"保存");
    for (const invalid of ["","-1","10001"]) {
      await input.fill(invalid);
      assert(await save.isDisabled());
    }
    await input.fill("96.5");
    await snapshot("admin-edit");
    await save.click();
    await first.getByText(/保存失败/).waitFor();
    assert.equal(await input.inputValue(),"96.5");
    await save.click();
    await first.getByText("96.5×",{exact:true}).first().waitFor();
    assert.equal(await button(first,"Gemini").getAttribute("aria-pressed"),"true");
    assert.equal(await first.getByText("96.5×",{exact:true}).count(),2);
    await edit();
    await input.fill("0");
    await save.click();
    await first.getByText("96.5×",{exact:true}).first().waitFor({state:"hidden"});
    assert.equal(await button(first,"Gemini").getAttribute("aria-pressed"),"true");
    assert.deepEqual(requests.map(({action,name,pool,revision,capacityX})=>[action,name,pool,revision,capacityX]),[
      ["capacity","晴空家庭","Gemini",17,96.5],
      ["capacity","晴空家庭","Gemini",17,96.5],
      ["capacity","晴空家庭","Gemini",18,0]
    ]);
    assert.doesNotMatch(await first.innerText(),/96\.5×/);
    await button(first,"设置整窗倍数").click();
    assert.equal(await input.inputValue(),"");
    await input.fill("10000");
    assert(await save.isEnabled());
    await input.press("Escape");
    assert.equal(await input.count(),0);
    delete data.reports[0].pools[0].audit;
    data.reports[0].pools[0].used = null;
    data.reports[0].pools[0].members[0].models[0].model = "<img src=x>"+"long-name".repeat(18);
    const limited = data.reports[1].pools[0];
    limited.audit = {capacityX:null,status:"limited",observedX:null,explainedX:null,unknownX:null};
    limited.members = [limited.members[0],...["安宁","南希"].map(name=>({name,coverage:"exempt",at:0}))];
    limited.total = {input:7,output:16,cache:2,unpriced:0};
    limited.observations = limited.observations.map(row=>({...row,usd:row.usd===null ? null : row.usd*25/42}));
    limited.reason = undefined;
    limited.coverage = "complete";
    await refresh();
    await first.getByText(/long-name/).first().waitFor();
    assert.equal(await first.locator("img").count(),0);
    assert.doesNotMatch(await first.innerText(),/120×|48×|0×/);
    assert.doesNotMatch(await second.innerText(),/0×|\$0\.00/);
    assert.equal(await second.getByText(/免报/).count() >= 2, true);
    await second.evaluate(element=>element.scrollIntoView());
    await snapshot("admin-limited");
    await page.setViewportSize({width:360,height:820});
    await fit();
    await frame.getByLabel("家庭组",{exact:true}).selectOption("海风家庭");
    assert.equal(await first.count(),0);
    await button(frame,"成员").click();
    assert.match(await frame.getByRole("row").filter({hasText:"安宁"}).innerText(),/—/);
    await button(frame,"明细").click();
    await frame.getByRole("searchbox").fill("南希");
    assert.equal(await frame.locator("tbody tr").count(),1);
    await button(frame,"总览").click();
    await fit();
    delete data.revision;
    data.reports[0].pools[0].audit = {status:"ok",unknownX:0,samples:4};
    data.reports[0].pools[0].members[0].models = [];
    await refresh();
    await first.getByRole("button",{name:/反代一致性核查/}).click();
    await first.getByText("未见异常",{exact:true}).first().waitFor();
    assert(await button(first,"设置整窗倍数").isDisabled());
    assert.match(await first.innerText(),/0×/);
    data.reports = [];
    await refresh();
    await frame.getByText("还没有家庭组").waitFor();
    await snapshot("admin-empty");
  } finally {
    await page.unroute(report);
    await page.unroute(write);
    await page.setViewportSize({width:1440,height:1000});
  }
}

module.exports = {dashboard,fixture};

async function run() {
  const engine = process.env.BROWSER || "chromium";
  const browser = await require("playwright")[engine].launch();
  const folder = process.env.MAGPIE_FAMILY_SCREENSHOTS;
  try {
    const page = await browser.newPage({viewport:{width:1440,height:1000},locale:"zh-CN",colorScheme:"light"});
    const errors = [];
    page.on("pageerror",error=>errors.push(error.message));
    page.setDefaultTimeout(6000);
    await page.route("**/*",require("../tests/app-pages.cjs").server("zh"));
    await page.route("**/api/artifacts",route=>route.fulfill({json:{family:true,familyAdmin:true}}));
    await page.route("**/api/artifacts/family",route=>route.fulfill({json:{html:"<p>准备中</p>"}}),{times:1});
    await page.goto("http://magpie.test/?view=artifacts&locale=zh",{waitUntil:"domcontentloaded"});
    await page.locator('.art-row[data-id="builtin:family"]').click();
    const frame = page.frameLocator("#artFrame");
    await frame.getByText("准备中").waitFor();
    await dashboard(page,frame,async name=>{
      if (!folder) return;
      fs.mkdirSync(folder,{recursive:true});
      await page.screenshot({path:path.join(folder,engine+"-"+name+".png")});
    });
    assert.deepEqual(errors,[]);
    console.log(engine,"family dashboard passed");
  } finally {
    await browser.close();
  }
}

if (require.main===module) run().catch(error=>{ console.error(error); process.exitCode=1; });
