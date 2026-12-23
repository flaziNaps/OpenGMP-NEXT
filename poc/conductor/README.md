# PoC-01 复跑手册

本目录是独立实验，只处理合成数字。参阅[第二轮开发记录](ROUND2.md)和[首轮开发记录](REPORT.md)。正式 Task、Compute、Platform 均无需运行。所有命令使用 Bash。只在可信、单人操作的开发机执行，管理 API 没有鉴权，禁止代理到外网或转发端口。Redis 和 ES 只在专属网络及宿主回环上以明文传输，ES 用专属实例的 elastic 管理账户初始化索引与 ILM。不要接入共享实例。

## 准备

在含本次改动的工作树根目录执行。普通 Platform 开发可跳过整个流程。

```bash
git submodule update --init -- engine/conductor
git -C engine/conductor fetch origin tag v3.34.12
sha=334a3e572848a5ff2ec8c14bb379030b902544cc
test "$(git -C engine/conductor rev-parse 'v3.34.12^{commit}')" = "$sha"
test "$(git -C engine/conductor rev-parse HEAD)" = "$sha"
test "$(git rev-parse :engine/conductor)" = "$sha"
git -C engine/conductor status --short
export PATH=/usr/local/go/bin:$PATH
go version
go mod download github.com/conductor-sdk/conductor-go@v1.10.3
go build -o /dev/null ./poc/conductor
cd poc/conductor
test -e .env || cp .env.example .env
ss -lnt | grep -E ':(18080|16379|19200) ' || true
docker version
docker compose version
cat /proc/sys/vm/max_map_count
df -h .
```

需要 Linux、Go 1.27.4、JDK 25、Git、curl、jq、OpenSSL、awk、ps、ss、sha256sum、Docker Engine 和支持 `--wait` 的 Compose v2。需要本账户可用的 Docker socket。检查 ES 主机条件、可用内存和磁盘，遇到限制先找负责人，不修改系统参数。端口冲突时改本目录可信的 .env，只填三个不同的高位端口。避免同机多份工作树共享 Compose 项目名。后续升级须另行评审，在子模块 fetch 指定新 tag，核实 SHA 后用 checkout --detach，更新 build 校验与 gitlink，禁止 remote 跟随分支。

### 构建

在 poc/conductor 下将已校验 JDK 解压到 .local/jdk，或导出 JAVA_HOME 指向已有 JDK 25。首次构建需 Gradle 分发源、插件仓库、Maven Central 和 Go 模块源可达，后端构建与镜像交付分开。需要代理时通过个人环境设置 GRADLE_OPTS，勿把秘密写入命令或脚本。

```bash
export JAVA_HOME=${JAVA_HOME:-$PWD/.local/jdk}
"$JAVA_HOME/bin/java" -version
./build
sha256sum .local/server.jar
"$JAVA_HOME/bin/jar" tf .local/server.jar | grep -E 'conductor-(es8-persistence|redis-lock|redis-persistence)'
```

预期 .local/build.log 有 BUILD SUCCESSFUL。build 使用独立 GRADLE_USER_HOME 和上游 Wrapper，不运行上游测试或 UI 构建。缓存完整后可在同目录重跑下列命令验证离线编译。

```bash
export GRADLE_USER_HOME=$PWD/.local/gradle
(cd ../../engine/conductor && ./gradlew :conductor-server:bootJar -PindexingBackend=elasticsearch8 -Pversion=3.34.12 --no-daemon --offline --max-workers=6 --rerun-tasks)
```

### 在线镜像与可选离线交接

默认由 ./lab up 复用本机镜像，缺失时从 Docker Hub 官方 Redis 仓库和 Elastic 官方仓库拉取指定标签。也可预先执行以下命令。第二轮使用 linux/amd64。只在系统已授权、当前进程尚未刷新组时，可在终端临时用 sg docker -c 包裹命令，项目不切换用户组。

```bash
docker pull --platform linux/amd64 redis:8.2.5
docker pull --platform linux/amd64 docker.elastic.co/elasticsearch/elasticsearch:8.19.11
docker image inspect --format '{{.Os}}/{{.Architecture}} {{.Id}} {{json .RepoDigests}}' redis:8.2.5 docker.elastic.co/elasticsearch/elasticsearch:8.19.11
```

以下离线流程仅备将来使用，本轮未验证。离线启动用 `POC_PULL=never ./lab up`。

