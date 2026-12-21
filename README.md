# OpenGMP-Next

OpenGMP-Next 是面向地理建模的智能平台，目标是将项目、数据与模型资源、本地建模环境和分布式计算组织到同一套科学工作流中。

## 项目架构与进度

项目采用单 Go Module 的 Monorepo 和粗粒度微服务架构。后端使用 Go 和 Gin，PostgreSQL 保存平台数据，Redis 管理会话。初期依赖基础设施通过 Docker Compose 启动。Conductor OSS 是候选编排引擎，Docker 单节点运行时已在限定环境通过独立复验，见[待评审方向](docs/knowledge/OPEN-QUESTIONS.md#平台级待评审方向)。

| 服务 | 规划职责 | 当前状态 |
| --- | --- | --- |
| Platform Service | 身份认证、建模项目、模型资源和数据资产 | 已实现身份认证、本地用户映射和私人项目管理，正式 OpenGMS 联调待完成。[Linux 本地对象存储模块](docs/knowledge/STATUS.md#storage-module)已接入 [File Module](docs/knowledge/STATUS.md#file-module)，支持[私有文件管理](接口文档.md#私有文件)、配额、流式传输和启动补偿。[Data Module](docs/knowledge/STATUS.md#data-module) 支持[个人科研数据集、项目引用与逻辑容量](接口文档.md#科研数据集)。[Model Module](docs/knowledge/STATUS.md#model-module) 支持[私有模型、版本、文件清单和项目引用](接口文档.md#私有模型) |
| Task Service | 工作流编排、任务调度与状态跟踪 | 已建立入口骨架 |
| Compute Service | 计算环境、执行节点与任务运行 | 入口负责本地恢复，主动请求 [Platform 交付接口](api/openapi/internal-access.yaml)，无提交 API |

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
docker compose exec -T postgres sh -c \
  'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < migrations/000006_data_access.up.sql
```

升级已有实例时，先停服并备份，按顺序补齐迁移后再启动新版 Platform。项目删除和文件删除依赖 000004 的数据集表及 000005 的模型表。新版删除及数据集换件还依赖 000006 的占用视图。`/readyz` 检查相关表。请勿让缺少引用保护的旧版本连接已有数据集或模型的数据库。

### 数据集配置

三项均为正十进制 int64，启动时读取，非法值阻止启动。既有部署未设置时使用以下默认值。

| 变量 | 默认值 | 含义 |
| --- | ---: | --- |
| DATA_MAX_DATASETS_PER_USER | 1000 | 用户有效数据集数 |
| DATA_MAX_FILES_PER_DATASET | 1000 | 每个数据集关联文件数 |
| DATA_MAX_DATASETS_PER_PROJECT | 100 | 每个项目引用数据集数 |

调低上限不移除已有资源，允许读取、删除和解除引用。超过新上限时不能继续增加对应数量。项目容量仅统计本人 READY 文件去重字节数，旧项目容量变量不再读取。项目引用允许编辑组成，仍阻止删除。活跃计算占用仍阻止组成变更及删除。项目引用和解除均可重试。单批最多 4096 个文件编号。设计见 [ADR-0009](docs/adr/0009-data-management.md)，接口详见[科研数据集](接口文档.md#科研数据集)。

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

本版仍使用 000001 至 000006，无新增迁移。先升级上传客户端，按实际文件字节数自动发送唯一 `X-File-Size`，空文件传 0，见[浏览器示例](接口文档.md#上传)。项目统计响应移除 quota_bytes。回退前停止写入并成套备份，核查旧版容量、组成限制和外部写入权限，禁止回退到缺少 05-B 占用保护的版本。不要回滚数据表或解除历史授权。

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

Phase 05-A 的 [Runtime Go 包](internal/compute/runtime/runtime.go) 仅供可信内部调用。Compute 无对外 HTTP API。**单节点独立复验通过，适用范围有限**。见[当时的状态记录](docs/knowledge/STATUS.md#runtime-module)，原独立复验报告缺失。

### 部署和配置

使用本机 rootful Linux Docker Engine，不启用 userns 重映射。需要 cgroup v2 的 CPU CFS、内存、swap 和 PID 控制，local 日志驱动、seccomp、强制模式 docker-default AppArmor。部署账号须能访问可信 Unix Socket，不能是 root 或 UID 65532。Docker 管理权限只给可信账号。镜像须经审核，含 /usr/local/bin/python3、ctypes、libc 及所需程序，无声明卷。

预建专用空目录，账号独占，权限 0700，使用 ext4、4096 字节页、openat2、flock 和 /proc/self/fd。祖先由本账号或 root 控制，无符号链接，组或其他人可写时要求粘滞位。与 STORAGE_ROOT 完全分开。保留实例名、根目录和标记，禁止复制实例。容器改名不改变完整 ID。只读根、受限 tmpfs、输出文件大小硬限制与 seccomp 限制预分配、日志轮转需同时生效。不可用容量监测替代。另为镜像、输入和保留结果预留隔离空间。

调用 [LoadConfig](internal/compute/runtime/config.go) 时给下列后缀加 `COMPUTE_`。也可用 Defaults 后显式设置 Trusted，再调用 New。正式 Compute 入口自动加载。

| 后缀 | 默认值与约束 |
| --- | --- |
| SOCKET / ROOT / INSTANCE | /var/run/docker.sock、/srv/opengmp/compute、local。路径绝对，根目录规范化，实例名遵循文件名规则 |
| TRUSTED | 必填，逗号分隔，无空格。仓库名加 @sha256 和冒号再接 64 位小写十六进制摘要，当前正则不支持端口 |
| CPU / MEMORY_BYTES / PIDS | 1、1000000000、128。整核，内存至少 6 MiB，向下对齐 4096 字节，PID 为正 |
| MAX_CPU / MAX_MEMORY_BYTES / MAX_PIDS | 4、8000000000、512。管理员可按节点能力调整，普通申请不可超出当前 Max |
| INPUT_BYTES / MODEL_BYTES | 各 800000000，分别限制单个输入和模型文件 |
| INPUT_FILES / MODEL_FILES | 各 1000，每次运行分类计数 |
| STAGE_RUN_BYTES / STAGE_TOTAL_BYTES | 5000000000、10000000000，输入与模型合计，分别按运行和实例限制 |
| STAGE_TOTAL_FILES / STAGE_FREE_BYTES | 10000 个文件、1000000000 字节磁盘安全余量 |
| WORK_BYTES / TEMP_BYTES | 67108864、16777216。/workspace 独立，/tmp 与 /dev/shm 各自使用 TEMP_BYTES |
| OUTPUT_BYTES | 67108864。单个持久输出，RLIMIT_FSIZE 同时约束其他普通文件 |
| LOG_BYTES / STREAM_BYTES | 1048576、4194304。local 每段轮转阈值，最多两段不压缩。流量按单次调用累计 |
| TIMEOUT | 5m，Go 正时长，限制 Exec 和交付管理器的 Start 至 Wait，直接调用 Runtime 时主进程由上层控制 |

工作、临时、输出、日志与流的字节值须为 4096 的倍数，范围 4096 至 2^40。默认规格不超过配置上限。Spec.Limits 省略时整套继承，指定时三项均须有效。无 GPU 选项。

Max 技术校验范围上界为 1024 核、2^50 字节、2^30 PID，实际可用值受节点与引擎约束。重开实例降低 Max 后，原超额容器不可首次启动或执行新 Exec。已运行容器不自动调额或停止。

暂存项均为正十进制 int64。每份副本按逻辑长度分别计量，空文件计数。ErrBudget 时检查单文件、数量、合计、可用块和 inode。Remove 不释放额度，Cleanup 成功才释放。重启按实际副本与留存记录取较大值。可用空间检查只估算余量，镜像、日志和留存输出另计。

### 调用与排障

1. Images 列本机镜像 ID，Exists、Pull 按可信摘要操作。Create 接收 Spec.Image、Argv、Inputs、Models、Output 和可选 Limits。原字节映射及输出文件名单级，首字符为 ASCII 字母或数字，后续可加点、下划线、短横线，总长至多 96。输入和模型分别挂到 /inputs、/models，结果写到 /outputs 下指定文件。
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

先停旧版并备份，依次应用迁移至 000006。无论是否启用内部监听都需要此迁移。Platform 使用原有数据库、Redis、OIDC 和对象区配置，用户监听默认 127.0.0.1:8080。Compute 仅使用 Runtime 配置和下面两个交付变量，禁止给它配置业务数据库或对象区访问权限。两进程都在同一主机网络命名空间运行，不发布或转发内部端口。

- `ACCESS_SECRET_FILE` 指向部署系统注入的独立密钥文件，两端内容相同，建议各自账号持有的 0400 文件。使用至少 32 个随机字节的无填充 Base64URL 编码，程序接受 32 至 128 个字母、数字、下划线或短横线。文件不得为符号链接或对组及其他账号开放。Platform 未配置时不监听，显式错误配置会启动失败，Compute 必须配置。更换前暂停签发，替换两侧文件并依次重启 Platform 和 Compute，核对遗留记录。
- `ACCESS_PORT` 默认 18091，固定绑定及直连 IPv4 回环。限制非可信本机账号，禁止在同端口启动代理。内部网络为明文，双方依赖受控主机和端口归属。不要打开请求头日志。
- 用 `go build -o bin/platform ./cmd/platform` 和 `go build -o bin/compute ./cmd/compute` 构建。预置受信镜像后依次启动。Compute 根目录独占，常驻进程和测试驱动须使用不同根目录，或先停止原进程。正式入口负责启动核对及每 30 秒重试，不接收提交。可信应用复用 `internal/compute/access.Open` 和 `Manager.Run`。测试票据通过匿名管道传入子进程。
- 准备期 30 分钟。Platform 启动及每分钟回收过期且未认领的授权。内部并发上限 8，单个 Manager 串行运行，清单响应最多 8 MiB，控制请求 15 秒，文件单次 10 分钟。两侧使用 64 KiB 复制缓冲。流式相对路径最多 18 段、1152 字节，单段 255 字节，每挂载组最多 4096 个子目录。每个子目录额外计 4096 字节和一个累计条目。老字节映射仍限制单级。
- 只给受限运维角色查询 `access_events` 和 `occupied_assets` 的权限。按 access_id 和 seq 核对状态、句柄及完整容器 ID。应先暂停相关签发，必要时由可信业务层按所有者调用 Revoke。恢复原引擎、根目录、实例名和服务通信，重启唯一 Compute 并确认 RELEASED 事件及占用消失。管理器核实原引擎、完整 ID、标签和绑定，停止遗留运行实例并删除容器。创建结果未知且无可核实实体时保留现场并升级人工核查，禁止直接更新状态、删除关联文件或仅按名称判定。保存审计事件与处理记录。
- 解除占用后用 Manager.OpenResult 读取保留结果。确认可以丢弃后才调用 Manager.Cleanup。回退前停止新签发，排空未释放授权，保留数据库、对象区与运行目录的一致备份。存在待核实占用时不得启动绕过占用检查的旧版本，不自动降级数据库。

复测使用上述隔离环境和 [测试镜像](test/integration/compute/runtime_test.go)。先确保镜像在本机可用，然后运行 `TEST_COMPUTE=1 TEST_FILE_LARGE=1 go test -count=1 -v ./test/integration/... -run 'TestAccess|TestStreamTree'`。交付协议见[中文接口](接口文档.md#同节点内部数据交付)。
