# PoC-01 第二轮开发自测 · 2026-12-23 UTC

## 环境与真实部署

沿用 [首轮](REPORT.md) 的 master 工作区、JDK、Gradle 缓存和 JAR。主仓库 HEAD 为 b2117eade41e8fe21ed35867b4be670f50021371，engine/conductor 为 v3.34.12 的 334a3e572848a5ff2ec8c14bb379030b902544cc。JAR SHA-256 为 6026bff9e37b5acea274077585dd26001a7dc41b36b2a528d2856dbd7bead969。Temurin 25.0.5.1+2，Go 1.27.4，官方 SDK v1.10.3。无上游改动。

系统查询 id flazi 和 getent group docker 均有 docker 组 111，当前宿主进程缺该补充组。沙箱内 sg 无法打开 audit 接口，宿主会话执行 sg docker -c 成功，主组临时为 111。未修改 Socket、组、安全策略或 sudo。Docker Server 29.1.3，Compose 2.40.3。两镜像均从官方仓库在线获取，linux/amd64，现场 docker image inspect 返回的 Image ID 与对应 RepoDigest 的 SHA-256 相同。

| 仓库及标签 | 实际版本 | ID 与仓库摘要的 SHA-256 |
| --- | --- | --- |
| docker.io/library/redis:8.2.5 | redis-server 8.2.5 | 510f41a055ce2b9fc08667e08f1fb91f12b1770a307206a88c149c2efb077a8e |
| docker.elastic.co/elasticsearch/elasticsearch:8.19.11 | 8.19.11，镜像内 JVM 25.0.1 | 16aad0c40d279838ace4bf50520bb7cef8deebec2ae38f11020cc756bef953e8 |

新建 opengmp-poc01 专属网络和两卷。首次启动 ES 拒绝 0444 密码文件，改为 0400 后启动成功。API、Redis、ES 分别绑定宿主回环 18080、16379、19200。Redis 开启 AOF、everysec、256 MiB、noeviction。JAR 首次启动 18.547 秒，日志确认 Redis Standalone、Redis 单机执行锁及 ES8。实际读到 p01.test.WORKFLOW 和 p01_queues.test.QUEUE.p01_mul.c 键、p01_workflow 别名和文档。ES 单节点副本未分配，索引 yellow，主分片可用。

首次命令会话结束后 JAR 随会话退出，后续预检失败，没有提交业务样本。保持宿主长会话重启 JAR 后读回原 a56a6775-70d4-4416-9bad-e181ae7f8084，状态 COMPLETED。单独计量的重启实验见下文。

## 负载与资源

20 个逻辑 CPU、31 GiB RAM。两个 Worker 各一个加法槽，连续提交一批 12 条独立请求，每条模拟 2 秒。两进程各执行 6 条，峰值 2，全部输出 15。scheduledTime 到 startTime 为 106 至 10045 ms，中位数 5072 ms。此差值包含排队等待。先后两次空闲采样相距 2.862 秒，负载区间从最后一次空闲采样到结束采样约 15.47 秒，中间采三次。

| 对象 | 空闲 | 负载与结束 |
| --- | --- | --- |
| JAR | CPU 24.1%，RSS 632100 KiB，堆已用 155905 KiB | CPU 35.7%，末次 RSS 683432 KiB，堆已用 214094 KiB |
| 两个 Worker 合计 | CPU 1.75%，RSS 32672 KiB | CPU 3.56%，末次 RSS 36748 KiB |
| Redis 容器 | CPU 1.78%，5.703 MiB | 三次 CPU 1.66%、1.86%、1.37%，末次 6.047 MiB |
| ES 容器 | CPU 1.10%，1.667 GiB | 三次 CPU 35.93%、13.40%、15.49%，末次 1.691 GiB |

进程 CPU 取 /proc 累计时钟差，100 ticks/s，100% 代表一个逻辑核。容器取 docker stats 瞬时值，JVM 堆取 jcmd。Redis AOF 从 364580 增至 566929 字节。ES 五个 p01 索引 store.size 从 462727 增至 1054258 字节，受刷新和段合并影响。指标不含完整卷与文件系统开销。空闲期仍有 JVM 预热、轮询及索引活动。短测无法给出生产 SLA。

## 基础链路与恢复

