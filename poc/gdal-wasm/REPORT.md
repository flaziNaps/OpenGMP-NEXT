# PoC-02A 开发自测报告

2026-12-29 UTC，工作区运行 `r02`。[复跑与证据地图](README.md) · [预设判据](PLAN.md) · [汇总与 SHA-256](evidence/summary.json) · [逐次记录](evidence/observations.jsonl)

**建议保留 Web 本机计算，02B 服务端优先验证 Docker 内 Native GDAL。** 两项结论相互独立。现有 Runtime 默认资源下，先选真实 S 跑通受控链路。M 及以上须在准入前核算输出预算并完整解码验收。Docker WASI 作为有条件备选。当前只有开发自测，等待负责人安排独立验收及 02B 准入评审。

## 决策问题

| 问题 | 证据和判断 |
| --- | --- |
| 浏览器能否交付真实数值 GeoTIFF | 能。在干净的 Chrome Headless Shell 中，静态资源加载后切断该上下文的网络，再选此前没有加载的 DEM，成功下载 Float32 GeoTIFF 和 JSON。GRASS 可导入，真实 S 与 Native 有效像元逐个相同 |
| 最大实测适用规模 | 真实地形到 S，合成压力到 XL。XL 下载 21.54 s，浏览器 RSS 合计采样峰值 4.64 GiB。仅本机一次观察。优先提供 S/M 试用，L/XL 提醒内存开销，不能推断普通桌面、手机、Safari 或 Firefox 上限 |
| Linux WASI 是否可行 | 可行。Wasmtime 52.0.1 直接运行 WASI 0.3 component，四档正确。需要 GDAL 与 PROJ 数据和明确的冷编译预算 |
| Docker 内 Wasmtime 有何收益与代价 | 同一个组件在容器与宿主复用，文件预开放叠加容器限制。多出 JIT、宿主 ABI、缓存和依赖维护。1 GB 冷启动 OOM，2 GB 冷启动 S 用 33.07 s，预热后 S 首次 0.65 s |
| 相对 Native 的差异 | 浏览器与容器 Native 在四档上均为零数值差。WASI 最大绝对误差 0.00000763°。小图 Native 更快，XL 热态 WASI 单次略快。版本、宿主、页缓存和计时范围均有影响 |
| 能复用到哪一层 | 工具标识、参数含义、上游 GDAL 算法、夹具和验收器均可复用。Native 对照共用相同程序，两个 WASI 环境共用相同组件与启动脚本，Web 另用 JS 胶接与单独编译目标 |
| 02B 先做什么 | 优先按既有安全边界准入固定摘要的 Native 镜像，验证 Runner 真实交付、终止、结果完整性和清退。先解决下述两项会误交付的风险。若无法保证这两项，建议暂缓扩大接入 |
| Engine / Studio 可留什么 | 保留工具与算法版本分离、参数契约、主输出元数据、离线自测、导出文件校验和故障样本。尚无桌面实测，不确定 Engine 语言、桌面框架、包或正式二进制 |

## 基线与范围

