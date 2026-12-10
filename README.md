# Hooklane

Hooklane 提供用户账户和组织协作功能。用户可以注册、登录，创建自己的组织，并通过站内通知接受或拒绝其他组织的邀请。每人最多创建一个组织，也可以作为成员加入多个组织。

组织内的用户可以查看成员名单和项目。点击组织卡片上的项目入口即可查看列表和详情。创建者还可以移除普通成员、创建项目和修改项目名称。

后端使用 Go、Gin、pgx 和 sqlc，前端使用 Vue 3、TypeScript 和 Vite。Docker Compose 一起启动 Web、API、PostgreSQL 和 Redis。

## 快速开始

启动 Docker Desktop，在仓库根目录打开 PowerShell。使用 Compose 运行时，宿主机无需安装 Go、Node.js 或 psql。

**1. 准备配置。** 全新安装可运行以下命令，为数据库密码和 JWT 密钥分别生成随机值。重复执行会保留已有 `.env`。

```powershell
if (!(Test-Path .env)) {
    $config = Get-Content -Raw -Encoding UTF8 .env.example
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        foreach ($name in 'POSTGRES_PASSWORD', 'JWT_SIGNING_KEY') {
            $bytes = New-Object byte[] 32
            $rng.GetBytes($bytes)
            $config = $config.Replace("$name=", "$name=" + [Convert]::ToBase64String($bytes))
        }
        [IO.File]::WriteAllText((Join-Path $PWD '.env'), $config)
    } finally { $rng.Dispose() }
}
```

已有 `.env` 但必填项为空时，按[配置已有环境](docs/本地开发.md#配置已有环境)补齐。沿用旧 PostgreSQL 数据卷时，请保留原数据库凭据，并按[数据库升级步骤](docs/本地开发.md#初始化或升级数据库)补齐组织、邀请和项目表。

**2. 启动并验证。**

```powershell
docker compose up -d --build --wait --wait-timeout 120
docker compose ps
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/readyz).StatusCode
```

四个服务应显示 `healthy`，就绪检查应返回 `200`。打开 [Hooklane 登录页](http://127.0.0.1:3000) 注册账户，登录后即可在“我的组织”创建组织。API 默认地址为 `http://127.0.0.1:8080`。端口可在 `.env` 中调整，变量名见 [.env.example](.env.example)。

## 常用命令

| 操作 | 在仓库根目录执行 |
|---|---|
| 只更新 Go API | `docker compose up -d --build --no-deps --wait api` |
| 只更新 Vue 前端 | `docker compose up -d --build --no-deps --wait web` |
| 查看 API 日志 | `docker compose logs --tail 30 api` |
| 运行 Go 常规测试 | `go test ./...` |
| 停止并保留数据库和 Redis 数据卷 | `docker compose down` |

## 项目结构

| 目录 | 职责 |
|---|---|
| `cmd/api/` | Go 进程入口、配置和依赖装配 |
| `internal/organisation/` | 组织、成员与站内邀请 |
| `internal/project/` | 组织下的项目查询、创建、改名与权限校验 |
| `internal/auth/`、`internal/health/`、`internal/postgres/` | 用户认证、健康检查和数据库访问 |
| `sql/` | PostgreSQL 建表脚本和查询源文件 |
| `tests/` | 使用真实 PostgreSQL 的 Go 集成测试 |
| `web/` | Vue 前端和 Playwright 浏览器测试 |

## 文档

- [HTTP 接口文档](docs/接口文档.md) · 请求、响应、权限、错误码及 PowerShell 调用示例。
- [本地开发指南](docs/本地开发.md) · 宿主机调试、数据库升级、sqlc 生成和测试命令。
- [开发记录](docs/开发记录.md) · 按日期查看项目进展。
- [开发规范](AGENTS.md) · 目录职责、中文注释、数据访问和测试约定。
