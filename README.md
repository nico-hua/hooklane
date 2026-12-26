# Hooklane

Hooklane 提供用户账户和组织协作功能。用户可以注册、登录，创建自己的组织，并通过站内通知接受或拒绝其他组织的邀请。每人最多创建一个组织，也可以作为成员加入多个组织。

组织内的用户可以查看成员名单和项目。点击组织卡片上的项目入口即可查看列表和详情。创建者还可以移除普通成员、创建项目和修改项目名称。

项目详情页默认打开“端点管理”，链接末尾加上 `?tab=events` 可直接进入“事件管理”。点击“项目信息”可以查看和复制项目 ID、组织 ID。

端点、事件、投递和 API Key 列表按窗口高度自动分页。分页栏显示当前页和总页数，输入页码后按回车或点击“跳转”即可直达目标页。筛选事件时会按匹配结果重新计算总页数。在同一项目内切换标签或关闭详情抽屉，会保留页码和筛选条件。

“端点管理”列出该项目的目标 URL。组织创建者可以创建、编辑、停用或重新启用端点，普通成员可以查看列表和详情。保存端点只记录配置。新建端点会生成独立的 Signing Secret，**仅在创建成功时展示一次**。请保存到接收端的密钥管理系统，按[Go 验签示例](docs/接口文档.md#webhook-接收方验签)校验 HMAC-SHA256。历史端点由创建者在详情中首次启用签名，已生成的投递保留原签名状态。

所有消费者共享[组织和端点并发额度](docs/架构设计.md#组织和端点并发控制)。默认同一组织跨项目最多同时投递 5 条，单个端点最多 2 条。Worker 通过 `ORGANISATION_MAX_CONCURRENCY` 配置组织上限，创建者可在端点表单设置最大并发数。额度不足时任务延期，不消耗自动重试次数。已有数据卷需先[执行增量 SQL](docs/本地开发.md#初始化或升级数据库)，再启动新服务。

创建者可以在创建或编辑端点时开启[端点限流](docs/接口文档.md#端点限流)。所有 Worker 按端点共享一个 Redis 令牌桶。每秒请求数控制长期平均速率，突发容量决定满桶时可立即放行的请求数。默认关闭，已有卷请先[升级数据库](docs/本地开发.md#初始化或升级数据库)。被限流的投递延后发布，不增加尝试序号和业务重试次数。

[端点熔断](docs/接口文档.md#端点熔断)默认关闭。创建者开启后，默认在最近 60 秒内至少有 20 个有效样本且失败率达到 50% 时暂停发送。冷却 30 秒后，所有 Worker 只放行一条真实投递探测，成功后恢复发送。成员也能在端点详情中刷新状态和失败率。配置与隔离测试见[验证端点熔断](docs/本地开发.md#验证端点熔断)。

在端点详情的“事件订阅”中，创建者可以按回车添加多个事件类型，或勾选“订阅全部事件”。端点和订阅均启用时才会匹配事件。

在项目详情的“事件管理”中，创建者可以提交 JSON 事件，所有成员都可以按事件类型筛选，查看事件和投递详情。每个匹配的订阅生成一条“等待投递”的记录，保存当时的目标地址。相同请求用原幂等键重试会返回同一事件。

“投递管理”支持按状态、端点和事件类型组合筛选。点击“只看死信”，打开详情可按时间倒序查看每次尝试的结果、耗时和脱敏摘要。仅创建者能[重新投递死信](docs/接口文档.md#手动重放死信)。确认前请核对历史目标地址和接收方幂等能力。重放保留原始事件、地址、签名密钥引用及全部历史，并重置自动重试次数。

事件、投递和 Outbox 任务在同一个 PostgreSQL 事务中提交。每条新投递对应一条首代任务，零匹配时只保存事件。独立 Worker 运行 Outbox Relay，把到期任务发布到 Redis 的 Asynq `delivery` 队列。Redis 短暂离线时 API 仍可接收事件。

Relay [按组织轮转领取](docs/架构设计.md#组织轮转和队列背压)。同一组织的项目共享一个轮次，组织内先处理最早到期的任务。默认 `delivery` 队列等待数达到 200 时暂停领取，降到 100 或更少时恢复。未发布的任务保存在 PostgreSQL。旧卷请先[升级 Outbox](docs/本地开发.md#初始化或升级数据库)。实验方法和实测数据见[调度对比实验](docs/调度对比实验.md)。

**默认只发布任务。** 设置 `DELIVERY_CONSUMER_ENABLED=true` 后，Worker 会向投递创建时保存的公网目标地址发送 HTTP POST，并在 `delivery_attempts` 中记录每次尝试。开启前请核对已有积压任务的地址和数据。已有卷需先[升级数据库](docs/本地开发.md#初始化或升级数据库)。

启用消费后，HTTP 408、429、5xx 及超时、连接失败或中断默认最多重试 5 次。首次重试在 5～10 秒后到期，后续按指数退避并加入随机抖动。每次发送沿用相同的 Delivery ID 并重新签名，接收方应按投递 ID 去重。详见[业务重试配置](docs/本地开发.md#验证-webhook-重试)。

首次体验建议运行[隔离投递测试](docs/本地开发.md#验证-webhook-投递)，无需开启开发队列消费。[故障恢复](docs/本地开发.md#启用投递故障恢复)可独立开启，用于补发丢失的队列任务或接管中断的执行，不消耗业务重试次数。

组织创建者可在项目详情的“API Keys”中为外部系统创建和撤销密钥。完整密钥仅在创建成功时展示一次。外部系统用项目密钥向 `POST /v1/events` 提交事件，和后台共享项目内的幂等键。参见[外部事件接入示例](docs/接口文档.md#外部事件接入)。

后端使用 Go、Gin、pgx、sqlc 和 Asynq，前端使用 Vue 3、TypeScript 和 Vite。Docker Compose 部署 `web`、`server`、`worker`、`postgres`、`redis`、`prometheus`、`tempo` 和 `grafana`。Prometheus 每 15 秒采集指标，API 和 Worker 通过 OTLP gRPC 批量向 Tempo 发送链路。Grafana 自动配置两个数据源和中文监控面板。

第一次使用监控时，建议先读[可观测性实现说明](docs/可观测性实现.md)。文档用一个订单事件串起接入、排队、重试和投递终态，并给出可直接执行的 PromQL 查询和[双端点投递的实测瀑布图](docs/可观测性实现.md#读懂一次双端点投递)。

## 快速开始

启动 Docker Desktop，在仓库根目录打开 PowerShell。使用 Compose 运行时，宿主机无需安装 Go、Node.js 或 psql。

**1. 准备配置。** 新安装运行以下命令，分别生成数据库密码、JWT 密钥、端点加密主密钥和 Grafana 管理员密码。已有 `.env` 时，只补齐缺失或留空的 Grafana 密码，保留其他配置。命令不会输出密码。

```powershell
$path = Join-Path $PWD '.env'
$names = @('GRAFANA_ADMIN_PASSWORD')
if (Test-Path -LiteralPath $path) {
    $lines = [IO.File]::ReadAllLines($path)
} else {
    $lines = [IO.File]::ReadAllLines((Join-Path $PWD '.env.example'))
    $names += 'POSTGRES_PASSWORD', 'JWT_SIGNING_KEY', 'ENDPOINT_ENCRYPTION_KEY'
}
$rng = [Security.Cryptography.RandomNumberGenerator]::Create()
$changed = $false
try {
    foreach ($name in $names) {
        if ($lines -match "^\s*$name\s*=\s*\S") { continue }
        $bytes = New-Object byte[] 32
        $rng.GetBytes($bytes)
        $entry = "$name=" + [Convert]::ToBase64String($bytes)
        if ($lines -match "^\s*$name\s*=\s*$") {
            $lines = $lines -replace "^\s*$name\s*=\s*$", $entry
        } else {
            $lines += '', $entry
        }
        $changed = $true
    }
    if ($changed) { [IO.File]::WriteAllLines($path, $lines) }
} finally { $rng.Dispose() }
```

已有 `.env` 但必填项为空时，按[配置已有环境](docs/本地开发.md#配置已有环境)补齐。沿用旧 PostgreSQL 数据卷时，请保留原数据库凭据，并按[数据库升级步骤](docs/本地开发.md#初始化或升级数据库)应用新增的建表脚本。

API 与开启消费的 Worker 必须使用相同的 `ENDPOINT_ENCRYPTION_KEY`，采用标准 Base64 编码的独立 32 字节随机值。请单独备份，丢失后无法解密现有端点密钥。仅运行 Relay、Recovery 或历史清理时 Worker 无需该配置。

**已有卷升级到 Phase 7.3**。按[升级说明](docs/本地开发.md#初始化或升级数据库)执行 `sql/schema/outbox_cleanup.sql`，为已关闭的 Outbox 建立部分索引。该脚本本身不删除数据。Phase 7.1 及更早的库还要先补齐 `outbox_tracing.sql` 等中间版本脚本。

**[历史 Outbox 清理](docs/本地开发.md#预演历史-outbox-清理)** 默认关闭。设置 `OUTBOX_CLEANUP_ENABLED=true` 时默认只统计。只有显式设置 `OUTBOX_CLEANUP_DRY_RUN=false` 才会删除。默认保留 7 天，每个 Worker 每轮最多删 10,000 条。只处理已成功投递且过期的已关闭任务，保留事件、投递、尝试和全部死信。

**2. 启动并验证。**

从旧版 `api` 服务升级时，首次启动在下面的 `up` 命令中加上 `--remove-orphans`，移除同一 Compose 项目中已不再定义的容器，释放旧服务占用的端口。前端镜像也需要重建，以便 Nginx 使用 `server:8080`。

```powershell
docker compose up -d --build --wait --wait-timeout 120
docker compose ps
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/readyz).StatusCode
```

API 就绪检查应返回 `200`。Worker 启动后也会发布历史积压任务，详见[配置和发布验证](docs/本地开发.md#运行和验证-outbox-relay)。以下地址使用 [.env.example](.env.example) 的默认端口。

| 本机入口 | 用途 |
| --- | --- |
| [Hooklane 管理台](http://127.0.0.1:3000) | 注册、登录并创建组织 |
| [API 指标](http://127.0.0.1:8080/metrics) | 查看 API 计数和耗时。Worker 的指标端口仅在容器网络内使用 |
| [Prometheus 抓取目标](http://127.0.0.1:9090/targets) | 确认 `server` 和 `worker` 的状态均为 `UP` |
| [Grafana 投递监控](http://127.0.0.1:3001/d/hooklane) | 首次使用 `admin` 和本地 `.env` 中的 `GRAFANA_ADMIN_PASSWORD` 登录，无需手动导入面板 |
| [Grafana Explore](http://127.0.0.1:3001/explore) | 选择 `Hooklane Tempo`，粘贴 Worker 日志里的 `trace_id`，或运行 TraceQL 查询 |

监控入口仅供内网使用。反向代理对外只转发 `/v1/`。Tempo 的 `4317` 和 `3200` 只监听容器网络。默认启用追踪，`OTEL_SAMPLE_RATIO=1.0`，可以设置 `OTEL_ENABLED=false` 关闭。参见[追踪配置与隔离演练](docs/本地开发.md#验证-opentelemetry-和-tempo)。

## 常用命令

| 操作 | 在仓库根目录执行 |
|---|---|
| 只更新 Go API | `docker compose up -d --build --no-deps --wait server` |
| 只更新 Worker | `docker compose up -d --build --no-deps worker` |
| 查看 Worker 日志 | `docker compose logs --tail 20 worker` |
| 只更新 Vue 前端 | `docker compose up -d --build --no-deps --wait web` |
| 查看 API 日志 | `docker compose logs --tail 30 server` |
| 运行 Go 常规测试 | `go test ./...` |
| 配置好宿主机环境后启动 API | `go run ./cmd` |
| 在 Windows 上构建 API | `go build -o "$env:TEMP/hooklane-api.exe" ./cmd` |
| 停止并保留数据库、Redis 和监控数据卷 | `docker compose down` |

## 项目结构

| 目录 | 职责 |
|---|---|
| `cmd/main.go`、`cmd/config.go` | 进程启动、配置、服务装配与关闭 |
| `api/router.go` | Gin 路由树、公开接口、后台 JWT 与外部 API Key 鉴权分组 |
| `database/postgres/` | PostgreSQL 连接池与连接参数 |
| `internal/auth/`、`internal/health/` | 认证、JWT 与健康检查 |
| `internal/users/`、`internal/organisations/` | 用户记录、邮箱规范化、组织创建和组织列表 |
| `internal/organisation_members/`、`internal/organisation_invites/` | 成员关系、站内邀请与通知 |
| `internal/projects/` | 组织下的项目列表、详情、创建与改名 |
| `internal/endpoints/` | 项目端点的创建、查看、编辑与启停 |
| `internal/endpoint_secrets/` | 生成端点密钥、使用 AES-256-GCM 加密、按投递快照读取与解密 |
| `internal/subscriptions/` | 端点订阅管理和项目内事件匹配 |
| `internal/api_keys/` | 项目密钥的生成、管理、认证与写入前复核 |
| `internal/events/` | 幂等接入、订阅匹配编排、事件查询与路由事务 |
| `internal/event_deliveries/` | 投递查询、执行租约、结果回写、自动重试和死信重放 |
| `cmd/worker/` | Worker 配置、生产者、消费者、恢复及历史清理组件的装配和优雅停机 |
| `internal/common/envconfig/` | API 和 Worker 共用的数据库配置读取逻辑 |
| `internal/outbox/` | 在事件事务内创建任务，维护领取、确认发布和释放租约的 SQL |
| `internal/worker/cleanup/` | 预演或分批清理成功投递的历史 Outbox，支持单独运行 |
| `internal/worker/producer/` | 按组织轮转、检查队列水位、Asynq Client 入队、任务 ID 冲突核验和发布退避 |
| `internal/worker/consumer/` | Asynq Server 与任务路由、消息校验、申请投递执行租约并调用执行器 |
| `internal/circuitbreaker/` | Redis 滑动窗口、状态切换、独占探测与只读查询 |
| `internal/concurrency/` | 用 Redis 有序集合与 Lua 同时授予和释放组织、端点并发许可 |
| `internal/ratelimit/` | Redis 令牌桶与原子扣减脚本，配置由端点管理 |
| `internal/worker/executor/` | 在创建尝试前依次检查熔断、两级并发和限流，在准备尝试和提交结果两个事务之间发起一次投递 |
| `internal/worker/retry/`、`internal/event_deliveries/retry.go` | 消费者启动后定时扫描，按策略安排业务重试，到期后换代并创建新 Outbox |
| `internal/dispatcher/` | 公网地址校验、Webhook 签名与请求、超时控制与响应脱敏 |
| `internal/delivery_attempts/` | 记录每次尝试的序号、状态、耗时、响应码及摘要 |
| `internal/worker/recovery/` | 核验待投递任务的队列状态，恢复丢失的任务和过期的执行租约 |
| `internal/queue/` | API 与 Worker 共用的 Redis 配置、Worker 任务协议和队列重试上限 |
| `internal/queue/inspection/` | 生产者与故障恢复共用的 Asynq Inspector 超时控制和任务内容核验 |
| `internal/common/httpapi/` | 业务接口共享的 HTTP 请求解析、期限和错误响应 |
| `internal/metrics/` | API 与 Worker 独立注册指标，记录请求、投递、延期和恢复情况 |
| `internal/tracing/` | 初始化 OpenTelemetry，传播 W3C 上下文，关联请求及任务日志 |
| `monitoring/` | Prometheus 抓取配置、Tempo 本地存储、Grafana 数据源与中文 Dashboard |
| `sql/schema/`、`sqlc.yaml` | 数据库建表脚本和各业务模块的 sqlc 配置 |
| `tests/` | 使用真实 PostgreSQL 和 Redis 的 Go 集成测试 |
| `web/` | Vue 前端和 Playwright 浏览器测试 |

## 文档

查找业务代码时，从对应模块的 `impl.go` 进入用例，再看同目录的 `queries.sql`。例如接受邀请的事务在 [邀请实现](internal/organisation_invites/impl.go)，锁定和更新邀请的 SQL 在 [邀请查询](internal/organisation_invites/queries.sql)，新增成员的 SQL 在 [成员查询](internal/organisation_members/queries.sql)。变更查询后使用[固定版本的 sqlc 生成命令](docs/本地开发.md#重新生成-sqlc-查询)更新各模块的 `repo/`。

- [架构设计](docs/架构设计.md) · 系统架构图、权限边界、事件路由事务与 Outbox 发布恢复。
- [HTTP 接口文档](docs/接口文档.md) · 请求、响应、权限、错误码及 PowerShell 调用示例。
- [本地开发指南](docs/本地开发.md) · 宿主机调试、数据库升级、sqlc 生成和测试命令。
- [开发记录](docs/开发记录.md) · 按日期查看项目进展。
- [开发规范](AGENTS.md) · 目录职责、中文注释、数据访问和测试约定。