入场 Git 根为 OpenGMP-NEXT，origin 为 [flaziNaps/OpenGMP-NEXT](https://github.com/flaziNaps/OpenGMP-NEXT)。本地 master、origin/master 及 ls-remote master 均为 `7afc3daccf1445f1b9f3a8b3c9f57d93d62869b5`。无未暂存、暂存、未跟踪文件或子模块改动。engine/conductor 为 `334a3e572848a5ff2ec8c14bb379030b902544cc`。PoC-01 工程基线 `8e42373e853746f9056e6e1fc9f5e009dd1ee4b2`。负责人在知识库基线之后确认接受 PASS WITH LIMITATIONS 并结束 01，批准 02 设计与 02A 实验。正常持卷重启不证明容灾，Conductor 仍为第一候选。

遵循[知识索引](../../docs/knowledge/README.md)、[Q06](../../docs/knowledge/OPEN-QUESTIONS.md#工作流与执行q06)、[ADR-0002](../../docs/adr/0002-services.md)、[0006](../../docs/adr/0006-project-types.md)、[0011](../../docs/adr/0011-compute-runtime.md)、[0013](../../docs/adr/0013-frozen-delivery.md) 和 [0014](../../docs/adr/0014-runtime-recovery.md)。变更限本目录及知识库 STATUS、OPEN-QUESTIONS。没有连接服务、业务库、存储根、Conductor、Worker 或 Runner，未更改正式配置和 Go 依赖，未作 ADR 决策。

Ubuntu 24.04.5 x86_64，Linux 6.8.0-151-generic，i7-12700，12 物理核 / 20 逻辑核，内存 31 GiB，入场可用约 28 GiB，磁盘 98 GiB、可用 46 GiB。会话 cgroup v2 的 memory.max、cpu.max、pids.max 无附加上限。Docker default 本地 socket，客户端及服务端 29.1.3，实际宿主账号已有 docker 组，无需 sg。沙箱内网络、回环和 Docker 受限，按授权在宿主执行相关命令。未调整权限或内核策略。无独立客户端设备。

入场 Python 3.12.3，Node 26.15.0，npm 12.2.3。PATH 无 GCC、Clang、GDAL、PROJ、Wasmtime、可用浏览器或桌面 GIS。使用锁定预构建包，无本机 C/C++ 编译。Python 验证栈 Rasterio 1.4.4（GDAL 3.10.3、PROJ 9.7.1）、NumPy 2.3.5、psutil 7.1.3，GRASS 8.3.2。前端 TypeScript 5.9.3、Vite 7.3.5、Playwright 1.61.1、Chrome Headless Shell 149.0.7827.55。Playwright 初次下载超时，改用 Google Chrome for Testing 同版分段获取，整包 MD5 与 Google 对象元数据吻合并固定 SHA-256。自动化用 Playwright 默认的无头启动设置，仅运行受控静态页面和公开样本。

## 分项结果

| 工作 | 状态 | 能力判断 |
| --- | --- | --- |
| A1 候选与冒烟 | PASS | 满足。两种预编译 WASM 实际可用。直接交换目标文件 FAIL，不满足 |
| A2 数据与 Native | PASS | 满足。真实地形、8 张理论图及压力图均可复现 |
| A3 Web | PASS | 受限。此无头 Chromium 可离线处理，用户设备与其他内核 BLOCKED，证据不足 |
| A4 Linux WASI | PASS | 受限。冷编译资源显著，宿主副本权限弱于只读挂载 |
| A5 Docker | PASS（预热矩阵），FAIL（1 GB 冷启动、默认 M 输出、L 即时中止） | 受限。两条容器路线皆有可靠 S 输出，需验收交付与取消。正式 Runner 接入 SKIP |
| A6 科学与性能 | PASS | 满足数值门槛。部分资源指标无法拆分，客户端推广证据不足 |

## 候选及可复用边界

- [GDAL](https://github.com/OSGeo/gdal) 的 [gdaldem](https://gdal.org/en/stable/programs/gdaldem.html) 和 [GDALDEMProcessing](https://gdal.org/en/stable/api/gdal_utils.html) 是算法入口。Native 来自 Ubuntu noble `3.8.4+dfsg-3ubuntu3`，PROJ 9.4.0，实查 GTiff 为 rw+vs。容器直接复制该程序及配套动态库。[gdal raster slope](https://gdal.org/en/stable/programs/gdal_raster_slope.html) 默认边缘处理不同，须指定 --no-edges。本实验全部显式 -s 1，避开新版自动比例，未使用百分比、-compute_edges 或重投影输出。
- [gdal3.js](https://github.com/bugra9/gdal3.js) 稳定版 2.8.1 的 src/allJsFunctions.js 没有 gdaldem，但公开 Module，产物导出 GDALDEMProcessing 及 OptionsNew/Free。实测 GDALOpenEx 限 GTiff，gdalinfo 返回波段和 WKT，再以 ccall 调 C API，关闭数据集并读回数值文件。包列 Emscripten 3.1.51、GDAL 3.8.4、PROJ 9.3.1，WASM 内有对应 GDAL 源版本，打包 proj.db 的 PROJ.VERSION 相符。与 Native 上游版本相同，发行版补丁和编译选项未经逐行比对。未测试 3.0 beta。
- [Crossbind GDAL](https://crossbind.dev/extensions/gdal/) 与[地形示例](https://crossbind.dev/examples/gdal-terrain/)仅作线索。[配方](https://github.com/crossbind/crossbind/tree/main/extensions/gdal)及 standalone-wasi 均固定 npm 2.0.0-beta.94。实装 dist/sbom.cdx.json 指向 GDAL 3.13.4 源码包，源 SHA-256 为 `5322358853bffd5d62f1123cfffb54197cfef71fb750fc5b5d549ad795f005ca`，PROJ 9.9.1。单线程 wasm32-wasip3，BUILD_APPS=ON，组件导入 wasi:cli 等 @0.3.0 接口。包未提供可核验的 gitHead，不推定精确源码提交。没有为另一个 Web 配方自建编译链。
- 实物路径为 dist/gdal.wasm 和 dist/data/{gdal,proj}。gdaldem.mjs 交给 crossbind-start.mjs 以 --argv0 gdaldem 调 Wasmtime，还会开放当前目录、网络并传递部分环境。实际 [wasi.sh](wasi.sh) 直接调用 [Wasmtime 52.0.1](https://github.com/bytecodealliance/wasmtime/releases/tag/v52.0.1)，显式 -S p3=y、禁 TCP/UDP、DNS 及继承网络，只预开 /inputs、/outputs、/gdal、/proj，设置 GDAL_DATA 和 PROJ_DATA。无 Node 及 Native 回退。--version 打印版本及用法后退出 1，实际坡度冒烟退出 0。[CLI 说明](https://docs.wasmtime.dev/cli-options.html)与[实测记录](evidence/wrun.log)。
- Web WASM 28,219,835 B，SHA-256 前缀 `350eec4ce9ae`，另有 11,595,145 B 数据及 191,138 B 胶接。WASI 61,759,852 B，前缀 `d828634b41ba`。同文件在宿主及容器中随相同版本 Wasmtime 运行，构建时核验[哈希](evidence/image.sha256)。浏览器 core 模块有 330 个导入，交给 Wasmtime 报缺少 `a::a`。反向交叉加载时 Chromium 期望版本字节 01 00 00 00，遇到 component 的 0d 00 01 00。[双向](evidence/abi.jsonl)[证据](evidence/emscripten.txt)限定于直接加载。
- 许可证按上游包核对。GDAL、PROJ 为宽松许可，gdal3.js 为 LGPL-2.1-or-later，Crossbind 配方 MIT，独立组件另含 LGPL、libtiff、Apache 等多种条款，详见下载后的 LICENSE、dist/THIRD-PARTY-LICENSES.md 与 SBOM。Wasmtime 为 Apache-2.0 WITH LLVM-exception，GRASS 为 GPL，Vite 为 MIT，TS 与 Playwright 为 Apache-2.0。Chrome for Testing 与各系统库沿用上游许可。未分发代码包、镜像、地图或浏览器，后续发布前仍需核对源码提供、再链接、通知及第三方再分发要求。此处未做供应链签名或法律审查。

## 数据和科学验证

[Copernicus DEM GLO-30 Public](https://registry.opendata.aws/copernicus-dem/) 的 [N37 W120 COG](https://copernicus-dem-30m.s3.amazonaws.com/Copernicus_DSM_COG_10_N37_00_W120_00_DEM/Copernicus_DSM_COG_10_N37_00_W120_00_DEM.tif)，美国加州 Yosemite 一带。该产品是 DSM，包含植被和建筑物。AWS 对象最后修改于 2022-05-09，未给 version-id 或确切发布批次。以对象名、日期与 SHA-256 固定快照。原始 3600²、41,541,372 B、DEFLATE、单波段 Float32、EPSG:4326、1 角秒、PixelIsPoint、无 NoData 标记。地表高程按产品为米，[垂直基准 EGM2008](https://documentation.dataspace.copernicus.eu/APIs/SentinelHub/Data/DEM.html)，文件本身没有波段单位或垂直 CRS，未作高程改正。原始文件 SHA-256 为 `0ef5f2cd935b20dac2bbe96e0402e1e9fc67a631b2efb9c82493e42c133fab84`。

按[产品页和署名要求](https://dataspace.copernicus.eu/explore-data/data-collections/copernicus-contributing-missions/collections-description/COP-DEM)与[公开许可](https://documentation.dataspace.copernicus.eu/APIs/SentinelHub/Data/DEM/resources/license/License-COPDEM-30.pdf)，派生结果保留以下署名。

> produced using Copernicus WorldDEM-30 © DLR e.V. 2010-2014 and © Airbus Defence and Space GmbH 2014-2018 provided under COPERNICUS by the European Union and ESA; all rights reserved.

`./poc data` 仅在基线外执行一次 Rasterio reproject，双线性、目标 UTM 11N / EPSG:32611、30 m，西南 (255000, 4164280)，东北 (285720, 4195000)，目标 NoData −9999。S 的 SHA-256 为 `2d26ba0ea1f2d02f94d631fa7bc58bf4a95402c005fffeff079d327baf4a66ef`。原始瓦片不足以覆盖更大档位，M/L/XL 用 PCG64 默认生成器、种子 20261229、正弦起伏加高斯扰动及间隔空洞。压力图坐标仅供网格核验，不代表相应地面。所有输入和输出无压缩，实际大小不同。

| 标识 | 边长 | 原始像元 | 输入 B | 输出 B | 有效 / NoData |
| --- | ---: | ---: | ---: | ---: | ---: |
| S 真实 | 1024 | 4 MiB | 4,197,858 | 4,197,754 | 1,044,484 / 4,092 |
| M 合成 | 4096 | 64 MiB | 67,133,922 | 67,133,818 | 16,738,880 / 38,336 |
| L 合成 | 8192 | 256 MiB | 268,485,090 | 268,484,986 | 66,988,239 / 120,625 |
| XL 合成 | 16384 | 1 GiB | 1,073,873,378 | 1,073,873,274 | 268,018,403 / 417,053 |

**第一层，独立理论。** 先验 Native，随后各路线对照 Native 和理论。17² 小图以首像元中心为原点，x 向东、y 向北，z=100+ax+by，步长 10 m，矩形扩展为 10×20 m。对全部有效中心用 `degrees(atan(hypot(a,b)))` 断言。每 10 m 上升 0、1、5、10、20 m 的显示值依次为 0、5.710593、26.565051、45、63.434949°。north 向北上升 5 m。双向 (0.5,1) 预期 48.189685°。从零计数，(2,2) 可手查，(0,8) 必须无效，hole 的 (8,8) 与 (7,7) 均无效，(6,6) 有效。普通平面 225 有效、64 无效，空洞图 216 有效、73 无效。Native、Web 和容器 Native 理论最大误差 8.554e−7°，两个 WASI 环境 2.960e−6°，全部通过。

**第二层，实际交付文件。** [validate.py](validate.py) 用独立进程和另一版 GDAL 解码，每块 128 行，按输入加一圈像元重建无效邻域，并比较参考掩膜。校验尺寸、类型、单波段、NoData、方向、范围和仿射参数，按 Rasterio CRS 语义比较。仿射和四界绝对容差 1e−8 m（步长项 m/像元），相对容差 0，仅吸收 double 舍入。没有插值对齐。共同有效区 float64 累积，要求非空且全部有限、0 至 90°，max ≤ 1e−4° 且 RMSE ≤ 1e−5°。全部矩阵掩膜差、异常值、超限数及超限比例为 0。Native 的真实及压力图以结构和掩膜验证，误差项留空，未宣称每个真实像元有独立真值。

| 与 Native 相比 | S 最大 / RMSE | M 最大 / RMSE | L 最大 / RMSE | XL 最大 / RMSE |
| --- | --- | --- | --- | --- |
| Web、容器 Native | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| Linux 和容器 WASI，单位 10⁻⁶° | 7.629 / 1.476 | 5.722 / 0.802 | 5.722 / 0.801 | 5.722 / 0.802 |

WASI 的真实 S 平均绝对误差为 9.683e−7°，最大差在行 1 列 876，46.2068328857° 对 46.2068252563°。每次 MAE、最差位置和两侧值见 [observations](evidence/observations.jsonl)。[负例](evidence/negative.json)在不同副本上验证加 1° 产生一个超限、角点改为有效产生一个掩膜差、沿 x 平移半像元触发变换拒绝，NaN 和全无效也均拒绝。

**第三层，GIS 互操作。** [GRASS 无头记录](evidence/grass.txt)由 r.in.gdal 实际导入原料 S 和五个首轮结果，g.proj、g.region、r.info、r.univar 和 r.what 核对。六图范围和 30 m 分辨率一致。输入 590.6287 至 3374.688 m，所有输出 FCELL、0 至 81.94875°、4092 个空值。(255015,4194985) 输入 2000.09 m、输出 NULL，(270375,4179625) 输入 1209.917 m、输出 11.92274°。另有两个样点。导入依赖 GDAL，只证明互操作性。未做 QGIS 人工检查。

## 时间、资源和网络

全部下表单元均为 PASS，已加载、运算、关闭或下载并通过科学对照。每格先列秒数，再列该档观测最高内存 MiB。S/M 为首次 → 后三次中位数 [范围]，L/XL 单次。Linux WASI 和 Docker WASI 均已预热编译缓存。容器 M 以上按文件上调本次实验的 fsize，XL 未经过正式暂存。详见下节的默认配置失败记录。

| 路线与内存口径 | S 真实 | M 合成 | L 合成 | XL 合成 |
| --- | --- | --- | --- | --- |
| Native RSS | 0.062 → 0.060 [0.057–0.060] / 56.4 | 0.437 → 0.415 [0.410–0.438] / 112.3 | 1.491 / 116.2 | 6.185 / 112.5 |
| Web 进程合计 RSS | 0.439 → 0.451 [0.314–0.793] / 644.9 | 2.498 → 2.402 [2.208–2.865] / 1097.9 | 6.603 / 1629.8 | 21.535 / 4753.3 |
| Linux WASI RSS | 0.325 → 0.314 [0.313–0.330] / 368.8 | 0.628 → 0.626 [0.625–0.635] / 368.8 | 1.549 / 368.8 | 5.214 / 368.8 |
| Docker WASI cgroup | 0.649 → 0.679 [0.630–0.696] / 300.0 | 1.017 → 1.030 [1.025–1.069] / 300.3 | 1.998 / 495.0 | 6.110 / 953.7 |
| Docker Native 对照 cgroup | 0.375 → 0.384 [0.335–0.401] / 9.3 | 0.743 → 0.774 [0.772–0.805] / 141.0 | 1.974 / 338.8 | 6.730 / 953.7 |

- 每次新进程或新容器，GDAL 单线程，RAYON_NUM_THREADS=1。宿主从启动到退出，GNU time 取 RSS 高水位和 CPU。容器从 create 到 wait 返回，含身份检查、启动与 guard，不含删除。两者不含输入暂存、摘要和事后校验。未强制 fsync 或清空 OS 缓存。开图、算法、编码、关闭和运行时加载合并计时。宿主未绑核，Docker 为 1 CPU。初次容器 Native 探针和部分宿主测量有时间重叠，非专用空载机。
- Docker 每约 50 ms 读 cgroup v2 memory.peak 和 cpu.stat，可能错过退出前最后增长，短进程尤甚。S 的 9.3 MiB 是观测下界，XL 两组均触及上限（含文件缓存）。停止命令阻塞期间采样暂停，强杀时的 CPU 与峰值不完整。GNU timeout 被强杀时仅测到包装进程，其 RSS 不代表子进程。CPU 秒和逐次读数见原始行。临时盘峰值、容器 tmpfs 高水位、独立 Worker RSS、JS 堆、Wasmtime 实际线性内存均 N/A。暂存只留一个输入和一个输出，XL 二者约 2 GiB，浏览器还可能有内部下载副本。输出目录没有多余 sidecar。
- Web 用同一页面和 Worker。生产构建含 tsc 0.58 s，Worker 初始化到可用 195.4 ms，含本地资源和实例化。表内为点击到 Playwright 保存 TIFF，含 UI 和 Blob 处理，不含选文件、截图、另存 JSON 及校验。首份 S 的打开、读取并计算编码、MEMFS 导出分别 23.1、289.7、1.3 ms，XL 为 15.9、17928.8、346.3 ms。读取在 GDAL 扫描时发生，无法拆出纯算法。每约 50 ms 通过 CDP 进程列表及 /proc 统计 RSS，可能重复计共享页。S 结束约 542–596 MiB，M 结束约 812–958 MiB，XL 后约 3764 MiB。非法输入和取消重建后约 743 MiB，未证明长期无泄漏。
- [Emscripten 文件系统](https://emscripten.org/docs/api_reference/Filesystem-API.html)中用 WORKERFS 只读挂载 File，未把全输入先发到服务端或复制到 WASM 堆。输出占用 MEMFS，readFile 整体复制，再转移 ArrayBuffer 建 Blob。WASM 容量观测恒为 512 MiB，不代表浏览器总占用。不依赖 SharedArrayBuffer 或跨源隔离。新选择撤销旧 URL，完成后关闭数据集、释放选项、卸载输入、删除输出。取消直接 terminate Worker，丢弃旧引用和下载链接。未实现算法内中断。
- [请求审计](evidence/network.json)首批 6 个回环静态 GET 后切断上下文，8 张理论图及 S/M/L/XL 的 18 次运行无新增请求，实际捕获 TIFF 与 JSON。随后恢复网络，测试坏文件、原始经纬度图、L 计算中取消和重新运行 S。其余 12 个请求也均为静态 GET，恢复输出与先前 S 相同。没有网络抓包或对其他内核作保证。初版自动化重复选择同一文件未触发 change 而超时，已改为先清空选择再重跑全组。

## 容器与 02B 边界

[Dockerfile](Dockerfile) 使用仓库[既有测试夹具](../../test/integration/compute/runtime_test.go)同摘要的 Docker Official Image Python 3.13.18。基镜像在本机已有，按 ID 检查其环境，配套 Ubuntu glibc 加载器、ldd 闭包与 GDAL、Wasmtime 均来自上文锁定环境。两个对照共用一个实验镜像，包含两套依赖、资源与预热缓存。最后一次构建脚本耗时 13.11 s，执行构建步骤时 --network=none。镜像 ID `sha256:54fa5ffd0e62c3b808a75d425b243505a7959dfdd60e0b42826f53375167916c`，Docker inspect Size 172,677,061 B，构建上下文约 368 MB。无 RepoDigest，未经正式供应链准入，不能推断精简镜像间的大小差。

| [Runtime v3](../../internal/compute/runtime/sandbox_linux.go) 对照项 | 本次执行与缺口 |
| --- | --- |
| 镜像和身份 | 本地完整 image ID，禁止运行时拉取，检查容器 ID 与 image，65532:65532，/workspace，主进程启动一次，禁健康检查。没有正式仓库摘要白名单、标记、根锁或准备记录 |
| 权限、网络、资源 | 只读根，cap-drop ALL、no-new-privileges、docker-default AppArmor、私有 IPC/cgroup、network none。取 Moby seccomp v0.3.0 default.json 移除 fallocate 和 io_uring_*，提取原 guard 以 /usr/local/bin/python3 -I -B -c 执行，实际通过检查。未声明与 Go 动态生成 profile 逐字节相同 |
| 输入与输出 | 独立副本只读非递归挂载 /inputs，前后核 SHA。唯一预声明可写 /outputs/slope.tif，绑定单文件，根目录不可写。没有开放宿主家目录、根或 socket。未接正式清单校验与暂存预算。XL 输入超过默认单文件 800,000,000 B |
| 可写空间与日志 | /workspace 64 MiB、/tmp 和 /dev/shm 各 16 MiB。前两者为 noexec、nosuid、nodev tmpfs，停止即丢弃。local 1 MiB × 2 不压缩，core=0。主输出软硬 fsize 相同，S 及小图 64 MiB，M/L/XL 用输入字节加 1 MiB 的实验规格。实际 Runtime 由部署配置决定输出上限，不能从单次 Spec 任意指定 |
| 计算与终止 | 1 CPU、128 PID、无额外 swap，1 GB 按页对齐至 999,997,440 B。冷启动另测 1,999,998,976 B。正常计算 300 s，Docker 控制命令各限 30 s，stop 宽限 2 s，wait、复核退出、按原 ID rm 并复查消失。未模拟守护进程失联、Crash、Exec、接管、并发槽或 20 s Retire 全部语义 |
| [Runner](../../internal/compute/access/runner.go) 交付和恢复 | 尚需可信调用方让 manifest → file → Prepare → finish 完成后由 Runner 计时创建、启动与等待。不可预填 Inputs。持久化非空 key，清退后 OpenResult、验证和保存，再显式 Cleanup。失联按 [ADR-0014](../../docs/adr/0014-runtime-recovery.md) 对账，不能靠重放或重复启动补救 |

### 失败与控制实验

1. **JIT 与缓存。** Linux 冷算 9×9 花 33.13 s、峰值 1,370,916 KiB，预热缓存约 48 MiB。第一个容器实验复制可执行文件后时间戳改变，且显式经动态加载器启动，缓存未见预期收益，34.86 s 退出 137、OOM，见[失败行](evidence/first-docker.jsonl)。复测同时保留原时间戳和直接入口，镜像内只读缓存可用。未单独鉴别两个变量。显式关闭缓存时 S 在 1 GB 下 32.46 s OOM，2 GB 下 33.07 s 成功，峰值 1,254,150,144 B，数值通过。必须固定 CPU 兼容性、运行时版本、缓存来源和回退预算。Linux 宿主 CLI 的预开放无逐目录只读标记，用 0555 目录与 0444 隔离副本、输出独立。GDAL/PROJ 资源目录仍受宿主同账号权限约束，不能当作强制只读沙箱。
2. **截断文件。** 两条容器路线均从 M 开始超过默认 64 MiB。默认 M 均写到 67,108,864 B，出现 `_tiffWriteProc: File too large.`，退出 0，独立复读均报 Read failed。默认预算下两条路线的最大完整实测为 S（WASI 必须热启动）。[控制组](evidence/controls-check.json)保留错误。不能以退出码、存在性或文件哈希代替完整解码。建议 02B 预估输出下界并在工具包装内检查 GDAL 错误、关闭和全部条带，再由可信侧核验后交付。
3. **取消和异常。** 四个非浏览器入口的坏文件均退出 1。Linux 的 50 ms 强制超时均退出 137，Native 留部分输出，WASI 未写出。两条容器路线均收到 stop，L 在宽限内跑完、返回 0，文件通过数值验证，取消意图仍应阻止交付。XL 均退出 137、非 OOM，Docker WASI 留 362,807,674 B，容器 Native 留 374,866,298 B。复读均无有效像元，禁止作为结果。初次脚本将 L 返回 0 判失败后停止，保留该记录，补跑另一组和更长 XL。未修改判据去接收取消产物。
4. **02B 建议。** Native 省去冷编译及缓存依赖，在小图、重复 S/M、API 和容器运维上风险更低。已有受限 Docker 对照支持优先验证，仍需正式可信镜像、输出检查包装、执行去重、取消优先和中断恢复。WASI 适合有独立组件复用需求且能验证预热缓存或额外冷启动预算时再评估。浏览器路线不承担服务端故障回退。不得绕开现有权限、隔离或镜像准入。

## 工程检查与交接

- PASS。按 SHA 锁到新目标目录安装 Python 依赖，按 45 个 Ubuntu 包摘要重解包。另建本地目录，用独立缓存重做数据和 host，输入清单与 36 个 Native/WASI 矩阵输出哈希均相同。npm ci 离线重装、TypeScript、Vite、生产站 Playwright、双向 ABI 探针、GRASS、Shell 语法、Python 编译、Node 语法及差异检查已执行。未在另一台空白主机从头安装。
- PASS。五条路线各 18 项，8 个理论样本加 10 次规模运行，另有 14 行进程与容器控制实验。全量复读及控制组复核通过。已知能力 FAIL 见上文。未将早期探针的资源数与 r02 混用。未测 L/XL 重复、真实大图、独立桌面、其他浏览器或多用户负载。
- SKIP。未改 Go、正式依赖、API、数据库或现有服务，不运行 Go build、vet、unit、全仓、race、业务数据库及旧 Docker 验收。没有重新验收历史工程。
- 已复核 dev 与 r02 标签下无实验容器，未发现本目录残留实验进程。保留忽略目录约 23 GiB，含复跑副本、失败原件、截图、缓存和日志，另保留本次本地构建镜像及中间层，未全局清理。早期镜像 ID 前缀为 9b0d3d36b3d9、d7d4eea1e9e6。重启和按运行清理见[操作手册](README.md)。
- 建议独立验收使用新的运行 ID，在真实客户端重复离线 S/M、取消恢复及下载检查，复核 1 GB 冷启动、M 截断和取消结果隔离，再评审 02B。未启动独立验收、02B 或正式选型，未提交、推送、开 PR 或发布制品。
