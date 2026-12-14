# OpenGMP-Next 项目知识索引

Git 仓库是主要事实来源。先确定任务和版本，再选一条路径，只读相关行或章节。可用 [project-knowledge](../../.agents/skills/project-knowledge/SKILL.md) 或直接按本页导航。

## 知识地图与读取顺序

| 任务 | 先读 | 需要细节时再查 |
| --- | --- | --- |
| 了解项目与本地环境 | [项目总览](../../README.md) | [Go 模块](../../go.mod)、[本地基础设施](../../compose.yaml) |
| 需求分析、追问 | [术语与别名](GLOSSARY.md) → [功能清单](../智能建模平台功能模块清单v0.1.md)相关编号 | [实现状态](STATUS.md) → [未决问题](OPEN-QUESTIONS.md) |
| 架构与服务归属 | [ADR 索引](../adr/README.md)中对应记录 | [工程约束](../../AGENTS.md)、[服务入口](../../cmd/) |
| 身份与项目接口 | [中文接口说明](../../接口文档.md)对应章节 → [OpenAPI](../../api/openapi/platform-auth.yaml)对应路径 | [Platform 实现](../../internal/platform/)、[门户参考](../reference/identity-integration.md)（仅外部能力） |
| 物理文件存储 | [ADR-0007](../adr/0007-file-storage.md) → [Storage 实现与验证](STATUS.md#storage-module) | [术语](GLOSSARY.md#文件存储)、[Q10 未决范围](OPEN-QUESTIONS.md#q10-文件与运行存储设计)、[未来发展目标](../adr/0007-file-storage.md#未来发展目标) |
| 私有文件与容量 | [ADR-0008](../adr/0008-file-management.md) → [状态机与容量术语](GLOSSARY.md#文件管理) → [实现、迁移与测试](STATUS.md#file-module) | [文件 API](../../接口文档.md#私有文件)、[OpenAPI](../../api/openapi/platform-auth.yaml)、[File](../../internal/platform/file/)、[Storage 接口](../../internal/platform/storage/storage.go) |
| Data 开发前 | [Q07 个人资产](OPEN-QUESTIONS.md#q07-个人科研资产管理范围) → [Q10 引用与容量](OPEN-QUESTIONS.md#q10-文件与运行存储设计) | [W04、X01、X06 至 X08 进度](STATUS.md#按产品编号查)、[File 未来目标](../adr/0008-file-management.md#未来发展目标) |
| 数据关系与实现核对 | [编号迁移](../../migrations/) → 对应模块的 repository | [单元测试](../../test/unit/)、[HTTP 集成测试](../../test/integration/platform/)中的预期行为 |
| 开发与评审 | [AGENTS.md](../../AGENTS.md) → [规范索引](../standards/index.md) | [风格](../standards/guide.md)、[Go 风格决策](../standards/decisions.md)、[最佳实践](../standards/best-practices.md)、[评审](../standards/eng-practices/review/index.md) |

用功能编号跨文档定位，用 ADR 编号查约束，用模块路径核实实现。例如查 W01 时，先区分“科研项目”和“建模空间”，再读 STATUS 的 W01、ADR-0005 和 ADR-0006，最后按需查 `internal/platform/project/`。基础能力无产品编号时按模块查，勿自造产品 ID。

## 追溯与冲突

- 在仓库根目录用 `git rev-parse HEAD` 和 `git status --short` 区分提交与工作区。用 `git log -p -- 接口文档.md` 追踪变更，用 `git show 94d1c9b:README.md` 查历史基线。引用写明版本、路径和章节、编号或符号，未提交内容注明“工作区”。
- 网页端有仓库读取权限时指定分支或提交和本索引。否则提供同版本的索引及相关文件，注明版本与未提交差异。缺少原文时标注未核实，不能假定链接已读取。
- 产品清单说明规划，已接受 ADR 和工程约束说明决策，接口文档与 OpenAPI 说明契约，代码及迁移说明实际实现。验证结论需同版本运行证据。冲突时并列记录来源、版本、影响和待确认点，关联 OPEN-QUESTIONS，避免用单方覆盖另一方。

## 更新规则

用户确认后，需求改原清单，术语改 GLOSSARY，架构取舍按 ADR 流程记录，接口变更同步两份契约。实现变动更新 STATUS 的范围与依据。未定方案只登记为问题或提案，结论落地后在问题条目链接主来源。同步检查受影响的编号和链接，不复制整段契约、规范或配置，不写入敏感信息。
