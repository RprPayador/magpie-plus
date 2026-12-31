# 家庭组与客户台账 Agent 结构化管理 API（`/v1/agent/*`）

本文档定义面向 Agent（如 yuuko 等受授权智能体）及命令行自动化工具的标准化 JSON API，聚合「家庭组实时额度 + 成员分桶用量 + 客户台账 + 订单收支 + 待办预警」，并提供带**乐观锁**、**24h 幂等重放**与 **`dryRun` 无副作用预演**的受控写入能力。

- 服务端实现：`internal/family/agent_api.go`（路由挂载于 `internal/family/customers.go` 与 `internal/family/server.go`）
- Magpie 管理代理桥接：`internal/gui/family.go`（`/api/artifacts/family/agent/*`）与 `internal/family/client.go`（`Client.AgentProxy`）
- 本机免粘贴调用助手：`scripts/family-agent-api.ps1`
- 单元测试：`internal/family/agent_api_test.go`、`internal/gui/family_test.go`

---

## 一、鉴权与安全边界

1. **服务端直连（`family-usage` 监听 `127.0.0.1:3496`）**
   - 必须通过 HTTP 头携带管理员凭据：`Authorization: Bearer <admin.key>`（与 `/v1/admin` 同等级别，恒定时间比对）。
   - **严禁在查询串中传递任何密钥**：包含 `key`、`token`、`admin`、`secret`、`auth`、`authorization`、`api_key`、`apikey`、`bearer`、`password` 参数名或包含真实密钥原文的请求一律返回 HTTP `401`（`unauthorized`）。
   - 拒绝携带 `Origin` 头的跨站直连请求（返回 `403` `unauthorized`）。
   - 所有响应强制附带 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff`、`Content-Type: application/json; charset=utf-8`，严禁在日志或响应中回显管理员密钥、上传令牌或 OAuth 凭据。
2. **经由 Magpie 管理代理（`/api/artifacts/family/agent/*`）**
   - 复用 `familyAdminGuard`：本机仅接受原生窗口或回环直连且已配置管理员密钥的请求；远端网页模式须通过已登录 Web 会话 + `webOrigin` / `webPeer` 反向代理白名单 + 写操作同源 `Origin` 校验。
   - 代理透明转发 `GET`、`POST`、`PATCH`、`DELETE` 及 `Idempotency-Key`、`X-Expected-Revision`、`If-Match` 头，由服务端自动注入本机 `admin.key` 并透传上游 JSON 信封。

---

## 二、统一 JSON 信封与机器错误码

### 成功响应
```json
{
  "ok": true,
  "apiVersion": "v1",
  "revision": 26,
  "serverTime": 1797793200,
  "data": { ... }
}
```

### 失败响应
```json
{
  "ok": false,
  "apiVersion": "v1",
  "revision": 26,
  "error": {
    "code": "revision_conflict",
    "message": "revision mismatch",
    "details": {
      "expectedRevision": 25,
      "currentRevision": 26
    }
  }
}
```

### 机器错误码一览

| `error.code` | HTTP 状态码 | 含义 |
| --- | --- | --- |
| `unauthorized` | `401` / `403` | 缺少或无效的管理员 Bearer 凭据、查询串含密钥参数或非法 `Origin` |
| `not_found` | `404` | 路由、家庭组、客户、订单或授权记录不存在 |
| `revision_conflict` | `409` | 传入的 `expectedRevision` 与服务端当前 `revision` 不一致 |
| `validation_error` | `400` | 参数格式错误、周期重叠、删除非空家庭组、缺少必填项等 |
| `cooldown_active` | `429` | 触发 VPS 官方刷新时所有目标主号均处于 3 分钟防风控冷却期内 |
| `idempotency_conflict` | `409` | 同一 `(action, idempotencyKey)` 在 24 小时内使用不同请求体重复提交 |
| `internal_error` | `500` | 服务端持久化或内部序列化异常 |

---

## 三、只读聚合查询端点（零副作用）

所有 `GET /v1/agent/*` 接口均为纯只读，不修改 `customers.json`，也不触发后台刷新队列。

| 方法与路径 | 说明 | 查询参数 |
| --- | --- | --- |
| `GET /v1/agent/overview` | 一次获取全局运营总览：`summary`（家庭数/席位/付费客户/空位/周总 USD & Token/到期/超软上限/关闭静默升级成员数/落后组/未授权主号）、`autoRefresh`（VPS `1h` 自动刷新 + `50m` 懒惰去重配置及最近巡检统计）、`families[]` 精简聚合卡、`finance`、`updates`（`agy`/`magpie` 最新上架版本、全局 `autoUpgrade` 与单成员覆盖清单 `memberOverrides`）、`alerts[]` | `expiringDays`（默认 `7`）、`mask`（`true`/`false`） |
| `GET /v1/agent/customers` | 联表聚合客户列表：档案（含 `autoUpgrade` 单成员覆盖与 `effectiveAutoUpgrade` 生效状态）+ 全部订单 + 有效服务期与剩余天数 + 多设备槽位（`deviceCount`、`devices[]`，含单设备 `unpriced`/`unpricedModels`）+ 所属家庭各池用量/软上限/未定价模型明细 + 邀请状态与客户端在线心跳 | `q`、`family`（支持 `unassigned`）、`product`、`status`（`active`/`expiring`/`expired`/`unassigned`/`upcoming`）、`exempt`、`overLimit`、`autoUpgrade`（按 `effectiveAutoUpgrade` 筛选）、`expiringDays`、`sort`（`expiry`/`spend`/`name`/`updated`，支持 `-` 降序）、`order`（`asc`/`desc`）、`limit`、`offset`、`mask`（`true` 脱敏邮箱与联系方式） |
| `GET /v1/agent/customers/{id}` | 单客户 360° 完整档案，含多设备明细 `devices[]`、各池 `timeline` 时序点列与 `models` 模型细分；`{id}` 支持 1-based 编号（如 `1`）、`stableId`（`cust_...`）或精确邮箱 | `expiringDays`、`mask` |
| `GET /v1/agent/families` | 全部家庭组完整结构化视图：主号、容量倍数（`1× Pro` / `20× Ultra`）、各池实时余量/估值/落后对齐/反代审计/聚合时序、成员（含 `deviceCount`/`devices[]`）与空余可售席位列表、VPS 刷新状态 | `expiringDays`、`mask` |
| `GET /v1/agent/families/{name}` | 单个家庭组完整视图（不存在返回 `404 not_found`） | `expiringDays`、`mask` |
| `GET /v1/agent/finance` | 按币种（CNY 等，精确返回分 `Fen` 与元 `Yuan`）、月份、家庭、产品维度汇总订单数、实收、成本、毛利、待核实/欠款订单列表与续费意向统计 | `month`（`YYYY-MM`）、`family`、`product`、`currency`（3 字母 ISO）、`expiringDays`、`mask` |
| `GET /v1/agent/alerts` | 按优先级排序（`high` > `medium` > `info`）的结构化运维待办清单：到期/即将到期、超软上限、额度落后最新消费、VPS 主号未授权、活跃上报成员离线超 24h、空余可售席位 | `expiringDays`（默认 `7`）、`mask` |
| `GET /v1/agent/schema` | 自描述 OpenAPI 3.1 风格接口清单（路由、参数、字段、错误码与写入语义），方便任意 Agent 零查源码自发现调用 | 无 |

---

## 四、受控写入与操作端点（乐观锁 + 幂等 + `dryRun` 预演）

### 通用安全机制
- **乐观锁**：请求体传入 `"expectedRevision": 26` 或请求头传入 `X-Expected-Revision: 26`（亦兼容 `If-Match`）。版本不匹配时返回 `409 revision_conflict` 与最新 `currentRevision`。
- **24 小时幂等**：请求体传入 `"idempotencyKey": "<key>"` 或请求头传入 `Idempotency-Key: <key>`。服务端按 `(action, key)` 在内存与私有目录 `agent_idempotency.json`（`0600`）保留 24 小时结果：
  - 同 key + 同 payload 重放：直接返回首次结果（附 `X-Idempotency-Replayed: true`），不重复落盘、不递增 `revision`（即使原请求带了旧 `expectedRevision` 也能安全重试）；
  - 同 key + 不同 payload：返回 `409 idempotency_conflict`。
- **`dryRun` 预演**：请求体传 `"dryRun": true` 或查询串加 `?dryRun=true`。服务端执行全部参数、权限、冲突和重叠校验，返回 `wouldChange`、`nextRevision`、`diff` 与 `preview`，**绝不落盘修改任何数据、绝不消费幂等键**。

### 写入端点一览

| 方法与路径 | 功能 | 核心请求体字段 |
| --- | --- | --- |
| `POST /v1/agent/families` | 新建家庭组或更新主号/各池整窗容量倍数 | `name`（必填）、`owner`（可选邮箱，空串清除）、`capacities`（可选 `{"Gemini": 20, "Claude & GPT": 20}`，`0` 清除） |
| `DELETE /v1/agent/families/{name}` | 删除空家庭组（若仍有成员分配则返回 `400 validation_error`） | 可选 `expectedRevision`、`idempotencyKey`、`dryRun` |
| `POST /v1/agent/customers` | 新增客户（支持 `family: ""` 暂不分组） | `email`（必填）、`salutation`、`contact`、`source`、`intent`、`note`、`family`、`displayName`/`alias`、`exempt`/`viewOnly`、`autoUpgrade`（可选 `*bool`，省略/`null` 继承全局默认开启、`false` 关闭该成员静默升级、`true` 显式开启）、`quotaLimitX`、`quotaLimitPct`、`usageSince`（可选 Unix ms）、`order`（必填首笔订单：`start`、可选 `startAt` Unix ms、`end`、`fen` 或 `yuan`、`product`，可选 `costFen`/`costYuan`、`currency`、`paidAt`、`status`、`note`）；响应与读回 JSON 暴露 `effectiveUsageSince` 与 `effectiveAutoUpgrade` |
| `PATCH /v1/agent/customers/{id}` | 增量更新客户资料（仅修改传入的非空字段；变更 `family` 时自动轮换成员标识使旧授权失效；`effectiveUsageSince` 前进时自动静默清洗旧分桶） | `salutation`、`contact`、`source`、`intent`、`note`、`family`、`displayName`/`alias`、`exempt`/`viewOnly`、`autoUpgrade`（`false` 关闭该成员静默升级、`true` 显式开启、`null` 清除覆盖恢复继承全局策略）、`quotaLimitX`、`quotaLimitPct`、`usageSince`（`0` 清除显式截断，非主号仍受订单起点约束） |
| `POST /v1/agent/customers/{id}/limit` | 快捷设置或清除单客户个人软上限标记（纯提示，绝不拦截使用） | `quotaLimitX`、`quotaLimitPct`、`clear: true` |
| `POST /v1/agent/customers/{id}/orders` | 新增/续费订单（严格校验周期不重叠与金额范围；返回 `effectiveUsageSince` 与 `scrubbed`） | `start`、`startAt`（可选 Unix ms；省略或 `0` 按 `start` `00:00` `Asia/Shanghai` 解析）、`end`、`fen`/`yuan`、`product`、`costFen`/`costYuan`、`currency`、`paidAt`、`status`、`note` |
| `PATCH /v1/agent/orders/{orderId}` | 修正既有订单字段并重校验不重叠边界（`orderId` 形如 `ord_<12hex>_<start>`，也支持 `<id>:<start>`）；`effectiveUsageSince` 前进时自动静默清洗早于起点的已存分桶并防反弹 | `product`、`fen`/`yuan`、`costFen`/`costYuan`、`currency`、`paidAt`、`start`、`startAt`（可选 Unix ms；`0` 清空回退为 `start` 日期 `00:00`）、`end`、`status`、`note` |
| `POST /v1/agent/invites` | 签发一次性或成员级多设备复用邀请码（支持单人最多 5 台活跃/待兑换设备：可选 `maxUses` `1`–`5`，省略或 `0` 默认 `1` 一次性；`maxUses > 1` 时同一邀请码每次 `/v1/redeem` 原子签发独立 `deviceId`/`uploadToken`/`sessionSalt` 与自动编号标签，直至用尽、达到 5 台上限、过期或撤销；`mode: "add_device"` 在已有活跃设备时默认保留旧设备，`mode: "replace"` / `replaceExisting: true` 仅在签发时一次性替换旧设备、后续复用兑换只增不踢；可选 `deviceLabel`、`ttl`/`ttlMinutes` 5m–72h、默认 15m；响应返回 `maxUses`/`uses`/`remainingUses`）或撤销单台设备（`deviceId`，撤销待兑换复用码不影响已激活设备）/全部设备（省略 `deviceId`）；非主号首次签发不再默认倒扫 7 天（`HistoryFrom` 收口至 `max(effectiveUsageSince, issuedAt)`），亦可通过可选 `historyFrom`（Unix ms，`[now-7d, now)`）精确指定断联回填起点（非主号自动钳制至不早于 `effectiveUsageSince`），返回 `effectiveUsageSince`；全新槽位默认 `allowNativeRemote: false`（仅用于 `agy-usage` 插件或本机直连），仅在给原版 Magpie 1.2.6 / 远程 `magpie-plus` 成员发码时显式传 `allowNativeRemote: true`（`action=revoke` 传入 `allowNativeRemote: true` 或非零 `maxUses` 返回 `400 validation_error`）；邀请码严禁写入服务端普通日志 | `action`（`issue` 默认 / `revoke`）、`customerId` 或 `email`、`mode`（`add_device`/`replace`）、`replaceExisting`（`bool`）、`maxUses`（可选 `1`–`5`，省略或 `0` 默认 `1`，仅 `issue` 支持）、`deviceLabel`（可选设备备注）、`deviceId`（仅 `revoke`）、`backfill7d`（`bool`）、`historyFrom`（可选 Unix ms 精确回填起点，`[now-7d, now)`）、`ttl`（如 `"12h"`）、`ttlMinutes`（`5`–`4320`）、`allowNativeRemote`（`bool`，默认 `false`，仅 `issue` 支持；已绑定 `agy >= 0.4.6` 的槽位即使开启仍强制拦截伪冒） |
| `POST /v1/agent/refresh` | 触发 VPS 美区出口官方 `agy usage` 按需刷新（严格遵守 3 分钟单号冷却与 8–12 秒串行错峰；与后台每小时自动刷新 + 50 分钟懒惰去重巡检互补，后台可通过 `FAMILY_VPS_AUTO_REFRESH_INTERVAL` / `FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW` 调整） | `family`（可选，省略则刷新全部已绑定主号的家庭组） |

---

## 五、本地调用助手快速上手（`scripts/family-agent-api.ps1`）

脚本自动读取 `%USERPROFILE%\.magpie-family.json`（不向 stdout/stderr 打印任何凭据）；优先直连本机隧道（如 `127.0.0.1:33496`），若隧道未通自动（或通过 `-ViaSsh <ssh-host>`）走 SSH 调远端 `127.0.0.1:3496`。

```powershell
# 1. 全局运营总览
.\scripts\family-agent-api.ps1 -Endpoint overview

# 2. 巡检待办预警（7 天内到期、超软上限、落后读数、未授权主号、空余席位）
.\scripts\family-agent-api.ps1 -Endpoint alerts -Query "expiringDays=7"

# 3. 筛选 Family-B 客户并脱敏展示（适合直接贴进对话）
.\scripts\family-agent-api.ps1 -Endpoint customers -Query "family=Family-B&mask=true"

# 4. 查询单个家庭组详情（含实时余量、成员、软上限与反代审计）
.\scripts\family-agent-api.ps1 -Endpoint families/Family-A

# 5. 查询收支财务统计
.\scripts\family-agent-api.ps1 -Endpoint finance

# 6. 自发现 OpenAPI 3.1 清单
.\scripts\family-agent-api.ps1 -Endpoint schema

# 7. 无副作用预演设置客户软上限（绝不落盘修改任何真实数据）
.\scripts\family-agent-api.ps1 -Method POST -Endpoint customers/1/limit -Body '{"quotaLimitX":1}' -DryRun

# 8. 正式写入（带乐观锁 + 幂等键示例）
.\scripts\family-agent-api.ps1 -Method PATCH -Endpoint customers/1 `
  -Body '{"intent":"高"}' -ExpectedRevision 26 -IdempotencyKey "intent-u1-20261221"

# 9. 签发默认邀请码（allowNativeRemote 默认 false，用于 agy-usage 插件或本机直连；先 -DryRun 预演）
.\scripts\family-agent-api.ps1 -Method POST -Endpoint invites `
  -Body '{"action":"issue","customerId":"1","deviceLabel":"MacBook"}' -DryRun

# 10. 给原版 Magpie 1.2.6 / 远程 magpie-plus 成员签发邀请码（显式传 allowNativeRemote: true）
.\scripts\family-agent-api.ps1 -Method POST -Endpoint invites `
  -Body '{"action":"issue","customerId":"1","deviceLabel":"远程Magpie","allowNativeRemote":true}' `
  -ExpectedRevision 26 -IdempotencyKey "invite-u1-native-20261227"
```

---

## 六、验证命令

```powershell
go test -count=1 ./internal/family/...
go test -count=1 -tags nogui -run "TestFamily|TestRemoteAgents|TestEveryRoute" ./internal/gui
go test -count=1 ./internal/cli -run "TestEveryRouteHasACommandOrIsNamed"
go vet ./internal/family/... ./cmd/family-usage/... ./internal/gui/... ./internal/cli/...
```
