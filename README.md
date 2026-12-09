# Hooklane

Docker Compose 一起启动 Vue 前端、Go API、PostgreSQL 和 Redis。在仓库根目录的 PowerShell 中执行以下命令。

## 首次配置

```powershell
if (!(Test-Path .env)) { Copy-Item .env.example .env }
notepad .env
```

在 `.env` 中填写 `POSTGRES_PASSWORD` 并保存。数据库名和用户名默认均为 `hooklane`。这些 PostgreSQL 初始化参数仅在数据卷为空时生效。本地 `.env` 已由 Git 忽略。

在仓库根目录生成一次本地 JWT 密钥。以下命令保留已有密钥，把 32 个密码学随机字节以 Base64 写入本地 `.env`。API 启动时检查编码和解码后的长度；更换密钥会使之前签发的令牌无法通过新密钥的签名校验。

```powershell
$path = (Resolve-Path .env).Path
if (-not (Select-String -LiteralPath $path -Pattern '^JWT_SIGNING_KEY=\S+' -Quiet)) {
    $bytes = New-Object byte[] 32
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    $entry = 'JWT_SIGNING_KEY=' + [Convert]::ToBase64String($bytes)
    $lines = [IO.File]::ReadAllLines($path)
    if ($lines -match '^JWT_SIGNING_KEY=') {
        $lines = $lines -replace '^JWT_SIGNING_KEY=.*$', $entry
    } else {
        $lines += '', '# JWT', '# HS256 访问令牌签名密钥，使用 Base64 编码。', $entry
    }
    [IO.File]::WriteAllLines($path, $lines)
}
```

## 用 Docker Compose 启动项目

```powershell
docker compose config --quiet
docker compose up -d --build --wait --wait-timeout 120
docker compose ps
```

四个服务都应显示 `healthy`。浏览器打开 <http://127.0.0.1:3000> 即可登录或注册。前端镜像在构建阶段编译 Vue，在运行阶段由 Nginx 提供静态文件并将同源 `/v1/` 请求转发到 `api:8080`。API 在项目网络中通过 `postgres:5432` 连接数据库。

修改前端后，可只更新 `web` 服务：

```powershell
docker compose up -d --build --no-deps --wait web
```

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

