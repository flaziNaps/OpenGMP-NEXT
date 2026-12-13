# 产品需求与工程实现

[返回索引](README.md) · [原始功能清单](../智能建模平台功能模块清单v0.1.md) · [架构记录](../adr/README.md)

基线 `94d1c9b`，按仓库可见范围静态核对。已实现表示列出的行为有实现代码，部分实现表示仅覆盖部分需求，仅有工程骨架表示只有空入口或占位，规划中表示清单有目标但未见对应能力，待确认表示范围仍未确定。优先级与删除线均不能单独证明交付。

## 按模块查

| 模块 | 状态 | 范围与实现依据 |
| --- | --- | --- |
| Platform 启动与配置 | 已实现 | [入口](../../cmd/platform/main.go)、[配置校验](../../internal/platform/config/config.go)、[健康检查](../../internal/platform/auth/handler.go) |
| Platform 身份与本地用户 | 已实现 | [OIDC、会话、注销和中间件](../../internal/platform/auth/)、[本地身份映射与状态](../../internal/platform/user/)。正式门户联调见 Q01 |
| Platform 私人项目 | 已实现 | [处理器](../../internal/platform/project/handler.go)、[存储](../../internal/platform/project/repository.go)支持项目元数据增删改查，见 ADR-0005、ADR-0006 |
| Platform 资产、模型、数据、案例、过程 | 仅有工程骨架 | [Platform](../../internal/platform/) 下 asset、model、data、cases、process 仅占位 |
| Task、Compute | 仅有工程骨架 | [Task](../../cmd/task/main.go)、[Compute](../../cmd/compute/main.go) 的 main 为空。编排和计算选型见 Q06 |

## 按产品编号查

下表每行对应原清单同编号条目。未见实现指在本基线的 [服务入口](../../cmd/) 和[内部模块](../../internal/)及仓库目录中未找到相关功能。后端元数据与页面能力分开判断。

| 功能编号 | 状态 | 已有依据与缺口 |
| --- | --- | --- |
| S01、S02 | 规划中 | 首页及建模中心页面未见实现 |
| S03 | 部分实现 | [项目接口](../../接口文档.md#项目管理)支持两类项目创建与查询，未见模式选择页面及进入空间的逻辑 |
| W01 | 部分实现 | 上述项目模块支持列表、详情、改名及软删除，未见工作台页面、归档和空间恢复 |
| X04 | 部分实现 | [认证中间件](../../internal/platform/auth/middleware.go)与项目所有权限制已存在，未见团队共享 |
| X05 | 部分实现 | [项目存储](../../internal/platform/project/repository.go)只体现私人项目数据隔离，不能据此认定计算任务隔离、限额或并发规模 |
| R01、R02、R03、R04、R05、R06、R07、R08 | 规划中 | 资源中心及环境接入，接口与接入范围见 Q07、Q09 |
| H01、H02、H03、H04、H05、H06、H07 | 规划中 | Harness 实际建模过程未见实现 |
| G01、G02、G03、G04、G05、G06、G07、G08、G09 | 规划中 | GEE 工作空间与工作流未见实现 |
| C01、C02 | 规划中 | 案例列表与详情仅有产品描述 |
| W02、W03、W04、W05、W06、W07 | 规划中 | 个人资产入口与管理，边界见 Q07 |
| W08 | 待确认 | 独立任务页待定，和 X02 的基础任务能力分开 |
| X01、X02、X03、X06、X07、X08、X09 | 规划中 | 文件、任务、模型绑定、计算环境、存储、缓存及大模型配置。方案与指标见 Q06 至 Q10 |
| X10 | 待确认 | 实时协同范围待定 |

## 已有验证信息

上述各项运行验证结果均为**未确认**。[单元测试](../../test/unit/)涉及配置、发现超时和请求体边界。[认证](../../test/integration/platform/auth_test.go)和[项目](../../test/integration/platform/project_test.go)集成测试使用 [Mock OIDC](../../test/integration/platform/mock_oidc_test.go)，缺少两项连接配置时会跳过。见[测试说明](../../README.md#测试)。目录、测试函数和提交说明均不证明通过。