联网准备机在独立交付目录执行，替换目标 SSH 地址和目录。核实镜像仓库、签名或组织认可摘要，单独可信传递 SHA256SUMS。

```bash
set -e
redis=redis:8.2.5
es=docker.elastic.co/elasticsearch/elasticsearch:8.19.11
for img in "$redis" "$es"; do docker pull --platform linux/amd64 "$img"; done
docker image inspect --format '{{.Os}}/{{.Architecture}} {{.Id}} {{json .RepoTags}} {{json .RepoDigests}}' "$redis" "$es" | tee images.txt
docker save -o p01.tar "$redis" "$es"
sha256sum p01.tar images.txt >SHA256SUMS
scp p01.tar images.txt SHA256SUMS "$TARGET:$DEST/"
```

目标机在交付目录执行。先检查同名标签，如已有不同 ID 则停止，避免覆盖。load 后 RepoDigests 可能为空，保留两端记录。离线包留在仓库外。

```bash
sha256sum -c SHA256SUMS
docker image ls --no-trunc
# 确认无冲突后继续
docker load -i p01.tar
docker image inspect --format '{{.Os}}/{{.Architecture}} {{.Id}} {{json .RepoTags}} {{json .RepoDigests}}' redis:8.2.5 docker.elastic.co/elasticsearch/elasticsearch:8.19.11 | tee loaded.txt
diff <(awk '{print $1,$2}' images.txt) <(awk '{print $1,$2}' loaded.txt)
```

## 启停与后端核实

回到 poc/conductor。首次使用空卷，先核对项目和卷归属。不要删除或复用来源不明的同名资源。init 只执行一次，本次开发工作区已执行。ES 镜像只接受 0400 或 0600 的密码文件。现场宿主 UID 和容器 ES UID 均为 1000，使用 0400，其他 UID 先核对挂载可读性。秘密文件由 .local 的 0700 父目录保护，容器只读挂载，JAR 通过环境变量接收，不把密码放进参数。保留卷时同步保留这两个文件。

```bash
docker compose -p opengmp-poc01 ps -a
docker volume ls --filter label=com.docker.compose.project=opengmp-poc01
docker compose config -q
test -s .local/es-pass || ./lab init
./lab up
./lab status
grep -E 'redis_standalone|RedisLockConfiguration|ElasticSearchV8Configuration|Started Conductor' .local/server.log
./verify core
```

up 默认使用 --pull missing，等依赖健康后用外置 server.properties 启动 JAR。就绪检查最多轮询 120 次，每次 curl 最多 2 秒，间隔 1 秒。SDK 注册并读回五个 p01_ 定义，检查 Redis 键和 p01_workflow 别名。核对 Redis AOF everysec、256 MiB、noeviction、单实例锁日志及队列键。core 还核对 ID、搜索、ES 命中与 Redis 键。缺少任一证据时保留日志，不能推定实际后端正确。核对离线恢复可用同一 ID。

```bash
export BATCH=manual-$(date +%s)
./lab worker -id manual >.local/manual.log 2>&1 & w=$!
id=$(./lab submit A)
./lab get "$id" | jq '{status,output,tasks}'
# 等到 COMPLETED 且 value 为 30 后停止本终端启动的 Worker
kill -TERM "$w"
wait "$w"
./lab stop
./lab up
./lab get "$id"
./lab search "$id"
./lab index "$id"
./lab keys | grep -F "$id"
unset BATCH
```

## 实验

每次仅运行一个专项，不同时启动手工 Worker。每个命令创建 .local/v场景-UTC时间-PID，输出目录名。失败时先核对原批次是否仍有未完成任务。使用 ./lab get、./lab retry、./lab terminate 加原 ID 逐条处置已核实归属的实验。不要自动重提结果未知的请求。若 SDK 路径失败，可独立执行 ./lab def A、./lab submit A、./lab get 和手工 Worker 对照原始 REST 数据。

```bash
./verify core
./verify load
./verify jar
./verify redis
./verify retry
./verify es
./verify timing
./verify crash
./verify cancel
./verify report
./verify keys
```