两个请求都应返回 `200`。宿主机端口默认为前端 `3000`、API `8080`、PostgreSQL `5432`、Redis `6379`，均绑定 `127.0.0.1`。端口冲突时，在 `.env` 中调整对应的 `WEB_PORT`、`API_PORT`、`POSTGRES_PORT` 或 `REDIS_PORT`，重新启动后使用新的宿主机端口访问。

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
$entry = Select-String -LiteralPath .env -Pattern '^JWT_SIGNING_KEY=(.+)$' | Select-Object -First 1
if (!$entry) { throw '请先生成本地 JWT 密钥' }
$env:JWT_SIGNING_KEY = $entry.Matches[0].Groups[1].Value
go run ./cmd/api
```

API 启动时创建一个最多 8 个连接的共享池。数据库连接按需建立。在第二个 PowerShell 窗口执行：

```powershell
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/livez).StatusCode
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8080/readyz).StatusCode
```

正常时两条命令均返回 `200`。`/livez` 只检查 API 进程。`/readyz` 在请求上下文中给获取连接和执行 `SELECT 1` 共两秒，查询失败、超时或结果异常时返回 `503`。数据库恢复后，下次请求会重新检查。按 Ctrl+C 会停止接收新请求，最多等待五秒排空在途请求，再关闭连接池。

## 初始化用户表

空数据卷首次启动 PostgreSQL 时自动执行 `sql/schema/users.sql`。已有数据卷请在数据库启动后执行以下命令；该脚本可重复执行，保留已有用户。若初始化数据库时自定义了用户名或库名，请调整 `-U` 和 `-d`。

```powershell
Get-Content -Raw -Encoding UTF8 sql/schema/users.sql | docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U hooklane -d hooklane
```

本阶段只有 `users` 表。注册时数据库生成 UUID 和时间戳，登录只读；后续修改邮箱或密码时由对应的 UPDATE 显式更新 `updated_at`。查询源文件在 `sql/queries/users.sql`，修改后从仓库根目录重新生成：

```powershell
docker run --rm --mount "type=bind,source=$PWD/sqlc.yaml,target=/src/sqlc.yaml,readonly" --mount "type=bind,source=$PWD/sql,target=/src/sql,readonly" --mount "type=bind,source=$PWD/internal/postgres/userdb,target=/src/internal/postgres/userdb" -w /src sqlc/sqlc:1.30.0 generate
```

## 注册和登录

以下示例在同一个 PowerShell 窗口执行。密码至少 8 个字符，UTF-8 编码后最多 72 字节，首尾空格计入密码。邮箱会去除首尾空白并转小写。

```powershell
$base = 'http://127.0.0.1:8080/v1/auth'
$email = Read-Host '注册邮箱'
$secret = Read-Host '密码' -AsSecureString
$password = [Net.NetworkCredential]::new('', $secret).Password
$body = [Text.Encoding]::UTF8.GetBytes((@{ email = $email; password = $password } | ConvertTo-Json -Compress))
$user = Invoke-RestMethod -Method Post -Uri "$base/register" -ContentType 'application/json; charset=utf-8' -Body $body
$user | Select-Object id,email,created_at
$login = Invoke-RestMethod -Method Post -Uri "$base/login" -ContentType 'application/json; charset=utf-8' -Body $body
$login | Select-Object token_type,expires_in
Remove-Variable password,secret,body
```

注册成功返回 `201`，重复邮箱返回 `409`。登录成功返回 `200`，令牌保存在 `$login.access_token`；邮箱不存在或密码错误均返回 `401` 和“邮箱或密码错误”。访问令牌采用 HS256，`sub` 是用户 UUID，有效期 900 秒。到期后需重新登录，尚无刷新或主动撤销接口。

携带登录得到的令牌可查询当前账户的 `id`、`email` 和 `created_at`：

```powershell
Invoke-RestMethod -Uri "$base/me" -Headers @{ Authorization = "Bearer $($login.access_token)" }
```

`GET /v1/auth/me` 会验证签名、过期时间和用户 UUID，并向数据库查询当前用户。签名有效但已过期时返回 `401 token_expired`；令牌缺失、无效或对应用户已删除时返回 `401 invalid_token`。数据库不可用时返回服务端错误。

## Vue 登录和注册页面

使用 Compose 启动前端时，宿主机无需安装 Node.js。需要 Vite 热更新时，准备 Node.js 22.12 或更新的兼容版本，按上面的说明配置本地密钥并初始化数据库，然后在仓库根目录运行：

```powershell
docker compose up -d --build --wait --wait-timeout 120 postgres api
Set-Location web
npm ci
npm run dev
```

浏览器打开 Vite 输出的本地地址（默认 `http://127.0.0.1:5173`）。前端通过同源 `/v1` 访问 API，Vite 默认代理到 `http://127.0.0.1:8080`。如果调整了 API 宿主机端口，在启动 Vite 前将 `$env:HOOKLANE_API_ORIGIN` 设为实际的 API 地址。

注册后在同一页面登录。浏览器只保存 `hooklane.access_token`；刷新或重新打开时，有令牌才请求 `/me`。临时服务故障可重试，`401` 或主动退出会清除本地令牌。退出只影响本地登录状态，已经签发的令牌仍按原有效期到期。

在 `web/` 中执行以下命令验证前端。浏览器用例会建立独立的 Compose 项目和临时数据库，测试完自动清理。

```powershell
npm run typecheck
npm run build
npx playwright install chromium
npm run test:e2e
```

本机已安装 Google Chrome 时，也可设置 `$env:PLAYWRIGHT_CHANNEL = 'chrome'` 后执行 `npm run test:e2e`。生产构建产物位于 `web/dist/`；部署静态文件时需将同源 `/v1` 转发给 Go API。

从仓库根目录运行 `go test ./...` 执行常规测试。在具备 Docker 的 Linux 测试主机上，`go test -count=1 -tags=integration ./tests` 会通过 Testcontainers 创建独立 PostgreSQL，验证注册、登录和当前用户查询，并清理测试库。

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
