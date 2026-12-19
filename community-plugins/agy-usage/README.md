# agy-usage

Estimate fallback: the panel prefers the server-provided pool estimate. When it is absent, it estimates the full-window USD value from this member's priced current-period amount divided by the official used percentage, and labels the result as a local estimate. If either input is unavailable, it shows that the estimate basis is insufficient.

AGY/Antigravity 原生插件。桌面侧栏的「家庭组用量」使用 AGY 的 MCP Apps 入口，可加入家庭和查看组内统计。插件通过 `hooks.json` 触发，
从 AGY 会话数据库读取 token 用量、从 `agy usage --output-format json` 读取周限额读数，按
`agy-bound-week-usd-v3` 协议上传到家庭服务。

- 协议实现：`protocol.go` 与 `community-plugins/family-usage/protocol.go` 逐字节一致（测试 `TestProtocolParity` 守护）。
- 采集使用会话 SQLite、CLI 日志和桌面逐笔响应证据，按响应编号去重。管理员为邀请开启历史回填后，插件自动补报可核验的本周历史。
- 家庭概览只读取所在组的共享池和成员汇总。整窗倍数由管理员按池设置，美元估值仅在服务端有足够依据时显示。旧服务仍可显示实测比例。
- 「我的用量」按各池实际重置周期统计，每 5 分钟按模型聚合输入、输出、缓存读取和请求次数。个人明细由 Windows DPAPI 加密保存在本机，不上传。升级后需成功同步一次，切换账号或上报时间不匹配时不显示旧明细。
- 状态机：`member.go`（加入、按服务端间隔节流、离线排队与 15s→5m 退避、撤销/过期/停报清理）。
- 契约与去重结论见 `NOTES.md`；安装步骤见 `INSTALL.md`。
