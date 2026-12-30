# OpenGMP-Next 项目知识索引

Git 仓库是主要事实来源。先确定任务和版本，再选一条路径，只读相关行或章节。可用 [project-knowledge](../../.agents/skills/project-knowledge/SKILL.md) 或直接按本页导航。

## 知识地图与读取顺序

先读 [最新受验基线与限制](STATUS.md#当前基线与既有独立复验记录) 和[当前实现入口](STATUS.md#当前实现入口)。项目与个人资产以 [ADR-0012](../adr/0012-platform-assets.md) 为准，计算占用过渡条款已由 [ADR-0013](../adr/0013-frozen-delivery.md) 替代。历史见[第一批初验](STATUS.md#第一批独立验收)和 [File 专项复验](STATUS.md#file-专项复验)。

| 任务 | 先读 | 需要细节时再查 |
| --- | --- | --- |
| 了解项目与本地环境 | [项目总览](../../README.md) | [Go 模块](../../go.mod)、[本地基础设施](../../compose.yaml) |
| 需求分析、追问 | [术语与别名](GLOSSARY.md) → [功能清单](../智能建模平台功能模块清单v0.1.md)相关编号 | [实现状态](STATUS.md) → [未决问题](OPEN-QUESTIONS.md) |
| 架构与服务归属 | [ADR 索引](../adr/README.md)中对应记录 | [工程约束](../../AGENTS.md)、[服务入口](../../cmd/) |
| 身份与项目接口 | [中文接口说明](../../接口文档.md)对应章节 → [OpenAPI](../../api/openapi/platform-auth.yaml)对应路径 | [Platform 实现](../../internal/platform/)、[门户参考](../reference/identity-integration.md)（仅外部能力） |
| 物理文件存储 | [ADR-0007](../adr/0007-file-storage.md) → [Storage 实现与验证](STATUS.md#storage-module) | [术语](GLOSSARY.md#文件存储)、[Q10 未决范围](OPEN-QUESTIONS.md#q10-文件与运行存储设计)、[未来发展目标](../adr/0007-file-storage.md#未来发展目标) |
| 中断上传与部署核查 | [恢复原则](../adr/0012-platform-assets.md#中断上传的归属与清理) → [部署和备份](../../README.md#文件恢复与门户暂断) | [发布及回滚](../../internal/platform/storage/object_linux.go)、[独立测试](../../test/integration/platform/file_review_linux_test.go)、[管理接口](../../接口文档.md#管理员单项恢复) |
| 私有文件与容量 | [ADR-0008](../adr/0008-file-management.md) → [状态机与容量术语](GLOSSARY.md#文件管理) → [现行规则](../adr/0012-platform-assets.md) | [文件 API](../../接口文档.md#私有文件)、[OpenAPI](../../api/openapi/platform-auth.yaml)、[File](../../internal/platform/file/)、[Storage 接口](../../internal/platform/storage/storage.go) |
| Data 领域设计 | [ADR-0009](../adr/0009-data-management.md) → [术语](GLOSSARY.md#科研数据集) | [Q07 个人资产](OPEN-QUESTIONS.md#q07-个人科研资产管理范围)、[Q10 运行存储](OPEN-QUESTIONS.md#q10-文件与运行存储设计) |
| 数据集与项目引用接口 | [中文契约](../../接口文档.md#科研数据集) → [OpenAPI](../../api/openapi/platform-auth.yaml) | [Data 路由](../../internal/platform/data/handler.go)、[参数](../../internal/platform/data/validation.go) |
| 生命周期与引用保护 | [资产与项目](../adr/0012-platform-assets.md#资产与项目) → [交付与源文件](../adr/0013-frozen-delivery.md) | [Data 写入](../../internal/platform/data/writes.go)、[File 删除](../../internal/platform/file/repository.go)、[Project 删除](../../internal/platform/project/repository.go) |
| 项目逻辑容量与数量限制 | [现行统计](../../接口文档.md#项目引用与容量) → [配置](../../internal/platform/config/data.go) | [准入](../../internal/platform/data/service.go)、[聚合](../../internal/platform/data/repository.go)、[并发测试](../../test/integration/platform/data_concurrency_test.go) |
| Data 实现与验证 | [现状](STATUS.md#platform-资产) → [03-C 历史](STATUS.md#data-module) → [源码](../../internal/platform/data/) → [迁移](../../migrations/000004_create_datasets.up.sql) | [单元](../../test/unit/data/)、[集成](../../test/integration/platform/data_test.go)、[未来目标](../adr/0009-data-management.md#未来发展目标) |
| 私有模型与项目版本引用 | [ADR-0010](../adr/0010-model-management.md) → [术语](GLOSSARY.md#私有模型) → [当前边界](STATUS.md#platform-资产) | [接口](../../接口文档.md#私有模型)、[OpenAPI](../../api/openapi/platform-auth.yaml)、[迁移](../../migrations/000005_create_models.up.sql)、[延期目标](../adr/0010-model-management.md#未来发展目标) |
| 同节点 Data Access | [冻结与删除保护](../adr/0013-frozen-delivery.md) → [调用链](STATUS.md#data-access) → [协议](../../api/openapi/internal-access.yaml) | [中文契约](../../接口文档.md#同节点内部数据交付)、[部署](../../README.md#同节点数据交付部署)、[预算与清理](../../README.md#交付预算与历史清理) |
| 单节点 Compute Runtime | [运行边界](../adr/0011-compute-runtime.md) → [安全恢复](../adr/0014-runtime-recovery.md) → [实现与测试](STATUS.md#compute-runtime) | [配置](../../README.md#计算运行时)、[重连与回收](../../README.md#重连与回收)、[05-A 历史](STATUS.md#runtime-module) |
| 数据库初始化与升级 | [选择来源](../../README.md#数据库初始化与升级) → [切换与回退](../../README.md#离线切换与回退) | [脚本](../../scripts/migrate)、[结构检查](../../migrations/baseline/check.sql)、[交付基线](../../migrations/baseline/delivery.sql) |
| 测试与恢复演练 | [模式及依赖](../../README.md#测试) → [恢复专项](../../README.md#数据库恢复专项) | [测试脚本](../../scripts/test)、[恢复脚本](../../scripts/test-delivery-restore) |
| 人工与智能体建模、Engine | [ADR-0015 协同边界](../adr/0015-agent-modeling.md) → [两类工作流术语](GLOSSARY.md#科研建模与计算工作流) | [项目类型](../adr/0006-project-types.md)、[独立建模与 Web、Studio](OPEN-QUESTIONS.md#平台级待评审方向)、[Q28 协同](OPEN-QUESTIONS.md#科研建模与计算资源评审) |
| 论文模型接入与科研复现 | [真实部署与重算目标](PAPER-MODELS.md) → [候选论文及材料](PAPER-MODELS.md#候选案例) | [现有资源限制](STATUS.md#资源配置与执行边界)、[Q15–Q28 待评审事项](OPEN-QUESTIONS.md#科研建模与计算资源评审) |
| 工作流逻辑计算空间与按需分配 | [ADR-0016 长期原则与候选策略](../adr/0016-workflow-resources.md) → [编排与调度职责](../adr/0016-workflow-resources.md#逻辑职责) | [服务分工](../adr/0002-services.md)、[Q06 实验结论与冻结范围](OPEN-QUESTIONS.md#工作流与执行q06)、[Conductor PoC-01 与 GDAL PoC-02A 状态](STATUS.md#按模块查) |
| 数据关系与实现核对 | [来源分支](../../scripts/migrate) → [迁移](../../migrations/) → 对应模块的 repository | [单元测试](../../test/unit/)、[HTTP 集成测试](../../test/integration/platform/)中的预期行为 |
| 开发与评审 | [AGENTS.md](../../AGENTS.md) → [规范索引](../standards/index.md) | [风格](../standards/guide.md)、[Go 风格决策](../standards/decisions.md)、[最佳实践](../standards/best-practices.md)、[评审](../standards/eng-practices/review/index.md) |

用功能编号跨文档定位，用 ADR 编号查约束，用模块路径核实实现。例如查 W01 时，先区分“科研项目”和“建模空间”，再读 STATUS 的 W01、ADR-0005 和 ADR-0006，最后按需查 `internal/platform/project/`。基础能力无产品编号时按模块查，勿自造产品 ID。

## 追溯与冲突

- 在仓库根目录用 `git rev-parse HEAD` 和 `git status --short` 区分提交与工作区。用 `git log -p -- 接口文档.md` 追踪变更，用 `git show 94d1c9b:README.md` 查历史基线。引用写明版本、路径和章节、编号或符号，未提交内容注明“工作区”。
- 网页端有仓库读取权限时指定分支或提交和本索引。否则提供同版本的索引及相关文件，注明版本与未提交差异。缺少原文时标注未核实，不能假定链接已读取。
- 产品清单说明规划，已接受 ADR 和工程约束说明决策，接口文档与 OpenAPI 说明契约，代码及迁移说明实际实现。验证结论需同版本运行证据。冲突时并列记录来源、版本、影响和待确认点，关联 OPEN-QUESTIONS，避免用单方覆盖另一方。

## 更新规则

用户确认后，需求改原清单，术语改 GLOSSARY，架构取舍按 ADR 流程记录，接口变更同步两份契约。实现变动更新 STATUS 的范围与依据。未定方案只登记为问题或提案，结论落地后在问题条目链接主来源。同步检查受影响的编号和链接，不复制整段契约、规范或配置，不写入敏感信息。
