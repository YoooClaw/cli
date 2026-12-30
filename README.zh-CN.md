# YoooClaw CLI

[English](README.md) | 简体中文

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Go native](https://img.shields.io/badge/native-Go-00ADD8.svg)](https://go.dev/)

yoooclaw 独立 CLI 工具 —— **自带后台守护进程（daemon），不依赖 openclaw 客户端在线**，为人类与 AI Agent 而生。本地接收手机通知、Relay 隧道、录音 ASR、灯效规则评估，统一 `--format` 输出，随包发布 Agent Skill 开箱即用。

Service-oriented 命令树、三层命令体系、Agent-Native。

[安装](#安装与快速开始) · [Agent 技能](#agent-技能) · [鉴权](#鉴权) · [命令体系](#三层命令体系) · [进阶](#进阶用法) · [安全](#安全与风险提示) · [贡献](#开发与贡献)

## 为什么用 yoooclaw？

- **自带守护进程** —— 本地 daemon 收通知、跑规则、连 Relay，不依赖 openclaw 客户端在线
- **Agent-Native** —— 随包 [Skill](skills/) 开箱即用，Agent 零额外配置直接调 `yoooclaw` 命令
- **三层命令体系** —— Shortcuts（人/AI 友好）→ Service Commands（结构化）→ Raw API（全覆盖），按粒度选择
- **纯读磁盘的查询** —— 通知 / 语音输入 / 录音 / 图片 / 已同步网页查询直接读 `~/.yoooclaw`，不需要 daemon 在跑
- **统一输出契约** —— `--format json|pretty|table|ndjson`，成功失败同通道、结构可预测；本地 CLI 错误返回非零退出码，Raw/daemon HTTP 响应请同时检查 `ok` / HTTP status
- **凭据安全** —— OS keychain 优先存储，多 api-key 管理，gateway token 鉴权本地 ingest
- **Go 原生二进制** —— 支持 macOS、Linux 和 Windows

## 能力一览

| 领域                  | 能力                                                         | daemon |
| --------------------- | ------------------------------------------------------------ | ------ |
| 📱 通知 Notification  | 按时间/应用/发送人/关键词查询，今日/最近摘要，多维聚合统计，大批量分片总结 | 🟢     |
| 🔄 同步 Sync          | 扫描/迭代未处理通知、按日期取详情、提交批次，供记忆系统消费   | 🟢     |
| 🗣️ 语音输入 Voice     | 列举/搜索每日 JSONL 口述历史、发现近期桌面 App ID/名称、检查可选音频 | 🟢     |
| 🎙️ 录音 Recording     | 统一查询 YoooClaw Capture 与智能硬件录音，并提供硬件 ASR 配置和事件流 | 🟢     |
| 🖼️ 图片 Image         | 列举与查询图片、本地路径 / 缩略图解析                        | 🟢     |
| 🌐 网页 Web            | 列举与搜索已同步网页、解析 Markdown 文件与存储目录路径       | 🟢     |
| 💡 灯效 Light         | 下发灯效指令到硬件（段 / 预设 / 规则三选一），或只在硬件屏幕显示文字 | 🟡     |
| 📐 灯效规则 Lightrule | 「通知 → 灯效」持久规则的增删改查、启用 / 停用               | 🟡     |
| ✅ 待办 Todo          | 云端待办的查询、创建、修改、完成 / 恢复与删除                 | 🟢     |
| 📦 迁移 Transfer      | 通过 OSS 任务 ID 或本地包在环境间迁移通知、录音、网页等数据   | 🟢/🟡  |
| ⏰ 监控 Monitor       | cron 驱动的定时通知监控任务                                  | 🟡     |
| 🔌 隧道 Tunnel        | Relay 隧道状态、强制重连、本地 ingest 回环自检               | 🟡     |
| 🛡️ 网关 Gateway       | 模拟手机端调 daemon，校验本地连通与鉴权                      | 🟢/🟡  |
| 📋 日志 Log           | daemon 日志检索与 error 级筛选                               | 🟢     |
| ⚙️ 基础设施           | config / profile / auth / daemon / owner / migrate / update / doctor / uninstall | 🟢/🔵/🟡  |
| 🧩 技能 Skills        | 把随包 SKILL.md 安装到 Agent 可发现目录                      | 🟢     |

> daemon 标记：🟢 不需要 daemon · 🟡 需要 daemon 在跑 · 🔵 管理 daemon 自身。

## 安装与快速开始

原生安装器提供 `yoooclaw` 和 `yc` 两个命令。macOS 和 Linux 支持 x64 和 ARM64，Windows 提供 x64 版本，ARM 设备可通过系统的 x64 兼容层运行。

### Windows

在 PowerShell 5.1 或更高版本中运行以下命令，无需管理员权限。

```powershell
irm https://artifact.yoooclaw.com/cli/install.ps1 | iex
```

默认写入 `%LOCALAPPDATA%\YoooClaw\bin`，安装 `yoooclaw.exe` / `yc.exe`，并自动加入当前用户 PATH。指定版本或覆盖升级：

```powershell
& ([scriptblock]::Create((irm https://artifact.yoooclaw.com/cli/install.ps1))) -Version 0.19.0 -Force
```

不传 `-Skill` 时只安装 CLI。要同时安装 Skill，请指定 `-Skill claude` 或 `-Skill codex`。省略 `-Edition` 时，首次安装默认个人版，升级保留当前选择。用 `-Edition personal` 切回个人版。以下示例为 Claude 安装企业版。

```powershell
& ([scriptblock]::Create((irm https://artifact.yoooclaw.com/cli/install.ps1))) -Skill claude -Edition enterprise -Force
```

如果检测到旧版全局 npm 包，安装器会先确认新的原生 CLI 可执行，再自动运行 `npm uninstall -g @yoooclaw/cli` 清理旧包；传 `-KeepNpm`
可选择保留。npm 清理异常不会撤销已经验证可用的新版本。

Windows 上的凭据以明文存储在 `~/.yoooclaw/credentials.json`，`yoooclaw doctor` 会提示此项。daemon 通过 HTTP 正常关闭。

### macOS / Linux

```bash
# 自动检测平台并校验下载的二进制文件
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh | sh

# 如需安装器自动把 bin 目录加入 shell PATH，请显式开启
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh \
  | sh -s -- --modify-path

# 指定版本 / 安装目录 / 覆盖
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh \
  | sh -s -- --version 0.19.0 --dir ~/bin --force
```

Unix 安装器默认不会修改 shell 启动文件；只有显式传入 `--modify-path` 才会写入 PATH。
Windows 安装器默认写入用户 PATH；传 `-NoModifyPath` 可关闭。

Linux Agent 中出现 `yoooclaw: command not found`，但普通终端可用时，请先使用安装器输出的完整路径（例如 `/home/admin/.local/bin/yoooclaw --version`）。非交互、非登录的 `bash -c` 通常不读取 `.profile` / `.bashrc`，所以 `--modify-path` 和重新打开终端不一定能修复 Agent 的 PATH。应在 **Agent runner / 服务的启动环境**中把实际安装目录加入 PATH，再重启对应进程；当前 Bash 会话也可执行 `export PATH="$HOME/.local/bin:$PATH"` 临时修复。安装器验证二进制可运行，不代表已经运行的 Agent 能按命令名找到它。

直装支持平台：`darwin-arm64` / `darwin-x64` / `linux-x64` / `linux-arm64` / `win32-x64`。也可从 [GitHub Releases](https://github.com/YoooClaw/cli/releases?q=cli-v) 手动下载（同 release 内 `checksums.txt` 校验）。

### 无影云电脑无人值守安装

专用脚本会安装 CLI、写入 account API key、初始化默认配置、为指定 Agent 宿主安装 Skills，并启动 daemon（优先启用登录自启；用户级服务管理器不可用时降级为 detached daemon）。`--skill` 为必填参数；首次安装需要 `--api-key`，已有凭据的升级可省略（保留现有凭据）：

对 Claude / Codex，脚本还会在已安装的 YoooClaw Skills 中写入本机 CLI 的绝对路径及所选 profile，指导 Agent 使用完整命令，不依赖 `~/.local/bin` 是否在 PATH 中。重复安装会更新这段配置；已有 Agent 会话需重新加载 Skills 或新建会话。其他宿主暂时只输出完整路径提示。

```bash
export YOOOCLAW_API_KEY='ock-xxxx'
curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
  | sh -s -- --api-key "$YOOOCLAW_API_KEY" --skill claude --env production

# Codex 宿主；重装/升级时覆盖 binary 与已安装 Skills（已有凭据时可省略 --api-key）
curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
  | sh -s -- --skill codex --env development --force
```

**首次安装默认个人版，升级时保留已选的 Skill 版本。** 无影和通用安装脚本都支持在 `--skill claude` 或 `--skill codex` 后加 `--edition enterprise` 选择企业版，或加 `--edition personal` 切回个人版。

当前 CLI 的 `--skill` 支持 `claude`、`codex`；该参数直接传给 CLI 的 Skill adapter，未来加入 DeepSeek Harness 等宿主后安装脚本无需改变。`--env` 支持 `development`、`test`、`production`，默认读取 `PHONE_NOTIFICATIONS_ENV`，未设置时使用 `production`，并持久化到 profile 配置供 systemd 服务使用。live 脚本默认安装发布它的同版本 CLI——由于预发布版不会覆盖 live 脚本和 `latest` 标记，默认装到的一定是正式版；也可显式传 `--version`（安装 beta 的唯一途径）、`--dir`、`--profile` 与 `--modify-path`。脚本不会打印 API key，并通过 stdin 写入权限为 `0600` 的共享凭据文件；建议像示例一样引用环境变量，避免在 shell 历史中留下明文。

> `yc update check`（兼容入口 `yc update self`）检查当前账号在灰度平台有资格更新的版本；`yc update install` 交给后台安装进程执行。需要 API Key。

### 快速开始（人类用户）

```bash
# 1. 交互式首次向导：生成 config + gateway token，并自动拉起 daemon
yoooclaw config init

# 2. 查鉴权与环境是否就绪
yoooclaw auth status
yoooclaw doctor

# 3. 开始用：纯读磁盘查通知，不需要 daemon
yoooclaw notification +today
```

### 快速开始（AI Agent）

> 以下步骤面向 AI Agent，部分需用户在终端确认。查询类命令纯读磁盘即可，控制类命令需 daemon 在跑。

```bash
# 1. 用 stdin 注入配置完成初始化（避免交互），随后自动起 daemon
yoooclaw config init --non-interactive --from-file -

# 2. 确认 daemon 在跑、隧道已连
yoooclaw daemon status
yoooclaw tunnel status

# 3. 流式查询通知（基于磁盘最新数据，勿依赖记忆）
yoooclaw notification summary --app 微信 --from 2026-06-01T00:00:00+08:00 --format json

# 4. 把随包 Skill 装到当前 Agent 的发现目录
yoooclaw skills install
```

## Agent 技能

[内置 Skill](skills/) 随 CLI 一起发布。安装 CLI 后，先查看当前版本提供的 Skill，再为使用的 Agent 运行对应的安装命令。

```sh
yoooclaw skills list --agent claude
yoooclaw skills list --edition enterprise                     # 预览 B 端，不修改配置
yoooclaw skills install --agent codex                         # 首次默认 C 端
yoooclaw skills install --agent claude --edition enterprise --force  # 选择 B 端
yoooclaw skills install --agent claude --force                # 沿用 B 端
yoooclaw skills install --agent claude --edition personal --force    # 切回 C 端
```

使用 `yoooclaw skills targets` 查看安装目录。每个目录的 `.yoooclaw-skills.json` 独立保存选择。无配置的旧安装按 C 端处理，即使原来已安装过企业 Skill。B 端额外安装 `yoooclaw-share` 和 `yoooclaw-knowledge`。切回 C 端会移除 CLI 管理的这两个 Skill。两端共用其他 Skill、CLI 命令和 RPC。

新增 Skill 时，将目录名写入 [skills/manifest.json](skills/manifest.json) 的一个分组。`shared` 两版共用，`personal` 仅个人版安装，`enterprise` 仅企业版安装。CI 会检查漏配、重复和无效目录。

OTA 刷新 Claude Skill 时沿用已保存的选择。手动升级后可对原安装目录重新运行安装命令并加 `--force`，再重启 Agent 会话。

| Skill                           | 说明 |
| ------------------------------- | ---- |
| `yoooclaw-media-generate`     | 使用 Python 3 生成图片和最长 30 秒的视频；从 `~/.config/yoooclaw/credentials` 读取 `MODEL_PROXY_API_KEY` |
| `yoooclaw-context-query`        | 查询手机上传记录、已保存文件、通知、日程、位置、健康、语音输入、录音、网页和同步图片，支持跨来源查询 |
| `yoooclaw-context-to-memory` | 从通知、日程、位置、健康与网页提炼有来源的记忆，验证持久写入后确认精确批次 |
| `yoooclaw-knowledge`            | 通过 `yoooclaw knowledge` 查询本组织知识库并回答问题，按需注明出处 |
| `yoooclaw-voice-hotwords`       | 查看、添加和删除云端语音识别热词 |
| `yoooclaw-light`                | 通过独立 CLI 播放一次性灯效并管理「通知 → 灯效」持久规则 |
| `yoooclaw-todo`                 | 管理个人 App 待办，查询指定的待办列表或事项 |
| `yoooclaw-share`                | 发起、转发和查询企业分享，读取分享文本、下载文件 |
| `yoooclaw-data-transfer`        | 默认通过 OSS 任务 ID、也可用本地包在两个环境之间迁移数据（通知、录音、网页，可选音频/图片），与 OpenClaw 插件 `ntf transfer` 的包互通 |
| `yoooclaw-tunnel-debug`         | 排查鉴权、daemon、ingest、Relay WebSocket 与手机同步链路（🟡） |

## 鉴权

yoooclaw 的鉴权围绕两类凭据：**api-key**（account 级，签名手机端上行 ingest）与 **gateway token**（本地 daemon HTTP 鉴权）。多数命令为本地检查（🟢），`auth check` 会端到端调 daemon（🟡）。

| 命令                               | 说明                                                     |
| ---------------------------------- | ---------------------------------------------------------- |
| `auth set-api-key <key>`           | 设置/轮换 account 级 default api-key（`-` 从 stdin 读）  |
| `auth add-api-key <key>`           | 新增一条 multi-key api-key，可带 `--label` / `--default` |
| `auth list-api-keys`               | 列出 api-key 条目（key 自动遮罩）                        |
| `auth set-default-api-key <label>` | 切换 default api-key                                     |
| `auth remove-api-key <label>`      | 删除指定 label 的 api-key                                |
| `auth token-rotate`                | 生成新 gateway token；daemon 在跑时随后 restart 生效     |
| `auth status`                      | 显示鉴权状态（本地检查，不调 daemon）                    |
| `auth check`                       | 端到端鉴权体检（调 daemon `/daemon/status`）             |

```bash
# 从 stdin 安全写入 default api-key，并存入 OS keychain
echo "ock-xxxx" | yoooclaw auth set-api-key - --keychain

# 多设备/多客户端：按 label 管理多条 api-key
yoooclaw auth add-api-key - --label phone-a --default
yoooclaw auth list-api-keys

# 轮换 gateway token 后让 daemon 生效
yoooclaw auth token-rotate
yoooclaw daemon restart
```

## Daemon 开机自启

初始化 active profile 时，默认注册用户登录自启并立即启动 daemon：macOS 使用
launchd，Linux 使用 systemd user service，Windows 使用计划任务。整个流程不安装
系统级服务，也不需要管理员权限。

```bash
yoooclaw daemon autostart status
yoooclaw daemon stop                 # 只停止本次登录，自启保持开启
yoooclaw daemon start                # 立即启动，不改变自启偏好
yoooclaw daemon autostart disable    # 立即停止，并关闭以后登录自启
yoooclaw daemon autostart enable     # 开启自启并立即启动
yoooclaw daemon logs --supervisor    # 查看系统服务启动失败日志

yoooclaw config init --no-start      # 开启自启，但当前不启动
yoooclaw config init --no-autostart  # 当前启动，但不开启自启
```

自启服务始终跟随 active profile；`profile use` 会在 profile 间转移正在运行的
daemon，但会保留用户手动 stop 后的停止状态。Linux 默认随用户服务管理器启动；是否
通过 `yoooclaw daemon autostart enable --boot` 显式开启当前系统用户的 linger，支持无人登录时开机启动。
`daemon autostart status` 会显示 `linger`、`unitEnabled`、`bootEnabled` 和 `bootWarning`，
`doctor` 会提示未具备开机自启条件。关闭本应用自启不会关闭 linger，以免影响其他用户服务。
从尚无自启偏好的旧版本升级时，即使 daemon 当时处于停止状态，也会为已初始化的
active profile 注册自启；用户明确执行过 `autostart disable` 或 Hermes 正在持有
owner 时不会被覆盖。

`profile use` / `profile delete` 切换时会先等旧 profile 的 daemon 真正释放**账号级
Relay 消费锁**再继续（防止旧进程还没退干净就把生产消息落错 profile），OS 托管自启
动的一并跟着停 / 起。

### Linux 自启与凭据重载诊断

运行 `yoooclaw daemon logs --diagnostics --lines 100` 一次汇总 daemon 日志、
`daemon-supervisor.log`、锁文件/进程身份、自启状态及 Linux 本次启动的服务 journal。
CLI 不在 PATH 时使用 `/usr/local/bin/yoooclaw` 等实际安装路径。

`service.entry` / `daemon.ready` 标明版本、PID、profile、配置路径及实际监听端口；
`status.observed` / `reload.request` 对照系统服务状态，并区分锁不存在、无法读取、
进程死亡、可执行文件不匹配和命令行不匹配；`systemd.command_begin/end` 记录服务操作及失败原因。
`credentials.reload_applied` 记录重载前后的来源、label、脱敏 SHA-256 指纹和隧道增删重启结果。
它只代表本地配置已应用，连接成功需随后出现 `connected`；401/403 会单独提示服务端鉴权拒绝。
日志不输出完整 key、gateway token 或凭据文件内容。若连 `service.entry` 都没有，优先检查汇总中的
systemd/journal；应用进程尚未运行时无法自行写启动日志。

## 存储所有权：CLI ↔ Hermes 插件

`~/.yoooclaw/profiles/<profile>/writer.lock` 保证同一 profile 同一时刻只有一个存储
写者。Hermes 插件以 daemonless 模式运行时持有这把锁，此时 `daemon start` /
`daemon run-foreground` 会被拒绝并返回 `YOOOCLAW_DAEMON_DISABLED_BY_PLUGIN`；
Windows 上探测锁本身失败（如权限错误）是 **fail-closed**——直接拒绝启动并返回
`YOOOCLAW_STORAGE_UNAVAILABLE`，不会把探测失败当成"未持有"。

```bash
yoooclaw owner activate cli                          # 把所有权从 Hermes 插件转交给独立 CLI
yoooclaw owner activate cli --hermes-profile work --no-start
```

`install.sh` / `install.ps1` 升级时默认**保留升级前的所有权归属**，不会因为一次升级
悄悄换手；只有显式传 `--activate` / `-Activate`（或
`YOOOCLAW_ACTIVATE_OWNER=cli`）才会在装完后主动把所有权转交给独立 CLI。

## Daemon lifecycle protocol

`yoooclaw daemon` exposes lifecycle metadata so external orchestrators such as
the Hermes plugin can keep the daemon and their websocket connections in the
same generation.

```bash
yoooclaw daemon run-foreground --owner hermes-plugin --generation abc123
yoooclaw daemon stop --owner hermes-plugin --generation abc123 --wait
yoooclaw daemon status --format json
```

`daemon status` includes `pid`, `version`, `executable`, `profile`,
`relay.env`, and a nested lifecycle object:

```json
{
  "ok": true,
  "version": "0.3.0",
  "executable": "/Users/me/.yoooclaw/hermes-plugin/bin/0.3.0/yoooclaw",
  "profile": "test",
  "lifecycle": {
    "owner": "hermes-plugin",
    "generation": "abc123",
    "startedAt": "2026-06-18T10:34:07Z"
  }
}
```

The lifecycle flags are optional; normal human `daemon start`, `stop`, and
`restart` usage remains unchanged. When supplied to `daemon stop`, owner and
generation are checked before the process is terminated.

### Ingress 模式（daemon 连接可选、可代理）

「到手机的连接」分层后可由 `--ingress` 选择**唯一** owner，避免独立 CLI 与宿主插件
（如 hermes-plugin）同时连 Relay 导致双连接、双 ingest。优先级 `--ingress` flag >
`YOOOCLAW_INGRESS` 环境变量 > `config.ingress.mode`，默认 `standalone`。

| 模式 | 到手机的连接 owner | Relay 隧道 | ingest 鉴权 | 出站事件 |
| --- | --- | --- | --- | --- |
| `standalone`（默认） | Go daemon 自己的隧道 | 启用 | gateway token / 本机 | 经 Relay 推回手机 |
| `proxied`（嵌入插件） | 宿主插件代理 | **关闭** | **必须 api-key** | POST 回宿主回调 URL |
| `direct`（LAN / 测试） | 调用方直接 POST | 关闭 | api-key / token | 丢弃（仅落盘） |

`proxied` 下 daemon 不连隧道，只暴露 ingest API（`POST /notifications` `/recordings`
`/images`，带 `Authorization: Bearer <api-key>`）供宿主把手机数据喂进来；出站事件
（如 `recording.status`）经 `--egress-callback-url` 回投宿主，再由宿主转发手机。

```bash
# 嵌入宿主：关掉 Go 自身隧道，让宿主代理连接并接收回投事件
yoooclaw daemon run-foreground --ingress proxied \
  --egress-callback-url http://127.0.0.1:8765/yoooclaw/egress \
  --egress-callback-token <token>
```

`daemon status` 输出新增 `ingressMode` 字段。完整分层设计见
[docs/design/ingress-layering.md](docs/design/ingress-layering.md)。

## 三层命令体系

按粒度从快捷到完全自定义，覆盖日常操作到任意 daemon 端点：

### 1. Shortcuts

以 `+` 前缀，对人类与 AI 都友好，自带智能默认值与表格输出。

```bash
yoooclaw notification +today          # 今日通知摘要
yoooclaw notification +recent         # 最近 1 小时通知
yoooclaw recording +latest            # 最新一条录音详情
yoooclaw recording +today             # 本地自然日内的今日录音
yoooclaw voice +latest                # 最新一条已保存的语音输入
yoooclaw voice +today                 # 本地自然日内的语音输入历史
yoooclaw lightrule +on                # 启用所有灯效规则
yoooclaw tunnel +test                 # daemon 本地 ingest + 鉴权自检
yoooclaw log +errors                  # 昨天起的 error 级日志
```

运行 `yoooclaw <service> --help` 查看某 service 的全部快捷命令。

### 2. Service Commands

`yoooclaw <service> <subcommand> [...flags]`，结构化访问各领域能力，service 列表见 `yoooclaw --help`。

```bash
yoooclaw notification search --app 微信 --keyword 会议 --limit 50
yoooclaw notification stats --dim app --from 2026-05-26
yoooclaw notification summary-job create --from 2026-06-01T00:00:00+08:00 --chunk-size 150  # 大批量通知分片总结：create→next→commit→result
yoooclaw recording list [--source all|mobile_app|capture_app] [--from <ISO_TIME_OR_DATE>] [--to <ISO_TIME_OR_DATE>]
yoooclaw recording setup-asr --mode api --language auto --non-interactive
yoooclaw recording setup-asr --mode api --language zh-TW --non-interactive   # 繁体中文 / 台湾语境提示
yoooclaw recording setup-asr --mode api --language zh-Hant --non-interactive # 繁体中文脚本提示
yoooclaw voice list [--from <ISO_TIME_OR_DATE>] [--to <ISO_TIME_OR_DATE>]
yoooclaw voice apps                                # 最近 7 天去重后的 App ID/名称
yoooclaw voice search "项目" --app com.microsoft.VSCode
yoooclaw recording list --last-days 7 --format json
yoooclaw notification summary --last-days 7 --format json
yoooclaw voice hotwords list --format json
yoooclaw voice hotwords add "Hermes" "YoooClaw Capture"
yoooclaw voice hotwords delete "Hermes" "YoooClaw Capture"
yoooclaw synced-web-page list [--from <ISO_TIME>] [--to <ISO_TIME>]
yoooclaw synced-web-page search "JavaScript" --limit 20
yoooclaw synced-web-page path <url-hash>
yoooclaw synced-web-page storage-path
yoooclaw todo list --is-done false --format json             # 云端待办
yoooclaw transfer export --via oss --format json              # 打包上传迁移数据，返回 taskId
yoooclaw light send --title "任务完成" --reason "构建已通过"   # 只在硬件屏幕显示文字
yoooclaw lightrule create --intent "老板发微信时红灯快闪"   # 云端 Agent 编译并保存规则
yoooclaw monitor create daily-standup --schedule "0 9 * * 1-5" --match-rules '{"keyword":"standup"}'
```

`synced-web-page list` 按 `capturedAt` 过滤索引：`--from` 包含起点，
`--to` 不包含终点；时间参数使用带明确时区的 ISO 8601 格式。

ASR 语言提示中，`auto` 表示保留 provider 侧自动识别；台湾繁体中文场景可使用 `zh-TW`，仅需指定繁体中文脚本时可使用 `zh-Hant`。

不带任何筛选条件的 `voice list` 默认返回滚动最近 72 小时，并在 JSON 中明确提示；查询全部已保存历史请使用 `voice list --all`。命令没有默认条数上限。
`voice apps` 默认查询滚动最近 7 天，按 `app_id` 去重并同时返回实际的 `app_id` 与
`app_name`；显式查询全历史 App 清单请使用 `voice apps --all`。
Voice 历史从每日 `audio-jsonl/YYYY-MM-DD.jsonl` 读取，对外 ID 是稳定的字符串
`voice_id`，不会回退读取旧 SQLite。Recordings 查询默认同时覆盖 `YoooClaw Capture`
（`capture_app`）和 YoooClaw 智能硬件（`mobile_app`），每条结果都会标明来源；
旧参数 `--source smart_hardware` 保留为 `mobile_app` 的别名。Capture 录音以网关
`recordings.result.write` 写入的 `voice/recordings/index.json` 为准；旧版应用写入的
`voice/recordings-jsonl/` 只作为尚未迁移的历史录音兜底，同一 ID 以网关为准。

> **升级说明**：录音查询输出的 `source_type` 已从 `smart_hardware` 统一为 `mobile_app`，
> `mobile_app` 即 App 连接的 YoooClaw 智能硬件。输入参数 `--source smart_hardware` 仍作为
> `mobile_app` 的别名；读取 JSON 的脚本请把旧值映射为 `mobile_app`。

### 3. Raw API

`yoooclaw api <METHOD> <PATH> [--data ...]` 直达 daemon HTTP 端点，覆盖未被 service 命令封装的部分。

```bash
yoooclaw api GET /daemon/status
yoooclaw api POST /images --data @image.json
echo '{"...":"..."}' | yoooclaw api POST /recordings --data -
```

### 日程上报

CLI 接收 `POST /calendars`。客户端经现有 Relay
`POST /api/message/messageBridge/send` 调用时，使用 `path: "calendars"`，
`payload` 为请求体序列化后的 JSON 字符串，沿用现有鉴权和 `x-api-key-id` 路由。
`/health` 的 `capabilities` 包含 `calendars`。

```json
{
  "startDate": "2026-10-09",
  "endDate": "2026-11-16",
  "collectedAt": "2026-10-19T15:00:00+08:00",
  "items": [
    {
      "id": "android:3:42:1792162800000",
      "calendarName": "工作",
      "title": "跨天活动",
      "startAt": "2026-10-16T23:00:00+08:00",
      "endAt": "2026-10-18T01:00:00+08:00",
      "timeZone": "Asia/Shanghai",
      "isAllDay": false
    }
  ]
}
```

`startDate`、`endDate` 都是包含当天的 `YYYY-MM-DD` 日期；由客户端按当地日期
计算前推一周至后推一个自然月的完整日期范围。每个请求是完整快照，不接收按日期
分组的输入。`items` 必须显式提供，`[]` 表示该范围没有日程；不能省略或传 `null`。

`collectedAt` 必填，是本次采集时刻（带偏移的 RFC3339 字符串），CLI 用它判断快照
新旧并拒绝迟到的旧快照。为避免异常客户端按天展开时耗尽内存或磁盘，单次请求最多
覆盖 366 天、最多 20000 条日程，跨天展开后的总大小上限为 16MB；超出返回 HTTP 400。
`collectedAt` 超前本机时钟 24 小时以上同样按非法参数拒绝，避免错误时钟冻结后续上报。

CLI 只解析 `startAt`、`endAt`、`timeZone` 以完成日期分组，其他字段原样保存。
时间必须为带偏移的 RFC3339 字符串，`timeZone` 为 IANA 时区标识，偏移须与该时区
对应时刻一致。全天日程也使用完整时间字符串；结束时刻不包含在内，次日 00:00
结束不占用次日。示例活动会写入 16、17、18 日的文件，同一实例保留相同 ID 和完整内容。

全量结果先解析完再按日期覆盖当前 profile 的 `calendars/YYYY-MM-DD.jsonl`，
每行一条记录；范围内无日程的日期也写为空文件，范围外文件保留。沿用
`YOOOCLAW_HOME` 和 profile 的数据根目录，不额外分来源目录，不比较 ID 或修改历史。
单个日期文件通过临时文件原子替换，目录权限为 `0700`，文件权限为 `0600`。
`calendars/state.json` 记录最近一次成功应用的 `collectedAt`；比它旧的快照整批跳过，
避免离线队列或重试乱序时用旧快照覆盖新数据。状态文件缺失或损坏视为没有历史，
继续应用，不会阻塞上报。

成功返回 HTTP 200 `{"ok":true,"applied":true,"ingested":1,"filesWritten":39}`，其中
跨天复制不重复计入 `ingested`；迟到的旧快照返回 HTTP 200
`{"ok":true,"applied":false,"ingested":0,"filesWritten":0}`，不算失败、无需重试。
非法请求为 HTTP 400，整批不开始写入；落盘失败为 HTTP 500、
`CALENDAR_WRITE_FAILED`。客户端查询失败就不上报；通过 Relay 上报后须检查内层 HTTP
状态和结果，不能只看 Relay 接受请求。重发相同完整快照会覆盖，不追加。
当前仅提供接收和按日期存储，未增加日程查询命令或迁移包。

### 位置上报

CLI 接收 `POST /locations`，请求体为 `{"items":[位置记录,...]}`。客户端经 Relay
的 `POST /api/message/messageBridge/send` 调用时，使用 `path: "locations"`，
`payload` 为该请求体序列化后的 JSON 字符串，并沿用现有鉴权与 `x-api-key-id` 路由。

```json
{
  "items": [
    {
      "longitude": 120.123456,
      "latitude": 30.123456,
      "deviceType": "iOS",
      "horizontalAccuracy": 35,
      "collectedAt": "2026-10-16T01:00:02.456Z",
      "poiText": "示例地点",
      "address": "示例市 示例路 1 号"
    }
  ]
}
```

`deviceType` 表示上报设备，为可选字符串，可省略、传 `null` 或空字符串 `""`；
CLI 原样保存，不限定设备名称或枚举值。

只校验经纬度为数值且分别在 `[-180, 180]`、`[-90, 90]` 内，零值合法；其他字段
不作业务校验，原样保存，不补充 `receivedAt`、`clientLabel`，也不去重。
请求必须包含非空 `items` 数组，整批经纬度校验通过后才开始写入。

记录按 **CLI 接收当天的本地日期** 追加到当前 profile 的
`locations/YYYY-MM-DD.jsonl`，每行一条 JSON；`collectedAt` 不参与文件日期计算。
目录与通知、录音使用同一数据根目录，遵循 `YOOOCLAW_HOME` 和 profile 配置，
目录权限为 `0700`，文件权限为 `0600`。

写入成功返回 HTTP 200 `{"ok":true,"ingested":1}`；非法请求返回 HTTP 400，
保存失败返回 HTTP 500、错误码 `LOCATION_WRITE_FAILED`。客户端须检查 Relay
返回的内层 HTTP 状态与 CLI 结果；重试会再次追加。当前仅提供上报和存储，
尚未接入位置查询命令、同步或数据迁移包。

## 进阶用法

### 全局 flags

| flag               | 说明                                                            |
| ------------------ | ------------------------------------------------------------------ |
| `--profile <name>` | 切换 profile（默认 `default`）                                  |
| `--format <fmt>`   | `json\|pretty\|table\|ndjson`（TTY 默认 pretty，管道默认 json） |
| `--quiet`          | 抑制进度日志，只输出最终结果                                    |
| `--no-color`       | 关闭终端颜色                                                    |

### 输出格式

```bash
--format json      # 完整 JSON（管道默认）
--format pretty    # 人类友好的格式化输出（TTY 默认）
--format table     # 可读表格
--format ndjson    # 行分隔 JSON，便于逐条管道处理
```

### 输出契约

成功与失败共用同一通道（stdout）与可预测结构。本地 CLI 校验 / 运行时错误会额外以非零退出码表达；`api` 这类 Raw HTTP 命令会尽量保留 daemon 原始响应，脚本里应同时检查 `ok` 与 HTTP status：

```json
{
  "ok": false,
  "error": {
    "code": "YOOOCLAW_DAEMON_NOT_RUNNING",
    "message": "...",
    "hint": "..."
  }
}
```

错误码统一前缀 `YOOOCLAW_*`（见 [internal/errs/errors.go](internal/errs/errors.go)）。

### 多 profile

`--profile <name>` 在不同账号/设备间切换，数据隔离在 `~/.yoooclaw/profiles/<profile>/`。

```bash
yoooclaw profile list
yoooclaw profile create work
yoooclaw --profile work notification +today
```

### 录音与 Relay

独立 daemon 用 Go 版录音存储、状态机、OSS 下载与 ASR 调度，并通过 `RelayClient + RelayDispatcher` 接收 App/云端的 `recordings.result.write`（写入转录/总结，可选下载音频）。
新录音请求应携带 `recording.created_at`（也兼容顶层 `createdAt` / `created_at`）；`transcript.generatedAt` 只表示转写产物生成时间，不再充当录音时间。
顶层 `durationMillis` 向下截断为整数秒，并以数值字段 `duration_sec` 保存；`duration_display` 提供 `16s`、`1m 16s`、`1h 1m 1s` 等带单位展示。音频下载落盘后，CLI 按兼容 Android `Formatter.formatShortFileSize()` 的 SI 短格式保存 `file_size_display`；已删除的 `file_size_bytes` 不再输出。

```bash
yoooclaw recording events --since 1h --limit 50
yoooclaw recording events --id <recording-id> --watch
```

音频下载复用阿里云 OSS Go SDK v2 的分片下载（8 MiB 分片、并发 3、Range + ETag 校验）：网络抖动时在本次下载内从断点续传，不再删掉片段从头重下；单个音频上限 5 GiB，本地已有非空音频时直接复用。`recordings.result.write` 可在顶层带可选的 `ossTaskId`（上传服务返回的任务 ID，≤256 字符，必须同时带音频 URL；不是 `transcript.source.taskId` 这个 ASR 任务 ID）：下载遇到 403 时 daemon 用发起写入的 api-key 向云端换一个新签名 URL 再试，api-key 不会发往 OSS；`ossTaskId` 保存到录音索引，并在写入响应、`recording list/status` 与 `recording.status` 事件中回显（无值时省略），新写入不带它时清除旧值。

录音配置落在当前 profile 的 `recordings/asr-config.json`。`recording events` 默认合并 `mobile_app` 的 `recordings/state/events.jsonl` 与 `capture_app` 的 `voice/recordings/state/events.jsonl`，按事件时间排序返回；每条事件都带 `sourceType`，合并结果仍可区分来源。`transcripts/` / `summaries/` 文件名约定为 `<YYYYMMDDHH>_<标题>_<id>.md`，按文件名即可时间排序（升级前的旧文件保留原名，不做批量迁移）。经 `/gateway/recordings.*` 写入的录音会打上发起写入的 api-key 对应 `clientLabel`，读侧（`recording list/status/events`）同样按这个标签隔离——通过 Relay 隧道或某个 api-key 接入的客户端只能看到自己名下的录音，本机 loopback / gateway token 请求不受限，`synced-web-page` 与相关端点同理。

### 通过 Relay 分享

用 `yc share send --file-name '报价单.pdf' --to-name '张三'` 分享上传文件，用 `yc share send --recording-name '产品周会' --to-name '李四'` 分享录音总结，用 `yc share reshare --title '培训指南' --to-name '张三'` 转发收件记录。CLI 自动校验文件。重名时先选候选项，再给原命令加上 `--pick 短编号`。所有分享均可由组织管理员审阅。仅管理员可见用 `--scope organization`，全员可见须经用户确认后使用 `--scope all --confirm-all`。分享本地文件和录音总结需要 daemon。文件任务仅在 `completed` 时成功。详见[自然语言分享](docs/design/natural-language-share.md)。

Agent 通过 `yc share` 查询企业分享，无需启动 daemon。`yc share overview --date today --tz Asia/Shanghai` 按“我收到的”和“我发出的”分组，组织管理员还会看到“其他同事的分享”。普通成员的结果省略 `others`。收件按首次收到时间筛选，发件及组织记录按创建时间筛选。按分享 ID 去重，同一条记录只计一次。`total` 和分组 `count` 覆盖全部匹配项，`--limit`（默认 20）和 `--offset` 按组分页。只查数量时加 `--count-only`。

`yc share list --date today` 查看今天收到的分享，`yc share count --scope sent` 统计已发送数量。管理员用 `yc share list --scope organization` 或 `yc share count --scope organization` 查询或统计本组织全部分享，查看详情和下载时带 `--organization`。`--scope public` 仅查全员可见的分享。`yc share list --keyword 星河` 按标题、分享人或文本正文搜索，不搜索文件内容。`yc share get <assetId>` 按需取正文，`--recipients` 查看可见接收人。`yc share download <assetId>` 返回校验后的临时文件路径，使用 `--output <新文件>` 可另存。`yc share status <requestId>` 查询本人发起的文件任务，需 Pixiu 支持 Agent 进度接口。

两种分享均须由 APP 生成 `requestId`（UUID）。网络重试沿用原 ID 和原参数，主动再次分享使用新 ID。参数冲突返回 `REQUEST_CONFLICT`。`recordings.share` 必须传 `recordingId` 和 `sourceType`（`mobile_app` 或 `capture_app`），分享索引中指定的文本总结。APP 直接 POST 到 `/api/message/messageBridge/send`，`path` 填 `gateway/recordings.share` 或 `gateway/files.share`，`payload` 填业务参数 JSON 字符串。解析响应 `data.body` 并检查 `ok`。必填 `shareScope`，可选 `organization`（仅管理员审阅）、`members`（指定成员）、`all`（全组织可见）。`members` 必须传非空 `shareTo`。`organization` 和 `all` 可省略该字段，也可传 `null` 或 `[]`。组织与个人混选按 `members` 提交。管理员可审阅所有分享。转发已收到的资产由 APP 直接调用 Pixiu。

调用 `files.share` 时，APP 可在 `payload` 中传入可选字符串 `artifactPrefix`（运行 CLI 的机器上的绝对目录），仅对当次请求生效。省略、传 `null` 或空字符串时使用本机 `data.artifactPrefix`。未配置时使用运行 daemon 的系统用户主目录，如 `/home/admin` 或 `C:/Users/YJH`。非空相对前缀报 `INVALID_PARAMS`。网络重试保持前缀和路径不变。

```json
{
  "requestId": "8054e385-2f21-43c4-8fa0-9f582e32a261",
  "artifactPrefix": "/srv/outputs",
  "filePath": "/WuyingArtifacts/report.pdf",
  "shareScope": "organization"
}
```

本次读取 `/srv/outputs/WuyingArtifacts/report.pdf`，不修改本机配置。执行 `yc config set data.artifactPrefix /srv/outputs` 后运行 `yc daemon restart` 生效。使用 `yc config unset data.artifactPrefix` 并重启可恢复默认值。APP 可以传 `/WuyingArtifacts/report.pdf` 或含当前前缀的完整路径，前缀只拼接一次。

APP 发起的分享沿用当前 Relay 连接的 API Key。本机直接执行 `yc share send` 时使用当前激活的 Key。可按路径分享前缀下的普通文件，包括隐藏文件、隐藏目录中的文件、`Context` 文件和硬链接。符号链接的目标必须在前缀内。若显式配置文件系统根目录（如 `/` 或 `D:/`），已鉴权的分享请求也能读取该卷下进程有权限访问的私有文件。

分享上传记录时用 `yc share send --data-id ID` 或 `--file-name NAME` 配合分享范围，普通存储和 Context 均支持。文本记录直接分享正文。文件大小、文件名长度、标题与正文长度、接收人数由 Pixiu 判断。可用 `--to` 传成员 ID 或手机号，由 Pixiu 判断本次操作是否支持该接收人。按姓名指定时用 `--to-name`。文件下载可以持续超过一小时，连续五分钟未收到数据才会触发传输超时。

每次主动分享生成新的 UUID 作为 `requestId`，网络重试沿用原 ID。RPC 返回受理结果，APP 通过 `GET /pixiu/app/v1/share-tasks/{requestId}` 查询最终状态。daemon 需要临时磁盘空间保存文件副本，分片续传与 STS 刷新仅在本次后台任务内有效。

### 数据迁移

`yoooclaw transfer` 以明文数据包在两个环境之间搬运本地数据（换电脑、重装、另一个 profile）。默认推荐通过 OSS 任务中转：

```bash
yoooclaw transfer export --via oss --format json     # 源端：打包 tar.gz 上传，返回 taskId
yoooclaw transfer import --task <taskId> --format json   # 目标端：自动换取地址、下载、校验并导入（--dry-run 只预览）
yoooclaw transfer complete --task <taskId> --object-key <objectKey>   # 上传已完成但确认失败时重试，不重新上传
```

OSS 中转使用当前 profile 的 account API key 与云端环境，源 / 目标必须同账号同环境。上传使用阿里云 OSS SDK 分片续传并在过程中自动续期 STS 凭据，下载带 Range 断点恢复；续传只在本次命令内有效。创建任务消耗配额，失败时不要反复 `export`。云端包由服务端在上传完成 24 小时后自动删除（与是否导入无关），CLI 不提供删除命令；签名下载地址只在命令内部使用。迁移数据包含大量隐私信息，请妥善保管任务 ID 与数据包。

离线场景使用本地包：`--out` 以 `.tar.gz`/`.tgz` 结尾时生成单个压缩包（0.12.0 起），其他路径生成包目录。包格式与 OpenClaw 插件的 `ntf transfer` 相同（schema 1），数据包和能力文件双向通用；低于 CLI 0.12.0 / 插件 1.18.0 的目标端只能导入包目录，带 `--target-capabilities` 导出 tar.gz 会报 `YOOOCLAW_TRANSFER_ARCHIVE_UNSUPPORTED_BY_TARGET`。压缩不等于加密。

```bash
yoooclaw transfer export --dry-run                                  # 预览范围，无需 daemon
yoooclaw transfer export --out ~/yoooclaw-pkg.tar.gz [--with-audio] [--with-images] [--with-html] [--from <ISO+时区>] [--to <ISO+时区>]
yoooclaw transfer capabilities --out caps.json                      # 在目标端执行（需要 daemon）
yoooclaw transfer import --file ~/yoooclaw-pkg.tar.gz                # 暂存 + 校验 + 预览，从不合并（压缩包或目录）
yoooclaw transfer import --local <localTransferId> --plan <planId>   # 执行预览出的计划 [--resume]
```

导入在拥有存储的目标 daemon 内执行。目标端已有记录永不覆盖：内容不同的记录报 `conflict`，PARTIAL 导入会在 `<profile>/transfers/` 下保留暂存包与 `report.json`。迁入的通知带 `transfer.memoryPolicy="skip-history"` 标记，不进入 `yoooclaw sync`（通知 → 记忆）。不迁移记忆、凭据与配置。

### AI TODO 云端待办（0.11.0）

`yc todo list|get|create|update|delete` 直接管理云端待办，无需 daemon，使用 `--format json` 获取结构化结果。

```sh
yc --format json todo list --is-done false
yc --format json todo get 841
yc --format json todo create --title '会议' --due-at '2026-09-11T15:00:00+08:00' --is-full-day false
yc --format json todo update 841 --is-done true
yc --format json todo update 841 --is-done false
yc --format json todo delete 841 --confirmed
```

时间指开始时间：定时使用带偏移的 ISO，全天使用日期，无时间传 JSON null。命令支持 `--json-file FILE`（`-` 为 stdin），不能与字段参数混用。CLI 默认查询不限时间的未完成事项；Agent 查询“今天”时应显式传当地日界。

创建返回 `requestKey`；结果未知时只用 `--request-key KEY` 和相同参数重放。部分成功通过 `ok:false`、分阶段结果及非零退出码呈现。`yoooclaw-todo` Skill 说明自然语言路由、创建后的查看入口及删除确认。

所有接口统一位于 `/api/message/todo/agent/`，凭据及环境沿用已有配置。当前联调中无时间创建仍返回业务码 `910001`，不会自动补时间绕过。详见[实施与验证记录](docs/ai-todo-implementation-plan.md)。

### 数据目录

`~/.yoooclaw/`（可用 `YOOOCLAW_HOME` 覆盖，便于测试 / 多实例）。布局见 [internal/paths/paths.go](internal/paths/paths.go) 与 PRD「数据模型」。

## 安全与风险提示

本工具会被 AI Agent 调用来自动化操作本地 daemon 与手机端链路，存在模型幻觉、不可预期执行与提示注入等固有风险。授权后 Agent 将在你的身份与授权范围内行事，可能导致敏感数据泄露或非预期操作，请谨慎使用。

为降低风险，工具默认开启多层防护：daemon 仅监听本地端口、本地 ingest 经 gateway token 鉴权、凭据优先存入 OS keychain、终端输出对敏感字段遮罩。**强烈建议不要主动放宽这些默认安全设置**；一旦放宽，风险将显著上升，后果需自行承担。请充分理解全部使用风险——使用本工具即视为自愿承担相关责任。

## 开发与贡献

```bash
go test ./...
go vet ./...
scripts/build-go.sh --current
dist-native/yoooclaw-darwin-arm64 --help
```

完整文档见 [yc-docs/src/cli](https://github.com/YoooClaw/yc-docs/tree/master/src/cli)。欢迎提 Issue / PR；较大改动建议先开 Issue 讨论。

### 源码结构

| 文件 / 目录                                         | 职责 |
| ---------------------------------------------------- | ---- |
| [cmd/yc/main.go](cmd/yc/main.go)                    | Go binary 入口 |
| [internal/cli/root.go](internal/cli/root.go)        | cobra root、全局 flags、service 命令接线 |
| [internal/cli/handler.go](internal/cli/handler.go)  | handler 包装、输出与错误渲染 |
| [internal/output/output.go](internal/output/output.go) | `--format` 统一序列化 |
| [internal/errs/errors.go](internal/errs/errors.go)  | `YOOOCLAW_*` 错误码 |
| [internal/paths/paths.go](internal/paths/paths.go)  | `~/.yoooclaw/` 目录布局解析 |
| [internal/daemon/server.go](internal/daemon/server.go) | daemon HTTP server、鉴权、Relay 装配 |
| [internal/daemon/server_ingest.go](internal/daemon/server_ingest.go) | notifications / recordings / images ingest |
| [internal/relay/dispatcher.go](internal/relay/dispatcher.go) | Relay 入站帧到 daemon HTTP/gateway 的进程内分发 |
| [internal/recording](internal/recording)            | 录音 OSS 下载、状态机、ASR、转写稿存储 |
| [internal/capturerecording](internal/capturerecording) | YoooClaw Capture 录音每日索引与产物事实检查 |
| [internal/voice](internal/voice)                    | 本地语音输入每日 JSONL 历史只读查询 |
| [internal/image](internal/image)                    | 图片 OSS 下载与索引 |
| [internal/ossdownload](internal/ossdownload)        | 录音与迁移共用的 OSS 分片续传下载器 |
| [internal/transfer](internal/transfer) / [internal/transfercloud](internal/transfercloud) | 数据迁移包导出 / 导入，以及 OSS 任务上传下载 |
| [internal/aitodo](internal/aitodo)                  | 云端待办 API 客户端与时间语义 |
| [internal/light](internal/light)                    | 灯效线协议、预设、发送器 |
| [internal/skills](internal/skills)                  | 内置 Skill 列举 / 安装到 Agent skills 目录 |

发布流程通过 `scripts/build-go.sh` 从 Go 源码构建原生二进制。早期的 TypeScript 实现可在 Git 历史中查阅。

## License

MIT —— 见 [LICENSE](LICENSE)。

### 切换云端环境

```bash
yc env show
yc env switch test       # production / test / development
```

环境保存在当前选中的共享 profile 中，不修改 API Key，也不自动接管。
Hermes 正在接管时，CLI 拒绝切换，请使用 Hermes 的环境命令。
当前 CLI daemon 运行时，先检查同步/下载是否忙碌，再重启并确认目标 Relay 连接；
没有运行进程时只保存配置。旧 daemon 不支持忙碌检查时，需要先更新并重启 daemon。
环境变量与目标冲突、自定义 Relay 配置不会被静默覆盖。
CLI 与 Hermes 接管切换后仍沿用共享环境，不是各自独立保存。

### 灰度更新（本分支新增，尚未发布）

```sh
yc update check
yc update install
yc update install --version 0.13.0
```

独立 daemon 启动约一分钟后检查更新，此后每四小时检查。开启自动更新时，连续十分钟没有业务请求且没有录音下载或活动请求才执行安装，安装前重新检查忙碌和灰度资格。关闭 `autoUpdate.enabled` 只关闭后台安装，保留检查、日志上报和手动安装；修改后需要重启 daemon 才生效。

官方原生安装脚本登记的独立 CLI 才能自动替换；Hermes 内置 CLI、显式共享程序及 npm 安装不参与。更新保留环境、Key、自启配置；有 Claude 时刷新随包 skill，保留无影的固定命令路径。手动更新无需 daemon 在线，也不能绕过灰度资格。

命令返回 `started` 仅代表交给后台执行。新版 daemon 运行并连接后才确认生效；离线安装等待下次启动确认。阶段日志和最终结果通过同一个 `updateId` 关联，本地队列保存七天并重试，日志写入前脱敏。官方脚本从支持上报的旧 CLI 开始可报告安装阶段；首次安装或旧 CLI 不支持上报时，不能补齐之前的早期日志。

### 二次开发时关闭自动更新

如果需要修改源码或使用自行构建的版本，请先关闭自动更新，避免被官方版本覆盖。对实际使用的 profile 执行：

```sh
yc config set autoUpdate.enabled false
yc daemon restart
```

开关在 daemon 启动时读取，不会定时重新读取。若 daemon 尚未运行，保存配置后下次启动即生效；非默认 profile 请为上述命令添加 `--profile <名称>`。恢复自动更新时将 `false` 改为 `true`，再重启 daemon。

### 通用文件通道（`yc data`）

保存任意原始字节，不解析、不执行、不渲染、不自动上传：

```sh
yc data put ./财报.pdf --title '季度财报' --tag finance
cat notes.md | yc data put - --name notes.md --mime text/markdown --tag meeting
yc data put --text '下周切换灰度' --source agent --meta '{"project":"demo"}'
yc data list --source harness-records --format json
yc data list --tag finance --type pdf --format json
yc data show OBJECT_ID
yc data get OBJECT_ID --out ./copy.pdf
yc data path OBJECT_ID
yc data cat OBJECT_ID > ./原始字节
yc data usage
yc data gc --dry-run
yc data rm OBJECT_ID --yes
yc data gc
```

`put/rm/gc` 要求 daemon 已运行（`yc daemon start`），不会自动启动；读取可离线。`get` 的目标文件必须不存在；`cat` 向终端输出二进制需 `--force`。每次写入新建不可变 UUID 对象，SHA-256 blob 去重。`--idempotency-key` 在同一客户端下对相同字节返回原对象，不同字节返回冲突。`--meta` 接受 JSON 对象或 `@file`；`--max-bytes` 增加客户端上限。

启用工作区的所有 profile（包括 `test` 和 `prod`）与 Thread 共用同一个 `~/Context`，能读到彼此写入的普通文件。各 profile 单独保存元数据。当前激活的 Key 能递归查询和分享普通文件，包括隐藏文件和指向工作区内部文件的软链接。配置多个 Key 时，新上传的记录写入各账号的私有库，其他 Key 只能查自己的私有记录。无影云电脑默认启用工作区，其他电脑可在对应 profile 设置 `data.contextRecords=true`。

Linux 上如需将历史 APP 上传记录搬入各 profile 共用的 `~/Context`，可手动运行 [`yc data migrate-context`](docs/design/data-records-context-migration.md)。要求本机 daemon 正在运行、已启用工作区且仅配置一个账号。升级和重启不会自动迁移，中断或部分失败后可重跑。原文件未变时仍可用旧 UUID 读取。

检索支持 `--type/--tag/--source/--client/--from/--to/--query/--limit/--cursor`，重复标签为 AND；时间是包含边界的 RFC3339，纯日期表示 UTC 零点。已绑定工作区时，默认列表合并私有库和 Context 文件，搜索匹配元数据和最多 2 KiB 的预览。指定 `--source harness-records` 时，按标题、附件名或文本消息正文搜索上传记录。APP 默认每页 50 条，单页最多 50 条。请求更多时仍按 50 条分页。本机列表支持更大的 `--limit`。两端的响应接近 2 MiB 时也会分页，使用 `nextCursor` 继续，保持过滤条件不变。

默认配置：`data.maxObjectBytes=33554432`（32 MiB，硬上限 64 MiB），`data.maxInlineBytes=524288`（Relay 解码后 512 KiB），`data.quotaBytes=1073741824`（1 GiB），`data.retentionDays=null`（永久保留）。正数 retention 在启动和写入时按创建时间清理。配额按去重后的磁盘 blob 统计；删除对象后需 GC 回收无引用 blob。

HTTP：`POST /data` 上传原始 body，query 传元数据，`Idempotency-Key` 可选；`GET /data` 检索，`GET /data/{id}` 元数据，`GET|HEAD /data/{id}/content` 下载，`DELETE /data/{id}` 删除；本机可调用 `POST /data/gc?dryRun=true`。Relay `data.write`（`POST /gateway/data.write`）使用元数据加 `contentBase64`，原始 `/data` 路由不支持 Relay 读取；记录页使用新增的有界 `data.list/get/content/resolve` 接口。下载固定 attachment/octet-stream、nosniff、sandbox CSP 和 no-store。

网页记录页还支持 `data.capabilities`、`data.upload.begin/chunk/status/commit/abort`。任意文件可以通过 Relay 分块上传和下载，无需新增平台 OSS 上传接口；文字、小文件继续用 `data.write`，已有 OSS 文件继续用 `data.import`。上传会话可断点恢复，只有提交后的 `succeeded + objectId` 表示保存成功。完整请求、权限和恢复约定见[记录与文件传输接口](docs/design/data-records-relay.md)。


本机写入标记 `local`，API key/Relay 只能访问自身 label 和共享历史对象。私有数据位于 `<profile>/data/`，目录 0700、文件 0600，**未静态加密，请勿保存高敏感密钥**。不接入 sync、memory、transfer。`daemon status` 提供用量及 `data` capability，`doctor` 检查目录与索引。详见 [文件查询说明](skills/yoooclaw-context-query/references/data.md)。

已通过现有 OSS 上传流程上传的大文件，可以异步导入：

```sh
yc data import --oss-task-id EXISTING_OSS_TASK --size 104857600 --sha256 SHA256 \
  --name recording.m4a --tag meeting --idempotency-key upload-123 --format json
yc data import-status IMPORT_TASK_ID --format json
yc data import-retry IMPORT_TASK_ID --format json
```

也可传 `--url 'https://BUCKET.oss-REGION.aliyuncs.com/object?...'`，附加 `--oss-task-id` 可在失败后刷新链接。必须提供原始大小和 SHA-256；受理返回 taskId，只有 `state=succeeded` 才表示保存成功，结果包含 `objectId`。Relay 对应 `data.import`、`data.import.status`、`data.import.retry`，通用内容通过独立的 `data.content` 分块读取。下载复用现有 OSS 分段/checkpoint 能力，支持 daemon 重启后恢复任务，校验实际大小、哈希和客户端身份。`data.maxImportBytes` 默认 **1 GiB**，可调至 5 GiB，与直传限额独立，最终仍受 profile 配额约束。OSS 原对象沿用现有上传服务的生命周期，daemon 不自动删除。详见[接口与恢复契约](docs/design/data-oss-import.md)。
