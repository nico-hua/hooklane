# Hooklane

Docker Compose 一起启动 Go API、PostgreSQL 和 Redis。在仓库根目录的 PowerShell 中执行以下命令。

## 首次配置

```powershell
if (!(Test-Path .env)) { Copy-Item .env.example .env }
notepad .env
```

在 `.env` 中填写 `POSTGRES_PASSWORD` 并保存。数据库名和用户名默认均为 `hooklane`。这些 PostgreSQL 初始化参数仅在数据卷为空时生效。本地 `.env` 已由 Git 忽略。

## 用 Docker Compose 启动项目

```powershell
docker compose config --quiet
docker compose up -d --build --wait --wait-timeout 120
docker compose ps
```

三个服务都应显示 `healthy`。Compose 将数据库配置从 `.env` 传入容器，API 在项目网络中通过 `postgres:5432` 连接数据库。修改 Go 源码后，重新执行上面的启动命令即可构建并运行新版本。

API 可独立于 PostgreSQL 启动。配置有效时，即使数据库离线，API 也会监听，`/livez` 返回 `200`，`/readyz` 返回 `503`。PostgreSQL 能接受连接并执行查询后，同一个 API 进程的下一次就绪检查即可返回 `200`。Compose 用 `pg_isready` 检查 PostgreSQL，用 `/readyz` 检查 API；上面的 `--wait` 会等待服务健康。

如需分步启动，在尚未启动数据库的项目中执行：

```powershell
docker compose up -d --build api
docker compose up -d --wait --wait-timeout 120 postgres
```

```powershell
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/livez).StatusCode
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/readyz).StatusCode
docker compose logs --tail 30 api
```

两个请求都应返回 `200`。宿主机端口默认为 API `8080`、PostgreSQL `5432`、Redis `6379`，均绑定 `127.0.0.1`。端口冲突时，在 `.env` 中调整对应的 `API_PORT`、`POSTGRES_PORT` 或 `REDIS_PORT`，重新启动后使用新的宿主机端口访问。

## 连接 PostgreSQL

只启动数据库并查看实际宿主机端口：

```powershell
docker compose up -d --wait --wait-timeout 120 postgres
docker compose port postgres 5432
docker compose exec postgres psql -X -U hooklane -d hooklane
```

默认映射为 `127.0.0.1:5432`。`psql` 在 `postgres` 容器内运行，宿主机无需安装客户端。在 `psql` 提示符下输入：

```sql
SELECT current_database(), current_user;
SELECT 1;
\q
```

默认数据库和用户均为 `hooklane`，第二条查询应返回 `1`，最后一行退出客户端。若初始化卷时自定义了用户名和库名，请相应修改 `-U` 和 `-d`。

## 可选：在宿主机调试 Go API

需要直接调试 Go 进程时，可先用 `docker compose stop api` 释放 API 端口，并按上一节启动数据库。Compose 会读取 `.env`，宿主机上的 Go 进程只读取自己的环境变量。在同一个 PowerShell 窗口运行下列命令，读取数据库凭据和实际发布的端口。

```powershell
$mapping = docker compose port postgres 5432
if ($LASTEXITCODE -ne 0 -or $mapping -notmatch '^127\.0\.0\.1:(\d+)$') { throw '无法取得数据库的本机映射端口' }
$env:POSTGRES_PORT = $Matches[1]
$env:POSTGRES_HOST = '127.0.0.1'
foreach ($key in 'POSTGRES_USER', 'POSTGRES_DB', 'POSTGRES_PASSWORD') {
    $value = docker compose exec -T postgres printenv $key
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrEmpty($value)) { throw "无法读取 $key" }
    [Environment]::SetEnvironmentVariable($key, $value, 'Process')
}
Remove-Variable value
$env:HTTP_ADDR = '127.0.0.1:8080'
go run ./cmd/api
```

API 启动时创建一个最多 8 个连接的共享池。数据库连接按需建立。在第二个 PowerShell 窗口执行：

```powershell
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/livez).StatusCode
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/readyz).StatusCode
```

正常时两条命令均返回 `200`。`/livez` 只检查 API 进程。`/readyz` 在请求上下文中给获取连接和执行 `SELECT 1` 共两秒，查询失败、超时或结果异常时返回 `503`。数据库恢复后，下次请求会重新检查。按 Ctrl+C 会停止接收新请求，最多等待五秒排空在途请求，再关闭连接池。

## 其他验证

```powershell
go list -m
docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U hooklane -d hooklane -Atc 'SELECT 1'
docker compose exec -T redis redis-cli --raw ping
```

三条命令应依次输出 `github.com/nico-hua/hooklane`、`1`、`PONG`。如果首次配置时自定义了用户名或数据库名，请相应调整 `-U` 和 `-d`。

## 停止并保留数据

```powershell
docker compose down
```

此命令移除项目容器和网络，保留两个独立的命名卷。再次执行启动命令时，PostgreSQL 和 Redis 会各自挂载原卷。PostgreSQL 已提交的数据保存在卷中，因此可以跨容器重建读回。加上 `-v` 会同时删除卷及其中的数据。
