# PoC-01 开发自测记录 · 2026-12-23 UTC

## 1. 结论

建议先补齐专属依赖和 Docker 访问条件，继续 PoC-01 专项复测，暂缓进入 PoC-02。已验证固定源码可重复编译，官方 SDK 能对 HTTP 替身领取任务、计算和重试上报。真实部署及核心链路尚无成功证据。环境阻塞不足以评价引擎能力，也没有依据切换候选。待负责人评审。

## 2. 基线与改动

开发机工作区 /home/flazi/work/OpenGMP-NEXT，master 与 origin/master 入场均为 b2117eade41e8fe21ed35867b4be670f50021371，origin 为 https://github.com/flaziNaps/OpenGMP-NEXT.git 。入场无暂存、未暂存、未跟踪文件或已有子模块，engine 目录空。采用部署章节的 engine/conductor 路径，未创建第二个 third_party 副本。只定向暂存 .gitmodules 和模式 160000 的 gitlink。未提交、未推送。

- 子模块 https://github.com/conductor-oss/conductor.git ，远端 v3.34.12、本地 tag、detached HEAD 和 gitlink 均为 334a3e572848a5ff2ec8c14bb379030b902544cc。上游工作树干净。settings.gradle、build.gradle、server/build.gradle、Wrapper 和 publish_build.yaml 表明 JDK 25，ES8 可显式选择，UI 独立构建，发布时覆盖 gradle.properties 的 3.34.0-SNAPSHOT。
- Temurin 25.0.5.1+2，JDK 包 SHA-256 为 760f91b22c3efc9bd1b64ff950598231be82928cc807e30691a0e7a2995a62c0。Gradle 9.8.2 分发包校验与 Wrapper 固定值 21bd5da2de49b642904077f38c0efdc7778e92b3ed0889392dca61b97e389607 一致。Spring Boot 4.1.1。构建提示弃用项，未运行上游测试。
- Go 1.27.4。github.com/conductor-sdk/conductor-go v1.10.3 模块源提交 ec377564163a72a9808bca57d6a40dd29f0e1cce。go.mod 增 1 个直接和 11 个间接要求，间接依赖 github.com/golang/protobuf 从 v1.5.0 选到 v1.5.2。go.sum 新增 463 行，tidy 无差异。模块图见 .local/sdk.graph。
- 主仓库另改 .gitignore、知识库 STATUS 与 OPEN-QUESTIONS，增加本目录构建、部署、Worker、工作流模板、实验脚本、文档及证据。测试见 [单元测试](../../test/unit/conductor/probe_test.go) 和 [真实专项](../../test/integration/conductor/conductor_test.go)。不改变业务接口和正式服务。依据 [Q06](../../docs/knowledge/OPEN-QUESTIONS.md#工作流与执行q06) 及 [ADR 索引](../../docs/adr/README.md) 的 0002、0006、0011 至 0014，冻结交付与 Runtime 恢复保留现状。
- Linux amd64，20 个可用逻辑 CPU，31 GiB RAM，入场可用约 28 GiB，磁盘可用 57 GiB，vm.max_map_count 为 1048576。Docker 客户端 29.1.3、Compose 2.40.3。入场和结束时三个预定端口均无监听。当前用户无 Docker socket 权限，无免密 sudo。未改变用户组、系统服务或全局参数。
- 本地保留 .env、.local 中的工具链、缓存、JAR、Worker、随机初始化文件、日志，以及上游忽略的构建目录。未启动任何容器，未创建卷、网络或修改共享数据。无本次 JAR 或 Worker 在运行。

## 3. 复现

按 [README](README.md) 依次初始化子模块、准备镜像、构建、启动、运行各专项并停止。现场已有首构 JAR 和初始化文件，具备 Docker 权限和离线镜像后可从 poc/conductor 运行下列命令。

```bash
export PATH=/usr/local/go/bin:$PATH
export JAVA_HOME=$PWD/.local/jdk
./lab up
./lab status
./verify core
```

可移交的脱敏材料为 [构建与失败日志摘录](evidence/development.txt) 和 [SDK 替身事件](evidence/sdk-fixture.jsonl)。开发机完整日志在 .local/build-first.log、rebuild.log、deploy.log、smoke/server.log、inline-blocked.log、existing.log 和 check-*.log。不要复制整个 .local。

## 4. 测试矩阵

真实服务端样本数 0，无真实 workflowId、taskId、索引延迟或恢复时间。下表阻塞均源于 Docker API 拒绝访问，镜像由负责人另行准备。Redis 8.2.5 与 ES 8.19.11 仅为配置目标，未验证可用性、维护状态、image ID、架构、摘要、包校验、导入导出或运行版本。

### 正常链路

| 编号 | 预期与样本 | 所见与状态 |
| --- | --- | --- |
| V1 构建 | 2 次、每次 116 个任务 | 通过。初次 4 分 51 秒，缓存离线强制重编译 36 秒。两次均为 3.34.12。JAR 内有 redis-persistence、redis-lock、es8-persistence。 |
| V1 运行 | 干净启动、持卷重启，API 读写、队列、锁、索引可核对 | 阻塞。Compose 解析成功。缺依赖负向试启动确认 18080、Redis AUTH 及 127.0.0.1:16379、ES8 BASIC 配置生效。es8IndexDAO 初始化连接被拒，日志出现启动失败，进程由 18 秒 timeout 收尾，退出 124。未证明成功建锁、读写或持久化。 |
| V2 | 单步 15，两个进程分发 12 项 | 部分。真实 SDK 对替身的单步结果 15。实际服务端注册、领取与分配阻塞。 |
| V3 | SDK 五组依次 15、30、25、16、11，REST 三组交叉验证 | 阻塞。jq 已生成并核对步骤引用。专项直接启动 TestInline 在 POST /api/workflow 连接拒绝，0.01 秒失败。未生成流程。 |

首构 SHA-256 为 `6026bff9e37b5acea274077585dd26001a7dc41b36b2a528d2856dbd7bead969`。重编译为 `4a1ba3a6d9a1db57f402905e534a2ccbfb5b80a6eef379115e42fcafea95dfa8`。逐项比较 637 个解压条目，仅 META-INF/build-info.properties 内容不同，差异是 build.time。未实现字节级复现。

### 故障与资源

| 编号 | 复跑入口与判据 | 实测 |
| --- | --- | --- |
| V4.1 | jar 检查排队点与前序次数 | 阻塞 |
| V4.2 | redis 正常重启检查 AOF 与排队恢复 | 阻塞，不能外推断电 |
| V4.3 | retry 验证自动重试及耗尽后原 ID 恢复 | 阻塞 |
| V4.4 | es 区分读取、搜索、提交、推进及补索引 | 阻塞，缺依赖启动失败不能替代运行中故障 |
| V5.1 | timing 比较 2 秒与 65 秒，响应期限 5 秒 | 阻塞 |
| V5.2 | timing 观察 8 秒回调与再次领取 | 仅函数分支单测通过，服务端阻塞 |
| V5.3 | crash 对照零次、一次重试 | 阻塞 |
| V5.4 | cancel 核对迟到上报、后续步骤及函数退出 | 阻塞 |
| V5.5 | report 核对两类窗口 | SDK 替身对照通过，真实接收与存储阻塞。详见下文 |
| V5.6 | keys 串行、并发、不同键与无键对照 | 阻塞 |
| V6 | load 比较空闲、12 条任务、结束后，观察 JAR、Worker、容器及卷 | 阻塞，无法估算队列延迟、恢复耗时、资源成本或 SLA |

TestSDK 三个相互隔离的本地 HTTP 替身各返回一条固定 w/t 任务。每组函数只进入一次。正常组上报一次，0.01 秒。before 首次发送前拦截，第二次到达替身，10.01 秒。after 首次上游返回 200 后代理丢弃响应，替身又收到一次上报，10.01 秒。三组共 3 次进入、3 次退出、5 次上报尝试。代理返回 502。不能从替身推断真实服务端收到后如何处理重复更新。

### 工程回归

Go 定向单元与竞态、go build ./...、go vet ./...、带 poc01 标签的专项 vet、scripts/test unit、go test ./...、go test -race ./... 均通过。宿主无 GCC，竞态使用隔离的 Zig 0.14.1 cc 和 CGO_ENABLED=1。专项竞态 11.033 秒。默认包发现 31 个包，子模块跟踪的 Go 文件为 0。默认既有集成测试另跑 -count=1 -v，顶层 PASS 30、SKIP 98，含跳过子用例的父测试。未设隔离数据库、Redis 和 TEST_COMPUTE，未跑 scripts/test platform、compute、full。未重开历史验收。真实专项缺前置时明确失败。Shell 语法、Compose 配置、gitlink、子模块和 Git 差异检查完成。

## 5. 风险与移交

以下为固定源码线索及复测建议，尚不能据此认定引擎存在缺陷。

- 配置层先测响应期限、扫描延迟、AOF everysec 和 ES 刷新。有限重试与较长超时均不能证明外部副作用只产生一次。
- 有限适配风险来自 SDK worker/task_runner.go 的 executeAndUpdateTask 和 updateTaskWithRetry。函数返回后才上报，失败后按 10、20、30 秒退避，替身实测覆盖第一次重试。后续 Runner 需核对逻辑步骤、实际执行和持久化结果，工作流取消不能证明外部进程已停止。
- 阻断下一阶段的重点是启动结果未知时能否安全重试、已完成步骤是否重复、索引故障后能否恢复。DeciderService 为重试生成新 ID 并保留旧 ID。WorkflowExecutorOps 对 IN_PROGRESS 调用 queueDAO.postpone。WorkflowServiceImpl 和 StartWorkflowInput 传入幂等字段，但普通 startWorkflow 的 ID 生成路径与显式 startWorkflowIdempotent 不同。不可将关联查询当成去重。需以真实故障样本判定是否构成重大障碍。

交由负责人评审。未作独立验收、正式选型或启动下一阶段。
