# agy-usage · AGY 原生家庭组用量插件

将已授权的 AGY 周限额与可核验调用，按 `agy-bound-week-usd-v3` 协议上报给家庭服务（与 Magpie 家庭组插件、管理端同一协议）。仅支持 Windows x64。

## 最短安装路径

1. 构建（需要 Go 1.26+）或解压已有的 `agy-usage-<version>.zip`，得到一个包含 `agy-usage.exe`、`plugin.json`、`hooks.json` 的目录：
   ```powershell
   cd community-plugins\agy-usage
   .\build.ps1
   ```
   产物在 `dist\agy-usage\`。
2. 安装到 AGY：
   ```powershell
   agy plugin install "C:\...\community-plugins\agy-usage\dist\agy-usage"
   agy plugin list --json
   ```
   安装后插件位于 `%USERPROFILE%\.gemini\config\plugins\agy-usage`。
3. 在 Antigravity 桌面侧栏的 **Plugins → 家庭组用量** 打开面板，粘贴管理员发来的完整邀请。选择上报的本机来源后加入，插件随后按管理员策略静默自动同步。邀请允许时，可回填最近 7 天内、本周周期内可核验的记录。CLI 与桌面使用同一份授权。

   也可以通过命令行加入：
   ```powershell
   agy-usage.exe join --invite "https://family.example/#<80位邀请>" --scope cli,desktop
   ```
   邀请通常 15 分钟失效；加入前确认 AGY 已登录账号（`agy login`），且原版 Magpie 家庭组插件没有仍在使用同一账号的授权（否则先在其面板停报）。
4. 正常使用 AGY 即可。插件核对桌面调用前后的登录和响应记录。会话钩子会自动唤醒到期同步。默认约 5 分钟同步一次，间隔由管理员调整。离线重试从 15 秒起，最多 5 分钟。

## 常用命令

```powershell
agy-usage.exe status          # 查看状态、下次同步时间、跳过原因
agy-usage.exe report          # 只读查看当前账号所属家庭
agy-usage.exe sync --force    # 立即同步一次
agy-usage.exe stop --consent  # 停报并清除本地授权、锚点、缓存与待补报
agy-usage.exe version
```

`status.state` 取值：`sent` 已上报、`offline` 断网已排队、`evidence` 没有可核验调用、`quota` 没有可核验周读数、`identity` 当前登录账号与授权不符（不上传）、`denied` 服务端已撤销（本地授权已清理）、`expired` 授权过期（已清理）、`off` 未加入。

## 统计范围

- 家庭报表按已计价模型汇总输入、输出和缓存金额。未计价的调用只统计笔数。响应编号和本机项目路径留在本机。
- 只读取 AGY 自己的会话数据库（`<app_data_dir>\conversations\<conversationId>.db`）里的 token 计数与实际服务模型，按 `response_id` 去重；不读取、不上传对话内容。
- CLI 历史要求同一份日志中有唯一匹配账号的登录事件和对应响应编号。桌面历史使用插件观察到的逐笔响应证据，也可读取本机 Magpie 已留存的逐笔账号归属索引。
- 身份取自 Windows 凭据管理器 `gemini:antigravity-unified`（退回 `gemini:antigravity`），仅取邮箱，不上传凭据与 token。
- 配额读数来自 `agy usage --output-format json`；模型价格优先读 `%USERPROFILE%\.cache\magpie\models.json`，否则用插件自带的 `prices.json`。
- 面板展示已核验用量和实际共享额度读数。日志缺失、其他设备、切号期间及缺少归属证据的旧记录可能造成部分覆盖。

## 升级 / 卸载 / 停报

- 自动升级：安装时须使用嵌入发布公钥的版本。插件在下一次策略同步时下载管理员设定的程序，校验签名与文件哈希，通过版本自检后启用。家庭授权保存在 `%LOCALAPPDATA%\agy-family-usage`。
- 手动升级：先 `agy plugin disable agy-usage`（或退出 AGY），`agy plugin install <新目录>` 覆盖，再 `agy plugin enable agy-usage`。授权在 `%LOCALAPPDATA%\agy-family-usage`，升级不会丢。
- 停报：先 `agy-usage.exe stop --consent`，再 `agy plugin uninstall agy-usage`。
- 被服务端撤销时：下次同步收到 401/403 会自动删除本地授权与缓存并停止上传。
