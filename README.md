# WorkBuddy 签到控制台（Go 版）

Web 版 [workbuddy-signin-web](../workbuddy-signin-web) 的 Go 重写版。功能与 Web 版一致，但镜像从 300MB+ 降到 **约 16MB**。

## 为什么这么小

Web 版镜像的大头不是签到逻辑（那部分代码才几百 KB），而是运行 CodeBuddy CLI 所需的 Node 运行时（~150MB）和 CLI 包（~165MB）——它们唯一的用途是**在容器内扫码登录**。

Go 版做了三件事：

1. 全部逻辑用 Go 标准库重写，签到/成长中心/通知直接打 HTTPS 接口，不经过 CLI。
2. 扫码登录也直接走腾讯插件授权协议（`state` → `token` → `account`），二维码用自写的纯 Go 编码器生成 SVG；不内置 Node、不内置 CLI、不引入任何第三方 Go 依赖。
3. 静态编译（`CGO_ENABLED=0` + `-trimpath -ldflags="-s -w"`），前端用 `go:embed` 编进二进制，运行阶段只用 alpine（约 8MB），非 root 运行。

对比：

| 版本 | 镜像体积 | 扫码登录 |
| --- | --- | --- |
| workbuddy-signin-web:latest | ~445MB | 容器内驱动 CodeBuddy CLI |
| workbuddy-signin-web:lite | ~146MB | 不支持，需导入凭据 |
| **workbuddy-signin-go（本版）** | **~16MB** | **容器内扫码（纯 Go 实现，无需 CLI）** |

> 在「登录与凭据」页点「发起登录（新账号）」，页面直接显示二维码和授权链接；用 WorkBuddy / 腾讯 Copilot 扫码确认后，后端轮询换取 token，账号直接进入列表并参与签到。二维码 5 分钟有效，过期需重新发起。凭据快到期时，点列表里该账号的「重新登录」覆盖原凭据，不会新增重复账号。若已有其他机器上的明文凭据，也仍可在同一页手动导入。

## 功能

- 容器内扫码登录：纯 Go 生成二维码，轮询授权结果，自动落盘明文凭据
- 凭据导入：支持粘贴 / 上传 `.info` 文件；列表里可为单个账号「导入凭据」覆盖其凭据
- 每日签到：签到、礼物、补登、连登兑换、抽奖、Buddy 一轮做完
- 成长中心：能量、连签天数、积分余额、待完成任务、快到期积分提醒（天数可在设置里配置，默认 7 天）
- 定时调度：每天固定时间跑一次，另按间隔轮询补签
- 九种命令：一键触发任意子命令，输出中文字句
- 多账号：凭据即账号，扫码或导入即自动加入；支持重命名、暂停/恢复、重新登录、清除，签到时所有账号一批同时执行
- 多渠道通知：企业微信、邮箱、Server酱、钉钉、Bark、Telegram、自定义 Webhook
- 日志：按天分文件，按账号筛选、关键字搜索、整份下载；多账号执行时每账号各记一条；单日条数上限可在设置里配置（默认 300，0 不限制）
- 统一时区展示：页面全部时间按设置中的时区格式化为 `YYYY-MM-DD HH:MM:SS`（默认 `Asia/Shanghai`），生效时区显示在「容器在线」后
- 失效告警：未登录、凭据过期、网络异常推送，标题写「签到异常」

Web 版的前端页面（HTML/CSS/JS）原样复用，浏览器体验完全一致。

### 多账号

不需要单独的「多账号」页。在「登录与凭据」页扫码或导入凭据，账号会自动加入列表，默认就参与签到；同一个 uid 重复扫码或导入只更新凭据，不会出现两行同账号。

列表每行提供：

- **重新登录**：凭据快到期时扫这个账号，成功后覆盖原凭据；若扫到的是另一个 uid，会作为新账号加入，不会覆盖原来的。
- **自检**：联网查询这个账号的签到状态，用来确认凭据还有效。
- **暂停 / 恢复**：暂停后定时任务不再执行这个账号，它的历史结果会保留在仪表盘。
- **重命名**：名称直接在列表里维护。
- **清除**：删除账号及其凭据副本。

执行方式：每次签到、成长中心或状态查询，都会把**全部未暂停的账号一批同时执行**，结果按账号逐条汇总；在「立即执行」页选某个账号则只跑那一个（手动执行会忽略暂停状态）。仪表盘「最近一次结果」按账号逐条显示，暂停账号显示暂停前的结果。运行日志支持按账号筛选。

启动时会自动把旧版留在数据目录里的散落凭据收编进账号清单，并按 uid 去重；收编后原文件会删除，凭据只保留账号自己的副本。

每行还有一个「导入凭据」：粘贴或选择本地客户端导出的明文 `.info` 内容，直接覆盖该账号的凭据，不用重新扫码。若导入的凭据属于另一个 uid，会作为新账号加入，不会覆盖原账号。

