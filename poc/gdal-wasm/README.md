# PoC-02A · 单波段 DEM 坡度

本目录独立于 Go 服务。先看[自测结论](REPORT.md)、[预设判据](PLAN.md)和[原始记录](evidence/observations.jsonl)。唯一工具为 `terrain.slope` 实验版 0.1。平台侧固定算法，用户只选本地数据。没有上传接口或生产 Runner 调用。

## 快速复跑

工作目录为仓库的 `poc/gdal-wasm`。按 Ubuntu 24.04 amd64、Python 3.12、Node 26.15.0 / npm 12.2.3、Docker 29.1.3 编写。需要 Bash、curl、tar、xz、unzip、dpkg-deb、GNU time/coreutils、ldd、Go 模块缓存中的 `github.com/moby/profiles/seccomp@v0.3.0`，以及 Chromium、GDAL、GRASS 的系统库。宿主动态库包版本见 [host-packages.txt](evidence/host-packages.txt)。这份清单用于核对运行环境，勿在其他发行版照搬。要求本地 Linux Docker、cgroup v2、docker-default AppArmor、seccomp 及允许当前开发账号使用的 socket。缺 Go 缓存时可在仓库根按 go.sum 使用 `go mod download github.com/moby/profiles/seccomp@v0.3.0`。实验不安装系统软件。

建议使用独立工作副本，预留 25 GiB 磁盘、16 GiB 可用内存。每个阶段串行，不要并跑同一目录。仅 setup 下载公开包及数据，Docker 构建可能由守护进程拉取摘要锁定的 Python 基镜像。构建上下文仅包含临时组装的依赖和脚本。命令失败时先查日志，保留失败目录，用新 ID 另跑，不复用失败结果。

```bash
cd poc/gdal-wasm
./poc setup
./poc data
./poc host repeat
./poc docker repeat
./poc web repeat
./poc abi repeat
./poc gis repeat
./poc check repeat
```

- 已准备的本机跳过 setup 和 data。运行 ID 限字母、数字、下划线、连字符。本次为 `r02`，再次运行请改用 `repeat` 等新 ID。检查本次保留文件可直接运行 `./poc check r02`。它会重写运行目录的派生汇总，不改 Git 中的记录。
- 下载清单 [downloads.lock](downloads.lock) 含固定 URL 和 SHA-256。[ubuntu.sh](ubuntu.sh) 按 [ubuntu.lock](ubuntu.lock) 从 Ubuntu archive 取 deb、验 SHA-256、局部解包。Ubuntu 更新仓库可能移除旧修订，复跑时可将同哈希包放到 `.lab/debs/`。Python 安装按 [requirements.lock](requirements.lock) 只取二进制 wheel。Web 用 [package-lock.json](web/package-lock.json) 和 npm ci。所有 WASM、PROJ、浏览器、地图数据及缓存保留在本地，禁止使用外来编译缓存。
- [fixtures.py](fixtures.py) 校验源并一次生成 12 个输入，禁止覆盖现有 fixtures。以 [.lab/fixtures/manifest.json 的快照](evidence/summary.json) 为准。host 先预热 Wasmtime，再运行 Native 和 Linux WASI。只重跑其中一种可在 `source env.sh` 后调用 `python3 bench.py repeat native` 或 `python3 bench.py repeat wasi`，后者需要同 ID 的 Native 参考。Docker 与浏览器也用该参考。独立复核某路线可用 `source env.sh && python3 validate.py repeat web`。
- [bench.py](bench.py) 负责复制输入、校验元数据、控制超时、计量和保留结果。Linux 调用 [native.sh](native.sh) 或 [wasi.sh](wasi.sh)。[docker.sh](docker.sh) 从当前仓库提取只读 guard 和匹配版本的 seccomp 设置。运行 Docker 前须先完成 host，确保专属缓存确由本机锁定的 Wasmtime 生成。不要在其他 CPU 上盲用本机镜像。Docker CLI 失联时查对应 `.id`，核对完整 ID、镜像、标签、挂载和状态后再处理，勿按标签批量删除。
- 预期检查输出为五行 `18 PASS` 和一行 `controls PASS`，随后是汇总。默认 1 GB 冷 JIT、默认 M 输出和双向直接加载均为专项探测，失败原件保留。若 ABI 或默认限额结果随环境变化，需重新判断。检查器要求固定样本顺序和数量，空记录会失败。GIS 使用 [gis.sh](gis.sh) 创建临时 GRASS location，结果见运行目录 `grass.txt`。算法与编码均由 GDAL 完成。

