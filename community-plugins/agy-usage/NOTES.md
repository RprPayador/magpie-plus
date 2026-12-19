# agy-usage — 调研与实现笔记

## A. AGY 原生插件契约（2026-12-18 实测）

### 安装与校验
- `agy plugin validate <dir> [--strict] [--json]`：校验 manifest 与文件；`--strict` 把 warning 也当失败。
- `agy plugin install <target>`：`target` 必须是目录（`agy plugin install --help` 会报 `install target must be a directory`）；安装后插件位于 `C:\Users\<user>\.gemini\config\plugins\<name>`（只读、更新时整体替换）。
- `agy plugin list --json` 输出 `{name, enabled, version, path, skills[]}`。
- 插件持久数据目录：`<app_data_dir>\plugin_data\<plugin-name>`（CLI 为 `~/.gemini/antigravity-cli/plugin_data`，App 为 `~/.gemini/antigravity/plugin_data`，IDE 为 `~/.gemini/antigravity-ide/plugin_data`）。
  - `PLUGIN_ROOT` / `PLUGIN_DATA` 仅保证导出给插件 MCP server；hook 进程不一定有该环境变量（pdf-reader 的 hook 用 `process.env.PLUGIN_DATA || ~/.gemini/antigravity/plugin_data/<name>` 兜底）。
  - 本插件把授权与状态放在固定的用户目录 `%LOCALAPPDATA%\agy-family-usage`，这样 CLI / App / IDE 三个 surface 共用同一份授权，不会各自要求一次性邀请。

### Manifest（https://antigravity.google/schemas/v1/plugin.json）
- 必需：`name`（`^[a-zA-Z0-9_-]+$`）。可选：`displayName`、`description`、`version`、`logo`、`author`、`homepage`、`repository`、`license`、`keywords`、`suggestedPrompts`(≤3)、`disabled`。
- `additionalProperties: false`：未知键会被 loader 忽略并由 `validate` 报 warning（`--strict` 失败）。
- 根目录 `plugin.json` + `hooks.json` 即被识别；`validate --json` 的 `components.hooks` 会显示解析到的 hook 数。

### hooks.json
- 原生格式：`{ "<hook-group-name>": { "SessionStart": [ { "type": "command", "command": "node ./x.mjs", "timeout": 10 } ], ... } }`,也可带 `enabled`。
- 事件：`SessionStart`、`PreToolUse`、`PostToolUse`、`PreInvocation`、`PostInvocation`、`Stop`。
- 命令在 Windows 经 `cmd.exe` 执行，工作目录是插件根；建议写相对路径（如 `.\agy-usage.exe hook`）。端口 portable 格式（Agent Plugins 1.1.0）存在但事件名不同，不使用。
- stdin 是 JSON；stdout 必须是 JSON（不输出东西也可，执行失败 fail-open）。本插件统一输出 `{}`。
- payload 公共字段：`conversationId`、`rootConversationId`（App≥2.38 / CLI≥1.5.22，顶层会话等于 conversationId）、`workspacePaths`、`transcriptPath`、`artifactDirectoryPath`、`modelName`、`lastUserInput`、`hookEventName`、`cwd`。
  - `transcriptPath` = `<app_data_dir>/brain/<conversationId>/.system_generated/logs/transcript.jsonl`，可以据此推出 `<app_data_dir>`。
  - `PreInvocation`/`PostInvocation` 额外有 `invocationNum`、`initialNumSteps`。
- **没有任何事件携带 token 用量、费用、账号邮箱**。因此 hook 只能当“触发器 + 会话身份锚点”，用量必须从 AGY 自己的会话数据读。

### 账号身份来源
- AGY 把登录写进 Windows Credential Manager（Generic）：
  - `gemini:antigravity-unified`（当前 CLI 使用，`auth_method=consumer`、`unified=true`、`id_token_email`、`token.refresh_token`、`writer_id`）；
  - `gemini:antigravity`（旧目标，本机已不存在，保留兼容）。
- 两个目标的 JSON 都能被 `family-usage` 的 `parseLogin` 规则校验（只取 `id_token_email`/`id_token` 里的邮箱；只在本机参与 HMAC 证明，绝不上传凭据）。
- 插件绝不读取 `token`、`writer_id` 等字段，也不上传邮箱本身（只上传 `HMAC(salt, email)` 派生值）。

