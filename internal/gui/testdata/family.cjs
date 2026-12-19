const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const playwright = require("playwright");
const [base, scenario] = process.argv.slice(2);
const engine = process.env.BROWSER || "chromium";
const folder = process.env.MAGPIE_FAMILY_SCREENSHOTS;

async function run() {
  const browser = await playwright[engine].launch({ headless: true });
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, locale: "zh-CN", reducedMotion: "reduce" });
    const {cookie, invite, server} = JSON.parse(fs.readFileSync(0, "utf8"));
    await context.addCookies([{ name: "magpie_web_" + new URL(base).port, value: cookie, url: base, httpOnly: true }]);
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    page.setDefaultNavigationTimeout(30000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", msg => {
      if (msg.type() === "error" && /Content Security Policy|family\.html|srcdoc/i.test(msg.text())) errors.push(msg.text());
    });
    const onboarding = page.locator("body:not(:has(dialog[open])) #modal:not([hidden]) .uf-sheet");
    await page.addLocatorHandler(onboarding, () => onboarding.locator(".bar button:not(.primary)").click());
    await page.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    await page.goto(base + "/?view=artifacts&locale=zh" + (scenario === "join" ? "&family=setup" : ""), {waitUntil:"domcontentloaded"});
    const snapshot = async name => {
      if (!folder) return;
      fs.mkdirSync(folder, { recursive:true });
      await page.screenshot({ path: path.join(folder, engine + "-" + name + ".png") });
    };
    if (scenario === "desk") {
      const desk = page.locator("#familyDesk");
      const click = name => desk.getByRole("button",{name,exact:true}).click();
      const fill = (name,value) => desk.locator(`[name=${name}]`).fill(value);
      await page.locator("#familyOffice").click();
      await fill("server",server);
      await fill("key",invite);
      await click("连接管理服务");
      await desk.locator(".fd-body:not([inert]) .fd-add:enabled").waitFor();
      assert.equal(await desk.locator(".fd-totals strong").first().innerText(),"0");
      assert(await desk.locator(".fd-policy").isHidden());
      await click("客户视图");
      await click("新增客户");
      await fill("email","unassigned@example.invalid");
      await fill("salutation","小林");
      await fill("contact","contact-fixture");
      await fill("product","仅网页");
      await fill("price","10");
      await click("保存");
      const unassigned = desk.getByRole("row").filter({hasText:"unassigned@example.invalid"});
      await unassigned.getByText("未分组").first().waitFor();
      await unassigned.getByText("contact-fixture").waitFor();
      await click("新建家庭");
      await fill("group","晴空家庭");
      await click("创建家庭组");
      await desk.locator(".fd-body:not([inert]) .fd-add:enabled").waitFor();
      for (const [email,source,price] of [["join","闲鱼","99.90"],["second","微信","120"],["third","小红书","109"]]) {
        await click("新增客户");
        await fill("email",email+"@example.invalid");
        await fill("source",source);
        await fill("product","AGY 家庭组");
        await fill("price",price);
        await click("保存");
        await desk.getByText(email+"@example.invalid").first().waitFor();
      }
      await desk.locator("input[type=search]").fill("闲鱼");
      await click("登记续费");
      await fill("price","88");
      await click("保存");
      await desk.getByText(/2 笔订单/).waitFor();
      await click("订单视图");
      await desk.locator("input[type=search]").fill("join@example.invalid");
      assert.equal(await desk.locator("tbody tr").count(),2);
      await desk.locator(".fd-order-sort").selectOption("priceLow");
      assert.match(await desk.locator("tbody tr").first().innerText(),/¥88.00/);
      await desk.locator(".fd-order-group").selectOption("product");
      await desk.locator(".fd-group-row").getByText("AGY 家庭组 · 2 笔",{exact:true}).waitFor();
      assert.equal(await desk.getByRole("columnheader",{name:"授权 / 插件"}).count(),0);
      await click("客户视图");
      await click("新建家庭");
      await fill("group","海风家庭");
      await click("创建家庭组");
      await desk.locator(".fd-body:not([inert]) .fd-add:enabled").waitFor();
      await click("关闭");
      await page.locator('.art-row[data-id="builtin:family"]').click();
      const frame = page.frameLocator("#artFrame");
      await frame.getByRole("heading",{name:"晴空家庭",exact:true}).waitFor();
      await frame.getByRole("heading",{name:"海风家庭",exact:true}).waitFor();
      await frame.getByLabel("家庭组").selectOption("海风家庭");
      assert.equal(await frame.getByRole("heading",{name:"晴空家庭",exact:true}).count(),0);
      assert.equal(await frame.getByText("contact-fixture").count(),0);
      await page.locator("#familyMemberSettings").click();
      const interval = desk.locator(".fd-interval");
      const autoUpgrade = desk.locator(".fd-auto-upgrade");
      await interval.waitFor();
      assert.equal(await interval.inputValue(),"5");
      assert(await autoUpgrade.isChecked());
      await interval.fill("2");
      await autoUpgrade.uncheck();
      await desk.locator(".fd-save-policy").click();
      await desk.locator(".fd-body:not([inert]) .fd-save-policy").waitFor();
      await desk.locator(".fd-refresh").click();
      await desk.locator(".fd-body:not([inert]) .fd-save-policy").waitFor();
      assert.equal(await interval.inputValue(),"2");
      assert(!await autoUpgrade.isChecked());
      await desk.getByRole("row").filter({hasText:"join@example.invalid"}).getByRole("button",{name:"邀请",exact:true}).click();
      await click("已核验，生成邀请");
      await desk.locator(".fd-code").waitFor();
      const code = await desk.locator(".fd-code").inputValue();
      assert(code.startsWith(server+"#"));
      await click("关闭");
      await page.locator("#artView .art-back").click();
      const shellDialog = page.locator("#modal:not([hidden])");
      if (await shellDialog.isVisible()) {
        await page.keyboard.press("Escape");
        await shellDialog.waitFor({state:"hidden",timeout:3000}).catch(async () => {
          throw new Error(`Unexpected app dialog: ${await shellDialog.innerText()}`);
        });
      }
      const join = page.locator("#artFamily");
      await join.locator(":scope > summary").click();
      await join.locator("[type=password]").fill(code);
      assert.equal(await join.locator("[type=url]").inputValue(),server);
      await join.locator("[name=consent]").check();
      await join.locator("[type=submit]").click();
      await join.getByText(/已开启上报/).waitFor();
      await page.waitForLoadState("networkidle");
      await page.reload({waitUntil:"domcontentloaded"});
      await page.locator("#familyOffice").click();
      await desk.getByText("¥426.90").waitFor();
      await snapshot("customers");
      await click("关闭");
      await page.locator('.art-row[data-id="builtin:family"]').click();
      await page.locator("#familyMemberSettings").click();
      await desk.getByText("已授权").waitFor();
      await click("撤销");
      await click("确认撤销");
      await desk.getByText("已授权").waitFor({state:"hidden"});
      await page.setViewportSize({width:390,height:880});
      await click("关闭");
      await page.locator("#familyOffice").click();
      await click("新增客户");
      await snapshot("customer-mobile");
      assert(await desk.evaluate(node => node.scrollWidth <= node.clientWidth + 1));
      assert.deepEqual(errors,[]);
      console.log(engine+" customer desk passed");
      return;
    }
    if (scenario === "join") {
      const join = page.locator("#artFamily");
      await join.getByText(/已检测到 AGY 登录/).waitFor();
      assert(await join.evaluate(node => node.open));
      assert(await join.locator("[name=tray]").isHidden());
      assert(!await join.locator("[name=consent]").isChecked());
      await snapshot("setup");
      const submit = async () => {
        await join.locator('[type=password]').fill(server + "#" + invite);
        assert.equal(await join.locator('[type=url]').inputValue(), server);
        assert(!await join.locator("[name=consent]").isChecked());
        await join.locator("[name=consent]").check();
        await join.locator("[type=submit]").click();
        assert.equal(await join.locator('[type=password]').inputValue(), "");
        assert(!page.url().includes(invite) && !(await page.content()).includes(invite));
      };
      await submit();
      await join.getByText(/已开启上报/).waitFor();
      await join.locator("[data-action=renew]").waitFor();
      await page.setViewportSize({width:390,height:880});
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      await snapshot("joined");
      await join.locator("[data-action=renew]").click();
      await submit();
      await join.getByText(/请检查服务地址/).waitFor();
      await join.locator('[data-action="sync"]').click();
      await join.locator("#familyProgress").filter({hasText:/请检查当前 AGY 账号/}).waitFor();
      await join.locator("#artFamilyManage summary").click();
      await join.locator('[data-action="stop"]').click();
      await join.getByText(/本机已停止上报/).waitFor();
      assert(await join.locator("#artFamilyManage").isHidden());
      await snapshot("stopped");
      assert.deepEqual(errors,[]);
      console.log(engine, "join, replay, missing account and stop passed");
      return;
    }
    const row = page.locator('.art-row[data-id="builtin:family"]');
    await row.click();
    assert.equal(await page.locator("#artView .art-ext, #artView .art-copy, #artView .art-viewmore").count(), 0);
    const frame = page.frameLocator("#artFrame");
    assert.equal(await page.locator("#artFrame").getAttribute("sandbox"), "allow-scripts");
    const fit = async () => {
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      assert(await frame.locator("body").evaluate(body => body.scrollWidth <= innerWidth));
      assert(!/NaN|Infinity|今天|近 7 天|近 30 天|5 小时/.test(await frame.locator("body").innerText()));
    };
    const bars = async expected => {
      const rows = await frame.locator(".person .track").evaluateAll(nodes => nodes.map(node => {
        const legend = node.parentNode.querySelectorAll(".breakdown small");
        return [...node.children].map((part,index) => ({
          fraction: part.getBoundingClientRect().width/node.getBoundingClientRect().width,
          color: getComputedStyle(part).backgroundColor,
          label: legend.length && getComputedStyle(legend[index],"::before").backgroundColor
        }));
      }));
      assert.equal(rows.length,expected.length);
      rows.forEach((parts,index) => {
        assert.equal(new Set(parts.map(part => part.color)).size,3);
        assert(Math.abs(parts.reduce((sum,part) => sum+part.fraction,0)-expected[index]) < .002);
        parts.forEach((part,field) => {
          assert(Math.abs(part.fraction-expected[index]*[1/3,1/2,1/6][field]) < .002);
          if (part.label) assert.equal(part.label,part.color);
        });
      });
    };
    if (scenario.startsWith("native-")) {
      const before = scenario === "native-before";
      const desktop = scenario === "native-desktop";
      const overlap = scenario === "native-ambiguous" || scenario === "native-retained" || desktop;
      const amount = before ? "—" : desktop ? "$7.20" : overlap ? "$5.40" : "$2.70";
      await frame.getByText("晴空家庭").waitFor();
      assert.equal(await frame.locator("#amount").textContent(),amount);
      assert.equal(await frame.locator(".person strong").textContent(),amount);
      const warning = await frame.locator(".person .warning").textContent();
      assert.equal(warning.includes("原生与网关可能重叠"),overlap);
      assert.equal(warning.includes("保留较高快照"),scenario === "native-retained" || desktop);
      assert.equal(await frame.locator("#estimate").textContent(),before || overlap ? "—" : "≈ $13.50");
      assert.equal(await frame.locator("#share").textContent(),"20%");
      await bars([before ? 0 : 1]);
    } else if (scenario === "denied") {
      await frame.getByText("没有家庭组查看权限").waitFor();
      assert.equal(await frame.locator(".person").count(), 0);
    } else if (scenario === "empty") {
      await frame.getByText("等待成员首次上报").waitFor();
      assert.equal(await frame.locator("#amount").count(), 0);
    } else if (scenario === "recovered") {
      await frame.getByText(/本周已用比例曾回落/).waitFor();
      await bars([1,2/3]);
      assert.equal(await frame.locator("#estimate").textContent(),"—");
      assert.equal(await frame.locator("#share").textContent(),"20%");
      assert.equal(await frame.locator("#amount").textContent(),"$100.00");
      assert.deepEqual(await frame.locator(".person strong").allTextContents(), ["$60.00","$40.00"]);
      assert.deepEqual(await frame.locator(".past b").allTextContents(),["$5.40","$18.00"]);
      await snapshot("recovered-wide");
      await page.setViewportSize({width:390,height:880});
      await bars([1,2/3]);
    } else if (scenario === "conflict") {
      await frame.getByText("晴空家庭").waitFor();
      await bars([1,6/6.84]);
      assert.equal(await frame.locator("#amount").textContent(),"$12.84");
      assert.deepEqual(await frame.locator(".person strong").allTextContents(),["$6.84","$6.00"]);
      await frame.locator(".person .warning").getByText(/保留较高快照/).waitFor();
      assert.equal(await frame.locator("#estimate").textContent(),"—");
      assert.equal(await frame.locator("#share").textContent(),"—");
      await frame.getByText(/共享额度读数冲突/).waitFor();
    } else {
      await frame.getByText("晴空家庭").waitFor();
      await frame.getByRole("button",{name:"模型",exact:true}).click();
      await frame.getByRole("heading",{name:"模型视图",exact:true}).waitFor();
      await frame.getByText("claude-sonnet-4-6",{exact:true}).first().waitFor();
      await frame.getByRole("button",{name:"成员",exact:true}).click();
      await frame.getByRole("heading",{name:"成员视图",exact:true}).waitFor();
      await frame.getByRole("button",{name:"总览",exact:true}).click();
      const check = async amount => {
        assert.equal(await frame.locator("#amount").textContent(), amount);
        await bars([1,.5]);
      };
      await check("$10.26");
      assert.equal(await frame.locator("#estimate").textContent(),"≈ $17.10");
      assert.equal(await frame.locator("#share").textContent(),"60%");
      assert.deepEqual(await frame.locator(".person strong").allTextContents(), ["$6.84","$3.42"]);
      assert.deepEqual(await frame.locator(".ratio").allTextContents(), ["相对用量 1.00","相对用量 0.50"]);
      assert.deepEqual(await frame.locator(".breakdown b").allTextContents(), ["$2.28","$3.42","$1.14","$1.14","$1.71","$0.57"]);
      assert.deepEqual(await frame.locator(".person .identity b").allTextContents(), ["小林","阿澄"]);
      assert.equal(new Set(await frame.locator(".person code").allTextContents()).size,2);
      assert.deepEqual(await frame.locator(".past b").allTextContents(),["$5.40","$18.00"]);
      assert.equal(await frame.getByText("提前重置").count(),1);
      await fit();
      await snapshot("wide");
      await page.setViewportSize({width:390,height:880});
      await fit();
      await bars([1,.5]);
      await snapshot("narrow");
      await frame.locator("footer").scrollIntoViewIfNeeded();
      await snapshot("history");
      await frame.getByLabel("额度池").selectOption({label:"Gemini"});
      await bars([0,0]);
      assert.equal(await frame.locator("#amount").textContent(),"—");
      assert.equal(await frame.locator("#estimate").textContent(),"—");
      await frame.locator(".person .warning").getByText("1 笔未计价").waitFor();
      assert.equal(await frame.locator(".past").count(),0);
      await fit();
      await snapshot("unpriced");
      await frame.getByLabel("额度池").selectOption({label:"Claude & GPT"});
      await check("$10.26");
      await page.emulateMedia({colorScheme:"dark"});
      await page.setViewportSize({width:1150,height:960});
      await page.locator("#artView .art-refresh").click();
      await frame.getByText("晴空家庭").waitFor();
      await check("$10.26");
      await fit();
      await snapshot("dark");
      await page.locator("#artView .art-back").click();
      await row.waitFor();
      assert.equal(await page.locator("#artFrame").count(),0);
    }
    if (scenario !== "dashboard") {
      await fit();
      await snapshot(scenario);
    }
    assert.deepEqual(errors,[]);
    await context.close();
    console.log(engine, scenario, "passed");
  } finally {
    await browser.close();
  }
}
run().catch(error => { console.error(error.message); process.exitCode = 1; });
