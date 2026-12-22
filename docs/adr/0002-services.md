# ADR-0002 Platform、Task 与 Compute 的职责

[决策索引](README.md) · Accepted（历史补录，基线 `94d1c9b`）

## 范围与决策

服务归属及项目元数据放置。

Platform 承载认证、建模项目、模型资源和数据资产，项目元数据留在 Platform。Task 负责工作流编排、调度与状态跟踪，Compute 负责计算环境、执行节点与任务运行。

## 影响与边界

职责表包含规划范围。原基线 Task 和 Compute 仅有骨架。命令入口仍为空，Compute 内部包现有[交付](0013-frozen-delivery.md)与 [Docker 运行时](0014-runtime-recovery.md)。Conductor OSS 仍是候选，见 [Q06](../knowledge/OPEN-QUESTIONS.md)。

## 书面依据

[服务职责表](../../README.md#项目架构与进度)、[项目元数据归属](../../AGENTS.md#repository-layout)。

原始决策理由、备选方案、讨论过程与批准日期未知。
