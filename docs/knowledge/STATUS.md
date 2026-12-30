# 产品需求与工程实现

[返回索引](README.md) · [原始功能清单](../智能建模平台功能模块清单v0.1.md) · [架构记录](../adr/README.md)

## 当前基线与既有独立复验记录

负责人确认前三批结束。最近一次全仓独立复验提交 `1b1a84888ca8f4cc98c21af8e92116e07716e29b`，tree `17b8925a233ef52f086290abbf426007b745f7bd`。下表依据负责人第四批提供的既有独立复验记录。第四批只做文档静态核对，结论不随提交自动转移，也不表示已经上线。

| 受验范围 | 结果和限制 |
| --- | --- |
| 1b1a848，第三批最终回归 | PostgreSQL 17.12、Redis 8、真实 Docker。构建、go vet、依赖检查通过。普通和竞态全仓各 158 个顶层测试、360 个子例，各 518 条通过记录，零失败、零跳过、零竞态告警。已覆盖开发自测因 Docker 权限跳过的范围 |
| 1b1a848，R37 最终 PASS | PostgreSQL 16.16 与 17.12 真实恢复矩阵通过。相同恢复库上旧脚本退出 3、新脚本退出 0，原约束不变。并发写入锁内排空与同名对象隔离补测通过。迁移定向竞态三轮共 87 条通过记录。PG16 仅声明迁移专项 |
| 3018705，第三批中间版本 | 普通和竞态全仓各 157 个顶层测试、334 个子例通过。独立备份恢复补测发现来源 6 和 7 均因等价 CHECK 表达变化被误拒，R37 当时阻塞。最终版改用[目标结构检查](../../migrations/baseline/check.sql) |
| 第二批 | Runtime 精简、Runner 超时修复及原 B1 保护通过独立验收。第三批前序提交为 `e3558c9`，不据此推定单次验收的提交或测试数字 |
| 第一批 | [初验 FAIL](#第一批独立验收) → [File 专项 PASS WITH LIMITATIONS](#file-专项复验)。两次均为 `bf7780a` 上的不同工作区。后续 `5b87219` 已提交专项实现和测试，未将工作区实测改记为该提交实测 |

[大清单专项](../../test/integration/platform/access_test.go)的 5,600,000,000 B 使用合成元数据验证签发和预算准入，仅探测首次打开。[实际大文件往返](../../test/integration/platform/file_test.go)为 800,000,000 B。正式门户、生产卷与断电、长期吞吐、宿主或 Docker Daemon 重启续算、全系统容灾未由上述结果证明。

## 当前实现入口

### Platform 资产

- [启动装配](../../internal/platform/server.go)允许门户暂断时提供本地能力。已有会话和重新登录条件见[部署说明](../../README.md#文件恢复与门户暂断)。[上传](../../接口文档.md#上传)按文件实长精确预留，独占根、归属凭据和保守补偿按 [ADR-0012](../adr/0012-platform-assets.md)。
- [项目软删除](../../internal/platform/project/repository.go)同事务解除两类关系，保留用户资产。[数据集](../../internal/platform/data/service.go)与[版本](../../internal/platform/model/service.go)先检查项目和目标归属、有效性。合法关联和解除重试均为 204，新增才查数量上限，越权或缺失为 404。[项目用量](../../internal/platform/data/repository.go)只按所引数据集内本人 READY File ID 去重统计，换件后随查询变化，模型清单不计入。用户容量和数量限制仍有效。
- [私有模型](../../接口文档.md#私有模型)新登记限 MANAGED，发布冻结具体版本与清单，不代表公开或可执行。历史 EXTERNAL 本人只读，已有项目关系可重试、解除，解除后不可重建。仅已发布版本的完整合法本地清单可交付，不拉取外部资源。[模型接口参考](../模型接口文档.md)不证明已接入门户模型或知识库。

### Data Access

[Platform Issue](../../internal/platform/access/repository.go) 事务冻结 → [回环 manifest、file](../../internal/platform/access/http.go) → [Compute 客户端](../../internal/compute/access/client.go)校验清单 → [Runtime](../../internal/compute/runtime/source_linux.go)流式校验大小和摘要、暂存只读副本 → [Runner](../../internal/compute/access/runner.go) 尝试 finish 后创建、启动、等待与清退。无 Compute 直连业务库或共享对象根。换件不改旧清单，授权只保护源文件。见[删除规则](../adr/0013-frozen-delivery.md)、[协议](../../接口文档.md#同节点内部数据交付)及[预算与清理](../../README.md#交付预算与历史清理)。

### Compute Runtime

[内部包](../../internal/compute/runtime/runtime.go)面向可信调用方。v3 独立根按[准备发布边界](../adr/0014-runtime-recovery.md)恢复。重连只核查和重计，不重放执行或续接崩溃前计时器。见[操作与限制](../../README.md#重连与回收)、[准备故障](../../test/integration/compute/prepare_linux_test.go)和[清理矩阵](../../test/integration/compute/cleanup_matrix_linux_test.go)。输出仅本地保留，正式入库未实现。

### 资源配置与执行边界

以下是 `b44a690` 的源码与[环境模板](../../.env.example)静态核对，未新增运行或验收证据。容量中的 MB、GB 用十进制，MiB 用二进制。模板只列出部分 Runtime 配置，未列项见 [Defaults 与 Validate](../../internal/compute/runtime/runtime.go)、[LoadConfig](../../internal/compute/runtime/config.go) 和[部署约束](../../README.md#部署和配置)。

| 层次 | 可配置的默认值 | 当前实现的边界 |
| --- | --- | --- |
| Platform [文件](../../internal/platform/config/file.go)与[交付](../../internal/platform/config/config.go) | 单文件 800 MB、用户文件容量 10 GB、同节点单票 5 GB | [签发](../../internal/platform/access/repository.go)按目标副本累计逻辑字节，选择数与展开份数各限 2000。项目用量仅统计，三种限额相互独立 |
| Compute [暂存](../../internal/compute/runtime/budget_linux.go) | 单份 800 MB、单次 1000 份及 5 GB、实例 10 GB | 输入与模型共享预算，目录另计开销，还查实例条目、可用块、inode 和安全余量。[清单预检](../../internal/compute/access/client.go)通过仍可能暂存失败 |
| Runtime [容器规格](../../internal/compute/runtime/sandbox_linux.go) | 默认 1 核、1 GB、128 PID，管理员可调的单容器 Max 默认为 4 核、8 GB、512 PID | 默认规格和每次申请均须逐项满足当前 Max，Max 另受代码校验范围限制。每实例 `MaxRunning` 固定为 4，无 GPU 选项 |
| Runtime 工作与输出 | 工作目录 64 MiB，临时目录与共享内存各 16 MiB，输出文件上限 64 MiB | 容量由部署配置控制。`Spec.Output` 仅允许一个预声明的本地输出文件，调大上限不能支持多文件回存 |
| [Exec](../../internal/compute/runtime/stream_linux.go) 与 [Runner](../../internal/compute/access/runner.go) | 计算超时 5 分钟 | 限制 Exec 和 Runner 的 Create 至 Wait，交付准备与独立清退另计。直接使用 Runtime 时由上层控制主进程期限 |

现有能力限于单节点执行、限额与恢复。未实现工作流逻辑计算空间、统一计算资源池、弹性调度、GPU 分配、分布式资源管理、多节点科研计算调度、完整模型训练或智能体集成。参见[长期原则](../adr/0016-workflow-resources.md)和[论文案例目标](PAPER-MODELS.md)。

### 数据库与测试

[初始化与升级](../../README.md#数据库初始化与升级)使用 [scripts/migrate](../../scripts/migrate)，新库走[现行基线](../../migrations/baseline/delivery.sql)，旧库先[排空与备份](../../README.md#离线切换与回退)。见[升级测试](../../test/integration/platform/delivery_upgrade_test.go)、[四种测试模式](../../README.md#测试)及[独立数据库恢复专项](../../README.md#数据库恢复专项)。

## 按模块查

| 模块 | 状态 | 范围与实现依据 |
| --- | --- | --- |
| Platform 启动与配置 | 已实现 | [入口](../../cmd/platform/main.go)、[配置校验](../../internal/platform/config/config.go)、[健康检查](../../internal/platform/router.go) |
| Platform 身份与本地用户 | 已实现 | [OIDC、会话、注销和中间件](../../internal/platform/auth/)、[本地身份映射与状态](../../internal/platform/user/)。正式门户联调见 Q01 |
| Platform 私人项目 | 已实现 | [处理器](../../internal/platform/project/handler.go)、[存储](../../internal/platform/project/repository.go)支持项目元数据增删改查，见 ADR-0005、ADR-0006 |
| Platform 物理文件存储 | 已实现 | [Storage Module](#storage-module) 提供独立的 Linux 本地对象操作，已接入 Platform 启动流程 |
| Platform 私有文件 | [专项限定通过](#file-专项复验) | [File](../../接口文档.md#私有文件) 支持私有文件上传、分页查询、改名、下载、删除和用户配额管理 |
| Platform 科研数据集 | 已实现 | [Data](../../接口文档.md#科研数据集) 管理个人数据集、项目引用、逻辑容量和引用保护 |
| Platform 私有模型 | 已实现 | [Model](../../接口文档.md#私有模型) 管理模型、版本、清单和固定引用 |
| Platform Data Access | 已实现 | [冻结清单与授权](#data-access)、[监听隔离](../../test/integration/platform/access_server_test.go)、[历史清理](../../test/integration/platform/access_sweep_test.go) |
| Platform 通用资产、案例、过程 | 仅有工程骨架 | [Platform](../../internal/platform/) 下 asset、cases、process 仅占位 |
| Task | 仅有工程骨架 | [入口](../../cmd/task/main.go) 为空，编排见 Q06 |
| Conductor PoC-01 | `8e42373` 独立验收有限制通过（PASS WITH LIMITATIONS） | 据负责人提供的独立验收摘要，动态编排、传参和步骤恢复通过，正常持卷重启后 95 个工作流逐 ID 比对无差异。默认集成测试跳过 98 项。另见[开发自测](../../poc/conductor/ROUND2.md)、[复跑手册](../../poc/conductor/README.md)及[限制与待决事项](OPEN-QUESTIONS.md#工作流与执行q06) |
| GDAL PoC-02A | `7afc3da` 后工作区开发自测，待评审 | [报告及限制](../../poc/gdal-wasm/REPORT.md)与[复跑入口](../../poc/gdal-wasm/README.md)。真实 1024² DSM 在 Native、无头 Chromium、Linux WASI、Docker WASI 和 Docker Native 对照中通过。更大样本为合成压力图，容器默认输出上限会截断 M，WASI 冷启动触及默认内存上限。未接入 Runner，阶段决定见 [Q06](OPEN-QUESTIONS.md#工作流与执行q06) |
| Compute | 部分实现 | [入口](../../cmd/compute/main.go) 为空，已有内部[交付](#data-access)与[运行时](#compute-runtime)，无常驻巡检或任务提交 API |

## 按产品编号查

下表每行对应原清单同编号条目。未见实现指在本基线的 [服务入口](../../cmd/) 和[内部模块](../../internal/)及仓库目录中未找到相关功能。后端元数据与页面能力分开判断。

| 功能编号 | 状态 | 已有依据与缺口 |
| --- | --- | --- |
| S01、S02 | 规划中 | 首页及建模中心页面未见实现 |
| S03 | 部分实现 | [项目接口](../../接口文档.md#项目管理)支持两类项目创建与查询，未见模式选择页面及进入空间的逻辑 |
| W01 | 部分实现 | 上述项目模块支持列表、详情、改名及软删除，未见工作台页面、归档和空间恢复 |
| X04 | 部分实现 | [认证中间件](../../internal/platform/auth/middleware.go)与项目、文件、数据集、模型所有权限制已存在，未见团队共享 |
| X05 | 部分实现 | [项目存储](../../internal/platform/project/repository.go)与个人资产按用户隔离。[Runtime](#compute-runtime) 有单容器限额及实例并发控制，尚无用户任务配额和生产并发验收 |
| R01、R06、R07、R08 | 规划中 | 资源中心及环境接入，接口与接入范围见 Q07、Q09 |
| R02、R03 | 规划中 | 可复用私有检索、详情和指定版本引用，未接门户、公共目录和输入输出规范 |
| R04 | 规划中 | 来源链接仅为元信息，未实现数据平台导航、外部 API 接入或自动下载 |
| R05 | 规划中 | 可复用 W04 后端，未实现资源中心入口、跳转或预览页面 |
| H01、H02、H03、H04、H05、H06、H07 | 规划中 | Harness 实际建模过程未见实现 |
| G01、G02、G03、G04、G05、G06、G07、G08、G09 | 规划中 | GEE 工作空间与工作流未见实现 |
| C01、C02 | 规划中 | 案例列表与详情仅有产品描述。[论文模型真实部署](PAPER-MODELS.md)另需实际重算，候选案例尚未接入 |
| W02、W05、W06、W07 | 规划中 | 个人资产入口与管理，边界见 Q07 |
| W03、X03 | 部分实现 | [私有模型](../../接口文档.md#私有模型)支持版本管理、发布与查看项目引用。缺个人页面、模型构建、镜像和输入输出绑定 |
| W04 | 部分实现 | [私有文件](../../接口文档.md#私有文件)支持个人文件列表、元信息、改名、下载与持久化。[Data](../../接口文档.md#科研数据集)支持数据集列表、来源与元信息管理、项目引用。缺项目文件导入流程、预览和资产页面 |
| X01 | 部分实现 | 具备文件上传、下载与持久化，可绑定数据集并列出项目引用及每集文件。未提供项目级汇总文件清单、前端页面或外部数据平台接入 |
| W08 | 待确认 | 独立任务页待定，和 X02 的基础任务能力分开 |
| X02 | 部分实现 | Runtime 有状态、日志、退出和本地结果，缺任务提交、跟踪与成果关联 |
| X09 | 规划中 | 大模型配置 |
| X06 | 规划中 | 已有同节点授权交付和 Docker 包，未覆盖跨节点传输、分布式计算、本地独立建模与计算环境配置 |
| X07 | 部分实现 | 流式 I/O、Range、文件配额、并发和磁盘保护已有后端实现。原清单的项目 5 GB 准入已由 [ADR-0012](../adr/0012-platform-assets.md) 取消。项目仅统计，交付和暂存另限。地理数据解析展示、生产容量与性能验收仍缺 |
| X08 | 部分实现 | 可信摘要镜像可在本机复用，运行副本和本地输出显式清理。缓存、中间结果管理与正式结果持久化待定 |
| X10 | 待确认 | 实时协同范围待定 |

## 历史验证与阶段快照

以下按受验时点保留，含已失效的配置、实现和测试名。源码链接指向当前树，复查历史可用 git show 查相应版本。早期基线为 `94d1c9b`。

## File 专项复验

**PASS WITH LIMITATIONS，2026-12-21。** `bf7780a` 加未提交专项修复，入场 47 项指纹匹配。原貌六项中仅 [TestFileProcessCrash](../../test/integration/platform/file_recovery_test.go) 失败。依据 [R17、R18](../adr/0012-platform-assets.md#中断上传的归属与清理) 调整其恢复断言并新增[独立测试](../../test/integration/platform/file_review_linux_test.go)。复验未改生产代码。保留下方[初验 FAIL](#第一批独立验收)供追溯。

- **F1 归属保护。** 旧夹具在手工登记后裸 Put，已发布的无凭据原件与冲突丢标记场景无法可靠区分。连续两次重启均保留 UPLOADING、原件和预留，既有 READY 仍可读。写入中未发布的记录清理后退款。真实 HTTP 发布后杀进程，恢复前核验凭据匹配，恢复后 FAILED、对象移除、仅退一次。
- **F2 清理与结算。** [File](../../internal/platform/file/service.go) 分别保留冲突、持久性及清理信号。空标记、旧 exists 或带 cleanup 后缀的待确认上传禁止在线结算。独占清理后，已明确冲突只结算失败上传，原件保留。[专项测试](../../test/integration/platform/file_fix_test.go) 覆盖清理阻塞、标记回包丢失、物理回滚后数据库结算失败及重复重启。
- **F3 期限与拒绝。** [文件错误](../../接口文档.md#文件错误)的 408 仅限上传，非上传等锁到期为 503，明确互斥或上传归属不明为 409。真实配额竞争、二进制中断及断连回归通过。见 [Q14](OPEN-QUESTIONS.md)。
- **实现与部署。** [Linux Local](../../internal/platform/storage/object_linux.go) 在发布前将 File UUID 和对象键作为 `user.opengmp.upload.v1` 写入临时 inode。旧 READY 的下载与合法删除无需该属性。部署要求可信独占根，先核实目标文件系统及备份还原能保留属性。不得凭大小、时间或摘要补写凭据，也不能让旧二进制恢复待处理数据。详见[运维说明](../../README.md#文件恢复与门户暂断)。
- **验证范围。** Linux ext4、PostgreSQL 17.12、Redis 8.12.2、Docker 29.1.3、Mock OIDC。定向竞态三轮、普通及竞态全仓均通过，含大文件、旧 05-B 多进程交付与恢复。属性故障用隔离进程注入，备份仅测临时副本。未验证正式门户、生产卷、真实断电或历史损失。此结论不涵盖整个 05-B 或第二批。

## 第一批独立验收

**FAIL，2026-12-20。** 受验对象为 `bf7780a` 加未提交第一批改动，入场时 42 个文件原始字节摘要均匹配。按[所有者确认范围](../adr/0012-platform-assets.md)评估。本节保留专项修复前的差异，后文各阶段的行为、配置及测试数字均按当时基线保留。

- [Platform](../../internal/platform/server.go) 检查本地依赖，门户暂断可启动。[路由](../../internal/platform/router.go)负责探针和装配，用户写入仍校验会话、角色要求、Origin 与 CSRF。Mock OIDC 的启动、信任拒绝、旧会话和并发恢复已回归，正式联调未测。
- [File](../../internal/platform/file/service.go) 统一打开正式对象，上传按必填实长预留。启动按主键扫描，异常大小隔离，在线管理员恢复与全实例写操作互斥。[独立补测](../../test/integration/platform/first_batch_test.go)确认等锁跨过票据到期后拒读并关闭句柄，持续存储错误阻止启动。
- **初验时待修复，后续见 [File 专项复验](#file-专项复验)**。TestBatchCollision 在已知键冲突且冲突标记无法持久化时，启动与管理员恢复均误删等长原件。TestBatchCleanup 在冲突和清理失败并存时复现独占重启前预留被释放。TestBatchRecoveryTimeout 复现恢复等锁返回未声明的 408。初验当时要求修复后复跑两种恢复、复合故障、重复启动、计量、互斥及全仓竞态。不能把启动成功当作数据安全证明。
- [Data](../../internal/platform/data/service.go) 保留数量检查与用户配额，项目仅统计 used_bytes。合成元数据覆盖跨 5 GB 去重和多项目换件。[Model](../../internal/platform/model/service.go) 新增限 MANAGED，旧 EXTERNAL 本人只读，已有项目关系可重试和解除。两类关系支持可见目标的重复关联与解除，项目软删除回滚和并发解除已测。
- [旧交付链路](../../internal/platform/access/) 及 [Compute 恢复](../../cmd/compute/main.go) 沿用 [000006](../../migrations/000006_data_access.up.sql) 认领、执行许可和占用保护。原貌普通、竞态全仓含真实 Docker、多进程、损坏、拒绝、故障恢复及大输入均通过。新增断言暴露上述缺陷。本次不构成整个 05-B 的独立验收，未进入第二批。

当前树缺少 04-A、05-A 引用的历史独立报告。`de97c6f` 同名文件属于 03-C-K，不能作为这两个阶段的证据。

## Storage Module

03-A 成果已提交至 `873e6dd`。03-A-K 当时核对范围为 `master` 的 `a32ab2b` 加未提交的 [go.mod](../../go.mod)、[Storage 源码](../../internal/platform/storage/)和[测试](../../test/unit/storage/)。[ADR-0007](../adr/0007-file-storage.md) 记录决策，下列为该工作区的实现与验证。

- [接口与错误](../../internal/platform/storage/storage.go)要求调用方生成规范 UUIDv4，删除后也应避免复用。[对象操作](../../internal/platform/storage/object_linux.go)提供流式写入与读取、大小查询和幂等删除。写入计算字节数与 SHA-256，查询不重算摘要。
- 写入先同步并关闭临时文件，再用 `renameat2(RENAME_NOREPLACE)` 发布并同步正式目录和临时目录。`Put` 返回非空 `Result.Key` 表示已发布，即使同时报错。正式目录同步失败返回 `ErrUncertain`，删除也可能出现此错误。发布后仅有 `ErrCleanup` 表示正式目录已同步，临时目录同步失败。详见 [Put 与 Delete](../../internal/platform/storage/object_linux.go)。
- [NewLocal 与 Close](../../internal/platform/storage/local_linux.go)管理根目录独占、路径和权限检查、启动恢复及关闭。实例内可并发读写，发布与删除的提交阶段串行。写入中止时尝试清理，独占启动时只清理自身命名的临时项。没有正式对象自动回收、业务授权或数据库协调，见 [Q10](OPEN-QUESTIONS.md#q10-文件与运行存储设计)。
- 运行账号须独占可信的 Linux 本地目录，根和内部目录权限为 `0700`。依赖可用的 procfs、`openat2`、目录协作锁、禁止覆盖的重命名、目录同步及设备正确执行刷新。不能让多个活跃实例共管同一根目录。[其他后端、CAS 与水平扩展](../adr/0007-file-storage.md#未来发展目标)仍属规划。

### Storage 验证

03-A-K 在上述工作区用 Go 1.27.4（linux/amd64）复跑 `go test -count=1 -v -coverpkg=./internal/platform/storage ./test/unit/storage`。10 项全部通过，Storage 语句覆盖率 85.3%。覆盖[生命周期、路径安全与中止清理](../../test/unit/storage/storage_linux_test.go)、[同键竞争、未完成写入不可见与关闭等待](../../test/unit/storage/concurrency_linux_test.go)、[跨进程独占、强制终止恢复与目录同步故障](../../test/unit/storage/process_linux_test.go)和[流式校验](../../test/unit/storage/stream_linux_test.go)。

据 `873e6dd` 中的 STATUS 转述，03-A 开发报告第 7 节（原文未找到）另记录 Linux/ext4 上的重复测试、竞态检测及 `go vet` 通过，11 项集成测试因未配置数据库和 Redis 而跳过。03-A 的 800 MiB 单次流式往返只验证 Storage。业务上限及 03-B 验证另见下文。

进程终止恢复仅验证进程级故障。真实断电、磁盘写满、设备故障、文件关闭失败、发布临界点取消、多种文件系统及长期容量与性能仍待验证。

## File Module

以下为 03-B 至 04-A 历史，当前上传与恢复见 [File 专项复验](#file-专项复验)。

03-B 的[后端源码](../../internal/platform/file/)、迁移、接口契约和测试已随 `023a546` 提交。文件归本地用户所有，项目引用和项目逻辑容量由 [03-C](#data-module) 实现。设计决策见 [ADR-0008](../adr/0008-file-management.md)。

- [服务启动](../../internal/platform/server.go)在独占 Storage 并恢复临时区后调用 [file.New](../../internal/platform/file/service.go)，完成恢复才开放路由。[Local 扩展](../../internal/platform/storage/capabilities_linux.go)提供 Bind、Available、OpenSeek，保留原 [Storage 接口](../../internal/platform/storage/storage.go)。File 通过对象接口访问，无需物理路径。
- [迁移 000003](../../migrations/000003_create_files.up.sql)用 file_storage 配对数据库与对象区，file_usage 记录每用户已用和预留，files 保存独立 UUID、唯一存储键、元信息、摘要和五态历史。000004 和 000005 另建业务关联表，尚无任务占用记录。
- [八个路由](../../internal/platform/file/handler.go)以 `/api/v1/files` 为基址。根路径 POST 上传、GET 分页，GET `/quota` 查容量，`/{id}` 支持 GET、PATCH 改名、DELETE，`/{id}/content` 支持 GET 流式下载及单区间、HEAD。详见[中文契约](../../接口文档.md#私有文件)和 [OpenAPI](../../api/openapi/platform-auth.yaml)。
- [会话中间件](../../internal/platform/auth/middleware.go)校验账号，写请求检查 Origin 和 CSRF。以本地用户 UUID 限定所有权，跨用户查询返回 404。正常访问仅限 READY，不返回存储键。[SQL](../../internal/platform/file/repository.go)在共享行锁内打开读取句柄并核对大小，释放锁后传输，删除不打断已有读取。
- [上传](../../internal/platform/file/upload.go)在读取首个 part 前检查进程名额与磁盘可用空间，保守扣除安全余量和在途额度，超限拒绝。校验名称后，reserve 在 PostgreSQL 同事务条件更新容量并登记 UPLOADING。当时可选 X-File-Size 指定上限，缺省按单文件上限预留。文件直接流入 Storage，完整请求通过后 settle 按旧状态条件转 READY，释放预留并计入实长。
- [补偿与恢复](../../internal/platform/file/service.go)在提交不明时通过 lockState 加锁重查，保护 READY。未确认上传清理后转 FAILED 并释放预留，已标记键冲突的对象不删。beginDelete 仅将本人 READY 转为 DELETING，物理删除确认后转 DELETED 并扣减已用。未能确认清理时保留状态与占用。重启独占处理遗留上传和删除，前后核对计量，配对、核对或恢复失败则停止启动。无在线重试器，03-C 已接入数据集引用保护，04-A 新增[模型清单保护](#model-module)。非上传超时的错误契约见 [Q14](OPEN-QUESTIONS.md)。

[配置加载](../../internal/platform/config/file.go)的 `STORAGE_ROOT` 缺省为 `/srv/opengmp/storage`，[开发模板](../../.env.example)改用用户目录。数据库和存储根须成套备份，见[部署说明](../../README.md#文件存储部署)。容量单位为十进制字节。

| 配置 | 默认值 |
| --- | --- |
| `FILE_MAX_SIZE_BYTES` / `FILE_USER_QUOTA_BYTES` | 800000000 / 10000000000 |
| `FILE_UPLOADS_PER_USER` / `FILE_UPLOADS_GLOBAL` | 2 / 8 |
| `FILE_UPLOAD_TIMEOUT` / `FILE_MIN_FREE_DISK_BYTES` | 30m / 1000000000 |

### File 验证

以下为 `023a546` 中保留的提交前工作区验证记录。

**03-B-K 复跑结果**（2026-12-14，Linux amd64，Go 1.27.4）。使用临时 PostgreSQL 16.16、Redis 7.0.15、Mock OIDC 和独立 schema，设置 TEST_DATABASE_URL、TEST_REDIS_ADDR，本机明文测试连接支持提交回包故障注入。

- `go test -count=1 ./test/unit/file ./test/unit/storage` 两包通过，覆盖[文件名与配置](../../test/unit/file/file_test.go)和 [Storage 扩展](../../test/unit/storage/capabilities_linux_test.go)等。
- `TEST_FILE_LARGE=1 go test -count=1 -v ./test/integration/... -run '^TestFile'` 13 项顶层文件测试通过，无跳过。[TestFileConcurrentQuota](../../test/integration/platform/file_test.go)在 8 字节配额下并发 8 次各预留 4 字节，2 次成功、6 次 409，最终已用 8、预留 0。同文件还覆盖权限、生命周期和 800,000,000 字节回环往返、摘要与尾部区间。
- [恢复与故障注入](../../test/integration/platform/file_recovery_test.go)覆盖 PostgreSQL 约束阻止 READY、DELETING、DELETED 转换时的补偿和计量、进程终止、并发准入与读删竞争。[服务与提交测试](../../test/integration/platform/file_server_test.go)覆盖正式启停和 READY 提交确认丢失后的重查。

**开发报告转述**：据 `023a546` 中的 STATUS，03-B 开发报告第 10 节记录了隔离环境下全仓测试、24 项集成测试（零跳过）、race 和 vet 通过。该提交未包含报告原文，无法独立核实这些结果。

**尚未验证** [Compose](../../compose.yaml) 的 PostgreSQL 17 与 Redis 8 组合、正式门户与代理、真实磁盘耗尽、设备故障、断电和长期生产负载。磁盘检查无法排除外部写入。进程恢复证据和单次大文件往返不能推导断电保证或生产性能。

## Data Module

以下为 03-C 历史，引用锁定与字节准入已被 [ADR-0012](../adr/0012-platform-assets.md) 部分替代。

03-C-K 核对本地 `master` 的 `846fa6bd22872b7db80520ff8ea94f2982459afb` 加未提交的 03-C 工作区。以下为静态实现依据，决策范围见 [ADR-0009](../adr/0009-data-management.md)。

- [Platform](../../internal/platform/server.go) 调用 [auth.Router](../../internal/platform/auth/handler.go)，挂载 [data.Register](../../internal/platform/data/handler.go) 的 13 个操作，`/readyz` 增查 Data 三表。[中间件](../../internal/platform/auth/middleware.go)检查会话和账号，写入含 PUT 校验 Origin 与 CSRF。以 CurrentUserID 限定本人有效资源，越权与缺失同类返回 404，无 Storage Key 或路径。见[接口](../../接口文档.md#科研数据集)和 [OpenAPI](../../api/openapi/platform-auth.yaml)。
- [迁移 000004](../../migrations/000004_create_datasets.up.sql) 在 000001～000003 后应用。datasets 保存所有者、元信息和删除时间，dataset_files、project_datasets 以复合主键防重，带反向索引和 RESTRICT 外键。非空、同属、READY 和有效性依赖写入协议。升级须停旧写入端，见[本地开发](../../README.md#本地开发)。
- [请求校验](../../internal/platform/data/validation.go)限制 256 KiB，单批 1～4096 个不同文件 UUID。创建必需名称和文件，PATCH 仅改普通元信息。来源链接只校验和保存。[模型与查询](../../internal/platform/data/repository.go)中的 dataset、linkedFile、page、usage 定义返回字段。withStats 聚合本人 READY 文件数及实长，多语句只读用 REPEATABLE READ。列表默认 20、最多 100，数据集按更新时间和 ID 降序，文件按 ID 升序。
- [Service](../../internal/platform/data/service.go) 与[写入 SQL](../../internal/platform/data/writes.go) 用 READ COMMITTED 短事务，按 Project → Dataset → File 取所需锁，多行按 UUID 升序。仅创建先用 lockUserAndCount 对用户行取 FOR NO KEY UPDATE，兼容外键 KEY SHARE，另句计有效记录。其他路径不在持资源锁后反向申请该用户锁。创建与首批关联一起提交或回滚。
- lockMutable 先锁本人有效数据集再查项目引用，保护追加、替换、移除及软删除。lockFiles 锁本人 READY 文件并核对数量。fileCounts 检查重复、上限及最后一个文件。remove 保留元信息并原子清除文件关联，不改文件和用户用量。
- attach 经 checkProject、lockDataset 稳定项目与候选数据集，referenceCounts 检查重复和数量。measure 按 file_id 分组，用 bool_or 区分已有成员，再分别累加原集合和并集字节。AllowsUsage 放行限内或零增量，检查与插入同事务。detach 解除单项，全部解除后可改组成。无项目预留或持久计数表。
- [项目 delete](../../internal/platform/project/repository.go) 更新项目后按序锁数据集、同事务删除引用，保留个人资产。[文件 beginDelete](../../internal/platform/file/repository.go) 与新增关联共用文件行锁，锁后另句查 dataset_files。仍有关联时 [remove](../../internal/platform/file/service.go) 直接返回 [409 file_referenced](../../internal/platform/file/handler.go)，不进入 DELETING。两层检查依赖软删除同步清理关系。File 上传、结算、补偿和恢复流程未改。

### Data 配置

[启动配置](../../internal/platform/config/config.go) 调用 [LoadData](../../internal/platform/config/data.go)，要求正 int64。下表为当时配置，现行三项见[数据集配置](../../README.md#数据集配置)。降额保留存量，可读、解除和按保护规则删除，禁止增加超限项。零增量引用仍检查项目引用数。

| 配置 | 默认值 | 范围 |
| --- | ---: | --- |
| DATA_PROJECT_QUOTA_BYTES | 5000000000 | 每项目唯一文件合计字节 |
| DATA_MAX_DATASETS_PER_USER | 1000 | 每用户有效数据集 |
| DATA_MAX_FILES_PER_DATASET | 1000 | 每数据集关联文件 |
| DATA_MAX_DATASETS_PER_PROJECT | 100 | 每项目引用数据集 |

### Data 验证

**03-C-K 独立复跑**（2026-12-14）。Ubuntu 24.04.5 LTS，Linux 6.8.0-151-generic amd64，Go 1.27.4。设置 TEST_DATABASE_URL 和 TEST_REDIS_ADDR 指向临时回环 PostgreSQL 16.16 与 Redis 7.0.15，使用 [Mock OIDC](../../test/integration/platform/mock_oidc_test.go)、[独立 schema 与四版迁移](../../test/integration/platform/auth_test.go)。以下两轮均零失败、零跳过。

- `go test -count=1 -v ./test/unit/data` 通过 3 项顶层[单测](../../test/unit/data/data_test.go)。TestDataValidation、TestDataConfig、TestUsage 检查参数、配置与字节准入。
- `go test -count=1 -v ./test/integration/platform -run '^(TestData.*|TestFileLifecycle|TestFileDownloadDelete|TestIntegrationProject.*)$'` 通过 13 项顶层测试（含子测试共 45 项）。[TestDataLifecycle、TestDataIsolation、TestDataLowerLimits、TestDataRollback、TestDataPage、TestDataReadiness](../../test/integration/platform/data_test.go) 覆盖重叠文件计量、所有权、降额、故障回滚、分页与缺表保护。[TestDataConcurrency](../../test/integration/platform/data_concurrency_test.go) 检查阻塞链及终态，10 个子场景覆盖删除与关联、组成与引用、最后文件、四项限制和反序输入。另含 [TestFileLifecycle](../../test/integration/platform/file_test.go)、[TestFileDownloadDelete](../../test/integration/platform/file_recovery_test.go) 和 [TestIntegrationProject 系列四项](../../test/integration/platform/project_test.go)。

**03-C 开发报告转述**（当时开发记录第 2、10、11 节）。同版本系统、Go、PostgreSQL、Redis 与 Mock OIDC，启用 TEST_FILE_LARGE=1。报告称最终单元 20、全仓 51、race 51、集成 31 项顶层测试分别通过，均无跳过，vet 无诊断。首次 CSRF 夹具错误已修正，race 首次未启用 cgo，随后用 GCC 13 重跑。03-C-K 未复跑全仓、race、vet 及大文件往返。

**边界**　未验证 Compose 17/8、正式门户、Data 提交回包丢失、生产规模及长期锁竞争与性能。提交结果不明时需重查。无前端页面、正式版本与完整科研复现、外部数据接入、地理解析与可视化、分布式访问、Task 占用或 Compute 结果管理。见[未来目标](../adr/0009-data-management.md#未来发展目标)与 [Q07、Q10、Q14](OPEN-QUESTIONS.md)。

## Model Module

以下为 04-A 历史，外部模型写入范围已由 [ADR-0012](../adr/0012-platform-assets.md) 收窄。

**Phase 04-A · PASS WITH LIMITATIONS**　2026-12-15 独立验收本地 master 的 `f8efed4` 加未提交工作区。私有资源管理范围已实现，隔离环境回归通过。正式部署组合与长期负载未验证。需求边界见 [ADR-0010](../adr/0010-model-management.md)，原逐项报告缺失。

- [路由](../../internal/platform/model/handler.go)接入 [Platform](../../internal/platform/auth/handler.go)，18 项[操作](../../接口文档.md#私有模型)覆盖个人登记、检索、草稿、发布、清单和项目引用。沿用 OIDC、Redis 会话、本地用户、Origin 与 CSRF。GET 用只读 REPEATABLE READ，写入用 READ COMMITTED。
- 在 000004 后执行[迁移 000005](../../migrations/000005_create_models.up.sql)。models 按用户和外部来源对有效登记建部分唯一索引。model_versions 对模型与标识全表唯一，检查状态与发布时间一致。model_version_files 以版本和路径防重，project_model_versions 以项目和版本为主键，均有反向索引。两级实体软删除，解除关系直接删关联行。/readyz 检查表和必要列，不能验证索引齐全。
- [校验](../../internal/platform/model/validation.go)限制可写字段与逻辑路径。[服务](../../internal/platform/model/service.go)和[写入](../../internal/platform/model/writes.go)按需锁用户、项目、模型、版本、文件。先锁父行再计数，重复外部登记与重复项目引用先于限额判断。版本变更共用草稿检查，发布复核清单、按 UUID 升序锁本人 READY 文件并条件更新。冻结和所有权依赖服务写入协议。
- [Project 删除](../../internal/platform/project/repository.go)同事务解除两类引用。[File 删除](../../internal/platform/file/repository.go)锁文件后另句检查数据集与版本清单，草稿也受保护。[Data 计量](../../internal/platform/data/repository.go)仍只看数据集。Model 不直接操作 Storage，不复制文件或远程模型。
- [启动配置](../../internal/platform/config/model.go)的四项正整数默认值与降额行为见[模型配置](../../README.md#模型配置)。沿用 PostgreSQL、Redis、OIDC 与 File 的 Linux 本地独占目录，当时按序迁移。现行升级见[来源选择](../../README.md#数据库初始化与升级)。

### Model 验证

Go 1.27.4、PostgreSQL 16.16、Redis 7.0.15、Mock OIDC。独立复跑[单测](../../test/unit/model/model_test.go) 2 项、[集成](../../test/integration/platform/model_test.go)含[并发](../../test/integration/platform/model_concurrency_test.go)共 6 项顶层测试通过。全量集成 37 项顶层通过，无跳过，含大文件往返。全仓测试、race、vet 通过。另将 12 个并发场景及临时补测的双重引用、越权清单操作、路径竞争等各复跑三轮通过。

未验证 Compose 17/8、正式门户、生产迁移与高并发吞吐。同模型写入串行，清单修改读取整个版本。下一步候选为复核部署组合、补入跨模块回归及评估锁等待。输入输出、封装、运行、共享与任务占用见[延期目标](../adr/0010-model-management.md#未来发展目标)，架构候选见[未决问题](OPEN-QUESTIONS.md#平台级待评审方向)。

## Runtime Module

**Phase 05-A 已结束 · PASS WITH LIMITATIONS（2026-12-16）**　本地 `c555d2f` 加修复后未提交工作区。见 [ADR-0011](../adr/0011-compute-runtime.md)（原独立复验报告缺失）。[Compute](../../cmd/compute/main.go) 仍无服务接口，Task 尚未接入。当时 05-B 尚在讨论，当前见[同节点交付](#data-access)。

- [runtime.go](../../internal/compute/runtime/runtime.go) 与 [config.go](../../internal/compute/runtime/config.go) 定义内部接口、规格和环境变量。[Docker](../../internal/compute/runtime/docker_linux.go) 负责引擎、根目录与摘要镜像，[沙箱](../../internal/compute/runtime/sandbox_linux.go) 创建容器，[生命周期](../../internal/compute/runtime/lifecycle_linux.go) 核实归属，[流](../../internal/compute/runtime/stream_linux.go) 提供 Logs、Exec，[文件](../../internal/compute/runtime/files_linux.go) 暂存只读副本并流式读取单文件输出。[预算](../../internal/compute/runtime/budget_linux.go) 串行预留输入与模型额度，重启重算，清理成功后释放。
- 实测 rootful Docker 29.1.3、Linux、ext4、4 KiB 页、cgroup v2、seccomp 与 AppArmor。受信 Python 镜像以 65532 运行，丢弃全部能力，禁提权、隔离网络。默认 1 核、1 GB、128 PID，部署上限默认 4 核、8 GB、512 PID，管理员可调，申请不得超限。只读根、工作区 64 MiB、临时与共享内存各 16 MiB、输出 64 MiB、日志两段各 1 MiB 轮转。详见[配置和限制](../../README.md#计算运行时)。
- [真实 Docker 套件](../../test/integration/compute/) 开启 race 后 22 项顶层测试通过。计算得 25，CPU 节流、内存 OOM、PID 拒绝、工作及临时目录、共享内存、输出写满与日志淘汰均有负载证据。取消和超时确认退出 137。Runtime 单测 4 项、Platform 集成 37 项、全仓回归、race 与 vet 通过。
- 三项初验阻塞已关闭。按完整 ID 找回改名容器，冲突或离线时拒绝清理。实测调整 Max 后逐项拒绝越界。暂存并发、降额、部分写入与失败回收通过。创建成功响应丢失后找回候选，未重放。管理进程崩溃后 Exec 可超过原期限，恢复方可显式停止。强杀被拒时返回 ErrUnknown，保留标记及结果。
- 未验证 Docker Daemon 或主机重启、断电、其他存储驱动、生产多租户和吞吐。暂存预算不含历史输出、镜像或日志物理开销。当时开放的同节点授权与保护现见[冻结交付](../adr/0013-frozen-delivery.md)，结果入库见[开放问题](OPEN-QUESTIONS.md)。

## 原基线验证信息

原基线各项运行验证结果均为**未确认**。[单元测试](../../test/unit/)涉及配置、发现超时和请求体边界。[认证](../../test/integration/platform/auth_test.go)和[项目](../../test/integration/platform/project_test.go)集成测试使用 [Mock OIDC](../../test/integration/platform/mock_oidc_test.go)，缺少两项连接配置时会跳过。见[测试说明](../../README.md#测试)。目录、测试函数和提交说明均不证明通过。
