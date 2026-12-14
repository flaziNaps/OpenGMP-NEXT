# 产品需求与工程实现

[返回索引](README.md) · [原始功能清单](../智能建模平台功能模块清单v0.1.md) · [架构记录](../adr/README.md)

原基线 `94d1c9b`，按仓库可见范围静态核对。Storage 及关联产品条目另按下述 03-A 工作区核对。已实现表示列出的行为有实现代码，部分实现表示仅覆盖部分需求，仅有工程骨架表示只有空入口或占位，规划中表示清单有目标但未见对应能力，待确认表示范围仍未确定。优先级与删除线均不能单独证明交付。

## 按模块查

| 模块 | 状态 | 范围与实现依据 |
| --- | --- | --- |
| Platform 启动与配置 | 已实现 | [入口](../../cmd/platform/main.go)、[配置校验](../../internal/platform/config/config.go)、[健康检查](../../internal/platform/auth/handler.go) |
| Platform 身份与本地用户 | 已实现 | [OIDC、会话、注销和中间件](../../internal/platform/auth/)、[本地身份映射与状态](../../internal/platform/user/)。正式门户联调见 Q01 |
| Platform 私人项目 | 已实现 | [处理器](../../internal/platform/project/handler.go)、[存储](../../internal/platform/project/repository.go)支持项目元数据增删改查，见 ADR-0005、ADR-0006 |
| Platform 物理文件存储 | 已实现 | [Storage Module](#storage-module) 提供独立的 Linux 本地对象操作，尚未接入 Platform 启动流程或 HTTP 文件接口 |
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
| W02、W03、W05、W06、W07 | 规划中 | 个人资产入口与管理，边界见 Q07 |
| W04、X01 | 规划中 | 仅有底层对象读写。尚无 HTTP 上传下载、项目文件导入与数据清单、个人数据管理、预览和引用，范围见 Q07 |
| W08 | 待确认 | 独立任务页待定，和 X02 的基础任务能力分开 |
| X02、X03、X09 | 规划中 | 任务、模型绑定及大模型配置。方案与指标见 Q06 至 Q10 |
| X06 | 规划中 | 单根目录独占不限定服务部署拓扑，尚未实现分布式计算或跨节点文件访问 |
| X07 | 部分实现 | 已有本地流式 I/O 和持久化机制，缺少数据展示、业务配额及容量与性能验收 |
| X08 | 规划中 | 物理对象可保存，镜像复用、缓存管理、中间结果与运行结果持久化尚未实现 |
| X10 | 待确认 | 实时协同范围待定 |

## Storage Module

03-A 核对范围为 `master` 的 `a32ab2b` 加未提交的 [go.mod](../../go.mod)、[Storage 源码](../../internal/platform/storage/)和[测试](../../test/unit/storage/)。[ADR-0007](../adr/0007-file-storage.md) 记录决策，下列为该工作区的实现与验证。

- [接口与错误](../../internal/platform/storage/storage.go)要求调用方生成规范 UUIDv4，删除后也应避免复用。[对象操作](../../internal/platform/storage/object_linux.go)提供流式写入与读取、大小查询和幂等删除。写入计算字节数与 SHA-256，查询不重算摘要。
- 写入先同步并关闭临时文件，再用 `renameat2(RENAME_NOREPLACE)` 发布并同步正式目录和临时目录。`Put` 返回非空 `Result.Key` 表示已发布，即使同时报错。正式目录同步失败返回 `ErrUncertain`，删除也可能出现此错误。发布后仅有 `ErrCleanup` 表示正式目录已同步，临时目录同步失败。详见[开发报告第 5 节](../../开发报告.md#5-故障语义与补偿)。
- [NewLocal 与 Close](../../internal/platform/storage/local_linux.go)管理根目录独占、路径和权限检查、启动恢复及关闭。实例内可并发读写，发布与删除的提交阶段串行。写入中止时尝试清理，独占启动时只清理自身命名的临时项。没有正式对象自动回收、业务授权或数据库协调，见 [Q10](OPEN-QUESTIONS.md#q10-文件与运行存储设计)。
- 运行账号须独占可信的 Linux 本地目录，根和内部目录权限为 `0700`。依赖可用的 procfs、`openat2`、目录协作锁、禁止覆盖的重命名、目录同步及设备正确执行刷新。不能让多个活跃实例共管同一根目录。[其他后端、CAS 与水平扩展](../adr/0007-file-storage.md#未来发展目标)仍属规划。

### Storage 验证

03-A-K 在上述工作区用 Go 1.27.4（linux/amd64）复跑 `go test -count=1 -v -coverpkg=./internal/platform/storage ./test/unit/storage`。10 项全部通过，Storage 语句覆盖率 85.3%。覆盖[生命周期、路径安全与中止清理](../../test/unit/storage/storage_linux_test.go)、[同键竞争、未完成写入不可见与关闭等待](../../test/unit/storage/concurrency_linux_test.go)、[跨进程独占、强制终止恢复与目录同步故障](../../test/unit/storage/process_linux_test.go)和[流式校验](../../test/unit/storage/stream_linux_test.go)。

[03-A 开发报告第 7 节](../../开发报告.md#7-测试结果)另记录 Linux/ext4 上的重复测试、竞态检测及 `go vet` 通过，11 项集成测试因未配置数据库和 Redis 而跳过。800 MiB 单次流式往返不能确定 X07 的 800 MB 限制，也不能作为生产性能验收。上述额外检查本轮未复跑。

进程终止恢复仅验证进程级故障。真实断电、磁盘写满、设备故障、文件关闭失败、发布临界点取消、多种文件系统及长期容量与性能仍待验证。

## 已有验证信息

原基线各项运行验证结果均为**未确认**。[单元测试](../../test/unit/)涉及配置、发现超时和请求体边界。[认证](../../test/integration/platform/auth_test.go)和[项目](../../test/integration/platform/project_test.go)集成测试使用 [Mock OIDC](../../test/integration/platform/mock_oidc_test.go)，缺少两项连接配置时会跳过。见[测试说明](../../README.md#测试)。目录、测试函数和提交说明均不证明通过。
