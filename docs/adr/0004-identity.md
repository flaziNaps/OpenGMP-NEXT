# ADR-0004 外部身份与本地用户映射

[决策索引](README.md) · Accepted（历史补录，基线 `94d1c9b`）

[ADR-0012](0012-platform-assets.md) 补充门户暂断与信任边界，原身份映射保持有效。

## 范围与决策

X04 的身份与所有者标识。

OpenGMS 身份映射至平台本地账号。用户迁移明确以 `issuer` 和 `subject` 联合确定外部身份，以本地 UUID 关联平台资源。

## 影响与边界

私人项目归属使用认证后的本地 UUID。门户资料与本地角色、状态分开维护。正式门户兼容性见 Q01。

## 书面依据

[认证与用户映射](../../README.md#项目架构与进度)、[所有权要求](../../AGENTS.md#platform-invariants)、[用户迁移的身份注释与唯一约束](../../migrations/000001_create_users.up.sql)。

原始决策理由、备选方案、讨论过程与批准日期未知。
