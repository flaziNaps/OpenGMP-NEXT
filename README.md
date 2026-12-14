# OpenGMP-Next

OpenGMP-Next 是面向地理建模的智能平台，目标是将项目、数据与模型资源、本地建模环境和分布式计算组织到同一套科学工作流中。

## 项目架构与进度

项目采用单 Go Module 的 Monorepo 和粗粒度微服务架构。后端使用 Go 和 Gin，PostgreSQL 保存平台数据，Redis 管理会话。初期依赖基础设施通过 Docker Compose 启动。工作流编排计划使用 Conductor OSS，计算运行环境计划使用 Docker。

| 服务 | 规划职责 | 当前状态 |
| --- | --- | --- |
| Platform Service | 身份认证、建模项目、模型资源和数据资产 | 已实现身份认证、本地用户映射和私人项目管理，正式 OpenGMS 联调待完成。[Linux 本地对象存储模块](docs/knowledge/STATUS.md#storage-module)已实现，尚未接入服务启动流程或 HTTP 文件接口 |
| Task Service | 工作流编排、任务调度与状态跟踪 | 已建立入口骨架 |
| Compute Service | 计算环境、执行节点与任务运行 | 已建立入口骨架 |

[平台功能模块清单](docs/智能建模平台功能模块清单v0.1.md)

## 目录

| 路径 | 内容 |
| --- | --- |
| `cmd/` | Platform、Task 和 Compute 服务入口 |
| `internal/` | 服务内部实现 |
| `test/unit/` | 按模块组织的独立单元测试 |
| `test/integration/platform/` | Platform 的认证与项目 HTTP 集成测试及 Mock OIDC |
| `pkg/` | 公共契约和客户端目录 |
| `migrations/` | PostgreSQL 迁移 |
| `api/openapi/` | OpenAPI 接口描述 |
| `docs/` | 项目功能规划和外部集成参考 |
| `compose.yaml` | 本地 PostgreSQL 和 Redis |

## 本地开发

需要 Go 1.27.4 和 Docker Compose。在项目根目录复制环境模板，再启动基础设施。已有 `.env` 时直接核对现有配置。已有数据库卷时使用初始化该卷的数据库凭证。

```sh
cp -n .env.example .env
docker compose up -d --wait postgres redis
```

新数据库按顺序执行两个迁移。已创建 `users` 表的数据库只执行第二个命令。每个数据库只需应用一次各版本迁移。

```sh
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000001_create_users.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000002_create_projects.up.sql
```

启动 Platform 前，在 `.env` 中配置 OpenGMS 分配的 `OIDC_CLIENT_ID`、`OIDC_CLIENT_SECRET` 和已登记的 `OIDC_REDIRECT_URL`。启用 PKCE 前向运营方确认后端客户端的 S256 支持。生产部署使用公开的 HTTPS 回调地址和 Secure Cookie，并通过 HTTPS 反向代理访问 Platform。

```sh
set -a
. ./.env
set +a
go run ./cmd/platform
```

默认地址为 `http://127.0.0.1:8080`。启动成功后，可用 `curl -f http://127.0.0.1:8080/readyz` 检查数据库迁移和 Redis 连接。登录请通过浏览器访问登录入口，并保持浏览器访问地址与已登记回调地址的 Origin 一致。

- [平台接口文档](接口文档.md)
- [项目管理接口](接口文档.md#项目管理)
- [OpenAPI](api/openapi/platform-auth.yaml)
- [OpenGMS 门户接入参考](docs/reference/identity-integration.md)

## 测试

```sh
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
```

只运行单元测试时，使用 `go test ./test/unit/...`。全部 Go 测试文件集中在 `test/`。

运行 PostgreSQL 和 Redis 集成测试时，设置 `TEST_DATABASE_URL`、`TEST_REDIS_ADDR`，以及 Redis 需要的 `TEST_REDIS_PASSWORD`。使用独立的测试实例。PostgreSQL 测试账号需要创建 schema 的权限。两个连接变量都未设置时，集成测试会跳过。竞态测试需要可用的 C 编译器和 cgo。

在设置上述变量后，运行以下命令可单独查看集成测试结果。测试自动执行迁移，并使用本地 Mock OIDC 验证项目登录闭环，无需正式门户凭证。

```sh
go test -count=1 -v ./test/integration/...
go test -race -count=1 ./...
```