| 编号 | 批次或 ID | 实测 |
| --- | --- | --- |
| V2、V3 | vcore-20261223T090055-3406293 | 同一批两个进程共 20 次函数进入，分配 9 和 11。TestInline 7.04 秒通过，REST 三个对照均有 Redis 键、API 搜索和 ES 命中。 |
| V2、V6 | vload-20261223T090157-3410007 | 12 个独立工作流全成功，含采样约 24 秒。 |
| V4.1 | aa8262d6-82ad-4ed8-96b4-2908f2336f79 | JAR 从开始重启到查到完成 21.394 秒。 |
| V4.2 | c3938802-f9ce-4ccc-988e-92f66a5d9e83 | 专属 Redis 正常 restart，至查到完成 3.201 秒。 |
| V4.3 | b6949c63-f809-4968-a397-8f204c1e1250 | s2 失败一次，自动重试成功。 |
| V4.3 | e8dbbe03-6ae9-4b30-b0cd-9cfde0baaf4b | s2 失败两次至工作流 FAILED，撤销注入后 POST retry，第三次成功。 |

SDK 单步 a56a6775-70d4-4416-9bad-e181ae7f8084 为 15。A 流程 d0a12c70-2648-4c8a-94d9-c6dba845162e 为 30，B 流程 0b7ec4b4-4bb6-4334-bd0c-349d97db4c5d 为 25。输入换成 3 后，25574b36-b6b9-4f37-9157-16800c0d183b 为 16，0c9b596f-3296-4973-b44a-c8f94e50246f 为 11。各步按引用传值。

两次重启均停在 s1 已得 15、s2 已排队的状态，重启后读取原工作流，启动下游 Worker，得到 30。三步各进入一次，无新尝试。恢复时间含脚本轮询及后续计算。两次失败注入也均保留 s1，最终输出 30。显式 retry 的 s2 三个 taskId 前缀依次为 0b03324c、8ae9ad8d、0bd14f16，后两次 retriedTaskId 均指向前一次。未测整机断电。

首次 V4.4 实验中，ES 停止后 a5dfee0d-ed3d-4a3c-80b3-96529c392af1 按 ID 仍可读，搜索返回 500。提交 A 在 0.028571 秒后返回 500 和 retryable=true，错误中给出 37c5e080-07f9-4395-bbb7-7ecc5807506e。无函数进入，恢复后该 ID 返回 404，ES 命中 0，Redis 扫描未见对应键。已有基准 ID 可重新搜索。单次失败观察不能保证所有异常都能完整回滚。

## 长任务和故障语义

实验参数以 [定义](probe/probe.go) 和现场 SDK 读回为准。timeoutSeconds 180，短响应组 5 秒，其他组 120 秒，FIXED 重试 1 次、间隔 2 秒，zero 为 0 次。每次状态等待约 150 秒。缩时同步计算只用来验证时序。

- V5.1 对照 b88ac7fa-0d74-480e-a27c-f788517036d2 执行 2 秒后完成。9347fd13-c6fd-4c61-b181-c69c68a90936 的 two 在 09:03:28.950 进入 65 秒函数。one 在 09:03:36.315 以新 taskId 再次进入同一步并完成，两个函数重叠。原调用 09:04:34.010 上报也获 200，但原任务 5d1e1685 仍为 TIMED_OUT，最终采用 f63fc9e9。未观察到函数执行期间 SDK 自动发送进度更新。
- V5.2 c85cb5c4-a3e9-4ba1-a988-46e50666532d 返回 IN_PROGRESS，callbackAfterSeconds=8。约 8.52 秒后同一 taskId 4758ae42-96be-48a9-bf8d-c1ff2701a594 再次进入函数，poll 从 1 到 2，retry 均为 0，最后完成。回调会产生另一次函数调用，不能据此将它视为续租。
- V5.3 两个受害进程均在记录 enter 后被 KILL。05fd5f3c-8942-4b99-8bae-01ea525eca3b 零重试，在服务端开始后 5.036 秒 TIMED_OUT。e8c3b224-4143-4055-a0ec-661dc5f22a5f 有一次重试，约 7.31 秒后 replacement 收到新 ID，完成并上报。未验证外部副作用是否撤销。
- V5.4 7b346da6-179f-44b8-8f81-b22fad2f1866 在 09:05:02.016 进入 TERMINATED，s2 已 CANCELED，s3 未启动。原函数在 09:06:05.973 才退出，返回 30，迟到上报 HTTP 200，服务端保留 CANCELED 和空输出。终止未打断同步函数。
- V5.5 33884701-1659-4af5-a99b-dc63b7979a11 首次 POST 在转发前被拦截，10.06 秒后 SDK 第二次上报成功。b387175a-d51d-469d-a427-2bcd5d49e746 首次真实上游 200 被代理丢弃，服务端 endTime 在首次响应前，约 10.02 秒后 SDK 重报也得到 200，服务端记录任务已完成。各计算一次，均持久化 15。客户端故障使用回环代理返回 502。
- V5.6 两批普通 POST /workflow 携带内联定义，每批独立 correlationId。同键 RETURN_EXISTING 串行 3 次产生 3 个 ID，另一键并发 5 次产生 5 个 ID，单独不同键 1 个，无键 2 个。两批 22 次请求全部 200、22 个不同 ID、22 次函数进入。首次关联查询分别找到 9、11 条，后续均核对到全部 11 条。此路径不能依赖启动键去重，也不能用即时关联查询缺失来决定补提。