### 从本地客户端导入凭据

本地客户端的登录凭据在这些位置（以实际客户端版本为准）：

- Windows 桌面端：`%LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\workbuddy-desktop.info`，AI 版为 `workbuddy-desktop-ai.info`
- macOS 桌面端：`~/Library/Application Support/CodeBuddyExtension/Data/Public/auth/workbuddy-desktop.info`
- Linux / CodeBuddy CLI：`~/.local/share/CodeBuddyExtension/Data/Public/auth/Tencent-Cloud.coding-copilot.info`

桌面端写出的通常是**加密信封**（`$wbEncrypted`），容器里解不开，直接粘贴会报「不支持加密凭据格式」；需要先在客户端侧导出明文，再用 CLI 那份明文凭据导入。本地客户端会自己刷新 token 并覆盖自己的文件，但导入到容器的是**一次性快照**，不会跟着本地客户端自动续期；过期后用「重新登录」或「导入凭据」更新即可。

## 部署

### Docker Compose（推荐）

建目录，放入 `docker-compose.yml`（本仓库已提供），然后：

```bash
cp .env.example .env       # 按需修改端口、CONSOLE_URL
mkdir -p data
docker compose up -d       # 自动拉取 GHCR 上构建好的镜像
docker compose logs -f     # 看启动横幅
```

镜像托管在 `ghcr.io/becase/workbuddy-signin-go:latest`，由 GitHub Actions 自动构建。首次拉取 GHCR 镜像若提示 `unauthorized`，先登录：

```bash
echo "<你的 GitHub Token>" | docker login ghcr.io -u <你的用户名> --password-stdin
```

Token 只需 `read:packages` 权限（在 GitHub → Settings → Developer settings → Personal access tokens 创建）。若仓库是公开的，多数情况下匿名即可拉取。

浏览器访问 `http://你的机器IP:18765`。首次打开设密码（至少 6 位），然后到「登录与凭据」点「发起登录」扫码；再回「概览」点一次「签到 + 成长中心」。

三处按自己情况改：

| 位置 | 说明 |
| --- | --- |
| `18765:8080` | 左边宿主机端口，被占用就改 `.env` 的 `WEB_PORT` |
| `CONSOLE_URL` | 实际访问地址，告警推送里会带上 |
| `LOG_RETENTION_DAYS` | 日志保留天数，`0` 表示永不清理 |

### 从源码构建

```bash
docker compose -f docker-compose-build.yml up -d     # 用本地源码构建
# 或
docker build -t workbuddy-signin-go:latest .
docker run -d --name workbuddy-signin-go -p 18765:8080 \
  -v ./data:/app/data -e TZ=Asia/Shanghai workbuddy-signin-go:latest
```

## 自动构建与发布（GitHub Actions）

参照 `ai-coding-plan-5h-quota-warmer` 的做法，仓库内置了 `.github/workflows/docker.yml`：

| 触发 | 行为 |
| --- | --- |
| push 到 `main` | 构建 amd64 + arm64 镜像，打 `latest` 和 `sha-*` 标签，推送 GHCR |
| push `v*` 标签 | 构建并打语义化版本标签（如 `v1.5.0` → `1.5.0`、`1.5`、`1`） |
| 手动触发 | 在 Actions 页面点 Run workflow |

流程：先构建 amd64 镜像并启动容器做健康检查冒烟测试 → 通过后才登录 GHCR、构建双架构镜像并推送。GHCR 权限用 GitHub 自动提供的 `secrets.GITHUB_TOKEN`，无需额外配置密钥。

> 发布 `v*` 标签时会校验标签与代码里的 `APP_VERSION`（在 `config.go`）一致，避免版本号与镜像内容对不上。当前版本以页面左上角显示的为准。

### 版本号自动升位

每次提交都会自动把 `APP_VERSION` 的修订号加一（如 `1.7.0` → `1.7.1`），不需要手动改；页面左上角显示的就是这个版本号，静态资源地址也带上它，所以每次部署后浏览器都会加载新文件。想升次版本号或主版本号（如 `1.7.3` → `1.8.0`）时，直接改 `config.go` 里的 `APP_VERSION` 再提交即可，自动升位会跳过那一次。

这由仓库自带的 `.githooks/pre-commit` 完成，每个克隆启用一次：

```bash
git config core.hooksPath .githooks
```

首次运行前需在仓库 **Settings → Actions → General → Workflow permissions** 里勾选 **Read and write permissions**，让 `GITHUB_TOKEN` 有推送包的权限（默认可能是只读）。

镜像地址：`ghcr.io/becase/workbuddy-signin-go`（仓库改名后需同步修改 workflow 里的 `Resolve image name` 步骤和 `docker-compose.yml`）。

### 本机直接运行

```bash
go build -o workbuddy-signin-go .
DATA_DIR=./data WEB_PORT=8080 ./workbuddy-signin-go
```