### 用量证据来源（实测本机）
- 会话数据库：`<app_data_dir>/conversations/<conversationId>.db`（SQLite；CLI `~/.gemini/antigravity-cli`，App `~/.gemini/antigravity`，IDE `~/.gemini/antigravity-ide`）。
  - 表：`steps(idx, metadata)`、`gen_metadata(idx, data)`、`trajectory_meta` 等。
  - `steps.metadata` 是 protobuf：`1=timestamp`、`8=end`、`9=usage{2=in,3=out,4=cache_write,5=cache_read,11=response_id}`、`20=gen_metadata idx`；`gen_metadata.data` 的嵌套字符串字段 19/21/22 给出实际服务模型（如 `gemini-4-neon-d`）。
  - `response_id` 是请求/响应唯一标识，跨 DB 去重与幂等补报都以它为准。
- 配额读数：`agy usage --output-format json`（实测 CLI v1.5.x 可用，约 12s；`status=SUCCESS`、`command.name=usage`、`groups[].buckets[]` 内 `window=weekly`、`remaining_fraction`、`reset_time`）。这就是 `internal/family` 的 `agy-bound-week-usd-v3` 里的 `used/reset` 来源。
- 计费：`family-usage` 从 Magpie 的 `~/.cache/magpie/models.json` 取 `cost`（美元/百万 token）。本插件优先读同一缓存，没有 Magpie 时退回插件自带的 `prices.json`（本次从本机 models.json 抽取相关模型）。

## B. 家庭服务协议要点（照搬 `community-plugins/family-usage` 与 `internal/family`）
- 端点：`POST /v1/redeem`（空体，Bearer=proof(secret,email)）、`POST /v1/check`（空体，Bearer=upload）、`POST /v1/usage`（snapshot JSON，Bearer=upload）。成功：redeem 200 JSON，check 200 JSON，usage 204。
- 邀请格式：`<server>#<80hex>[.<cert b64url>]`；仅 HTTPS（或 `http://127.0.0.1:<port>`），拒绝重定向，可选叶证书 pin。
- proof = HMAC-SHA256(secret 或 salt, `"family-agy\0"+email`) 十六进制；邀请 code = proof(secret,email)[:16]；`permit.salt = sha256(secret)`。
- 上传 token = 64 hex（redeem 返回），本地 DPAPI 保存。
- snapshot：`{basis:"agy-bound-week-usd-v3", at, windows:[{pool, codes:[permit.code], read, reset, used, last, atRead, previous[], input, output, cache, unpriced, incomplete}]}`。
  - `pool` 只能是 `Gemini`/`Claude & GPT`/`Claude`/`GPT` 或 16 hex；`used` 0–100；`last` 必须落在窗口内且 ≥ permit.from；非 fullLedger 时窗口必须 `incomplete:true`。
  - 服务端按 `(成员, pool)` 保存**累计快照**（`period.put` 只在 `at` 更新且 `read` 不回退时替换，`retain` 保证金额不下降），不是增量累加。

## C. 双插件去重结论
- 协议层已经有互斥与去重，`integer/family` 源码依据：
  1. `invite.go Server.Invite`：同一个 login（邮箱）只要还有另一个成员授权有效（`Upload != ""` 或未过期）就返回 `ErrDenied` → 同一账号不可能同时持有两份不同成员身份的授权。
  2. 同一成员重新邀请会覆盖 `records[id]`（`records[id] = authorization{...}`），旧 upload token 立即失效；旧插件下次上传收到 401/403，按“撤销”停止并清理本地授权 → 这就是“接管”。
  3. `weekly.go ledger.accept/cycle.put` 以 `digest(access.writer)`（成员名）为 key 保存**每窗口累计快照**，`at<=before.At || read<before.Read` 丢弃，`retain` 不降额；两插件即便同时上报同一批调用也是替换而非相加，不会重复计数。
- 客户端补充：`agy-usage` 单实例锁（`sync.lock`）+ 退避，加入前提示“若原 Magpie 家庭组插件已加入，请先在其面板停报，再由管理员重新邀请本插件”。