## ES 补测与全栈持久化

再次停 ES 前先让 0712ec06-5ad1-4509-b934-7da919d1a756 排队。停机时新提交仍 500，错误 ID 93c4e96a-fa79-4155-af70-7b2b10e14d2f 在恢复后查询为 404，索引零命中。原排队流程的 s2 在 09:06:38.313 被记录为 IN_PROGRESS，workerId=during，pollCount=1。引擎日志记录任务索引失败和推迟消息。10 次按秒查询及 ES 恢复初期都未看到函数进入。09:07:38.847 同一个 taskId fba0512e-261e-4223-a3c9-55b70be31c4b 以 pollCount=2、retryCount=0 首次进入函数。两次领取相隔约 60.53 秒。最终输出 30，ES 与按 ID 查询终态一致。观测到的 IN_PROGRESS 不能单独证明计算已经开始。

V1 共发起 59 次启动，成功返回 57 个不同 workflowId，另两次为停 ES 时的失败提交，不计入执行样本。函数进入 86 次，退出 84 次，差额为两次主动强杀。最终 55 个 COMPLETED、1 个预期 TIMED_OUT、1 个主动 TERMINATED。09:07:52.078 全部正常停止流程开始，09:07:56.142 开始保留卷启动，09:08:32.495 就绪，09:08:34.858 完成核对。重启前后逐 ID 比较 57 条记录的状态、结果、执行时间、步骤 ID、输入输出及尝试信息，差异为零，Redis 工作流键与 ES 工作流文档均为 57。最后已执行 ./lab stop，保留专属容器、两卷、网络、镜像和本地构建材料。无本次 Worker 或 JAR 在运行。

## 证据、改动与工程回归

- [事件](evidence/round2/events.jsonl) 按时间合并，同一流程的 enter 包含批次。对照 [工作流快照](evidence/round2/workflows.jsonl)、[启动键与响应](evidence/round2/starts.txt)、[资源原始采样](evidence/round2/load.txt)、[部署和日志摘录](evidence/round2/runtime.txt)。
- 宿主 poc/conductor/.local/v场景-20261223T09* 下保留 trace、请求体、SDK 与 Worker 日志、每次 ID 查询和 events.jsonl。两次 ES 批次分别为 090302、090630，启动键为 090627、090745。首轮与预检失败批次单独保留。第二轮 .local/round2 下有镜像日志、run、core、es2、keys2、keys-later、esfailed*、before.jsonl、after.jsonl、diff、restart、stopped 和工程检查日志。宿主原始目录不随 Git 分发。
- 修改 lab、compose.yaml、verify 和 [操作说明](README.md)。默认在线补齐固定版本，支持显式禁止拉取。修复密码挂载权限，增加进程 CPU 计量、ES 已排队流程故障实验和关联查询复核。知识库保持 Q06 待定。未修改正式代码、Go 依赖、上游源码或主项目 Compose。
- go build ./...、go vet ./...、专项标签 vet、scripts/test unit、go test ./...、go test -race ./...、默认集成测试 -count=1 -v 均退出 0。Go 全仓测试含缓存。默认既有集成顶层 30 个 PASS 和 98 个 SKIP，未配置业务数据库和 TEST_COMPUTE。真实 TestInline 由 verify core 带标签强制重跑。未执行 platform、compute、full、离线导入或上游全套测试。

## 建议

建议负责人评审后有条件进入 PoC-02，仅验证真实 Runner 接入。动态编排和步骤恢复已有证据，现有小样本不足以确认长期维护成本。若必须单靠该引擎实现启动去重、外部计算恰好一次或同步取消，当前实测不满足。优先复验普通启动同键多 ID、领取与函数进入差异、迟到更新 200、ES 故障期间的状态与恢复。下一阶段需明确业务执行标识、重复副作用约束、进度更新与取消责任，不能将本次函数试验外推到科研容器或门户。未实施补偿系统、独立验收、正式选型或后续阶段。