## 手动尝试

运行 `./poc serve`，用同一台机器的浏览器打开 [本地页面](http://127.0.0.1:4173/)。只向回环提供生产构建白名单文件。无桌面的服务器可将工作副本和准备好的公开样本置于本机复跑。等待“已就绪”，再选择 `.lab/fixtures/S.tif`，点击“计算坡度”，分别下载 GeoTIFF 和 JSON。选择另一文件时旧链接应消失。用 L 开始计算后点击取消，再次选 S 时会重新载入本地静态资源。关闭页面并用 Ctrl+C 停服务。

要求固定的 North-up 投影米制 Float32 单波段、米制高程标记 `m`、无缩放、NoData −9999，边长 3 至 16384，浏览器文件上限 1150 MiB。不会猜测缺失单位。原始经纬度源应被拒绝。自动化由 [Playwright](web/test.mjs) 建临时服务及干净上下文，下载后使用 [独立校验器](validate.py) 全图比对。仅对自备公开夹具使用无头测试环境。

## 证据和清理

| 路径 | 内容 |
| --- | --- |
| [summary.json](evidence/summary.json) | 输入 SHA、网格、构建产物哈希、镜像 ID、首次与后续统计。版本和环境关联本次 [REPORT](REPORT.md) |
| [observations.jsonl](evidence/observations.jsonl) | 90 次矩阵和 14 次宿主或容器控制实验。每行由 `run_id/route` 定位到 `.lab/<run_id>/<route>/`。文件和日志名相对此路径，Web 的 exit=0 表示下载与验证流程成功 |
| [网络及恢复](evidence/network.json) · [GIS](evidence/grass.txt) · [人为破坏](evidence/negative.json) · [控制组复核](evidence/controls-check.json) | 浏览器请求、GRASS 导入、逐像元负例和截断文件复读 |
| [WASI 版本](evidence/wsmoke.log) · [冷算](evidence/wrun.log) · [早期 Docker OOM](evidence/first-docker.jsonl) · [镜像文件](evidence/image.sha256) | 冒烟和首次失败，镜像中相对 /opt 的关键文件 SHA-256 |
| [浏览器 ABI](evidence/abi.jsonl) · [Wasmtime ABI](evidence/emscripten.txt) | 双向直接交叉加载 |
| `.lab/r02/{native,web,wasi,docker,container}/S-0.tif` | 实际交付样本。web 同名 JSON 和 `offline.png`，其他目录有同名 log，容器有 id，宿主有 usage |
| `.lab/r02/{docker,container}/{default-M,cancel,cancel-XL}.tif` | 被截断及取消输出，禁止交付。冷 JIT 现场在 docker/cold* |
| `.lab/{dev,trial1,smoke,replay,chrome,cache,image.*,sys,py}` | 探针、早期失败、二次生成、浏览器、缓存、镜像上下文和局部依赖。构建日志为 `.lab/build3.log`，浏览器日志为 `.lab/r02-play.log` |

`./poc clean repeat` 只删除已汇总的指定复跑目录，确认无需该目录中的结果后使用。脚本不会清除输入、其他运行、Docker 镜像或缓存。完全回收时先确认专属容器均已移除，再对照本次 `.lab/<run_id>/image.id` 与 `docker image inspect`，仅对确认独占且无需留存的镜像用 `docker image rm --no-prune <完整镜像ID>`。确认资料已另存后可移除该工作副本内的 `.lab/`、`web/dist/`、`web/public/`、`web/node_modules/` 和 Python 缓存。禁止全局 prune。
