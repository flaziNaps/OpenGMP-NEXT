# 领域术语

[索引](README.md) · [实现范围](STATUS.md) · [未决问题](OPEN-QUESTIONS.md)

“已确认”只指来源明确的含义。“规划”限定为产品或服务目标。“待确认”只登记原文用词，暂不定义。英文列提供检索词，接口字面值使用代码格式。

| 标准名称 | 英文名称及别名 | 定义 | 易混边界 | 状态 | 来源 |
| --- | --- | --- | --- | --- | --- |
| OpenGMP-Next | OpenGMP-NEXT、OpenGMP（检索词） | 面向地理建模的智能平台 | 单称 OpenGMP 时按上下文核对版本，与外部门户 OpenGMS 区分 | 已确认 | [项目总览](../../README.md)、[模块名](../../go.mod) |
| OpenGMS | OpenGMS Portal、门户 | 本平台接入的外部身份提供方 | 门户支持的登录方式不等同于平台已接入能力 | 已确认 | [接入参考](../reference/identity-integration.md)、[登录](../../接口文档.md#发起登录) |
| 平台服务 | Platform Service | 承载身份、项目、私有文件及规划中的模型与数据资产 | 当前实现范围见 STATUS | 已确认 | [服务表](../../README.md#项目架构与进度) |
| 任务服务 | Task Service | 负责工作流编排、调度和状态跟踪的规划服务 | 与计算执行区分 | 规划 | [服务表](../../README.md#项目架构与进度) |
| 计算服务 | Compute Service | 负责计算环境、执行节点和任务运行的规划服务 | 服务入口仍为空 | 规划 | [服务表](../../README.md#项目架构与进度) |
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

以下含义来自 [ADR-0008](../adr/0008-file-management.md)。数据库字段和状态约束见[迁移 000003](../../migrations/000003_create_files.up.sql)，后续模型见 [Q07、Q10](OPEN-QUESTIONS.md)。

| 术语 | 英文检索词 | 项目含义与边界 |
| --- | --- | --- |
| 文件标识 | File ID | 对外业务 UUID，与内部 Storage Key 独立，首期一一关联 |
| 文件所有权 | File Ownership | 归属于本地平台用户，独立于项目生命周期 |
| 文件引用 | File Reference | 科研资源使用文件的业务关系，引用不转移所有权。尚无对应关系表 |
| 文件生命周期 | File Lifecycle | 从登记上传到确认可用或失败，再从可用到删除的[状态转换](../adr/0008-file-management.md#q3-持久化文件状态机) |
| 上传待确认 | `UPLOADING` | 已登记，尚未确认成功或完成补偿，物理对象可能已发布 |
| 可用 | `READY` | 业务确认成功，可下载，满足未来引用的状态前提 |
| 上传失败 | `FAILED` | 必要补偿已完成，预留已释放 |
| 删除中 | `DELETING` | 删除意图已登记，尚未完成结算，新读取被拒绝 |
| 已删除 | `DELETED` | 物理删除与结算已确认，仅保留历史 |
| 用户文件配额 | Storage Quota | 限制单用户文件已用与预留之和，不代表磁盘可用空间 |
| 已用字节 | Used Bytes | READY 与 DELETING 的实际文件字节之和 |
| 预留字节 | Reserved Bytes | UPLOADING 占用的额度，含尚未完成补偿的部分 |
| 容量预留 | Quota Reservation | 写入前按上限原子占用额度，与登记同事务 |
| 容量结算 | Quota Settlement | 成功按实计入，失败补偿后退还预留，删除确认后扣减已用 |
| 项目逻辑数据容量 | Logical Data Capacity | 项目引用数据的计量，统计方式和默认限制待定 |
| 上传准入 | Upload Admission | 写入前检查大小、并发、磁盘余量和用户配额，超限不排队 |
| 补偿 | Compensation | 操作失败时清理本次对象并在确认后结算 |
| 一致性协调 | Reconciliation | 依据数据库状态核对待处理操作和计量，回滚未确认上传或继续删除 |
| 字节范围读取 | HTTP Range | 首期只响应单区间 GET，HEAD 忽略 Range |
