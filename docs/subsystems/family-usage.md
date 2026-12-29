# 家庭组用量

默认关闭。每人继续使用自己的模型账号，调用路径不变。独立服务只收 AGY 的家庭统计，按共享周额度池提供报表。无需开启或分发 WebDAV、备份、网关或模型凭据。

## 当前安装方式

管理员使用 Magpie Plus 的家庭管理页。成员可以在原版 Magpie 安装[家庭组插件](../../community-plugins/family-usage/INSTALL.md)，也可以在 Antigravity 安装独立仓库的 [AGY 用量插件（`RprPayador/agy-family-usage`）](https://github.com/RprPayador/agy-family-usage)（参见 [community-plugins/agy-usage/README.md](../../community-plugins/agy-usage/README.md)），从桌面侧栏打开「家庭组用量」。两款插件使用同一邀请、校验和上报协议。下面的 RC4 安装说明供维护旧安装时查阅。

上传正文最多 256 KiB，服务先在台账和授权锁之外接收数据，再按此时有效的授权核验并写入。上传途中撤销授权会阻止该次入账。管理、报表、兑换和上传均拒绝带查询串或网页来源头的请求。

## 自动同步与插件升级

管理员在「客户台账」的订单视图查看逐笔订单，可按家庭、产品、月份、状态和客户分组，并按服务日期、金额或客户排序。客户视图管理称呼、联系方式与家庭归属，已有客户的订单保留原有周期。台账只保存订单、称呼、联系方式和家庭归属，不保存用量字段。称呼和联系方式属于管理台账，成员端仍使用单独设置的组内显示名。

「家庭组用量」默认显示所有家庭，管理员可筛选家庭、额度池、周期与覆盖状态。明细按成员的本期汇总和家庭的历史周期汇总展示。邀请、免报、上报间隔和插件更新在这个入口的「成员与同步设置」里管理。成员插件使用既有的家庭读取接口，服务端根据成员凭据确定所属家庭。

加入家庭后，成员插件按管理员设置的间隔自动发送汇总用量。默认间隔为 5 分钟，管理员可在「家庭组用量 → 成员与同步设置」中按分钟调整，范围为 1 到 60 分钟。成员不需要打开面板或点击同步按钮，离线时保留本地待报快照并自动退避重试。

「成员与同步设置」列出插件类型、运行版本、最近上线时间和升级状态。管理员可为 AGY 插件或原版 Magpie 插件选择已发布版本，打开或关闭全局默认自动升级，也可按单名成员独立开关静默自动升级（`customers.json` 中的可选 `*bool` 字段 `autoUpgrade`：`nil`/省略继承全局默认开启、`false` 对该成员全部设备关闭静默升级、`true` 显式开启；关闭时 `/v1/policy` 省略 `update` 且 `/v1/update` 返回 `404`——对携带 `X-Magpie-Attest-Version: v1` 或 `X-Magpie-Manual-Upgrade: 1` 的新客户端同步下发 `autoUpgrade` 与 `targetVersion` 供面板提示，对旧版严格解码器不输出未知字段——仍支持管理员显式手动下发升级）。成员端在下次策略同步时下载同源二进制，校验 Ed25519 签名、客户端类型、版本、大小和 SHA-256。新版自检通过后启用，保留家庭授权和本地用量索引。

## 额度与用量核对

每个家庭的每个共享额度池独立计算。整窗容量由管理员按套餐填写，填 0 清除。假设某一池整窗为 20×，已用比例从 30% 升到 35%，实际观测到的扣减为 1×。同一共享池的多名成员看到同一次扣减，合计仍为 1×。没有容量配置时仍可按官方百分比和已计价金额显示本地美元下界估算，但套餐名称、成员购买的份额和 API 标价均不能直接推导整窗容量。

[服务端](../../internal/family/quota_history.go)按家庭、成员和池分开保存本周期已接受的读数。每分钟最多保留最后一份，单文件上限 4 MiB。收到新周期或新授权标识时更换该文件的内容。历史周账仍走原有汇总。读数时间取自客户端的额度快照，采集时间用于识别重传和迟到。同步频率不保证额度源以相同频率更新。旧周总额不能恢复当时的变化轨迹。

启用 VPS 隔离官方直刷（`AGY_BIN` 与 `AGY_HOMES_DIR`，见 [vps_refresher.go](../../internal/family/vps_refresher.go)）时，`family-usage serve` 在保留原有按需触发（`quotaBehindUsage` 落后消费对齐、用量事件 15 分钟冷却、手工刷新与 `/v1/agent/refresh` 3 分钟冷却）的同时，启动可取消的**每小时自动刷新 + 懒惰去重**后台巡检：间隔由 `FAMILY_VPS_AUTO_REFRESH_INTERVAL` 控制（默认 `1h`，设 `0` 关闭，下限钳制 `15m`），新鲜去重窗由 `FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW` 控制（默认 `50m` 或 `interval - 10m`）。每轮巡检按四重懒惰规则过滤后才进入既有的全局单飞串行队列（8–12 秒随机错峰、经同一美区出口代理）：跳过未完成 VPS 授权的主号、跳过 50 分钟内已有官方实时读数的家庭、跳过零客户且零活跃成员的空家庭、跳过正在刷新/冷却中或处于失败指数退避期的主号。每次官方直刷成功除更新 `quota_snapshots.json` 外，还按 `(家庭, 池)` 将带时间戳的官方观测追加至有界 `quota-official-<hash>.jsonl`（同分钟去重、跨周自动轮换、最多 504 条 / 256 KiB，不丢弃跨小时未变化的 `used%` 读数），并在管理员报表、Agent API 与成员指标报表的 `observations` 中与成员采样合并呈现。

[管理员报表](../../internal/family/customers.go)通过原 `GET /v1/admin/reports` 和 `Accept: application/vnd.magpie.family-audit+json` 获取扩展字段。旧客户端、普通查看者和成员报表不含跨组核对结果。曲线中的美元值为截至该读数各上报人最近一次可见的累计金额之和，可能滞后。校准另行对齐每个人的有效截点，按模型从多段单人、单模型样本学习美元等值与额度的关系。不同模型分别换算。存在未计价、冲突、免报、迟到或断档时，不将缺少的记录补零。

例：同模型多个有效区间显示 100 美元约消耗 1×，后来一段记录到 50 美元，额度消耗 1×，待核查差额约 0.5×。如果另一模型稳定在 50 美元每 1×，同样情形对它就没有差额。先查看相邻区间的补报、计价和额度重置，再与同模型、同类额度池交叉比较。差额可能来自漏报、价格变化、免报或其他入口。仅凭额度与客户端记录无法确认反代、定位实际调用方或认定个人责任。

在安装包中嵌入 `-UpdatePublicKey` 指定的发布公钥。用 `community-plugins/family-update/cmd/family-release` 为已构建的二进制签发描述文件。将二进制和描述文件成对放在家庭服务私有目录 `updates/<agy|magpie>/<version>.exe` 和 `updates/<agy|magpie>/<version>.json`。发布私钥留在构建机。管理端默认自动升级到已发布的最高版本。已安装最初的签名版后，例行升级由原先的插件入口加载新版二进制。

## 旧版 Windows 客户端（RC4）

管理员和成员使用同一份安装程序。当前客户端沿用 RC3 的家庭服务、原网页、原有权限和统计协议。安装完成页和开始菜单用 `magpie.exe gui family-setup` 打开「使用 → Artifacts」里的家庭组设置。静默安装不开窗。安装不设置开机自启，不新增服务或网络入口。退出旧版后升级，保留已有授权。详见[使用说明](../../build/family/使用说明.txt)。

在 AGY 登录后粘贴完整邀请，核对服务地址和读取范围即可加入。加入完成后自动同步，不要求成员再次确认上报。只在兑换成功后增加选中的 `antigravity` 和 `agy` 读取权限，已授予的读取权限仍在「设置 → 隐私」管理。选中托盘自启后使用 Magpie 已有的当前用户启动项。已有其他安装的启动项时不覆盖。自动启动仅在 Windows 本机应用提供，不接受来自网页的托盘设置。确认停报会删除本机上传授权。全局读取权限、托盘自启和查看权限独立。卸载只移除指向本安装的托盘启动项，保留用户配置。

「刷新一次 AGY 额度并同步」在本机和服务端确认授权后请求当前账号的 Antigravity 额度卡。常规同步读取缓存（支持感知其他 Magpie 进程写入 `quotas.json` 的更新）；当缓存缺失、读数超过 15 分钟或任一周额度池已跨过重置时间点且未开启「仅在我询问时读取额度」时，后台调度会在复核授权与身份后按 5 分钟最小退避间隔自动刷新当前授权账号的 Antigravity 额度，绝不触碰未绑定账号。若仍有周额度池处于过期状态，同步会上报其余有效池并将状态标为 `quota`（按 1 分钟间隔重试），不再静默报 `sent`。最近成功同步时间只在当前进程内保存。处于暂停状态或由另一版本提供本机网关时，检查托盘和网关状态。

[调度器](../../internal/family/local/scheduler.go) 在授权后唤醒。Windows 上每 3 秒采样已允许的 AGY 桌面主进程和 CLI 进程，包括 Orca 的 ACP 进程。更新器、渲染进程和独立 IDE 不触发同步。进程变化只用来触发同步，身份仍由下文的逐笔证据核验。进程变化时先将连续观测到的响应边界写入本机索引。采样之间启动又退出的短进程可能等到下轮才计入。关闭窗口保留托盘时继续工作，完全退出后需重新打开或等下次 Windows 登录。没有额外驻留进程，不改 AGY 启动方式。

同步任务串行处理，同步期间的进程变化合并成一次待处理通知。成功后按服务端策略再次采集，默认约 5 分钟。后台网络失败后等待 15、30、60、120、240 秒，之后每 5 分钟重试。缺少有效额度时约 1 分钟后再查缓存。切回已授权账号时重新采集。每次重算累计快照，不重放旧凭据或请求。离线补报仍受授权、额度周期、会话文件和归属证据的限制。

从仓库根目录运行 `powershell -NoProfile -File build/family/build-client.ps1` 构建 Windows x64 程序及 ZIP，在已配置 NSIS 的环境运行 `makensis -INPUTCHARSET UTF8 build/family/setup.nsi`。仅在无同名安装的测试用户下执行 `build/family/test-setup.ps1`，检查安装、重装、卸载和保留数据，并写入安装包摘要。安装包未签名。

## 图形管理模式（RC3 起）

单实例运行 `family-usage serve <独立私有目录>`。首次启动生成 `admin.key`，管理员在本机私有连接上配置一次。已配置的 Magpie Web 用原网页登录，点「使用 → Artifacts → 家庭管理 · 客户台账」，建组后按邮箱登记、编辑、续费、签发邀请及撤销。未建组和没有成员时，已授权报表分别提供建组和添加成员提示，所有统计保留真实空值。普通成员将完整邀请粘贴到应用邀请码框，核对自动填入的服务地址。管理、报表和上传使用不同凭据。

远端网页默认关闭家庭功能。管理员配置 `webOrigin` 和 `webPeer` 后，Web 登录校验与同源校验仍生效，另须来自回环反向代理，原始 Host 和两个来源 IP 头与配置一致。仅允许已配置的查看和管理权限，远端页面不能设置服务和密钥、代替本机加入、停报或触发同步。不可信线路仅返回锁定提示。`memberURL` 与 `memberCert` 独立指定成员 HTTPS 地址和可选的公开叶证书，邀请通过可信渠道传递。证书只在该成员客户端使用，保留证书有效期和主机校验。管理员兑换同源成员邀请时仍沿用私有连接。详见[部署说明](../../build/family/部署说明.md)。

一个管理实例可维护多个家庭，每个家庭最多 64 个账号。客户可先登记为未分组。每笔订单保存产品、价格和周期，客户另有来源、续费意向、备注、组内显示名及免报设置。旧台账与已签发的邀请保持原家庭归属，旧订单的产品留待补录。更换家庭会使旧授权失效，重新分配也不会恢复旧邀请。

成员使用现有 HTTPS `/v1/check` 读取报表。服务端从有效凭据确定唯一家庭，响应列出组内显示名、周用量、额度及各人上报状态。未设置显示名时使用组内编号。产品、邮箱、价格、备注及管理权限留在管理员台账。免报成员仍可查看家庭，服务端拒绝该成员的上传。旧版管理员客户端继续使用原来的家庭视图，新版客户端可管理全部家庭。

订单以人民币分保存，日期区间含开始日，截止日不含。续费周期不得重叠，最多保留每个邮箱 120 笔订单。部署与权限说明见 `build/family/部署说明.md`。

## 旧版手动模式快速配置

所有人使用同一份 Magpie。服务端工具在可信机器上运行 `family-usage init private https://usage.example.org 晴空家庭 小林 阿澄`，替换示例域名和昵称，目录必须不存在。只将 `private/groups.json` 交给服务端。`private/viewer.json` 只留给查看者，首次可复制为用户主目录的 `.magpie-family.json`。已有配置请先备份，确认服务地址相同后仅合并 `view`。从下文第 3 步启动服务，已有可执行文件可跳过构建。

加入后可点「立即同步用量」。缺少周额度时请先刷新对应账号额度。「停止上报」经确认后移除本机上传凭据，保留独立查看权限与服务端历史。重开需新邀请。发码和撤销在服务端执行。

## 手动配置

1. 管理员在仓库外准备仅本人可读写的目录，给每个查看者生成一份独立随机凭据。以下命令在该目录运行，终端只显示摘要。每次换用新文件名。

   ```sh
   python -c "import secrets,hashlib,os; token=secrets.token_hex(32); f=os.fdopen(os.open('viewer.key',os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600),'w'); f.write(token); f.close(); print(hashlib.sha256(token.encode()).hexdigest())"
   ```

2. 建立私有 `groups.json`。每个查看摘要只能授权一个组。组名和成员名是持久标识，请用昵称，勿复用给他人。调整查看摘要后重启服务。

   ```json
   [{"name":"晴空家庭","members":[{"name":"小林"},{"name":"阿澄"}],"viewers":["<查看凭据的 SHA-256 十六进制摘要>"]}]
   ```

3. 在源码根目录构建。只运行一个服务实例，监听 `127.0.0.1:3496`。下列 `private` 代表上面准备的私有目录路径。Windows 使用 `family-usage.exe`。

   ```sh
   go build -o family-usage ./cmd/family-usage
   ./family-usage private/groups.json private/data
   ```

4. 管理员对照 Google 家庭名单和 AGY 实际登录邮箱，确认账号属于该家庭。另开终端运行签发命令，从标准输入提供核验过的邮箱一行。邀请码只写入新文件，通过安全渠道一次交付本人，随后移除该文件。主人也按同样流程加入。

   ```sh
   ./family-usage private/groups.json private/data invite 晴空家庭 小林 private/invite.txt
   ```

5. 成员在本机 Magpie「使用 → Artifacts → 加入家庭组用量统计」输入可信服务地址和邀请码，点「开启上报」。同机测试可用 `http://127.0.0.1:3496`。客户端本地读取共享 AGY 登录，登录不符无法兑换。每位成员只用一台上报主机。查看者单独在用户主目录 `.magpie-family.json` 添加 `view`，保留原有字段，限制为本人可读。可先设查看权限再兑换同一服务的邀请。

   ```json
   {"server":"https://usage.example.org","view":"<独立查看凭据原文>"}
   ```

6. 在本机 Magpie 的会话读取设置中，桌面版允许 Antigravity，CLI 和 Orca 允许 Antigravity CLI。保持本机 Magpie 网关进程运行。AGY 和 Orca 仍然直连 Google，网关请求账本可以为空。若没有读数，在本机「用量」刷新 AGY 额度。获准查看者在本机窗口或已登录的回环 Web 界面打开「使用 → Artifacts → 家庭组用量」。工具栏刷新只重新查询报表。

**撤销、续期与多设备合并上报**。单名成员最多可同时绑定 5 台活跃/待兑换设备（零客户端协议破坏，现有 `agy-usage 0.4.5` 与 `family-usage 1.2.5` 直接按各自的上传令牌独立上报）。成员已有活跃设备时，默认新签发邀请采用 `add_device` 模式保留旧设备（可显式传入 `mode: "replace"` 或 `replaceExisting: true` 替换全部设备），并支持自定义邀请码有效期（5m–72h，默认 15m）与可选设备备注名；撤销时可按 `deviceId` 仅撤销单台设备，或省略 `deviceId` 撤销该成员全部设备（更换家庭会自动撤销全部设备）。周期周账按 `(家庭, 池, 周期, 成员, deviceId)` 独立执行单调防回落（单台重传不重复计数，单台回落不丢弃另一台），报表与管理接口自动按成员汇总金额、Token、模型明细与 30 分钟时序分桶，并在 `/v1/check`（`X-Magpie-Family-Metrics: 1`）通过非敏感响应头 `X-Magpie-Family-Device-Count` 返回合并设备数（发送 `X-Magpie-Family-Devices: 1` 或 `X-Magpie-Family-Metrics: 2` 时同时在 JSON 中附带 `deviceCount`）。邀请默认 15 分钟内仅可兑换一次，人工核验从签发时起最多有效 30 天。已有统计保留。若成员也拥有查看权限，另行撤销其查看摘要。删除本机配置可停止后续采集。

新版成员插件支持本周历史回填。管理员发码时开启补报，插件在兑换邀请时自动申请将可上报的调用起点提前最多 7 天。回填仍需匹配账号、响应和周窗口，额度使用授权签发后取得的实测读数。旧授权需要重新签发才能扩大统计起点。

```sh
./family-usage private/groups.json private/data revoke 晴空家庭 小林
```

本功能没有接入 Google 家庭名单接口。登录身份和邀请码均不能证明当前家庭资格，管理员需要定期人工复核。预绑定和本机检查适用于受信任的客户端，不能远程证明客户端未被修改、Google 账号所有权或自报金额真实。

## 采集与计价

- [身份核对](../../internal/provider/agy_identity.go) 读取本机共享 AGY 登录存储。存在环境变量覆盖、账号信息冲突、缺少登录或无法确认时停止。每轮采集前与发送前均复核授权和登录。服务端从上报令牌确定组、成员、预绑定账号指纹和授权期。客户端固定兑换时的授权摘要，服务端更换绑定需重新兑换。本机 `~/.magpie-family.json` 支持多账号分槽上传凭证（`uploads` 按 `sha256(lower(login))` 索引，每条独立保存 `upload`、`binding`、`permit` 以及可选 `server`/`memberURL`/`cert`，并自动兼容迁移原有单槽配置与顶层 `admin`/`view`/`memberURL`/`memberCert`）；新账号兑换邀请仅新增或更新对应槽位、不覆盖其他已绑账号，支持按槽位单独解绑，切入未绑定账号时返回 `ErrDenied`（`identity`）停传且绝不误用其他槽位令牌。
- [原生调用](../../internal/sessions/agy_verified.go) 读取本机 `~/.gemini/antigravity-cli` 和 [Orca 的独立 ACP 目录](../../internal/sessions/calls_agy.go)（含桌面 userData 下及 headless `orcad` 的 `~/.orca/agy-sessions/<slot>`）。在同一个 `log/cli-*.log` 或 `log/acp-server-*.log` 中，必须先有唯一的 `server_oauth.go` 消费者登录事件，邮箱与授权一致且无额度项目，再有 `http_helpers.go` 的 Google 直连生成响应。仅认可已核验的 Cloud Code 域名、路径和日志格式。多次登录、身份冲突或响应先于登录会排除整份日志。`family-verified-calls.json` 按账号匿名绑定摘要分桶持久化已核验调用（自动兼容迁移旧单槽账本），同一电脑来回切换多个 AGY 账号时各自保留已核验调用记录且互不串账。两个成员插件按同一规则核验。
- 使用同一目录下 `conversations/*.db` 的[步骤用量与模型解析器](../../internal/sessions/antigravity_app.go)。`steps.metadata` 的 `9.11` 必须精确等于日志 `ResponseID`，读取完成时间 `8`、用量 `9` 和生成器 `20.3` 对应的 `gen_metadata` 模型。只计已完成、处于授权期内的调用。按响应 ID 去重，冲突副本排除。不解析对话内容，不转储请求，不保存身份索引。当前登录、会话创建者、唯一账号、切换时间和时间接近均不能证明历史归属。
- 本机验证的 AGY CLI 1.5.27、Orca ACP 支持上述关联。独立 IDE、T3、WSL、远端以及没有配对证据的旧版本或自定义日志位置不在原生采集范围内。日志或数据库被清理、格式变化、CLI 进程内切号、会话读取关闭均可能漏计。重新登录授权账号后可重算仍有完整证据的授权期内调用。家庭资格仍由管理员线下核验。
- [网关记录](../../internal/usage/agy_usage.go) 要求本机 `gatewayRecords` 中实际来源为 `antigravity`、`agy-cli`、`agy-cli-plugin`，有回环地址、成功应答且 `ProviderAccount` 与授权账号一致。按供应商请求 ID、响应 ID 或网关路由 ID 去重，标识冲突、未知账号、非 AGY、转发、共享分片、客户端上报、探测和失败尝试都排除。回环地址无法证明最终使用人。
- [跨来源核对](../../internal/usage/agy_overlap.go) 发生在身份核对后。相同响应 ID 只计一次，不同响应 ID 各计一笔。网关缺响应 ID 时，按实际模型族和 `matchTokens`、`localMatchTokens` 的用量口径查找网关结束时刻落在原生步骤起止前后两秒内的候选。时间不参与身份归属。互相连通的候选按组处理，每组仅取可区分笔数较多的一侧，平手取原生。连请求和路由 ID 也没有的网关行只能触发警示，不增加笔数。即使一对一也保留「原生与网关可能重叠」提示，标记记录不完整并停止外推。独立调用可能少计，账本不认定这些候选为同一请求。模型、时间或用量口径超出候选范围时仍可能漏掉跨来源重叠。
- 复用 `apiPricer`、`pricedInput` 和 `catalog.Price` 的计价时段、服务档、长上下文阶梯及缓存口径。优先实际响应模型，否则用账本调用模型。输入不含缓存，输出已含推理，一小时写入是总缓存写入的子集。缺分项价的整笔标未计价。按当前本地价目重算，建议各机保持相同版本。金额是 API 美元等值，仅供比较。
- [采集](../../internal/family/local/local.go) 通过 `CachedAgyCards` 只取绑定账号本机保存的 AGY 额度，保留读数时间、周截止和模型映射，重启后也能读取。关闭账号发现时停止。仅取七天共享池，按 `CountsIn` 唯一匹配实际模型。原生调用复用 `AgyPriced` 的 AGY 价格。各池独立切换。以当期同池最高成员美元为 1，紫、绿、橙条分别按输入、输出、缓存美元除以该最高额，并列均为 1，全零不算比值。

## 桌面与 IDE 的证据边界

2026-12-12 在 Windows 桌面版 2.38.0 的两次真实调用中核对到响应编号。两次属于不同会话，账号顺序由用户确认。同一会话切号用隔离合成数据验证。

| 来源 | 可见证据 | 未覆盖原因 |
| --- | --- | --- |
| 桌面 App 2.38.0 | `%APPDATA%/Antigravity/logs/language_server.log` 的直连生成 `ResponseID` 匹配 SQLite 步骤 `9.11`。 | 只计连续观察期间可关联的响应。早期仅有追踪号的日志不能补算。 |
| 独立 IDE 2.5.5 | 既有语言服务日志中有 34 条带响应 ID 的记录。扩展声明支持语言服务持久运行、重启与查看日志。 | 缺少与响应绑定的认证主体。持久运行、重启或分开使用工作区均未提供账号不可切换的保证。 |
| 两端的后续调用 | `HookArgsCommon` 含会话和执行编号，`PreInvocationHookArgs` 与 `PostInvocationHookArgs` 有调用序号，`ModelUsageStats` 有响应 ID 和用量。`GetUserStatusResponse` 可表示当前用户状态。 | 前后钩子没有计费账号，当前用户状态不含相应执行编号或响应 ID，执行元数据也没有计费主体。会话所有者、执行者和实例版本均不能证明计费归属。 |

启用上报后，[桌面观察器](../../internal/sessions/agy_desktop.go) 每 3 秒核对一次本机 `app_storage.json` 中的 `agy.onboarding.lastLoginUsername`、共享登录账号和本地授权。新加入时在 `.magpie-family.json` 中缓存与绑定摘要匹配的授权，已有客户端在下次在线核验成功时补齐。离线期间仅在有效期内做本地记录，收到撤销拒绝后清除缓存授权。上报仍须在线复核。

从有效登录状态开始，只认之后新增的响应。重新登录、退出、账号不符、日志替换、观察中断超过 8 秒都会切断连续时段。步骤开始、日志响应、步骤完成须按顺序落在同一时段。同一聊天里切换私人账号再切回，前后两段各自计入。正在切换、长时间未完成或无法关联的调用可能漏计。桌面端没有随响应返回的计费邮箱，归属依赖本机登录证据，无法保证识别应用未记录的身份变化。保留普通邀请的覆盖警示。

本机 Magpie 配置目录下的 `family-desktop.json` 只保留响应编号摘要、按响应计算的账号摘要和时间边界。写入时清理超过 30 天的条目。日志轮换后仍可凭索引和原数据库重算。首次观察前、进程未运行期间或数据库已删除的调用不补猜。索引不参与上报。

## 周期与估值

- [共享周账本](../../internal/family/weekly.go) 使用额度卡周截止减七天为起点，含起点、不含终点。截止不变时，剩余额度一次或多次回升都保留本周累计和排名。服务端锁存已用比例回落，客户端也检查本地同窗历史。无法确认补给量或分段覆盖时不外推。例如 80% → 0% → 20% 的 $80 加 $20 仍为 $100，不推算 $500。采样之间未留下读数的恢复无法识别。
- 正常到期等待下一周读数。提前换期需新起点落在前后读数之间，截止延后超过 5 分钟、消耗下降，且两个成员或相隔至少 5 分钟的独立读数确认同一新截止。单次、漂移、重复和乱序不直接切期。边界待确认时不合并前后金额。
- 普通 `invite` 默认标记覆盖不完整，保留已计价贡献，不外推。仅在管理员能确认该账号全部消费均由这台主机的可核验账本覆盖时，才可将命令中的 `invite` 替换为 `invite-ledger-only`。这是一项人工确认，无法自动发现全部直连用量。存在直连、其他设备或遗漏时请使用普通邀请。
- 估值按五级兜底始终返回具体美元金额（仅当全服务端同池既无实时也无历史/同档位数据时才允许为 0）：`aligned`（精确实时对齐）→ `live_at_read`（有对齐读数折算，含回升/滞后/部分覆盖）→ `live_total`（累计美元折算）→ `cycle_history`（本周期历史观测或 `quota-*.jsonl`）→ `prior_cycle`（同家庭上周期历史估值）/ `plan_history`（跨家庭同池同档位或按 `capacityX` 比例折算）。偏差方向（`estimateBias`：`normal`/`low`/`high`/`uncertain`）不再将 `recovered` 死板标为偏低，而是先基于本周期 `observations`（`used >= 2%` 且 `usd > 0`，`>= 3` 点取稳态中位数，不足时退回上周期估值）与成员异常交叉校验：显著高于稳态（`>+30%`）或单人折算超全组官方已用时标 `high`；显著低于稳态（`<-15%`）或无基线且有缺口/未定价时标 `low`；无基线的单纯 `recovered` 标 `uncertain`。管理端（`/v1/admin/*`、`/v1/agent/*`、`/v1/report`）始终输出 `estimateBasis`、`estimateBias` 与 `estimateNote`；成员端 `/v1/check` 始终在既有 `estimate` 字段返回非零兜底值，且仅在携带 `X-Magpie-Family-Estimate-Meta: 1` 请求头时在 `pools[i]` 输出上述 3 个新增元数据字段（`limits` 保持既有 3 字段，对 `agy-usage 0.4.6–0.4.12` 严格解码保持 100% 兼容）。
- **活跃窗预扣剔除**（[`active_reserve.go`](../../internal/family/active_reserve.go)）：Gemini 池官方读数中，真实消耗使周已用 `used` 增加 x 时 5h `sessionUsed` 增加 4x；成员新开活跃窗时两者各预扣 +1.00，之后退回。因此同一 5h 窗口内 `q = used - sessionUsed/4` 在真实消耗下不变，每笔未退预扣使其上升 0.75。`annotateActiveReserve` 读取 `quota-official-*.jsonl` 当前周期、当前 5h 窗口（同 `sessionReset`）的样本，以窗口内最低 q 为零点计数未退预扣（台阶 ≥0.8 记 1 笔），从 `used` 中扣除后再算 `aligned`/`live_at_read`/`live_total` 估值，并在 `estimateNote` 追加「已剔除约 X% 活跃预扣（未剔除 $Y）」。以下情况一律不校正：没有 `sessionUsed`、窗口内样本少于 3 个、池的 `used` 与最新官方样本相差超过 0.05 或官方样本比池读数早 20 分钟以上、有消费的成员少于 2 人。扣除量不超过 5 点，也不超过本窗口最低 q 点以来周已用的涨幅。跨 5h 重置结转的周预扣无法从 q 识别，不做扣除。剔除量只在服务端内部使用，不新增任何 JSON 字段（旧版客户端严格解码）。
- **订单级服务开始时间（`Term.StartAt`）与防串账硬截断（`effectiveUsageSince`）及结构化一致性异常检验**：订单支持可选 `startAt`（Unix 毫秒，兼容仅有 `YYYY-MM-DD` 的 `start`），并由单一权威 helper 计算非主号成员的 `effectiveUsageSince = max(customer.UsageSince, earliestValidOrderStart)`（跳过 `refunded`/`cancelled`/`void` 订单；无 `startAt` 时按 `Asia/Shanghai` 当日 `00:00:00` 解析；主号默认豁免订单起点截断，除非显式设置 `usageSince > 0`；老成员续费保留最早有效订单起点避免误截当周用量）。三层硬防护在不改动 `access.json` 既有授权的前提下生效：（1）发码许可证 `historyFrom` 收口——非主号首次签发 permit 不再默认倒扫 7 天（`HistoryFrom = 0`，即自 `issuedAt` 起算）；老成员加新设备或持有早于 `issuedAt - 7d` 有效订单时才允许回填至 `max(issuedAt - 7d, effectiveUsageSince)`（仅日期且无显式 `usageSince` 时不早于首台已兑换设备的 `issuedAt`）；（2）写时拦截与变更自动清洗——新建/编辑客户、订单或变更家庭主号导致 `effectiveUsageSince` 前进时，自动静默清洗早于起点的已存分桶与 `quota-*.jsonl`，后续心跳带回旧分桶一律硬丢弃、绝不反弹；（3）零丢弃快速路径——当成员当期全部上报分桶均未触发裁剪（丢弃 0 个分桶，如新周期或客户端已按 `historyFrom` 上报干净数据）时，完整保留 `models[]` 模型明细且不无故标记 `incomplete=true`。管理端客户台账表单支持精确到分钟的「服务开始时间（`datetime-local`）」，客户/成员详情区域同步展示「用量自 MM-DD HH:mm 起计」。一致性检验（`audit.go`）不再因 `exempt` 免报成员强制瘫痪，也不再遇 `recovered`/`partial`/`limited` 早退跳过异常检验：始终运行 `estimate_anomaly`（偏离稳态 `>+30%`/`<-25%`）、`prejoin_pollution`（单人超全组已用 / 入组前历史分桶占比 `>=60%` 且 `>=$20` / 入组后增幅失衡）与 `unpriced_gap`（`>=10` 次未定价调用），检出高危异常时自动将 `audit.Status` 提升为 `review` 并同步写入 `/v1/agent/overview` 与 `/v1/agent/alerts`。
- 失败不保存原始请求，下一轮或重启后从授权签发起重新汇总。无网络恢复即时触发。服务端按组、池、周期和成员接收累计快照，重试不累加。若新快照累计美元回落，保留原有较高快照的整套分项和指纹，仍更新读数，锁存覆盖警示并停止本期外推。后续较高快照可继续更新，历史补报同样保护，换期独立计算。已结束周期只保留最近四期，依赖本机额度历史匹配完整边界补报。
- 服务端只有汇总，无法分辨日志清理、重新定价、证据失效或授权续期导致的回落。保留较高快照可能高于修正后金额。不能把清理前后两份有交集的快照直接相加，新增消费可能只部分体现。清理发生在首次成功上报前，或新增用量抵消了缺失而没有发生回落时，无法保证恢复或识别缺口。

## 数据边界

远程成员使用 HTTPS 的 `POST /v1/redeem`、`POST /v1/check`、`POST /v1/usage`、`POST /v1/policy` 和 `GET /v1/update`。版本心跳只传插件类型、版本、状态和客户端完整性摘要。反向代理若启用 `proxy_pass_request_headers off`（白名单转发），必须在成员接口显式透传 `Authorization`、`Accept`、`X-Magpie-Family-History`、`X-Magpie-Family-Metrics`、`X-Magpie-Family-Limits`、`X-Magpie-Family-Devices`、`X-Magpie-Family-Estimate-Meta`、`X-Magpie-Family-Early-Reset`、`X-Magpie-Family-Presence`、`X-Magpie-Manual-Upgrade`、`X-Magpie-Manual-Target`、`X-Magpie-Client-Platform`、`0.4.6+` 完整性校验头（`X-Magpie-Client-Version`、`X-Magpie-Client-Hash`、`X-Magpie-Client-Manifest-Hash`、`X-Magpie-Client-Manifest-Sig`）以及全部 5 个 `attest-v1` 验签头（`X-Magpie-Attest-Version`、`X-Magpie-Attest-Timestamp`、`X-Magpie-Attest-Nonce`、`X-Magpie-Attest-Body-SHA256`、`X-Magpie-Attest-Sig`），并由代理盖章 `X-Magpie-Edge: member-proxy`、`X-Real-IP` 与 `X-Forwarded-For`。服务端在 Go 应用层对 `/v1/admin`、`/v1/admin/reports`、`/v1/agent/*` 和 `/v1/report` 强制要求直连回环地址且无任何代理头（`X-Forwarded-For`、`X-Real-IP`、`Forwarded`、`X-Forwarded-Host`、`X-Forwarded-Proto`、`Via`、`X-Magpie-Edge`），即使携带有效 `admin.key` 也直接返回 `403`；并对 `/v1/redeem`（5 次/分钟）、成员鉴权失败（20 次/分钟，先于 `access.json.lock` 检查）和管理端鉴权失败（10 次/分钟）实施进程内按 IP 限流（`429`），同时对已认证成员路由 `/v1/policy`、`/v1/check`、`/v1/usage` 实施按设备槽位令牌哈希的 60 次/分钟频控（超限后先于 `access.json.lock` 快速返回 `429` 与 `Retry-After: 60`）；限流器按作用域（`redeem`、`member-auth`、`admin-auth`、`member-api`）隔离容量（每作用域上限 2048 键），桶满清理时优先淘汰未封禁、命中次数最少且最近活跃最早的键，严禁随机解封活跃封禁 IP；`challengeStore` 按 `(accessID, deviceID)` 槽位限制最多保留 16 条未过期挑战，并在全局满容（4096）时优先从持有条目最多的槽位逐出最早过期条目。

**客户端哈希完整性策略（`agy-usage 0.4.6+`）**：服务端从 `updates/agy/*.json` 加载经官方 Ed25519 发布公钥验签的官方版本白名单。`0.4.6+` 官方签名版通过二进制 SHA-256 与 Ed25519 签名 `manifest.json` 校验后放行并在管理端显示绿色「官方校验」徽章；从未升级至 `0.4.6+` 的历史官方旧版（`0.4.3`–`0.4.5`）仍允许上报并在管理端标注琥珀色「旧版待升级」提示；已观测或通过 `>= 0.4.6` 的槽位实行单调版本下限，禁止降级申报 `< 0.4.6` 绕过校验。`/v1/policy` 先基于既有只读槽位完成完整性校验，仅在放行后写入 `Client`/`Version`/`PlusVersion`/`Platform`/`Audit` 等元数据；哈希不匹配、未签名/未知版本、`manifestOk=false`、版本降级或已绑定 `agy` 的槽位经非回环冒充 `magpie-plus`/`magpie` 在 `/v1/usage`、`/v1/check`、`/v1/policy` 硬拒绝 `403`（`X-Magpie-Integrity: rejected`），持久化 `tampered` 状态并在管理端显示红色「疑似篡改/非官方版本」徽章及 `GET /v1/agent/alerts` 高危告警（`code: client_integrity_tampered`）。槽位进入 `tampered` 后禁止任何 `legacy` 或升级过渡分支洗白，仅当提交完整验签通过的官方版本或管理员撤销重建槽位时才恢复。本机直连回环无代理头的 `magpie-plus`/`magpie` 请求（含与 `agy-usage` 共用成员槽位的本机上报，且不改动该槽位的 `agy` 完整性状态）以及存量已绑定原版 `magpie` / `magpie-plus` 且未绑定 `agy` 的远端/经反代槽位保持豁免且绝不标 `tampered`；全新未绑定客户端的槽位（`slot.Client == ""` 且 `slot.PlusVersion == ""`）默认 `allowNativeRemote: false`，仅当管理员通过 `/v1/admin` 或 `/v1/agent/invites` 显式签发 `allowNativeRemote: true` 时才允许经非回环 `/v1/policy` 握手绑定为 `magpie`/`magpie-plus`（已绑定 `agy >= 0.4.6` 的槽位即使开启 `allowNativeRemote: true` 仍强制拦截伪冒）；非回环未完成 `/v1/policy` 握手的全新无头槽位（`slot.Client == ""` 且 `slot.PlusVersion == ""`）在 `/v1/check`/`/v1/usage` 返回 `503`（`X-Magpie-Integrity: transitioning` 与 `Retry-After: 5`）引导重试，绝不写入账本亦不返回裸 `403`；当 `readPolicy()` 读取策略失败时，`/v1/policy`、`/v1/check` 与 `/v1/usage` 统一 Fail-Closed 返回 `503` 与 `Retry-After: 5`。禁用缓存和请求头、正文日志。`GET /v1/report` 和 `POST /v1/admin` 保持私有。数据目录不得对外提供静态访问。客户端拒绝跳转。

[协议](../../internal/family/report.go) `agy-bound-week-usd-v3` 记录统计口径、采集时刻、池类别或代号、预绑定匿名指纹、读数和截止、已用比例、冲突与恢复和覆盖标记、最近用量时间、读数时金额、本期与匹配旧期的分项美元和未计价笔数。可选的 `models` 按实际模型汇总输入、输出、缓存金额及单模型未计价笔数（即使金额为 `$0` 只要 `unpriced > 0` 也完整保留并参与多设备合并；旧版未上报模型名时由服务端告警与管理界面显式标注「未上报模型名（旧版或空模型字段）」）。缺少模型明细的历史金额显示为未分类。

`overlap` 标记可能重叠，`retained` 标记服务端保留过较高快照，均须伴随 `incomplete`。旧版严格解码器会拒绝新增字段，升级时应先更新服务端。兑换传递 HMAC 证明。用量上报不包含原始邮箱、模型凭据、登录态、请求 ID、会话正文或本机项目。成员凭据只能查看所在家庭的报表，上传权限限本人统计。管理员可汇总多个家庭。[内嵌页面](artifacts.md#work--artifacts) 通过原有入口读取报表。

## AGY 个人面板

新版面板通过原有成员授权调用 `POST /v1/check`，使用原报表媒体类型并按需附带 `X-Magpie-Family-Limits: 1` 与/或 `X-Magpie-Family-Metrics: 1`（或 `2`）。门控规则如下：两者均不携带时返回基础成员报表，不包含 `limits` 与 `pools[i].audit`；仅携带 `X-Magpie-Family-Limits: 1`（不带 `Metrics`）时返回 `limits` 与匿名化的 `pools[i].audit`（不含完整指标字段）；携带 `X-Magpie-Family-Metrics: 1`（或 `2`）时（无论是否同时携带 `X-Magpie-Family-Limits: 1`），返回完整指标字段与 `limits`，且不输出 `pools[i].audit`（服务端执行 `includeAudit := includeLimits && !includeMetrics`）。按本家庭当前池名和重置时间匹配管理员配置的整窗倍数及服务端可计算的美元估值。服务端没有整窗估值时，面板用同一共享池的已计价成员或模型金额除以官方已用百分比，跨模型先保持各自美元金额再求和。成员记录不完整时仅显示可证据支持的下界，并标注本地估算和部分证据。缺少有效金额或只有零值时保持缺少证据，不把缺失当作零。概览自动显示共享池成员对比图和可核验人数，不要求用户手动打开图表。新版扩展请求还显示反向校验状态、样本数和匿名化异常信号，旧客户端收不到新增字段，旧服务不返回 `limits` 时仍显示实测百分比。金额是 API 价格等值，不代表供应商账单。成员不接收审计、跨家庭比较或管理台账。

本机个人明细按各池周窗口和模型分为五分钟一桶，来自已校验去重的调用。仅在本机登录、授权范围、周窗口及本人报表时间都匹配时交给面板。无可核验请求时，本机可显示新鲜额度读数，但不能凭空补零用量。可在独立仓库 `RprPayador/agy-family-usage` 安装了 Playwright 及对应浏览器的环境运行 `node --test panel.test.cjs` 检查侧栏与宽屏。

## 验证

`go test -tags nogui ./internal/family/... ./internal/sessions ./internal/usage ./internal/provider ./internal/gui -run TestFamily -count=1` 使用隔离目录、随机凭据、合成数据及回环 HTTP。设置 `MAGPIE_FAMILY_TEST_NODE` 为 Node 绝对路径、`NODE_PATH` 为 Playwright 模块目录、`PLAYWRIGHT_BROWSERS_PATH` 为浏览器目录后会实际操作本机 Web 界面。`BROWSER` 可选 `chromium` 或 `webkit`，`MAGPIE_FAMILY_SCREENSHOTS` 指定截图目录。`TestFamilyNativeArtifact` 在空网关账本下使用合成进程日志与 SQLite，核对两个 Orca 槽和 CLI 同时直连的输入、输出和缓存分项，生成 `native-before` 和 `native-after` 截图，并检查私人账号、切号、跨槽、离线重启、重试与网关去重。

合成账目从无可核验用量变成空网关下的 $2.70。增加相同响应 ID 后仍为 $2.70。另有一笔直连及多份缺编号的候选时为 $3.60。两个并发候选各自有两份来源记录，再加不同响应 ID 的一笔，`native-ambiguous` 显示 $5.40 并提示可能重叠。轮换两份合成日志后本机重算为 $3.60，服务端重启后 `native-retained` 仍显示 $5.40 并提示保留。`TestFamilyRetainsConfirmedSnapshots` 另核对同周金额回落、分项一致性、跨周和历史补报。