## 环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `WEB_PORT` | `8080` | 容器内监听端口 |
| `LOG_RETENTION_DAYS` | `30` | 日志保留天数，`0` 不清理 |
| `CONSOLE_URL` | 空 | 告警推送里带的控制台地址 |
| `DATA_DIR` | `/app/data` | 数据目录 |
| `TZ` | `Asia/Shanghai` | 容器系统时区（调度按北京时间，代码里固定 UTC+8，不依赖此变量） |
| `WORKBUDDY_TIMEZONE` | `Asia/Shanghai` | 页面统一展示时区，可在「设置」中修改（如 `America/New_York`），不影响调度 |

## 数据、备份与升级

`./data` 是全部数据：

```
data/
├── config.json          # 密码哈希、定时、通知配置（600 权限）
├── state.json           # 上次运行时间、告警抑制状态
├── logs/                # 按天的 jsonl 日志
├── auth/                # 导入的凭据
├── accounts/            # 多账号凭据快照与清单
└── xdg/                 # 扫码登录写入的 CLI 登录态目录
```

备份：`tar czf workbuddy-backup-$(date +%F).tar.gz data/`。迁移时把 `data/` 拷到新机器，compose 照抄即可，密码、凭据、配置全在。

> **从 Web 版迁移数据**：直接把 Web 版的 `data/` 目录拷过来即可。密码哈希用的是 werkzeug 的 `pbkdf2` 格式，本版兼容；若你的 Web 版用的是较新的 `scrypt` 格式（旧哈希开头是 `scrypt:`），本版不支持验证，删除 `config.json` 里的 `password_hash` 字段重启后重新设一次密码即可。

升级：`docker compose pull && docker compose up -d`（本版需 `docker compose build` 后重启）。

## HTTP 接口

与 Web 版一致，前端可直接复用：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/api/health` | 健康检查，不需要登录 |
| GET | `/api/setup/status` | 是否需要初始化密码 |
| POST | `/api/setup` | 设置初始密码 |
| POST | `/api/login` | 登录 |
| POST | `/api/logout` | 登出 |
| POST | `/api/password` | 改密码 |
| GET | `/api/state` | 概览数据 |
| POST | `/api/run` | 触发命令，返回 task_id |
| GET | `/api/task/<id>` | 查任务结果 |
| GET/DELETE | `/api/logs` | 读/清空日志，GET 支持 `date` / `keyword` / `account` / `limit` |
| GET | `/api/logs/download` | 下载日志 |
| GET/POST | `/api/schedule` | 定时配置 |
| GET/POST | `/api/settings` | 环境变量配置 |
| GET/POST | `/api/notify` | 通知配置 |
| POST | `/api/notify/test` | 测试通知 |
| GET | `/api/accounts` | 账号清单（含暂停状态、最近结果） |
| POST | `/api/accounts/action` | `op` 支持 `pause` / `resume` / `rename` / `delete` / `check` |
| GET | `/api/auth/status` | 凭据概况，`accounts` 为全部账号 |
| POST | `/api/auth/login/start` | 发起扫码登录，可传 `target` 指定重新登录的账号 |
| GET | `/api/auth/login/poll?id=...` | 轮询扫码结果，成功后按 uid 更新或加入账号 |
| POST | `/api/auth/login/cancel` | 取消扫码会话 |
| POST | `/api/auth/import` | 导入凭据；可传 `target` 指定覆盖的账号，按 uid 更新或新建 |
| DELETE | `/api/auth?name=...` | 删除指定账号；不带 `name` 清空全部账号 |
| GET | `/api/doctor` | 离线自检 |
| GET | `/api/capabilities` | 命令列表 |

认证方式：登录成功后下发签名 Cookies（`wb_session`，HttpOnly + SameSite=Lax，7 天有效），后续接口需带该 Cookie。密码用 PBKDF2-HMAC-SHA256 加盐存储。

## 与 Web 版的差异

| 项 | Web 版 | Go 版 |
| --- | --- | --- |
| 镜像体积 | 300MB+ | ~16MB |
| 扫码登录 | 容器内驱动 CodeBuddy CLI（Node + CLI） | 容器内扫码，纯 Go 直连协议，无 Node/CLI |
| 凭据解密 | 支持加密信封（调桌面端 helper） | 仅明文凭据（加密凭据需重新登录导出明文） |
| 密码哈希 | werkzeug scrypt/pbkdf2 | 兼容 pbkdf2；scrypt 需重设密码 |
| 定时/通知/多账号/日志/前端 | — | 完全一致 |

签到与成长中心的接口调用来自 [88lin/workbuddy-auto-signin](https://github.com/88lin/workbuddy-auto-signin)，本版只做容器化与 Web 外壳。仅供个人学习与自用，接口来自桌面端逆向，账号风险自负。
