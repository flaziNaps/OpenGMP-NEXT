# OpenGMP-Next

OpenGMP-Next 是面向地理建模的智能平台，目标是将项目、数据与模型资源、本地建模环境和分布式计算组织到同一套科学工作流中。

## 项目架构与进度

项目采用单 Go Module 的 Monorepo 和粗粒度微服务架构。后端使用 Go 和 Gin，PostgreSQL 保存平台数据，Redis 管理会话。初期依赖基础设施通过 Docker Compose 启动。Conductor OSS 是候选编排引擎，Docker 单节点运行时已在限定环境通过独立复验，见[待评审方向](docs/knowledge/OPEN-QUESTIONS.md#平台级待评审方向)。

| 服务 | 规划职责 | 当前状态 |
| --- | --- | --- |
| Platform Service | 身份认证、建模项目、模型资源和数据资产 | 已实现身份认证、本地用户映射和私人项目管理，正式 OpenGMS 联调待完成。[Linux 本地对象存储模块](docs/knowledge/STATUS.md#storage-module)已接入 [File Module](docs/knowledge/STATUS.md#file-module)，支持[私有文件管理](接口文档.md#私有文件)、配额、流式传输和启动补偿。[Data Module](docs/knowledge/STATUS.md#data-module) 支持[个人科研数据集、项目引用与逻辑容量](接口文档.md#科研数据集)。[Model Module](docs/knowledge/STATUS.md#model-module) 支持[私有模型、版本、文件清单和项目引用](接口文档.md#私有模型) |
| Task Service | 工作流编排、任务调度与状态跟踪 | 已建立入口骨架 |
| Compute Service | 计算环境、执行节点与任务运行 | 入口为空骨架，可信调用方通过包主动请求 [Platform 交付接口](api/openapi/internal-access.yaml)，无提交 API |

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

新数据库按顺序执行七个迁移。已有数据库先按[离线切换](#离线切换与回退)排空，再执行尚未应用的迁移。每个数据库只需应用一次各版本迁移。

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
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000006_data_access.up.sql
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000007_delivery.up.sql
```

升级已有实例时，先停服并备份，按顺序补齐迁移后再启动新版 Platform。项目删除和文件删除依赖 000004 的数据集表及 000005 的模型表。文件删除依赖 000007 的授权关闭时间与到期时间。`/readyz` 检查相关表。请勿让缺少引用保护的旧版本连接已有数据集或模型的数据库。

### 数据集配置

三项均为正十进制 int64，启动时读取，非法值阻止启动。既有部署未设置时使用以下默认值。

| 变量 | 默认值 | 含义 |
| --- | ---: | --- |
| DATA_MAX_DATASETS_PER_USER | 1000 | 用户有效数据集数 |
| DATA_MAX_FILES_PER_DATASET | 1000 | 每个数据集关联文件数 |
| DATA_MAX_DATASETS_PER_PROJECT | 100 | 每个项目引用数据集数 |

调低上限不移除已有资源，允许读取、删除和解除引用。超过新上限时不能继续增加对应数量。项目容量仅统计本人 READY 文件去重字节数，旧项目容量变量不再读取。项目引用允许编辑组成，仍阻止删除。换件不改变已签发的清单。项目引用和解除均可重试。单批最多 4096 个文件编号。设计见 [ADR-0009](docs/adr/0009-data-management.md)，接口详见[科研数据集](接口文档.md#科研数据集)。

### 模型配置

Platform 启动时读取以下正十进制 int64。未设置时使用默认值，非法配置阻止启动。

| 变量 | 默认值 | 限制 |
| --- | ---: | --- |
| MODEL_MAX_MODELS_PER_USER | 1000 | 用户有效模型数 |
| MODEL_MAX_VERSIONS_PER_MODEL | 100 | 模型有效版本数 |
| MODEL_MAX_FILES_PER_VERSION | 1000 | 版本文件关联数 |
| MODEL_MAX_VERSIONS_PER_PROJECT | 100 | 项目模型版本引用数 |

本地只写 MANAGED，旧 EXTERNAL 登记、版本及清单由本人只读，保留旧关系及文件保护，可解除项目引用。降额保留存量，禁止超限新增。模型只关联已有 File，不占用 Data 项目逻辑容量。版本标识上限固定为 64 字符。发布只冻结私有版本，运行与共享仍在规划中。见 [ADR-0010](docs/adr/0010-model-management.md) 和[私有模型](接口文档.md#私有模型)。

### 文件存储部署

Platform 直接运行在 Linux 主机，Compose 仅启动数据库与 Redis。已有 `.env` 请补齐 [.env.example](.env.example)中的文件配置。开发环境可设 `STORAGE_ROOT=${HOME}/.local/share/opengmp/storage`。未设置时使用 `/srv/opengmp/storage`。根目录须为规范绝对路径，不能含符号链接。运行账号需要创建目录的权限，已有根目录及内部目录须归该账号所有且权限为 0700。需要支持 openat2、renameat2、flock、user.* 扩展属性和目录 fsync 的本地文件系统，以及 /proc/self/fd。容器化 Platform 时将独立持久卷挂载到该路径。

第一次启动只在无文件记录和空对象区配对，数据库 `file_storage` 与 `objects/.deployment` 保存同一标识。每个数据库与根目录只运行一个实例，备份、迁移和还原时需停服并成套处理，禁止单独复制标识或同时运行副本。标识不匹配、容量核对失败或无法安全隔离的恢复失败时启动中止。检查挂载、数据库版本、权限及可用空间，修复后重启。不要手改容量或删除对象。重启只补偿未确认上传和继续已登记的删除。

所有容量以十进制字节计。单文件、用户容量、两级并发与超时须为正，磁盘安全余量允许为零。容量和上传限制的默认值见[环境模板](.env.example)，计量与恢复原则见 [ADR-0008](docs/adr/0008-file-management.md)。降低配额不影响已有文件读取和删除。反向代理应关闭上传请求缓冲，允许文件加 64 KiB 的请求体，按上传时限和下载耗时设置超时。

### 文件恢复与门户暂断

> **第一批验收发现数据丢失风险。** 专项修复前的版本若上传发生对象键冲突且冲突标记写库失败，重启或管理员恢复可能删除原件。冲突同时伴随临时清理失败时，在线恢复可能提前退还预留。遇到这些情况或无法确认对象归属时，暂停写入，保全数据库、对象区及日志，交由维护人员核查。[隔离环境复验](docs/knowledge/STATUS.md#file-专项复验)无法判定历史实例是否受损。完成只读核查与审批前，不要用下列重启或单项恢复步骤处理可疑记录。

File 专项修复不改表，联合切换另需 000007。先升级上传客户端，按实际文件字节数自动发送唯一 `X-File-Size`，空文件传 0，见[浏览器示例](接口文档.md#上传)。项目统计响应移除 quota_bytes。回退前停止写入并成套备份，核查旧版容量、组成限制和外部写入权限，禁止跳过历史授权核查。

专项修复增加 Linux 文件扩展属性要求，无需变更数据库。根目录必须由可信的服务账号独占，禁止其他程序绕过 Storage 修改对象或属性。新上传在发布前将文件 UUID 与独立对象键写入同一 inode 的 `user.opengmp.upload.v1`，启动时会在临时区探测写入、同步、重命名和读取。先在隔离副本验证文件系统、备份还原工具和运行账号支持并保留扩展属性。不能把带待处理记录的库和根目录交给修复前的二进制恢复，旧程序可能误删对象。

独占启动先清理并同步临时区，再核对部署绑定及容量，按文件编号推进。已记录冲突时保留原件，清理确认后只退还失败上传的预留。其余中断上传仅在对象不存在或归属证据匹配且大小不超过预留时回滚。缺失或不匹配的凭据、超预留对象及大小异常的待删对象均隔离，保留状态和计量，日志记录文件 UUID 和状态，继续扫描后项。清理、绑定、对账或系统性 I/O 故障阻止启动。旧 READY 的读取和合法删除不要求新属性。

**可疑存量只读排查**　先暂停写入，按部署流程协调停服保全数据库一致性快照、完整存储根（含隐藏标识、临时区、属主、权限和扩展属性）及审计日志，限制副本访问。在只读副本按文件 UUID 参数查询并比对同时间点的计量及日志。

```sql
SELECT f.id, f.status, f.failure_code, f.reserved_bytes AS file_reserved,
       u.used_bytes, u.reserved_bytes AS account_reserved
FROM files f JOIN file_usage u ON u.user_id = f.owner_id
WHERE f.id = $1::uuid;
```

逐项核实发布和清理证据。历史记录不得凭同名、同长度或同摘要补写归属。无法确认时继续隔离并交维护人员审核恢复方案，禁止手工改账、补标、删除对象或反复重启。

针对未完成记录，管理员可在写入空闲期调用[单项恢复](接口文档.md#管理员单项恢复)。使用已登录的管理员浏览器，同源执行以下函数，传入脱敏运维日志中的 UUID。检查 HTTP 状态及服务端操作者、文件编号和结果日志。成功后核对文件状态与容量。409 时先等待在途操作结束。清理未确认或失败标记缺失时，只有排除可疑历史风险、完成成套保全并经批准后，才安排使用修复版独占清理。归属不明的原件继续隔离。500 时排查存储，503 时核对数据库可用性、锁等待和实际结算结果。管理员恢复等锁到期返回 503 file_unavailable，408 upload_timeout 仅适用于上传。

```js
async function recoverFile(id) {
  const me = await fetch("/api/v1/users/me")
  if (!me.ok) throw new Error(String(me.status))
  return fetch("/api/v1/admin/files/" + encodeURIComponent(id) + "/recover", {
    method: "POST",
    headers: {"X-CSRF-Token": me.headers.get("X-CSRF-Token")}
  })
}
```

本地 PostgreSQL 迁移、Redis 与存储须健康。门户发现超时、网络不可达、限流或暂不可用时可启动。登录或回调按需重试发现，单次最多 5 秒，同一时刻最多一次，失败后间隔 1 秒。信任检查失败会拒绝启动或拒绝该次恢复，不缓存无效客户端。门户暂断不影响本地会话过期、账号校验与注销。`/healthz` 表示 HTTP 存活，`/readyz` 只检查本地表及 Redis，故障返回 503。

### 启动 Platform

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

## 计算运行时

[Runtime Go 包](internal/compute/runtime/runtime.go) 仅供可信内部调用。Compute 无对外 HTTP API。历史 05-A 复验只适用于当时版本。见[当时的状态记录](docs/knowledge/STATUS.md#runtime-module)，原独立复验报告缺失。

### 部署和配置

使用本机 rootful Linux Docker Engine，不启用 userns 重映射。需要 cgroup v2 的 CPU CFS、内存、swap 和 PID 控制，local 日志驱动、seccomp、强制模式 docker-default AppArmor。部署账号须能访问可信 Unix Socket，不能是 root 或 UID 65532。Docker 管理权限只给可信账号。镜像须经审核，含 /usr/local/bin/python3、ctypes、libc 及所需程序，无声明卷。

预建专用空目录，账号独占，权限 0700，使用 ext4、4096 字节页、openat2、flock 和 /proc/self/fd。祖先由本账号或 root 控制，无符号链接，组或其他人可写时要求粘滞位。与 STORAGE_ROOT 完全分开。保留实例名、根目录和标记，禁止复制实例。容器改名不改变完整 ID。只读根、受限 tmpfs、输出文件大小硬限制与 seccomp 限制预分配、日志轮转需同时生效。不可用容量监测替代。另为镜像、输入和保留结果预留隔离空间。

调用 [LoadConfig](internal/compute/runtime/config.go) 时给下列后缀加 `COMPUTE_`。也可用 Defaults 后显式设置 Trusted，再调用 New。交付包 Open 自动加载。

| 后缀 | 默认值与约束 |
| --- | --- |
| SOCKET / ROOT / INSTANCE | /var/run/docker.sock、/srv/opengmp/compute、local。路径绝对，根目录规范化，实例名遵循文件名规则 |
| TRUSTED | 必填，逗号分隔，无空格。仓库名加 @sha256 和冒号再接 64 位小写十六进制摘要，当前正则不支持端口 |
| CPU / MEMORY_BYTES / PIDS | 1、1000000000、128。整核，内存至少 6 MiB，向下对齐 4096 字节，PID 为正 |
| MAX_CPU / MAX_MEMORY_BYTES / MAX_PIDS | 4、8000000000、512。管理员可按节点能力调整，普通申请不可超出当前 Max |
| STAGE_FILE_BYTES | 800000000，单份副本 |
| STAGE_FILES | 1000，每次运行全部副本合计 |
| STAGE_RUN_BYTES / STAGE_TOTAL_BYTES | 5000000000、10000000000，输入与模型合计，分别按运行和实例限制 |
| STAGE_TOTAL_FILES / STAGE_FREE_BYTES | 10000 个文件和子目录合计、1000000000 字节磁盘安全余量 |
| WORK_BYTES / TEMP_BYTES | 67108864、16777216。/workspace 独立，/tmp 与 /dev/shm 各自使用 TEMP_BYTES |
| OUTPUT_BYTES | 67108864。单个持久输出，RLIMIT_FSIZE 同时约束其他普通文件 |
| LOG_BYTES / STREAM_BYTES | 1048576、4194304。local 每段轮转阈值，最多两段不压缩。流量按单次调用累计 |
| TIMEOUT | 5m，Go 正时长，限制 Exec 和Runner 的 Create 至 Wait，直接调用 Runtime 时主进程由上层控制 |

工作、临时、输出、日志与流的字节值须为 4096 的倍数，范围 4096 至 2^40。默认规格不超过配置上限。Spec.Limits 省略时整套继承，指定时三项均须有效。无 GPU 选项。

Max 技术校验范围上界为 1024 核、2^50 字节、2^30 PID，实际可用值受节点与引擎约束。重开实例降低 Max 后，原超额容器不可首次启动或执行新 Exec。已运行容器不自动调额或停止。

暂存项均为正十进制 int64。每份副本按逻辑长度分别计量，空文件计数。每个输入子目录另计 4096 字节及一个实例条目。ErrBudget 时检查单文件、数量、合计、可用块和 inode。Remove 不释放额度，Cleanup 成功才释放。重启按实际副本与留存记录取较大值。可用空间检查只估算余量，镜像、日志和留存输出另计。

### 调用与排障

1. Images 列本机镜像 ID，Exists、Pull 按可信摘要操作。Spec 指定 Image、Argv、Inputs、Output 和可选 Limits。Inputs 为相对路径到 Source 的映射，小数据可用 runtime.Bytes。统一只读挂到 /inputs。输出文件名单级，首字符为 ASCII 字母或数字，后续可加点、下划线、短横线，总长至多 96，写入 /outputs 下的指定文件。Prepare 完成全部校验和关闭后可用 Prepared.Create 创建一次，未提交时可用 Cleanup 放弃。直接 Create 合并这两步。
2. 保存 Create 返回的 key，包括同时返回错误的情况。Start 只启动一次，运行中重复调用成功。用 List、Inspect 和 Wait 核实状态。启动成功后检查程序仍可能退出 125，应查 Logs 中的 guard 行号、镜像依赖、挂载和 cgroup。用户程序也可返回 125。
3. Logs 可跟随主进程，Exec 串行运行 argv，非零退出码见 Result。持续接收 Chunk，按 Stderr 分流，返回后再关闭通道。单块最多 32 KiB，nil 丢弃仍计量。超总量或发送阻塞一秒返回 ErrLimit。取消 Logs 或 Wait 仅停止观察。Exec 附加后发生取消、超时或流错误时尝试强杀整个容器。无法确认退出时按 ErrUnknown 处理。
4. Stop 提供两秒宽限。Remove 只用于已确认身份且未运行的容器。OpenResult 返回须关闭的流，运行中可能读到半成品。先核实完整 ID 已消失并确认结果已保存，再显式 Cleanup。停止即丢失 tmpfs。Close 释放管理权，容器及结果保留。
5. ErrEngine 检查 Socket 与权限，ErrUnsafe 检查引擎能力、目录、镜像和归属，ErrBusy 检查同根实例或同句柄操作。ErrUnknown 时保留目录，结合完整 ID、标签和引擎状态核对，禁止盲重试或清理。缺少 ready 时禁止启动和 Exec。ExecPending 表示存在执行标记，管理进程崩溃后超时不会续接，须人工核查并按需显式停机。Remove 和 Cleanup 分别向原引擎核实完整 ID 已消失且无冲突，离线时保留结果。

### 真实 Docker 测试

要求上述条件、可访问 Docker Hub、可写的 ext4 临时目录及可用 C 编译器。测试用独立临时目录，镜像摘要及缩小的测试规格见[夹具](test/integration/compute/runtime_test.go)。会拉取镜像并创建测试容器。未启用 TEST_COMPUTE 时跳过真实套件。

```sh
go test -count=1 ./test/unit/runtime
TEST_COMPUTE=1 go test -race -count=1 -v -timeout=300s ./test/integration/compute
docker ps -a --filter label=org.opengmp.runtime.owner
```

查询可能包含其他实例，禁止按标签批量删除。当前真实套件见[集成测试](test/integration/compute/)。

### 同节点数据交付部署

无论是否启用内部监听，均须先完成 000007。Platform 继续使用原有数据库、Redis、OIDC 和对象区。Compute 只接收 Runtime 配置和下列两项，禁止传入业务库、Redis、对象区凭据或挂载。两端共用主机网络命名空间，限制本机账号，不发布、代理或转发内部端口。Docker 管理权限相当于宿主特权，部署仍依赖可信主机与可信调用方。

- `ACCESS_SECRET_FILE` 指向两端分别注入、内容相同的密钥文件。建议 0400 和至少 32 个随机字节的无填充 Base64URL 编码。程序接受 32 至 128 个字母、数字、下划线或短横线，文件最多 256 字节，禁止链接或组和其他账号权限。Platform 未设置时关闭监听，显式错误会阻止启动。交付客户端必须配置。轮换前停签发并排空，替换两侧文件后重开。
- `ACCESS_PORT` 默认 18091，仅直连 127.0.0.1。明文 HTTP 依赖受控端口归属。禁用请求头日志。契约见[同节点内部数据交付](接口文档.md#同节点内部数据交付)。

运行 `go build ./cmd/...` 核对构建。预置可信镜像后启动 Platform，验证用户端口的 /readyz。cmd/compute 是空骨架，没有常驻恢复、自动杀超时容器或提交入口。由可信应用调用包，跨进程安全传递票据由上层负责，测试专用子进程使用匿名管道。避免在命令行和环境中传票据。

以下片段分属两端。owner 来自已认证本地用户，selection 类型为 Platform access.Selection。compute 为 internal/compute/access 的导入别名，rt 为 internal/compute/runtime。trustedImage 和 trustedArgs 均经业务方审核，不能从清单提取启动参数。

```go
ticket, err := service.Issue(ctx, owner, selection)
if err != nil {
    return err
}
// 仅把 ticket 交给可信调用方。
```

```go
runner, err := compute.Open(ctx)
if err != nil {
    return err
}
defer runner.Close()
key, err := runner.Run(ctx, ticket, rt.Spec{
    Image: trustedImage, Argv: trustedArgs, Output: "answer",
})
if err != nil {
    // 非空 key 也要保留，重连核查后再决定是否回收。
    return err
}
result, err := runner.Local.OpenResult(key, "answer")
if err != nil {
    return err
}
if err := errors.Join(save(result), result.Close()); err != nil {
    return err
}
return runner.Local.Cleanup(key)
```

每个实例最多四次并发 Run，启动准入额外核对同实例遗留容器。暂存写入串行，等待可取消。清单 15 秒、8 MiB，文件单次 10 分钟，每主机最多 4 条连接，禁用重定向、压缩和代理。服务端最多并发 8，请求体 4096 字节，读取准入 10 秒，写超时 10 分钟。两端使用 64 KiB 缓冲。成功、失败和取消均尝试 finish，独立上下文每次 3 秒，至多三次，间隔 100 和 200 毫秒。告警后以到期兜底，不重取或重执行。Run 在进程内控制主命令期限，取消或超时后另用 20 秒尝试停止、确认和移除。上例中 save 表示调用方确认结果已妥善保存。

重连时用相同配置调用 compute.Open 或直接 rt.New。对照根下的运行目录与 List、Inspect，按原句柄逐项核实。preparing 且归属一致、无提交痕迹可显式 Cleanup。creating 表示可能已提交，未取得 ready 的唯一匹配候选只供观察和回收，不可启动。调用 `compute.Retire(ctx, runner.Local, key)` 前设有界上下文，确认可以停止。结果不明、找不到未知创建的候选、引擎不可达、身份冲突时隔离现场，禁止按名称删除。主控崩溃后不续接计时器，不承诺宿主或守护进程重启后续算。

### 离线切换与回退

1. 停止签发和新运行，保留旧版核查能力。用旧库只读查询 `SELECT id,state,expires_at,runtime_key,container_id FROM data_access WHERE state <> 'RELEASED'`，对照旧事件、占用视图、旧根 .access、容器完整 ID、标签及引擎。未认领的准备记录由旧版按旧规则到期。已认领和已许可的实例须用旧版核对、排空、确认终止和释放，不能用 TTL 推断死亡。无法证明时停止升级。
2. 旧版导出保留结果并校验，停写停服，成套备份数据库、含扩展属性的 Storage、旧运行根和实例标识、部署配置及二进制。核对待处理上传与备份还原能力。保留原根和引擎身份，禁止复制运行根作为新实例。新版本只初始化独立空根，拒绝旧实例标记、额外根条目和旧 models 布局。给旧结果另留空间。
3. 核对空查询后用上文命令按序补迁移。000007 在事务内独占锁旧表，仍有任何未释放记录时拒绝，回滚后交旧版核查。成功后删除旧协议事件和恢复字段，旧记录转为已关闭历史，需长期留存的事件以备份为准。新旧协议和库不可混用。
4. 按下表迁移设置，联合更新 Platform 和可信调用程序。检查 /readyz、内部监听、镜像与新根，先在隔离环境复测再开放签发。回退前再次停签发、排空并核实所有新容器，导出结果。仅在无切换后写入或已另行完成一致性恢复核验时，成套还原原版数据库、对象区、运行根、配置和程序。禁止只降二进制或覆盖新增科研数据。

| 原 COMPUTE_ 后缀 | 新后缀 | 升级规则 |
| --- | --- | --- |
| INPUT_BYTES、MODEL_BYTES | STAGE_FILE_BYTES | 缺项按 800000000 补齐，取较小值 |
| INPUT_FILES、MODEL_FILES | STAGE_FILES | 缺项按 1000 补齐，取较小值作为所有副本总数 |
| STAGE_RUN_BYTES、STAGE_TOTAL_BYTES、STAGE_TOTAL_FILES、STAGE_FREE_BYTES | 同名 | 保留原值，目录开销按统一树计入 |

旧四个变量只要存在就拒绝加载，包括空值及新旧并存。先按以上规则核算，若另有更严格新上限继续取小值，再移除旧项。平台授权上限不会放宽计算预算。

使用独立 TEST_DATABASE_URL、TEST_REDIS_ADDR 和按需的 TEST_REDIS_PASSWORD，执行 `TEST_COMPUTE=1 TEST_FILE_LARGE=1 go test -count=1 -v -timeout=30m ./...`，再加 `-race` 复跑。多进程交付、迁移和重连测试分别见 TestAccessProcess、TestDeliveryUpgrade 和 TestReconnectedLimit。
