# OpenGMP-Next 架构决策记录

[知识索引](../knowledge/README.md) · [实现状态](../knowledge/STATUS.md) · [未决问题](../knowledge/OPEN-QUESTIONS.md)

ADR-0001 至 ADR-0006 历史补录的 Accepted 表示在 `94d1c9b` 已有明确书面约束，仅涵盖原文范围，不代表另有审批记录或已经验证。按各记录的相对路径在该提交查原文。当前实现与未来计划分开标注。

| 编号与主题 | 检索范围 |
| --- | --- |
| [ADR-0001 单 Go Module 与粗粒度微服务](0001-repository.md) | 仓库组织与服务粒度 |
| [ADR-0002 Platform、Task 与 Compute 的职责](0002-services.md) | 服务归属及项目元数据放置 |
| [ADR-0003 PostgreSQL 与 Redis 的职责](0003-storage.md) | 平台数据与登录会话的归属 |
| [ADR-0004 外部身份与本地用户映射](0004-identity.md) | X04 的身份与所有者标识 |
| [ADR-0005 私人项目所有权与软删除](0005-private-projects.md) | W01、X04 中现有私人项目访问范围 |
| [ADR-0006 Harness 与 GEE 的项目类型边界](0006-project-types.md) | S03 和 W01 中项目与建模空间的关系 |
| [ADR-0007 Platform 本地文件存储与恢复边界](0007-file-storage.md) | 不可变对象、原子发布与持久性、UUID 与 SHA-256、根目录独占、临时恢复及后续共享存储与去重 |
| [ADR-0008 Platform 私有文件管理与容量一致性](0008-file-management.md) | 用户所有与项目引用、状态机、配额预留与结算、上传准入、下载与删除、补偿及恢复 |
| [ADR-0009 Platform 科研数据集与项目数据引用管理](0009-data-management.md) | 个人数据集、文件组成、项目引用、逻辑容量与数量、删除保护及跨模块锁顺序 |
| [ADR-0010 Platform 私有模型、版本冻结与项目引用](0010-model-management.md) | 托管与外部来源、文件清单、发布、固定引用、删除保护与配额 |
| [ADR-0011 Compute 单节点计算运行时](0011-compute-runtime.md) | Docker、执行契约、隔离与限额、运行文件、归属与恢复 |
| [ADR-0012 Platform 私有资产、授权读取与本地可用性](0012-platform-assets.md) | 补充 0004、0007，明确[中断上传归属和清理](0012-platform-assets.md#中断上传的归属与清理)，部分替代 0008–0010 的上传预留、项目组成与容量、外部模型写入条款 |
| [ADR-0013 同节点冻结交付](0013-frozen-delivery.md) | 替代 0012 的过渡占用与执行许可，明确源文件保护 |
| [ADR-0014 单节点运行时安全恢复](0014-runtime-recovery.md) | 替代 0011 分类计数，补充准备发布、归属和回收 |
| [ADR-0015 人工与智能体协同建模](0015-agent-modeling.md) | 长期目标。共享科研模型表达、Engine、两类工作流的调用粒度与执行状态责任 |
| [ADR-0016 科研工作流逻辑计算空间与按需分配](0016-workflow-resources.md) | 长期原则。按运行组织、按步骤分配，区分编排、任务管理、资源调度和执行。策略与服务归属待评审 |

## 如何维护

新建记录沿用四位递增编号和简短英文文件名。记录状态、范围、决策、理由、备选方案、影响、书面来源与版本。未知项明确写未知。仅有实现细节时记入实现说明，未决问题留在问题表。

提案用 Proposed，明确确认后改 Accepted 并附确认来源，否决用 Rejected。替代既有决策时新增记录，仅整体失效时把旧记录标为 Superseded，部分替代时注明条款，双方互链，更新本索引和受影响的知识条目。Go 风格选择另见[编码规范](../standards/decisions.md)。
