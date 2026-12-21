# agy-usage-installer

Windows x64 一键安装 Antigravity 家庭组用量插件 (`agy-usage`) 的零依赖安装器，支持镜像直连优先 + GitHub Release 自动回退与强制 SHA-256 校验。

## 快速安装（Windows PowerShell）

### 方式一：PowerShell 一行脚本（免 Node.js）

```powershell
irm https://mirror.example.invalid/agy-usage/install.ps1 | iex
```

带邀请串一步完成安装与加入：

```powershell
& ([scriptblock]::Create((irm https://mirror.example.invalid/agy-usage/install.ps1))) -Invite "https://server/#<邀请码>"
```

### 方式二：npx 一键安装（需要 Node.js >= 18）

```powershell
npx agy-usage-installer
```

带邀请串直接加入：

```powershell
npx agy-usage-installer --invite "https://server/#<邀请码>"
```

### 方式三：直接运行托管的 `install.mjs`

```powershell
irm https://mirror.example.invalid/agy-usage/install.mjs -OutFile install.mjs
node .\install.mjs --invite "https://server/#<邀请码>"
```

## 常用参数

| 参数（Node CLI） | PowerShell 参数 | 说明 |
| --- | --- | --- |
| `--invite "<完整邀请串>"` | `-Invite "<完整邀请串>"` | 安装完成后自动调用 `agy-usage.exe join` 加入家庭组 |
| `--source auto\|vps\|github` | `-Source auto\|vps\|github` | 下载源策略，默认 `auto`（优先直连镜像，失败回退 GitHub Release） |
| `--version 0.4.4` | `-Version 0.4.4` | 指定插件版本，默认 `0.4.4` |
| `--mirror <URL>` | `-Mirror <URL>` | 覆盖默认镜像基地址（也可设环境变量 `AGY_USAGE_MIRROR_URL`） |
| `--dir <目标目录>` | `-Dir <目标目录>` | 插件解压目录，默认 `%LOCALAPPDATA%\agy-usage-plugin\agy-usage` |
| `--scope cli,desktop` | `-Scope cli,desktop` | 上报范围，默认 `cli,desktop` |
| `--no-history` | `-NoHistory` | 关闭 7 天历史回填（默认开启，由邀请策略控制是否允许） |
| `--no-join` | `-NoJoin` | 仅安装插件，不询问也不执行加入 |
| `--dry-run` | `-DryRun` | 仅实测下载、SHA-256 校验与环境检测，不修改本机插件与授权 |

> PowerShell 脚本同时兼容 GNU 风格参数（如 `--dry-run`、`--invite`）。

## 安全与校验说明

- **仅支持 Windows x64**：在非 Windows x64 环境运行会直接提示并退出。
- **强制 SHA-256 校验**：所有下载的压缩包在解压前都会比对 SHA-256 摘要，校验不符将立即删除临时文件并拒绝安装。
- **默认 7 天历史回填**：调用 `agy-usage.exe join` 时遵循插件默认行为（`--history=true`），如管理员邀请允许，将回填最近 7 天本周周期内可核验记录；可传 `--no-history` 关闭。
- **零第三方依赖**：Node.js CLI 仅使用 Node 18+ 内置模块。