## D. 实现边界与限制
- AGY 插件没有 Magpie 那样的面板；加入/查看/停报用命令行子命令（见 INSTALL.md）。
- 仅支持 Windows x64（DPAPI、Credential Manager）。
- hook 只记录锚点并异步拉起同步；`agy usage` 约 12s，会放在后台同步里，不阻塞 agent 回合。
- 未验证：AGY App（`~/.gemini/antigravity`）是否会加载本插件 hooks（App 与 CLI 共用 `~/.gemini/config/plugins`，但需真实 App 会话验证）；IDE（`antigravity-ide`）同样未验证；真实生产家庭服务器与真实 Magpie 管理端联调（本轮用 `internal/family` 真实服务端代码在 127.0.0.1 上做隔离 E2E）。

## E. Phase C 验证（2026-12-18）

### 定向单测
- `go build ./...`、`go vet ./...` 通过。
- `go test ./...`：`ok github.com/RprPayador/magpie-plus/community-plugins/agy-usage`（覆盖协议逐字节一致性 `TestProtocolParity`、hook 锚点与 response_id 去重、真实服务端规则复刻的 snapshot 校验、加入/上报/节流/断网排队退避/恢复/撤销清理、身份切换与停报、TLS 固定叶证书与拒绝重定向）。
- 构建产物为 `dist\agy-usage\` 和 `dist\agy-usage-<版本>.zip`（`build.ps1`）。
- `agy plugin validate dist\agy-usage --strict --json`：0 error / 0 warning（仅提示无 logo），解析到 hooks 组件。

### 隔离本地家庭服务 E2E（真实 `internal/family` 服务端代码 + 真实插件 exe）
环境：`D:\magpie-plus\internal\family`（只读引用，未修改）在 `127.0.0.1` 随机端口启动 `family.NewServer`，`viewers` 用随机 64-hex token 的 sha256，成员 `Alice`；插件用临时 `AGY_FAMILY_USAGE_DATA` 与临时伪造 `USERPROFILE`（不碰真实 `~/.gemini` 数据），登录身份读本机 Credential Manager 的真实邮箱；hook 通过 stdin 传 `conversationId`/`transcriptPath` 落锚点，用量来自按 AGY 会话库 protobuf 格式合成的 `steps`/`gen_metadata` 记录，配额用缓存的 `agy usage` 同格式 JSON。

结果（`run4`）：
1. `hook`：输出 `{}`，`anchors.json` 绑定当前登录邮箱并记录 `conv-e2e-1`。
2. `join --invite http://127.0.0.1:<port>#<token> --scope cli --consent`：`state=waiting`，`scope.cli=true`。
3. 第 1 次 `sync --force`：`state=sent`；`GET /v1/report` 200，`Gemini used=50 total=0.0067 Alice=0.0067`（1 次调用：in=1000/out=200/cache_read=5000）。
4. 第 2 次 `sync --force`（同一调用重复上报）：`state=sent`，report 仍 `total=0.0067`（仅 `at` 前进）→ 未重复计数。
5. 关闭服务端后 `sync --force`：`state=offline`、`retry=15000`（15s 起，指数退避上限 5 分钟），已上报时间与计数保持。
6. 同端口重新启动服务端后 `sync --force`：`state=sent`，report 仍 `total=0.0067` → 断网后补报成功、仍不重复。
7. 追加第 2 个不同 `response_id` 的调用（in=2000/out=400）后 `sync --force`：`state=sent`；report `total=0.0188`（+0.0121）→ 累计快照正确增长。
8. `srv.Revoke("E2E","Alice")` 后 `sync --force`：`state=denied`；`status` 为 `off`；数据目录仅剩 `sync.lock`，`membership.dat`/`state.dat`/`anchors.json`/`history.json`/`quota.json` 已全部清除 → 撤销后停报并清理本地授权。

### 边界
- E2E 使用的是合成会话 DB 与缓存配额 JSON；`agy usage --output-format json` 与真实 AGY 会话库读取在前序阶段已分别实测，但未在“真实 AGY 会话 + 真实生产家庭服务器”上做完整联调。
- Offline 场景验证的是 `check` 阶段失联后的退避与恢复；`/v1/usage` 发送阶段失败时的本地 `Pending` 快照路径由单元测试（`TestSyncLifecycle`）覆盖，未在真实服务端上单独复现。
