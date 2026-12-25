# CDT Monitor

CDT Monitor 是一个用于多云流量监控（阿里云 CDT、AWS 光帆）、云主机自动化控制和费用观察的轻量级单机控制台。HTTP 服务、定时调度器、并发 Worker、SQLite、API 和前端静态资源全部集成在一个 Go 进程中，适合通过 Docker 或独立二进制快速部署。

> 目标平台：Linux / Windows / macOS，amd64 / arm64
> 数据库：SQLite WAL，不需要 MySQL 或 Redis

## 功能

- 多阿里云账号、地域和 ECS 实例集中管理。
- 支持 AWS 光帆（Lightsail）实例（作为默认关闭的可选内置扩展，在「设置 → 扩展」中启用）：手写 SigV4 直连 JSON 1.1 端点，无需 aws-sdk；流量取 NetworkIn + NetworkOut，额度优先取 `gbPerMonthAllocated`，未知套餐回退 bundle 表（含半额度区域），按 UTC 自然月统计，并自动回填天/小时累计曲线。
- 厂商能力矩阵（`/api/v1/providers`）：前端权限、开关、提示全部由能力位驱动——光帆开关机会换动态公网 IPv4，因此该厂商不开放定时开关机与抢占式保活（已自动隐藏），也不查余额 / 账单；其余能力（开机 / 停机、超限停机、入 / 出向拆分、换公网 IP）正常提供。
- 光帆支持一键更换动态公网 IPv4（停机 → 启动 → 轮询新地址）；静态 IP 实例会被拒绝。
- CDT 国内/海外流量分类聚合与用量历史图表。
- 同一阿里云账号下多台实例共享同一 CDT 流量池时，总量按流量池去重统计，只计一次；实例卡片会标注「账号共享」。
- 可配置流量阈值，支持“停机并通知”和“仅通知”。
- 普通停机 `KeepCharging` 和节省停机 `StopCharging`。
- 每日定时开关机，任务延迟或进程重启后提供短窗口补偿。
- 抢占式实例保活，阈值熔断优先于保活。
- Web 控制台手动开机、关机和刷新。
- SMTP、Telegram Bot、WxPusher 个人推送和自定义 Webhook 通知；Telegram 支持自定义反代和 SOCKS5。
- 中国站和国际站 BSS 端点、CNY/USD 账单与余额缓存。
- 首次安装向导、管理员 Session、登录限速、CSRF 防护。
- AES-GCM 加密 AccessKey Secret 与通知凭据，管理员密码使用 Argon2id。
- 带 scope、可撤销的 API Key，供 Android、iOS 和桌面小组件使用。
- 自动清理日志/统计，健康检查和 JSON 容器日志。
- 原 PHP SQLite 数据库可原地升级；启动前请先备份 `data/data.sqlite`。
- 日报推送，精准掌握每台实例流量消耗情况
- 数据备份与恢复：本地导出/导入、口令加密备份，以及 WebDAV / S3 云端备份。
- 可选扩展机制（默认关闭）：内置 DDNS 扩展支持 Cloudflare、DNSPod（旧版 API）、腾讯云 DNSPod、阿里云 DNS、华为云 DNS，支持优先级故障切换、流量差值均衡与额度耗尽接力，并与定时开关机编排联动；内置在线终端扩展提供浏览器内的 SSH 终端（仅管理员会话，需二次验证）。
## 截图
| ![https://assets.qninq.cn/qning/Mj50xXuE.webp](https://assets.qninq.cn/qning/Mj50xXuE.webp) | ![https://assets.qninq.cn/qning/049BVuDm.webp](https://assets.qninq.cn/qning/049BVuDm.webp) | ![https://assets.qninq.cn/qning/vPQwvG0F.webp](https://assets.qninq.cn/qning/vPQwvG0F.webp) |
|---|---|---|
| ![https://assets.qninq.cn/qning/RPDnZGFl.webp](https://assets.qninq.cn/qning/RPDnZGFl.webp) | ![https://assets.qninq.cn/qning/kWxAPeC8.webp](https://assets.qninq.cn/qning/kWxAPeC8.webp) | ![https://assets.qninq.cn/qning/H6o7uCzG.webp](https://assets.qninq.cn/qning/H6o7uCzG.webp) |

## 架构

```text
浏览器 / 小组件
       │
       ▼
Go HTTP API ──► SQLite WAL 状态快照
       │
       ├──► 内置调度器 ──► 持久化 Job ──► Worker Pool ──► 阿里云 RPC
       │                                      │
       └──► 管理操作                           └──► Notification Outbox
                                                        │
                                             SMTP / Telegram / Webhook / WxPusher
```

状态查询只读取 SQLite 快照，不在页面请求内等待阿里云 API。刷新和控制返回 `202 + job_id`，由后台 Worker 执行。调度租约和动作事件键用于防止任务重叠、重复开关机和重复阈值通知。

更完整的现状与技术决策见 [架构分析](docs/architecture-analysis.md)。

## WxPusher 推送

「通知通道 → WxPusher」为独立渠道，支持两种模式：

- **个人推送（SPT）**：免建应用，适合单人接收。在 WxPusher 客户端获取[个人推送令牌（SPT）](https://wxpusher.zjiecode.com/docs/spt.html#get)并填入即可。
- **应用推送（AppToken）**：适合多收件人，填写 `AT_` 开头的 App Token 与 `UID_` 开头的 UID 列表（每行一个，也支持逗号分隔）。

两种模式分开保存，切换不会互相清空；已保存的令牌留空可保留原值。按「发送测试」会尝试真实发送一次，确认客户端收到后再启用并保存。此通道会将通知正文（包括事件字段及按配置生成的日报）发给 WxPusher；如仍启用旧版 WxPusher Webhook，请在测试确认后手动关闭以避免重复通知。

## Docker 安装

### Docker Compose

```yaml
services:
  cdt-monitor:
    image: ghcr.io/wang4386/cdt-monitor:latest
    container_name: cdt-monitor
    restart: unless-stopped
    init: true
    ports:
      - "43210:8080"
    environment:
      CDT_DATA_DIR: /data
      CDT_LISTEN: :8080
      CDT_WORKERS: 4
      TZ: Asia/Shanghai
    volumes:
      - cdt-data:/data

volumes:
  cdt-data:
```

启动：

```bash
docker compose up -d
docker compose logs -f cdt-monitor
```

浏览器访问 `http://服务器地址:43210`，首次访问会进入安全安装向导。

### Docker CLI

```bash
docker run -d \
  --name cdt-monitor \
  --restart unless-stopped \
  -p 43210:8080 \
  -v cdt-data:/data \
  ghcr.io/wang4386/cdt-monitor:latest
```

Docker Hub 用户也可以使用：

```text
qninq/cdt-monitor:latest
```

运行镜像使用非 root 用户和 `scratch` 基础层，不包含 Nginx、PHP-FPM、Cron、shell 或包管理器。HTTPS 请求所需的 CA 证书会单独复制进镜像。

## 二进制安装

从 GitHub Releases 下载对应平台压缩包，解压后运行：

```bash
./cdt-monitor serve --data ./data --listen :8080
```

Windows：

```powershell
.\cdt-monitor.exe serve --data .\data --listen :8080
```

支持的命令：

| 命令 | 用途 |
| --- | --- |
| `serve` | 启动 Web、调度器和 Worker，默认命令 |
| `run-once` | 创建一轮监控任务并等待执行结束 |
| `migrate` | 执行数据库迁移并退出 |
| `version` | 输出版本、Commit 和平台 |
| `healthcheck` | 请求本机 `/healthz`，供容器健康检查使用 |

环境变量：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CDT_DATA_DIR` | `./data` | SQLite 和 `master.key` 所在目录 |
| `CDT_LISTEN` | `:8080` | HTTP 监听地址 |
| `CDT_WORKERS` | `4` | 后台任务并发数 |
| `TZ` | 系统时区 | 容器环境时区；业务时区以控制台设置为准 |

## 从 PHP 版本升级

1. 停止旧容器或 PHP Cron，避免两个版本同时执行自动化任务。
2. 完整备份旧 `data/`，尤其是 `data/data.sqlite`。
3. 将同一数据目录挂载到新版 `/data`。
4. 启动新版。程序会补齐 schema，并自动把旧明文 AccessKey Secret、SMTP 密码、Telegram Token 和 Webhook Headers 加密。
5. 使用原管理员密码登录；首次成功登录会把旧明文管理员密码升级为 Argon2id。
6. 检查实例、历史流量、账单、定时计划和通知配置。
7. 创建具有 `cron:run` scope 的专用 API Key，再替换旧的 URL Cron。

新版不会重排账号或日志自增 ID。账号主键保持稳定，历史统计不会因为保存配置而重新绑定。

> `data/master.key` 是解密凭据的必要文件，必须与 SQLite 一起备份。丢失该文件后无法恢复已加密 Secret。

## 可选扩展：AWS 光帆

AWS 光帆（Lightsail）作为默认关闭的内置扩展在「设置 → 扩展」中按需启用，无独立设置页，入口为添加 / 编辑实例时的厂商选项：

- 关闭时：新建实例不展示光帆选项，停止轮询、**停止超限自动停机保护**、停止日报与 DDNS 联动，手动刷新 / 启停 / 换 IP / 指定该实例日报返回 403 `extension_disabled`，但已有实例配置与历史数据会保留（仍可修改备注/日报/手动额度等偏好或删除实例）。
- 启用后：即时生效，无需重启；恢复监控、阈值停机、动态 IP 更换与 DDNS 联动。在途的换 IP 操作不会被停用开关中途取消，避免实例停留在停机状态。
- 备份导入会忠实恢复备份内的扩展开关状态；若备份中曾启用 AWS 光帆，重启后将立即恢复轮询与超限停机保护。

## 可选扩展：DDNS

扩展在「设置 → 扩展」中按需启用，默认关闭；关闭时核心功能与界面不受任何影响。

内置的 DDNS 扩展启用后，设置中会出现 DDNS 页（含「编排 / 账号」两个次级页签）：

- 账号页维护 DNS 服务商账号（Cloudflare、DNSPod 旧版 API、腾讯云 DNSPod、阿里云 DNS、华为云 DNS），凭据加密保存，并可一键校验连通性与可见域名；未绑定账号的记录可使用全局 Cloudflare 密钥。
- 编排页把一条 DNS 记录绑定到一组候选实例：实例运行且 IP 可用时自动把解析切到当前生效成员，成员异常时自动切换。切换策略可选优先级故障切换、流量差值均衡（默认差值 10 GB）或额度耗尽接力（默认 95%）；成员临近定时停机时会自动提前切走。
- 已绑定的实例会在控制台卡片 IP 旁出现带分组色点的 DDNS 标记，点击可直达 DDNS 设置。

## 可选扩展：在线终端

同样在「设置 → 扩展」中按需启用，默认关闭。启用后，实例卡片右下角会出现终端按钮，在浏览器中直接打开该实例的 SSH 终端：

- 仅管理员浏览器会话可用（API Key 无法访问），打开终端需先通过管理员密码或 Passkey 二次验证；验证窗口为服务端状态（绑登录会话），滑动有效期 4 小时、使用中自动续期，刷新页面不丢失。
- 支持密码与密钥登录；连接配置可按需保存，凭据使用独立的 `data/terminal.key` 加密存储，该密钥不进入备份包，备份恢复到新机器后需重新录入凭据。
- 首次连接需核对并确认主机指纹（TOFU），指纹变化会被硬拦截；连接目标仅限实例记录的公网 IP 或其他公网地址。
- 全局同时仅保留一个终端会话；空闲 15 分钟或连接满 2 小时自动断开。会话仅记录审计元数据（时间、实例、来源 IP、时长），不记录命令与输出。

## API Key 与小组件 API

在“设置 → API Key”中创建 Key。Token 只显示一次，数据库只保存 SHA-256 哈希。

权限：

| Scope | 能力 |
| --- | --- |
| `widget:read` | 读取小组件摘要、状态与历史 |
| `instance:control` | 手动刷新、开机、关机和更换公网 IP |
| `cron:run` | 调用兼容 URL Cron |

请求示例：

```bash
curl -H "Authorization: Bearer cdt_xxx" \
  http://127.0.0.1:8080/api/v1/widget/summary
```

```bash
curl -X POST \
  -H "Authorization: Bearer cdt_xxx" \
  http://127.0.0.1:8080/api/v1/accounts/1/actions/start
```

主要接口：

```text
GET  /api/v1/widget/summary
GET  /api/v1/status
GET  /api/v1/accounts/{id}/history
POST /api/v1/accounts/{id}/refresh
POST /api/v1/accounts/{id}/actions/start
POST /api/v1/accounts/{id}/actions/stop
POST /api/v1/accounts/{id}/rotate-ip
GET  /api/v1/jobs/{job_id}
GET  /healthz
GET  /readyz
```

兼容 URL Cron：

```text
GET /monitor.php?key=<具有 cron:run scope 的 API Key>
```

不再支持把管理员密码放在 URL 中。

### Android 桌面小组件

仓库中的 [`android-widget`](android-widget/README.md) 是基于 `/api/v1/widget/summary` 的 Android 小组件原型，源码暂时随主项目保存，供后续研究和完善。当前不作为正式稳定客户端发布。

## 相关链接

- 项目主页：[GitHub](https://github.com/wang4386/CDT-Monitor)
- 作者博客：[qninq.cn](https://qninq.cn)
- 技术社区：[NodeSeek](https://www.nodeseek.com/) · [Linux.do](https://linux.do/)

## 本地开发

要求 Go 1.24 和 Node.js 22：

```bash
cd web
npm ci
npm run build
cd ..
go test ./...
go run ./cmd/cdt-monitor serve --data ./tmp-data
```

开发前端时可以使用 `npm run dev`，API 请求需要由 Vite 代理或使用同源构建产物测试。

生产构建：

```bash
cd web && npm ci && npm run build && cd ..
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o cdt-monitor ./cmd/cdt-monitor
```

## GitHub Actions

| Workflow | 触发条件 | 输出 |
| --- | --- | --- |
| `CI` | `dev`/`main` push、PR | 前端构建、Go race test、vet、Linux build |
| `Automatic Release` | `main` push 或手动 | 自动计算 patch 版本、创建 tag 并调用正式发布流程 |
| `Release Binaries` | 自动发布、`v*.*.*` tag 或手动 | Linux/Windows/macOS 二进制、SHA-256 校验和及 GitHub Release |
| `Container Images` | `dev`/`main`/tag | 同时发布 GHCR 与 Docker Hub 的 linux/amd64、linux/arm64 镜像 |
| `Android Widget` | 仅手动触发 | Android 原型 APK/AAB workflow artifact |

镜像标签：

- `dev` 分支：`ghcr.io/wang4386/cdt-monitor:dev`、`qninq/cdt-monitor:dev`
- `main` 分支：`ghcr.io/wang4386/cdt-monitor:latest`、`qninq/cdt-monitor:latest`
- Release：两个仓库均发布 `v2.x.x`、`2.x.x` 与 `2.x` 标签

## 安全建议

- 公网部署必须在反向代理或网关层启用 HTTPS。
- 阿里云 RAM 用户只授予 CDT 查询、ECS 查询/启停和可选 BSS 查询所需的最小权限。
- AWS 光帆的 IAM 用户至少需要 `lightsail:GetInstance`、`lightsail:GetInstanceMetricData`、`lightsail:StartInstance`、`lightsail:StopInstance` 四个动作。其中 `GetInstance` 与 `GetInstanceMetricData` 需要 `Resource: "*"`（可配合 `aws:RequestedRegion` 条件键限制区域），仅 `StartInstance` 与 `StopInstance` 可限制到具体实例 ARN；不要用根账号密钥。停用 AWS 光帆扩展后将停止轮询与超限自动停机保护，AWS 会对超额流量继续计费。
- IPv6 采集会先请求 `DescribeInstances` 的主网卡扩展字段；未返回地址时，按实例 ID 调用 `DescribeNetworkInterfaces` 查询主、副网卡。旧 RAM 策略需补充 `ecs:DescribeNetworkInterfaces` 读取权限，并授权对应 ENI 资源（[官方授权说明](https://help.aliyun.com/zh/ecs/developer-reference/api-ecs-2014-05-26-describenetworkinterfaces)）。补查及分页最多等待 3 秒；权限不足或超时会记录警告，保留上次 IPv6，仍正常更新实例状态和 IPv4。成功查询确认无地址时才清除旧 IPv6。
- 小组件只使用 `widget:read` Key；不要把 `instance:control` Key 放入公开脚本。
- 定期撤销不再使用的 Key，并备份整个数据目录。
- 不要把 `data/`、日志或 API Token 提交到 Git。

## License

[MIT](LICENSE)