| 命令 | 输入、动作与判读 |
| --- | --- |
| core | 两个进程不重启。带 poc01 标签的 TestInline 用 SDK 启动、查询，10 加 5 得 15，A 得 30，B 得 25，换输入 3 得 16 和 11。随后 REST 再跑前三项。比对各步 x 与前一步 value。 |
| load | 两进程各任务类型一槽。12 条独立加法，每条模拟 2 秒，逐条期望 15。比较 idle、load 三次采样、end、counts 和 concurrency。 |
| jar、redis | 只启动加法 Worker，等待 s1 完成且 s2 排队，停止 Worker。分别重启 JAR、正常 restart Redis，仍应读到 s1=15，再启动全量 Worker，核对结果 30 和 s1 只进一次。 |
| retry | s2 首次失败后自动重试。另一次持续失败至耗尽，撤掉故障后 POST retry。检查两次失败及 s1 次数，未调用从头 restart。 |
| es | 先验证基准 ID 有索引。另将 A 停在 s2 排队，再停 ES。启动下游 Worker 后查 ID、搜索、提交新的 A 并观察原排队任务推进，恢复后查索引与关联记录。关注超时后已受理、索引未补齐和空结果。 |
| timing | 短响应定义下 2 秒正常对照与 65 秒同步函数，观察另一槽是否进入。独立回调组返回 IN_PROGRESS 和 8 秒 callback，核对 poll、ID、进入间隔及 pending。 |
| crash | 看到 enter 后只对本次子进程发 KILL，换 Worker，比较 zero 与 slow。原进程退出不保证外部副作用回滚。 |
| cancel | A 的 s2 进入后 DELETE 终止，等函数退出和上报，再查终态及 s3 是否执行。 |
| report | 进程内回环代理在 POST /api/tasks 首次发送前失败，或读到上游 2xx 后丢掉响应，SDK 收到代理 502。对照 report、exit 和最终 ID 查询。2xx 不能单独证明持久化。 |
| keys | 普通 POST /workflow，RETURN_EXISTING，串行 3 次、另一键并发 5 次、不同键 1 次、无键 2 次，同一 correlationId。对照 requests、ids、counts、correlated 和 correlated-later。保留首次结果，最多再查 45 轮。 |

默认任务 retryCount=1，zero=0，FIXED 间隔 2 秒，timeoutSeconds=180，responseTimeoutSeconds=120，slow/zero 为 5。totalTimeoutSeconds 未设置，上游默认 0。除回调外 callback 为 0。SDK 每次轮询等待 1 秒，HTTP 超时 10 秒，空轮询间隔 200 毫秒。每个状态观察约 150 秒，单次 REST 最多 12 秒，提交 15 秒，索引最多 45 轮，允许扫描延迟。脚本退出码仅表示程序断言，需人工核对故障行为。强杀后如未恢复，检查状态再执行 ./lab deps start es 或 ./lab jar-start。

events.jsonl 由 Worker 同步追加，enter 为实际函数入口，exit 为返回，report 为上报尝试。按 workflowId 和 taskReferenceName 计数，区分 taskId、retriedTaskId、retry 与 poll。逐 ID 的 jsonl 记录引擎快照，trace 记录操作顺序和秒数，sdk.log 保留提交定义。REST 的 json、body、http 分别为请求、响应、HTTP 码和耗时。以进程累计 CPU 时间差除以墙钟时间、RSS KiB、jcmd 堆、docker stats、AOF 字节与 ES 索引字节比较资源。queueMs 为服务端 start 减 scheduled，含调度等待。concurrency 为进程事件合计，异常退出缺少 exit 时不可用。

## 停止与清理

```bash
./lab logs
./lab stop
docker compose -p opengmp-poc01 ps -a
docker volume inspect opengmp-poc01_redis opengmp-poc01_es --format '{{.Name}} {{json .Labels}}'
# 确认 p01.owner 等于当前目录，已留存证据并决定丢弃两卷时才执行
docker compose -p opengmp-poc01 down --volumes
```

默认 stop 保留卷。JAR 核对 PID、启动时间和绝对路径。容器日志每个最多 3×10 MiB，JAR 按 10 MiB 滚动并保留 3 份压缩日志，启动器输出见 .local/launcher.log。专项启动前检查 ES 存储，小于 1 GiB 才继续。按短测批次管理磁盘，运行前后用 ./lab sample、du -sh .local 和 df -h 检查增长。卷没有文件系统硬配额，避免长期运行，按批次归档脱敏证据后清理。不要分享原始秘密、运行目录、请求头或全量环境。常见错误包括 Docker socket 权限、镜像标签缺失、ES 启动内存不足、旧卷密码不匹配和端口占用。保留原卷并查明原因，禁止清库、全局 prune 或绕过认证。
