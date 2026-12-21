# agy-usage

Estimate fallback: the panel prefers the server-provided pool estimate. When it is absent, it estimates the full-window USD value from the priced current-period amounts available for that pool divided by the official used percentage. It keeps model-priced amounts separate until their USD values are summed, matches the pool reset before using local history, and labels incomplete evidence as a local lower bound. Missing or zero-valued evidence stays unknown and is shown as missing evidence.

AGY/Antigravity 原生插件。桌面侧栏的「家庭组用量」使用 AGY 的 MCP Apps 入口，可加入家庭和查看组内统计。插件通过 `hooks.json` 触发，
从 AGY 会话数据库读取 token 用量、从 `agy usage --output-format json` 读取周限额读数，按
`agy-bound-week-usd-v3` 协议上传到家庭服务。

- 协议实现：`protocol.go` 与 `community-plugins/family-usage/protocol.go` 逐字节一致（测试 `TestProtocolParity` 守护）。
- 采集使用会话 SQLite、CLI 日志和桌面逐笔响应证据，按响应编号去重。管理员为邀请开启历史回填后，插件自动补报可核验的本周历史。
- 家庭概览只读取所在组的共享池和成员汇总，并自动显示当前池的成员对比图及可核验人数。整窗倍数由管理员按池设置，美元估值优先使用服务端估值，缺失时按同池已计价成员或模型金额与官方已用比例做本地下界估算。缺少证据或只有零值时显示缺少证据。旧服务仍可显示实测比例。
- 新版扩展请求会显示服务端反向校验状态、样本数和异常信号。异常信号只保留用户可见别名或“成员”，不会把邮箱、订单台账或凭据传到成员面板。旧客户端仍收到原成员报告格式。面板中的金额是 API 价格等值，用于比较，不代表供应商账单。
- 「我的用量」按各池实际重置周期统计，每 5 分钟按模型聚合输入、输出、缓存读取和请求次数。个人明细由 Windows DPAPI 加密保存在本机，不上传。升级后需成功同步一次，切换账号或上报时间不匹配时不显示旧明细。
- 状态机：`member.go`（加入、按服务端间隔节流、离线排队与 15s→5m 退避、撤销/过期/停报清理）。
- 契约与去重结论见 `NOTES.md`；安装步骤见 `INSTALL.md`。
