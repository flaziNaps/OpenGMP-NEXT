# ADR-0003 PostgreSQL 与 Redis 的职责

[决策索引](README.md) · Accepted（历史补录，基线 `94d1c9b`）

## 范围与决策

平台数据与登录会话的归属。

PostgreSQL 保存平台数据，Redis 管理平台会话。

## 影响与边界

当前用户及项目表落在 PostgreSQL，短期登录事务也使用 Redis。后者是实现现状。本记录不规定未来文件存储或 Redis 持久化策略。

## 书面依据

[架构说明](../../README.md#项目架构与进度)、[Platform 约束](../../AGENTS.md#platform-invariants)。实现参见[迁移](../../migrations/)和[会话](../../internal/platform/auth/session.go)。

原始决策理由、备选方案、讨论过程与批准日期未知。
