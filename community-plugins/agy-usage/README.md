# agy-usage

AGY/Antigravity 原生插件。桌面侧栏的「家庭组用量」使用 AGY 的 MCP Apps 入口，可加入家庭和查看组内统计。插件通过 `hooks.json` 触发，
从 AGY 会话数据库读取 token 用量、从 `agy usage --output-format json` 读取周限额读数，按
`agy-bound-week-usd-v3` 协议上传到家庭服务。

- 协议实现：`protocol.go` 与 `community-plugins/family-usage/protocol.go` 逐字节一致（测试 `TestProtocolParity` 守护）。
- 采集使用会话 SQLite、CLI 日志和桌面逐笔响应证据，按响应编号去重。管理员为邀请开启历史回填后，插件自动补报可核验的本周历史。
- 状态机：`member.go`（加入、15 分钟节流、离线排队与 15s→5m 退避、撤销/过期/停报清理）。
- 契约与去重结论见 `NOTES.md`；安装步骤见 `INSTALL.md`。
