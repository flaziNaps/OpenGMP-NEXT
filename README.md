# OpenGMP-Next

OpenGMP-Next 是面向地理建模的智能平台，目标是将项目、数据与模型资源、本地建模环境和分布式计算组织到同一套科学工作流中。

## 项目架构与进度

项目采用单 Go Module 的 Monorepo 和粗粒度微服务架构。后端使用 Go 和 Gin，PostgreSQL 保存平台数据，Redis 管理会话。初期依赖基础设施通过 Docker Compose 启动。Conductor OSS 是候选编排引擎，Docker 单节点运行时已在限定环境通过独立复验，见[待评审方向](docs/knowledge/OPEN-QUESTIONS.md#平台级待评审方向)。

| 服务 | 规划职责 | 当前状态 |
| --- | --- | --- |
| Platform Service | 身份认证、建模项目、模型资源和数据资产 | 已实现本地用户映射、私人项目、[文件](接口文档.md#私有文件)、[数据集](接口文档.md#科研数据集)、[模型版本](接口文档.md#私有模型)和[同节点授权](docs/knowledge/STATUS.md#data-access)。正式 OpenGMS 联调待完成 |
| Task Service | 工作流编排、任务调度与状态跟踪 | 已建立入口骨架 |
| Compute Service | 计算环境、执行节点与任务运行 | 入口为空骨架，可信调用方通过包主动请求 [Platform 交付接口](api/openapi/internal-access.yaml)，无提交 API |

Platform 是后端，持有项目元数据、科研资产及访问决策。Web 建模应用、建模空间恢复和 Task 调度尚未交付。Harness 与 GEE 独立，不要求 Harness 采用 DAG。见[当前实现与既有复验](docs/knowledge/STATUS.md)、[平台功能模块清单](docs/智能建模平台功能模块清单v0.1.md)和[后续方向](docs/knowledge/OPEN-QUESTIONS.md#平台级待评审方向)。

## 目录

| 路径 | 内容 |
| --- | --- |
| `cmd/` | Platform、Task 和 Compute 服务入口 |
| `internal/` | 服务内部实现 |
| `test/unit/` | 按模块组织的独立单元测试 |
| `test/integration/platform/` | Platform 的认证、项目、文件、数据集与模型 HTTP 集成测试及 Mock OIDC |
| `test/integration/compute/` | 单节点 Docker 运行时集成测试 |
| `scripts/` | 数据库初始化与升级、分组测试、数据库恢复专项 |
| `pkg/` | 公共契约和客户端目录 |
| `migrations/` | PostgreSQL 迁移 |
| `api/openapi/` | OpenAPI 接口描述 |
| `docs/` | [知识索引](docs/knowledge/README.md)、架构决策、功能规划和外部集成参考 |
| `compose.yaml` | 本地 PostgreSQL 和 Redis |

## 本地开发

需要 Linux、Go 1.27.4、Docker Compose、Bash 与本机 psql。在项目根目录复制环境模板，先替换示例密码并限制文件权限，再启动基础设施。已有 `.env` 时直接核对现有配置。已有数据库卷时使用初始化该卷的数据库凭证。

```sh
cp -n .env.example .env
# 编辑并核实 .env 后再执行下一步
docker compose up -d --wait postgres redis
```

### 数据库初始化与升级

Compose 只准备 PostgreSQL 17 和 Redis 8，健康检查不安装应用 schema。启动 Platform 前用 [scripts/migrate](scripts/migrate) 离线执行。先核实发布记录、备份和目标 schema 的来源版本。已有实例先执行[停服、排空与备份](#离线切换与回退)。来源未知或结构异常时停止，不能靠试跑选择分支。

| 已核实的来源 | 仅执行对应命令 | 基线处理 |
| --- | --- | --- |
| 空目标 schema | `scripts/migrate fresh` | 000001–000005 加 [baseline/delivery.sql](migrations/baseline/delivery.sql)，直接建立现行交付表 |
| 6，已排空 | `scripts/migrate 6` | 仅用保留的 [000007](migrations/000007_delivery.up.sql) 转换旧协议 |
| 7，含现行基线 | `scripts/migrate 7` | 校验后跳过基线，不重建表 |

三条路径先校验编号连续性，再输出或执行前置检查、对应基线处理和 000007 之后的共同增量（本版暂无）。末尾加 `--sql` 只输出 SQL，不连接或验证数据库。实际执行通过 psql 读取 libpq 的 `PG*` 参数，必须显式指定非空 PGDATABASE。脚本不加载 .env，不自动映射 `POSTGRES_*` 或 Platform 的 DATABASE_URL。使用受保护的密码文件或交互输入。以下仅示范新库，替换占位符，确认连接与应用指向同一库和 schema。

```sh
export PGHOST='<主机>' PGPORT='<端口>' PGUSER='<迁移账号>' PGDATABASE='<目标库>'
export PGOPTIONS='-c search_path=<目标schema>'
psql -X -c 'SELECT current_database(), current_user, current_schema()'
scripts/migrate fresh --sql
# 确认目标为空后执行一次
scripts/migrate fresh
```

[R37 前置检查](migrations/baseline/check.sql)限定目标 schema，检查关键对象、列、关系及冲突，已移除整库 DDL 文本摘要。它不能替代来源确认和全面结构审计。遇错停止，按实际已提交的步骤排查，不能假设整条计划已回滚。无论内部监听是否启用，文件删除和就绪检查都依赖现行交付结构。

### 数据集配置

三项均为正十进制 int64，启动时读取，非法值阻止启动。既有部署未设置时使用以下默认值。

| 变量 | 默认值 | 含义 |
| --- | ---: | --- |
| DATA_MAX_DATASETS_PER_USER | 1000 | 用户有效数据集数 |
| DATA_MAX_FILES_PER_DATASET | 1000 | 每个数据集关联文件数 |
| DATA_MAX_DATASETS_PER_PROJECT | 100 | 每个项目引用数据集数 |

调低上限不移除已有资源，允许读取、删除和解除引用。超过新上限时不能继续增加对应数量。项目容量仅统计本人 READY 文件去重字节数，旧项目容量变量不再读取。项目引用允许编辑组成，仍阻止删除。换件不改变已签发的清单。项目引用和解除均可重试。单批最多 4096 个文件编号。现行规则见 [ADR-0012](docs/adr/0012-platform-assets.md)，接口详见[科研数据集](接口文档.md#科研数据集)。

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

所有容量以十进制字节计。单文件、用户容量、两级并发与超时须为正，磁盘安全余量允许为零。容量和上传限制的默认值见[环境模板](.env.example)，计量与恢复原则见 [ADR-0012](docs/adr/0012-platform-assets.md#中断上传的归属与清理)。降低配额不影响已有文件读取和删除。反向代理应关闭上传请求缓冲，允许文件加 64 KiB 的请求体，按上传时限和下载耗时设置超时。

### 文件恢复与门户暂断

> **第一批验收发现数据丢失风险。** 专项修复前的版本若上传发生对象键冲突且冲突标记写库失败，重启或管理员恢复可能删除原件。冲突同时伴随临时清理失败时，在线恢复可能提前退还预留。遇到这些情况或无法确认对象归属时，暂停写入，保全数据库、对象区及日志，交由维护人员核查。[隔离环境复验](docs/knowledge/STATUS.md#file-专项复验)无法判定历史实例是否受损。完成只读核查与审批前，不要用下列重启或单项恢复步骤处理可疑记录。

File 专项修复不改表，联合切换按[数据库来源](#数据库初始化与升级)选择路径。先升级上传客户端，按实际文件字节数自动发送唯一 `X-File-Size`，空文件传 0，见[浏览器示例](接口文档.md#上传)。项目统计响应移除 quota_bytes。回退前停止写入并成套备份，核查旧版容量、组成限制和外部写入权限，禁止跳过历史授权核查。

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

本地 PostgreSQL 迁移、Redis 与存储须健康。门户发现超时、网络不可达、限流或暂不可用时可启动。登录或回调按需重试发现，单次最多 5 秒，同一时刻最多一次，失败后间隔 1 秒。信任检查失败会拒绝启动或拒绝该次恢复，不缓存无效客户端。门户暂断期间，Redis 中未过期、未注销的会话仍须通过本地账号状态及权限检查。重新登录需门户恢复并通过发现、换码和身份验证。`/healthz` 表示 HTTP 存活，`/readyz` 只检查本地表及 Redis，故障返回 503。

### 启动 Platform

启动 Platform 前，在 `.env` 中配置 OpenGMS 分配的 `OIDC_CLIENT_ID`、`OIDC_CLIENT_SECRET` 和已登记的 `OIDC_REDIRECT_URL`。AUTH_PKCE_ENABLED 默认开启，正式接入前向运营方确认后端客户端的 S256 支持。生产部署使用公开的 HTTPS 回调地址和 Secure Cookie，并通过 HTTPS 反向代理访问 Platform。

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

在仓库根目录运行 [scripts/test](scripts/test)。需要 Bash、Go、awk、可写临时目录及相应 Linux 文件系统能力。Platform 使用隔离的 TEST_DATABASE_URL、TEST_REDIS_ADDR 和按需的 TEST_REDIS_PASSWORD，账号须能创建 schema。夹具应用迁移并使用 Mock OIDC，提交回包故障注入需要本机明文测试连接。Compute 需要下文[真实 Docker 环境](#真实-docker-测试)。

| 命令 | 依赖、范围和检查 |
| --- | --- |
| `scripts/test unit` | 运行 test/unit 全部包，要求 TestTicketBytes 通过，无需外部数据库或 Docker |
| `scripts/test platform` | 要求两项连接变量，覆盖 Platform 集成、基线、升级与 Sweep。按名排除 TestAccessProcess、TestRunnerSlots、TestDeliveryBudget、TestFileStreaming |
| `scripts/test compute` | Linux 且 docker info 成功，自动设 TEST_COMPUTE=1。运行 Compute 集成，要求清理矩阵、崩溃、guard 和预算测试通过 |
| `scripts/test full` | 合并上述依赖，另需 CGO_ENABLED=1、可用的 Go CC 和大文件空间。先用 TestDeliveryBaseline 预检，再启用 TEST_FILE_LARGE=1，以 -p 1 分别执行普通和竞态全仓，检查多进程、重连、限额、清理故障子例及 800,000,000 B 文件往返等指定记录 |

各主套件用 `go test -count=1 -v -timeout=30m`。脚本遇依赖检查或命令失败、零通过、缺指定 PASS、出现 SKIP 或 FAIL 即失败。按名排除的测试不参与该轮。普通 `go test ./...` 在两项连接都缺时跳过数据库测试，只缺一项则夹具失败，未启用计算或大文件开关也会跳过对应测试。构建、`go vet ./...` 与依赖检查另做。

### 数据库恢复专项

单独运行 [scripts/test-delivery-restore](scripts/test-delivery-restore)，full 不调用。使用可执行 initdb 的非 root 账号，PATH 指向同一版本的 initdb、pg_ctl、postgres、createdb、psql、pg_dump、pg_restore，检查输出版本。需要 Bash、cmp、可写且空间足够的 /tmp 和本地 Unix Socket 权限。脚本自建临时 PostgreSQL 实例，仅在私有目录监听套接字，退出时尝试停止并清理。覆盖 6、7、fresh 与未排空旧票的备份恢复、快照比对、拒绝路径和升级。仅演练数据库，不涵盖对象卷、运行根或全系统容灾。

## 计算运行时

[Runtime Go 包](internal/compute/runtime/runtime.go) 仅供可信内部调用。Compute 无对外 HTTP API。宿主机、专用服务账号、调用方和 Docker 管理面均须可信。共享内核的单节点限制不提供针对恶意多租户的强隔离。见[恢复决策](docs/adr/0014-runtime-recovery.md)。

### 部署和配置

使用本机 rootful Linux Docker Engine，不启用 userns 重映射。需要 cgroup v2 的 CPU CFS、内存、swap 和 PID 控制，local 日志驱动、seccomp、强制模式 docker-default AppArmor。部署账号须能访问可信 Unix Socket，不能是 root 或 UID 65532。Docker 管理权限只给可信账号。镜像须经审核，含 /usr/local/bin/python3、ctypes、libc 及所需程序，无声明卷。

预建专用空目录，账号独占，权限 0700，使用 ext4、4096 字节页、openat2、flock 和 /proc/self/fd。祖先由本账号或 root 控制，无符号链接，组或其他人可写时要求粘滞位。需支持 statx 创建时间、O_TMPFILE、linkat、禁止覆盖的 renameat2 和目录同步。使用独立 v3 根，与 STORAGE_ROOT 和旧根完全分开。模板中的 compute-v2 只是路径名，切换时指定新的空目录。保留实例名、根目录和标记，禁止复制实例。容器改名不改变完整 ID。只读根、受限 tmpfs、输出文件大小硬限制与 seccomp 限制预分配、日志轮转需同时生效。不可用容量监测替代。另为镜像、输入和保留结果预留隔离空间。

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
| TIMEOUT | 5m，Go 正时长，限制 Exec 和 Runner 的 Create 至 Wait，直接调用 Runtime 时主进程由上层控制 |

工作、临时、输出、日志与流的字节值须为 4096 的倍数，范围 4096 至 2^40。默认规格不超过配置上限。Spec.Limits 省略时整套继承，指定时三项均须有效。无 GPU 选项。

Max 技术校验范围上界为 1024 核、2^50 字节、2^30 PID，实际可用值受节点与引擎约束。重开实例降低 Max 后，原超额容器不可首次启动或执行新 Exec。已运行容器不自动调额或停止。

暂存项均为正十进制 int64。每份副本按逻辑长度分别计量，空文件计数。每个输入子目录另计 4096 字节及一个实例条目。ErrBudget 时检查单文件、数量、合计、可用块和 inode。Remove 不释放额度，Cleanup 成功才释放。重连按[恢复规则](#重连与回收)重计。可用空间检查只估算余量，镜像、日志和留存输出另计。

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

先完成[数据库初始化或升级](#数据库初始化与升级)。Platform 继续使用原有数据库、Redis、OIDC 和对象区。Compute 只接收 Runtime 配置和下列两项，禁止传入业务库、Redis、对象区凭据或挂载。两端共用主机网络命名空间，限制本机账号，不发布、代理或转发内部端口。Docker 管理权限相当于宿主特权，部署仍依赖可信主机与可信调用方。

- `ACCESS_SECRET_FILE` 指向两端分别注入、内容相同的密钥文件。建议 0400 和至少 32 个随机字节的无填充 Base64URL 编码。程序接受 32 至 128 个字母、数字、下划线或短横线，文件最多 256 字节，禁止链接或组和其他账号权限。Platform 仅在该变量未设置时关闭监听，显式空值、非法文件或监听失败均阻止启动。交付客户端必须配置。轮换前停签发并排空，替换两侧文件后重开。
- `ACCESS_PORT` 未设或为空时默认 18091，有效范围 1～65535，仅直连 127.0.0.1。明文 HTTP 依赖受控端口归属。禁用请求头日志。契约见[同节点内部数据交付](接口文档.md#同节点内部数据交付)。

### 交付预算与历史清理

[Platform 配置](internal/platform/config/config.go)在启动时读取 ACCESS_TICKET_MAX_BYTES，即使监听关闭也校验。仅未设置时默认十进制 5,000,000,000 B，可调高或调低。直接构造 Service 时 TicketMaxBytes 为零则每次 Issue 从环境读取，负值拒绝。环境中的字节预算必须为正十进制 int64，空串、非整数、非正数或溢出均失败。

选择总数和展开副本数各限 2000。同一 File 在不同目标按份累计，空文件也计份数。Platform 只累加逻辑字节。[Compute Open](internal/compute/access/runner.go) 调用 LoadConfig 时独立加载 COMPUTE_STAGE_RUN_BYTES，清单预检与 Runtime 共用此值。Runtime 再加每个不同输入子目录 4096 B，另查单份大小、每次份数（默认 1000）、实例字节与条目总量、可用块、inode 和安全余量。例如逻辑字节恰好达到运行预算时，新增目录即可导致 ErrBudget。调整单票限额不会改变这些约束或[路径限制](接口文档.md#同节点内部数据交付)。

仅在 [Listen](internal/platform/access/http.go) 成功启用时，后台立即执行一轮 [Sweep](internal/platform/access/repository.go)，随后每分钟触发。按 `coalesce(closed_at, expires_at) < statement_timestamp() - interval '1 day'` 从旧到新选取，跳过锁定父行，级联删除清单。每批最多 100 张，独立提交，每轮最多 5 批共用 5 秒。遇不足一批、超时或失败停止，子表锁也可能消耗预算。已提交批次保留，后续轮次继续。500 张只是单轮上限。关闭监听不影响到期拒读与文件删除判断。

### 可信调用流程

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

每个实例最多四次并发 Run，启动准入额外核对同实例遗留容器。暂存写入串行，等待可取消。清单 15 秒、8 MiB，文件单次 10 分钟，每主机最多 4 条连接，禁用重定向、压缩和代理。服务端最多并发 8，请求体 4096 字节，读取准入 10 秒，写超时 10 分钟。两端使用 64 KiB 缓冲。票据格式初检通过后，名额满或准备结束（含失败、取消）均尝试 finish，独立上下文每次 3 秒，至多三次，间隔 100 和 200 毫秒。告警后以到期兜底，不重取或重执行。上例省略了上层对非空 key 的持久记录，调用方须先记录再处理错误或导出结果。save 成功表示结果已妥善保存。

[Runner.Run](internal/compute/access/runner.go) 拒绝预填 Inputs。manifest → file → Prepare → 尝试 finish 后，才开始 Create → Start → Wait 的 COMPUTE_TIMEOUT 计时，父上下文可更早结束。创建失败时保留非空 key，若执行上下文已结束且错误不含 ErrUnknown，会尝试 Cleanup。创建成功后无论执行结果如何，另用独立的 20 秒上下文 Retire，按需停止、确认并移除容器。非零退出或 OOM 算执行失败，清退错误合并返回，清退期间到期不会改写已确定的执行结果。

### 重连与回收

保留原账号、实例、引擎和目录，用 compute.Open 或 rt.New 重连。检查 PreparedKeys、List、Inspect 和上层保存的 key。Close 只释放管理权。管理进程崩溃后没有自动续接的超时计时器，须核实仍在运行的容器。宿主机或 Docker Daemon 重启后续算未验证。

| 现场 | 恢复行为与处置 |
| --- | --- |
| [准备中](internal/compute/runtime/prepare_linux.go) | 串行准备先发布单份根级 .preparing.json，再在 .prepare- 前缀目录写入。启动或后续准备可收尾，未发布且证据一致才自动回滚。记录损坏、孤立临时目录、临时和正式目录并存或身份冲突时停用并核查 |
| 已原子发布，仍为 preparing | 自动收尾保留正式目录和预算。即使 Prepare 报错也查 PreparedKeys。原 Prepared 可提交一次，重连不重放。确认未提交且放弃时显式 Cleanup |
| [创建交接](internal/compute/runtime/sandbox_linux.go) | creating 表示可能已提交。引擎明确拒绝时尝试还原标记并清理。未知结果禁止重试。核对引擎、根身份、实例与句柄双标签、完整 ID 和本地记录。缺 ready 时额外核实唯一候选的只读输入挂载，observed 只供观察和回收。无候选且结果未知、冲突或离线时保留现场 |
| 已创建或移除 | 确认可停止后用有界上下文调用 `compute.Retire(ctx, runner.Local, key)`。Remove 保留本地结果，先 OpenResult 导出、校验并关闭流，再显式 Cleanup。没有自动提交到 Platform 的结果持久化流程 |
| [B1 清理中断](internal/compute/runtime/cleanup_linux.go) | 根级 .cleanup- 记录绑定目标 inode、创建时间、原预算及适用的已移除容器 ID。重连只重计，不自动续删。按原 key 重试 Cleanup，必要时再次向原引擎确认消失且无冲突。目录删除、同步、记录撤销和最终同步成功后才退款一次 |

[重计](internal/compute/runtime/budget_linux.go)先同步根。普通目录的输入字节和条目须与准入记录一致。清理中的残留不得超过原记录，即使只剩记录也按原额计一次。异常时保全证据，禁止按名称删除、手改记录或强行退款。

### 离线切换与回退

1. 停止签发和新运行，保留旧版核查能力。仅对来源 6，用旧库只读查询 `SELECT id,state,expires_at,runtime_key,container_id FROM data_access WHERE state <> 'RELEASED'`，对照旧 Manager 的 access_events、occupied_assets、旧根 .access、容器完整 ID、标签及引擎。未认领的准备记录由旧版处理到期释放，须核对最终状态。已认领和已许可的实例须用旧版核对、排空、确认终止和释放，不能用 TTL 推断死亡。来源 7 也须核实本地运行并排空在途交付和计算，不能从 closed_at 推断容器状态。无法证明时停止升级。
2. 旧版导出保留结果并校验，停写停服，成套备份数据库、含扩展属性的 Storage、旧运行根和实例标识、部署配置及二进制。核对待处理上传与备份还原能力。保留原根和引擎身份，禁止复制运行根作为新实例。从旧根切换时只初始化独立空根，拒绝旧实例标记、额外根条目和旧 models 布局。给旧结果另留空间。
3. 按[来源表](#数据库初始化与升级)执行对应路径。来源 6 须确认上述查询为空。000007 在事务内独占锁旧表，即使过期，仍为 PREPARING 或 GRANTED 等非 RELEASED 状态也拒绝，回滚后交旧版核查。成功后删除旧协议事件和恢复字段，旧记录转为已关闭历史，需长期留存的事件以备份为准。新旧协议和库不可混用。
4. 按下表迁移设置，联合更新 Platform 和可信调用程序。检查 /readyz、内部监听、镜像与新根，先在隔离环境复测再开放签发。回退前再次停签发、排空并核实所有新容器，导出结果。仅在无切换后写入或已另行完成一致性恢复核验时，成套还原原版数据库、对象区、运行根、配置和程序。禁止只降二进制或覆盖新增科研数据。

| 原 COMPUTE_ 后缀 | 新后缀 | 升级规则 |
| --- | --- | --- |
| INPUT_BYTES、MODEL_BYTES | STAGE_FILE_BYTES | 缺项按 800000000 补齐，取较小值 |
| INPUT_FILES、MODEL_FILES | STAGE_FILES | 缺项按 1000 补齐，取较小值作为所有副本总数 |
| STAGE_RUN_BYTES、STAGE_TOTAL_BYTES、STAGE_TOTAL_FILES、STAGE_FREE_BYTES | 同名 | 保留原值，目录开销按统一树计入 |

旧四个变量只要存在就拒绝加载，包括空值及新旧并存。先按以上规则核算，若另有更严格新上限继续取小值，再移除旧项。平台授权上限不会放宽计算预算。

切换验证入口见[测试](#测试)和[数据库恢复专项](#数据库恢复专项)。
