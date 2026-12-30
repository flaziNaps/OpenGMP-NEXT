# 领域术语

[索引](README.md) · [实现范围](STATUS.md) · [未决问题](OPEN-QUESTIONS.md)

“已确认”只指来源明确的含义。“规划”限定为产品或服务目标。“待确认”只登记原文用词，暂不定义。英文列提供检索词，接口字面值使用代码格式。

| 标准名称 | 英文名称及别名 | 定义 | 易混边界 | 状态 | 来源 |
| --- | --- | --- | --- | --- | --- |
| OpenGMP-Next | OpenGMP-NEXT、OpenGMP（检索词） | 面向地理建模的智能平台 | 单称 OpenGMP 时按上下文核对版本，与外部门户 OpenGMS 区分 | 已确认 | [项目总览](../../README.md)、[模块名](../../go.mod) |
| OpenGMS | OpenGMS Portal、门户 | 本平台接入的外部身份提供方 | 门户支持的登录方式不等同于平台已接入能力 | 已确认 | [接入参考](../reference/identity-integration.md)、[登录](../../接口文档.md#发起登录) |
| 平台服务 | Platform Service | 承载身份、项目、私有文件、科研数据集及私有模型资源 | 当前实现范围见 STATUS | 已确认 | [服务表](../../README.md#项目架构与进度) |
| 任务服务 | Task Service | 负责工作流编排、调度和状态跟踪的规划服务 | 与计算执行区分 | 规划 | [服务表](../../README.md#项目架构与进度) |
| 计算服务 | Compute Service | 负责计算环境、执行节点和任务运行的规划服务 | 命令入口为空，内部包提供同节点交付与本地运行，无提交 API | 部分实现 | [服务表](../../README.md#项目架构与进度) |
| 外部身份 | External identity、门户身份 | 由 `issuer` 和 `subject` 共同标识的门户身份 | 邮箱和旧系统标识不作为该组合键 | 已确认 | [用户迁移](../../migrations/000001_create_users.up.sql) |
| 本地用户 | Local user、平台账号 | 由平台 UUID 标识，具有本地角色和状态 | 项目所有者引用该 UUID，与门户标识分开 | 已确认 | [用户迁移](../../migrations/000001_create_users.up.sql)、[项目迁移](../../migrations/000002_create_projects.up.sql) |
| 登录事务 | Login transaction、state 关联记录 | 绑定浏览器发起的一次登录过程 | 回调时一次性消费，与登录后的会话分开 | 已确认 | [授权回调](../../接口文档.md#授权回调) |
| 平台会话 | Session、本地会话 | 登录成功后用于识别当前用户的本地会话 | 平台注销只销毁本地会话 | 已确认 | [注销](../../接口文档.md#注销) |
| 科研项目 | Project、建模项目、私人项目 | 当前由本地用户拥有的建模项目元数据 | 创建记录不代表建模空间已就绪 | 已确认 | [项目管理](../../接口文档.md#项目管理) |
| 项目类型 | Project type、`type` | 创建时选定的建模路线标识 | 创建后不可修改，不代表执行引擎 | 已确认 | [项目契约](../../api/openapi/platform-auth.yaml) |
| Harness | Harness、`harness` | 基于智能体的科研建模路线 | 类型已定义，H01 至 H07 是规划 | 已确认 | [项目管理](../../接口文档.md#项目管理)、[功能清单](../智能建模平台功能模块清单v0.1.md) |
| GEE 混合工作流 | GEE、`gee` | GEE 风格的混合工作流路线 | 无需 Google Earth Engine 服务，与 Harness 独立 | 已确认 | [项目管理](../../接口文档.md#项目管理)、[S03](../智能建模平台功能模块清单v0.1.md) |
| 建模空间 | Modeling workspace、工作空间 | 规划中用户进入对应路线后开展建模的区域 | S03、W01 的进入与恢复能力不能由项目 UUID 推定 | 规划 | [S03、H01、G01、W01](../智能建模平台功能模块清单v0.1.md) |
| 软删除 | Soft delete、`deleted_at` | 保留项目记录并从有效项目中排除 | 不代表已提供归档或恢复 | 已确认 | [项目迁移](../../migrations/000002_create_projects.up.sql)、[项目管理](../../接口文档.md#项目管理) |
| 个人建模资产 | Personal assets、个人资产 | 包含用户所有的文件与个人数据 | 完整范围见 Q07 | 部分确认 | [W02 至 W07](../智能建模平台功能模块清单v0.1.md) |
| 运行任务 | Running task、任务 | 待确认 | 独立页面范围见 Q08 | 待确认 | [W08、X02](../智能建模平台功能模块清单v0.1.md) |

## 文件存储

| 标准名称 | 英文名称及别名 | 定义 | 易混边界 | 状态 | 来源 |
| --- | --- | --- | --- | --- | --- |
| 物理存储模块 | Storage Module | Platform 内部处理对象读写、检查、删除和临时区恢复的代码模块 | 无独立服务入口，不管理业务权限 | 已确认 | [ADR-0007](../adr/0007-file-storage.md) |
| 正式对象 | Storage Object、Immutable Object | 已发布、按标识定位的不可变对象 | 可明确删除，修改须创建新对象 | 已确认 | [ADR-0007 Q1](../adr/0007-file-storage.md#q1-不可变正式对象) |
| 存储标识 | Storage Key | 首期用 UUID 定位正式对象 | 独立于展示名、绝对路径和内容摘要，不能用作凭证 | 已确认 | [ADR-0007 Q3](../adr/0007-file-storage.md#q3-uuid-与独立的-sha-256) |
| 临时对象 | Temporary Object | Storage 写入期间尚未发布的数据 | 与计算临时文件区分 | 已确认 | [ADR-0007 Q5](../adr/0007-file-storage.md#q5-分层异常恢复) |
| 内容校验值 | SHA-256 Checksum、摘要 | 对对象内容独立计算的 SHA-256 值 | 首期不作为存储标识 | 已确认 | [ADR-0007 Q3](../adr/0007-file-storage.md#q3-uuid-与独立的-sha-256) |
| 原子发布 | Atomic Publication | 使完整对象一次性可见且不覆盖已有对象 | 可见时可能仍在等待同步 | 已确认 | [ADR-0007 Q2](../adr/0007-file-storage.md#q2-原子发布与持久化确认) |
| 持久性 | Durability | 在约定存储环境下，通过文件和必要目录同步确认写入可持久保存 | 发布后确认失败时，持久性仍可能未知 | 已确认 | [ADR-0007 Q2](../adr/0007-file-storage.md#q2-原子发布与持久化确认) |
| 文件管理模块 | File Module | 管理私有文件元信息、权限、容量并协调数据库与物理对象状态 | 数据集与项目引用留给 Data | 已确认 | [ADR-0008](../adr/0008-file-management.md) |
| 内容寻址存储 | Content-Addressable Storage、CAS | 通过内容哈希识别对象的存储方式 | 仅计算摘要不构成内容寻址或去重 | 规划 | [发展目标](../adr/0007-file-storage.md#未来发展目标) |

## 文件管理

以下含义来自 [ADR-0008](../adr/0008-file-management.md)。数据库字段和状态约束见[迁移 000003](../../migrations/000003_create_files.up.sql)，源文件保护见 [ADR-0013](../adr/0013-frozen-delivery.md)。

| 术语 | 英文检索词 | 项目含义与边界 |
| --- | --- | --- |
| 文件标识 | File ID | 对外业务 UUID，与内部 Storage Key 独立，首期一一关联 |
| 文件所有权 | File Ownership | 归属于本地平台用户，独立于项目生命周期 |
| 文件引用 | File Reference | 科研资源使用文件的业务关系，引用不转移所有权。数据集通过 dataset_files 关联文件 |
| 文件生命周期 | File Lifecycle | 从登记上传到确认可用或失败，再从可用到删除的[状态转换](../adr/0008-file-management.md#q3-持久化文件状态机) |
| 上传待确认 | `UPLOADING` | 已登记，尚未确认成功或完成补偿，物理对象可能已发布 |
| 发布归属凭据 | UploadSource、xattr | 现行 Linux 实现将 File UUID 与对象键绑定于同一 inode，供中断上传回滚时核验。不能作为读取授权或 READY 证明 |
| 独占清理 | Exclusive Cleanup | Storage 在独占根下清理并同步临时区。在线重试不能替代尚未确认的清理 |
| 隔离 | ErrUnverified | 未能确认上传对象归属或超出预留时保留原件、状态与计量，启动继续扫描其他记录。系统性故障另行处理 |
| 可用 | `READY` | 业务确认成功，可下载，满足数据集引用的状态前提 |
| 上传失败 | `FAILED` | 必要补偿已完成，预留已释放 |
| 删除中 | `DELETING` | 删除意图已登记，尚未完成结算，新读取被拒绝 |
| 已删除 | `DELETED` | 物理删除与结算已确认，仅保留历史 |
| 用户文件配额 | Storage Quota | 限制单用户文件已用与预留之和，不代表磁盘可用空间 |
| 已用字节 | Used Bytes | READY 与 DELETING 的实际文件字节之和 |
| 预留字节 | Reserved Bytes | UPLOADING 占用的额度，含尚未完成补偿的部分 |
| 容量预留 | Quota Reservation | 写入前按唯一必填的 X-File-Size 精确占用额度，允许零，与登记同事务 |
| 容量结算 | Quota Settlement | 成功按实计入，失败补偿后退还预留，删除确认后扣减已用 |
| 上传准入 | Upload Admission | 写入前检查大小、并发、磁盘余量和用户配额，超限不排队 |
| 补偿 | Compensation | 操作失败时清理本次对象并在确认后结算 |
| 一致性协调 | Reconciliation | 依据数据库状态核对待处理操作和计量，按[归属与清理原则](../adr/0012-platform-assets.md#中断上传的归属与清理)回滚或隔离未确认上传，继续已登记的删除 |
| 字节范围读取 | HTTP Range | 首期只响应单区间 GET，HEAD 忽略 Range |

## 科研数据集

领域含义见 [ADR-0009](../adr/0009-data-management.md)，关系与字段见[迁移 000004](../../migrations/000004_create_datasets.up.sql)、[读模型](../../internal/platform/data/repository.go)及[接口文档](../../接口文档.md#科研数据集)。

| 术语 | 英文检索词 | 项目含义与边界 |
| --- | --- | --- |
| 数据管理模块 | Data Module | Platform 内管理科研数据资产、项目引用和逻辑容量的模块 |
| 科研数据集 | Dataset | 可独立于项目存在的个人科研资产，包含元信息和至少一个文件引用 |
| 数据集标识 | Dataset ID | 数据集业务 UUID，区别于 File ID 和 Storage Key |
| 数据集所有权 | Dataset Ownership | 属于本地用户，项目引用不转移所有权 |
| 数据集文件关联 | Dataset-File Association | 本人 READY 文件与数据集之间的多对多关系，禁止重复，不复制对象 |
| 项目数据集引用 | Project-Dataset Reference | 同一所有者的有效项目与数据集间的多对多关系，项目通过它引用科研数据 |
| 文件组成 | Dataset Composition | 数据集关联的 File ID 集合 |
| 动态组成 | Dataset Membership | 项目引用与有效交付授权均允许换件。项目按当前组成统计，已签发清单不变 |
| 数据集元信息 | Dataset Metadata | 名称、描述、分类、标签、来源及链接、许可等。文件数和总字节由平台计算 |
| 项目逻辑数据容量 | Logical Data Capacity | 每个项目对所引全部数据集按唯一 File ID 累加实长，等长或同摘要的不同 ID 分计，独立于用户已用字节与物理磁盘占用 |
| 项目用量 | used_bytes | 仅统计所引数据集内本人 READY 文件，不含模型清单。引用数仍受限 |
| 引用保护 | Reference Protection | 项目引用阻止数据集删除，数据集关联阻止文件进入 DELETING，有效交付授权独立保护清单源文件 |
| 数据集软删除 | Dataset Soft Delete | 无项目引用时保留元信息并标记删除，同事务解除文件关联，保留文件和用户用量 |
| 数据集数量限制 | Dataset Count Limit | 每用户有效数据集默认最多 1000 个，另限每集文件数和每项目引用数，见[配置](../../internal/platform/config/data.go) |

## 私有模型

见 [ADR-0010](../adr/0010-model-management.md) 和[迁移 000005](../../migrations/000005_create_models.up.sql)。

| 术语 | 英文检索词 | 项目含义与边界 |
| --- | --- | --- |
| 模型 | Model | 用户独立拥有的科研计算资源。新增限 MANAGED。旧 EXTERNAL 本人只读，旧项目关系可重试和解除 |
| 模型版本 | Model Version | UUID 标识一条版本记录。label 是模型内自定义标识，external_version_id 是可选的外部版本绑定 |
| 私有版本发布 | DRAFT → PUBLISHED | 草稿通过完整性校验后冻结，可被项目引用。公开发布和运行就绪另行设计 |
| 文件清单 | Manifest、Link | 文件关联 ID 标识清单项，File ID 标识本人文件，path 是版本内逻辑路径，与物理存储路径无关 |
| 固定引用 | Project-Model Version | 项目绑定具体已发布版本 UUID，新增版本不会改变原引用 |

## 同节点交付

见 [ADR-0013](../adr/0013-frozen-delivery.md)、[交付表](../../migrations/baseline/delivery.sql)与[内部契约](../../接口文档.md#同节点内部数据交付)。

| 术语 | 含义与边界 |
| --- | --- |
| 资产引用 | 项目与数据集或具体版本的关系，不产生文件副本 |
| 冻结清单 access_entries | 签发时确定的 File ID、目标路径、大小和摘要，仍需逐份读取验证 |
| 交付授权 data_access | 有限期的源读取资格，独立于容器运行。关闭、撤销或到期阻止新读取，已准入流可完成 |
| 历史清理 Sweep | 删除满足保留期条件的授权和清单，对失效时点没有影响 |
| 清单逻辑字节 | 按目标副本累加实长，同一 File 多个目标分计，不含目录开销 |
| 只读副本 | Compute 独立验证、落盘并只读挂载的本地输入。授权失效不清除此副本 |

## 计算运行时

依据 [ADR-0011](../adr/0011-compute-runtime.md)、[ADR-0014](../adr/0014-runtime-recovery.md) 与[内部接口](../../internal/compute/runtime/runtime.go)。

| 术语 | 含义与边界 |
| --- | --- |
| 计算运行时 Runtime | Compute 内部管理执行环境的组件，单次执行不代表完整科研任务或建模过程 |
| Runtime Interface | Go 的 Runtime 接口，供可信上层组合镜像、容器、命令和运行文件操作 |
| Docker Runtime | 通过 Moby 客户端调用本机 Docker Engine 的 Linux 实现 |
| 受管理容器 | 由本实例创建、有本地记录和匹配引擎标识的容器 |
| 容器归属 | 实例与容器之间的管理关系，依赖引擎、目录身份、完整容器 ID、记录及标签，名称可变，不提供平台用户鉴权 |
| 容器生命周期 | 创建、启动、观察、停止或自然退出、删除。文件清理独立进行 |
| 容器主进程 | 容器启动时的 PID 1，其存活决定 Exec 的执行窗口，输出由 Logs 读取 |
| 命令执行 | 传入参数数组运行程序，分别观察输出、退出码与运行时错误 |
| Exec | 向运行中的容器附加命令，输出单独传递，异常中断会尝试终止整个容器 |
| 计算输入 | 可信调用方提供的数据和模型字节，暂存后只读挂载 |
| 暂存预算 Staging | 输入和模型共用预算，空文件计份数，子目录另计字节和实例条目。可用块和 inode 单独校验，见[预算](../../README.md#交付预算与历史清理) |
| 准备发布 Prepare | 暂存验证成功后原子发布正式运行目录。PreparedKeys 用于发现已发布但未交给创建的句柄 |
| 创建交接 creating | 本地已进入可能提交 Docker 创建的阶段，不能据此推断已创建或启动。与 Platform 授权无关 |
| 正式回收 Cleanup | 确认放弃准备或核实容器移除后，清理运行文件并结算预算。Remove 只移除容器，Close 释放管理权 |
| 计算输出 | 当前约定为一个预声明的可写结果文件，与标准输出分开 |
| 运行文件 | 某次执行的输入副本、临时文件和本地输出，保留周期各异 |
| 正式科研资产 | Platform 按所有权、配额及引用规则管理的文件、数据集和模型，本地输出不会自动入库 |
| 资源限制 | 对 CPU、内存、swap、PID、可写空间和日志等的执行约束，和用户资产配额分开 |
| 执行标记 ExecPending | Exec 进行中或终止尚未确认，需核实引擎状态，不能单凭标记推断进程仍在运行 |
| 计算运行时恢复 | 管理进程重建后重查原容器并继续管理，未包含任务重试、检查点续算或建模空间恢复 |

## 科研建模与计算工作流

下列术语用于[协同建模](../adr/0015-agent-modeling.md)、[逻辑计算空间](../adr/0016-workflow-resources.md)和[论文案例](PAPER-MODELS.md)的规划。实现范围见[当前基线](STATUS.md#当前实现入口)。

| 术语 | 英文检索词 | 项目含义与边界 |
| --- | --- | --- |
| 智能体工作流 | Agent workflow | 组织需求理解、推理、规划、工具选择、结果分析和动态决策的流程。一个节点可调用完整科研计算工作流 |
| 科研计算工作流 | Scientific computing workflow | 依据数据依赖推进科研计算步骤、追踪执行并交付结果的流程。可由人工或智能体发起 |
| 科研模型定义 | Scientific model definition | 平台可理解、验证并据以生成执行流程的建模表达。区别于现有私有模型的资源登记与文件清单 |
| 逻辑计算空间 | Logical compute space | 单次科研工作流运行中组织数据、模型、状态、结果和日志的独立范围。区别于用户建模空间、单容器工作目录和项目逻辑数据容量 |
| 逻辑计算资源池 | Logical compute resource pool | 统一描述可用计算资源的抽象，保留单机容量和设备边界 |
| 工作流编排 | Workflow orchestration | 根据依赖和执行状态确定下一步可执行的工作流节点 |
| 计算资源调度 | Compute resource scheduling | 将已具备执行条件的步骤与可承载它的执行节点及资源匹配。依赖就绪时仍可能需要等待资源 |
| 资源按需分配 | On-demand resource allocation | 按步骤的需求与允许范围分配资源，用完及时释放。科研数据和结果另有保留周期 |
| 模型推理 | Model inference | 使用已训练的模型权重对输入进行计算并生成预测，可使用作者提供的权重 |
| 模型训练 | Model training | 利用训练数据和学习过程拟合或更新模型参数。推理时调整输入或运行选项不代表训练 |
| 科研过程复现 | Research reproducibility | 按约定范围重建科研步骤、重新执行并核验产出，结论限于实际复现的环节 |
