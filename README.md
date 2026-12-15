# OpenGMP-Next

OpenGMP-Next 是面向地理建模的智能平台，目标是将项目、数据与模型资源、本地建模环境和分布式计算组织到同一套科学工作流中。

## 项目架构与进度

项目采用单 Go Module 的 Monorepo 和粗粒度微服务架构。后端使用 Go 和 Gin，PostgreSQL 保存平台数据，Redis 管理会话。初期依赖基础设施通过 Docker Compose 启动。Conductor OSS 是候选编排引擎，Docker 计算运行环境仍在规划中，见[待评审方向](docs/knowledge/OPEN-QUESTIONS.md#平台级待评审方向)。

| 服务 | 规划职责 | 当前状态 |
| --- | --- | --- |
| Platform Service | 身份认证、建模项目、模型资源和数据资产 | 已实现身份认证、本地用户映射和私人项目管理，正式 OpenGMS 联调待完成。[Linux 本地对象存储模块](docs/knowledge/STATUS.md#storage-module)已接入 [File Module](docs/knowledge/STATUS.md#file-module)，支持[私有文件管理](接口文档.md#私有文件)、配额、流式传输和启动补偿。[Data Module](docs/knowledge/STATUS.md#data-module) 支持[个人科研数据集、项目引用与逻辑容量](接口文档.md#科研数据集)。[Model Module](docs/knowledge/STATUS.md#model-module) 支持[私有模型、版本、文件清单和项目引用](接口文档.md#私有模型) |
| Task Service | 工作流编排、任务调度与状态跟踪 | 已建立入口骨架 |
| Compute Service | 计算环境、执行节点与任务运行 | 已建立入口骨架 |

[平台功能模块清单](docs/智能建模平台功能模块清单v0.1.md)

## 目录

| 路径 | 内容 |
| --- | --- |
| `cmd/` | Platform、Task 和 Compute 服务入口 |
| `internal/` | 服务内部实现 |
| `test/unit/` | 按模块组织的独立单元测试 |
| `test/integration/platform/` | Platform 的认证、项目、文件、数据集与模型 HTTP 集成测试及 Mock OIDC |
| `pkg/` | 公共契约和客户端目录 |
| `migrations/` | PostgreSQL 迁移 |
| `api/openapi/` | OpenAPI 接口描述 |
| `docs/` | [知识索引](docs/knowledge/README.md)、架构决策、功能规划和外部集成参考 |
| `compose.yaml` | 本地 PostgreSQL 和 Redis |

## 本地开发

需要 Go 1.27.4 和 Docker Compose。在项目根目录复制环境模板，再启动基础设施。已有 `.env` 时直接核对现有配置。已有数据库卷时使用初始化该卷的数据库凭证。

```sh
cp -n .env.example .env
docker compose up -d --wait postgres redis
```

新数据库按顺序执行五个迁移。已有数据库只执行尚未应用的迁移。每个数据库只需应用一次各版本迁移。

```sh
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000001_create_users.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000002_create_projects.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000003_create_files.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000004_create_datasets.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000005_create_models.up.sql
```

升级已有实例时，先停服并备份，按顺序补齐迁移后再启动新版 Platform。项目删除和文件删除依赖 000004 的数据集表及 000005 的模型表。`/readyz` 检查相关表。请勿让缺少引用保护的旧版本连接已有数据集或模型的数据库。

### 数据集配置

四项均为正十进制 int64，启动时读取，非法值阻止启动。既有部署未设置时使用以下默认值。

| 变量 | 默认值 | 含义 |
| --- | ---: | --- |
| DATA_PROJECT_QUOTA_BYTES | 5000000000 | 项目内按 File ID 去重后的逻辑容量，十进制字节 |
| DATA_MAX_DATASETS_PER_USER | 1000 | 用户有效数据集数 |
| DATA_MAX_FILES_PER_DATASET | 1000 | 每个数据集关联文件数 |
| DATA_MAX_DATASETS_PER_PROJECT | 100 | 每个项目引用数据集数 |

调低上限不移除已有资源，允许读取、删除和解除引用。超过新上限时不能继续增加对应数量或容量，零新增字节仍检查项目引用数。单批最多 4096 个文件编号。设计见 [ADR-0009](docs/adr/0009-data-management.md)，接口详见[科研数据集](接口文档.md#科研数据集)。

### 模型配置

Platform 启动时读取以下正十进制 int64。未设置时使用默认值，非法配置阻止启动。

| 变量 | 默认值 | 限制 |
| --- | ---: | --- |
| MODEL_MAX_MODELS_PER_USER | 1000 | 用户有效模型数 |
| MODEL_MAX_VERSIONS_PER_MODEL | 100 | 模型有效版本数 |
| MODEL_MAX_FILES_PER_VERSION | 1000 | 版本文件关联数 |
| MODEL_MAX_VERSIONS_PER_PROJECT | 100 | 项目模型版本引用数 |

降额保留存量，允许解除、替换和删除，禁止超限新增。模型只关联已有 File，不占用 Data 项目逻辑容量。版本标识上限固定为 64 字符。发布只冻结私有版本，运行与共享仍在规划中。见 [ADR-0010](docs/adr/0010-model-management.md) 和[私有模型](接口文档.md#私有模型)。

### 文件存储部署

Platform 直接运行在 Linux 主机，Compose 仅启动数据库与 Redis。已有 `.env` 请补齐 [.env.example](.env.example)中的文件配置。开发环境可设 `STORAGE_ROOT=${HOME}/.local/share/opengmp/storage`。未设置时使用 `/srv/opengmp/storage`。根目录须为规范绝对路径，不能含符号链接。运行账号需要创建目录的权限，已有根目录及内部目录须归该账号所有且权限为 0700。需要支持 openat2、renameat2、flock 和目录 fsync 的本地文件系统，以及 /proc/self/fd。容器化 Platform 时将独立持久卷挂载到该路径。

第一次启动只在无文件记录和空对象区配对，数据库 `file_storage` 与 `objects/.deployment` 保存同一标识。每个数据库与根目录只运行一个实例，备份、迁移和还原时需停服并成套处理，禁止单独复制标识或同时运行副本。标识不匹配、容量核对失败或未完成操作恢复失败时启动中止。检查挂载、数据库版本、权限及可用空间，修复后重启。不要手改容量或删除对象。重启只补偿未确认上传和继续已登记的删除。

所有容量以十进制字节计。单文件、用户容量、两级并发与超时须为正，磁盘安全余量允许为零。容量和上传限制的默认值见[环境模板](.env.example)，计量与恢复原则见 [ADR-0008](docs/adr/0008-file-management.md)。降低配额不影响已有文件读取和删除。反向代理应关闭上传请求缓冲，允许文件加 64 KiB 的请求体，按上传时限和下载耗时设置超时。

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

设置隔离集成环境后，用 `TEST_FILE_LARGE=1 go test -count=1 -v ./test/integration/... -run TestFileStreaming` 验证 800,000,000 字节 HTTP 往返。预留足够临时磁盘空间。提交回包故障测试要求本地明文测试连接。
