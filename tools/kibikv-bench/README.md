# kibikv-bench — KibiKV 自研 Go 性能压测组件

`kibikv-bench` 是仓库内独立的 Go 语言性能压测模块（`tools/kibikv-bench`，零外部依赖，纯标准库实现），按 [`doc/validation/perf_harness_requirements_zh.md`](../../doc/validation/perf_harness_requirements_zh.md) 的全部验收口径设计，用于替代对 `valkey-benchmark` / `memtier_benchmark` 的依赖，并可直接交叉编译为静态单二进制传输到 Linux 真机运行。

工具用实际路由、物理键分布、错误、重复采样离散度、持久化状态和压测端 CPU 解释测量结果。操作步骤和三机清单见[压测与容量基线](../../site/content/docs/operations/benchmark.md)。

> 只在可丢弃的专用集群运行。保留旧命令的默认行为，预填充默认对目标主库执行 `FLUSHALL`，影响所有 DB。先跑 `--preflight` 核实目标。下方测量示例都显式关闭清库，仍会写入测试键。

---

## 1. 构建与交叉编译（传输到真机）

本模块为独立 `go.mod`，不改动主仓库产品代码与根 `go.mod`/`go.sum`，`CGO_ENABLED=0` 零依赖静态编译：

```bash
# 本地编译（宿主机架构）
make -C tools/kibikv-bench build
# -> tools/kibikv-bench/bin/kibikv-bench

# 在 macOS / 任意开发机上直接交叉编译 Linux 真机二进制
make -C tools/kibikv-bench build-linux-amd64
# -> tools/kibikv-bench/bin/linux-amd64/kibikv-bench

make -C tools/kibikv-bench build-linux-arm64
# -> tools/kibikv-bench/bin/linux-arm64/kibikv-bench

# 传输到目标机器即可直接运行（无需 Go/Python/valkey-benchmark 环境）
scp tools/kibikv-bench/bin/linux-amd64/kibikv-bench root@<ecs-ip>:/root/bin/kibikv-bench
```

运行自检与竞态测试：

```bash
make -C tools/kibikv-bench test
make -C tools/kibikv-bench race
make -C tools/kibikv-bench vet
```

---

构建时会在同一目录创建旧命令 `codis-bench` 的相对符号链接。运行 A/B 时，每个目录独立选择 `kibikv-*` 二进制，只有新文件不存在才尝试旧文件名。证据保留旧的摘要键，实际路径见各条目的 `path`。

## 2. 解决的已知缺陷（P-02 ~ P-05）

| 缺陷 | 根治机制 |
| --- | --- |
| **P-02** 占位符退化（`key:__rand_int__` 单键坍缩） | 确定性键名 `cb:000000000`..`cb:000999999`；预填充后核对各 master `DBSIZE` + `SLOTSINFO 0 1024` + `SCAN` 样本占位符校验；样本中统计全部 1024 个 KibiKV slot（CRC32 IEEE + `{tag}`）与分片占比，任一分片占比 < 期望值 50% 则样本自动作废。 |
| **P-03** 高噪声（20–40% 离散度） | 独立预热窗口（不计入统计）+ 默认 5 次重复采样 + 计算中位数/均值/min/max/stddev/相对离散/CV；`CV > --max-cv`（默认 5%）标记 `noisy` 并自动追加采样（`--max-extra-samples`），不产出误导结论。 |
| **P-04** 持久化状态发散与后台干扰 | 测量窗口前/中/后持续轮询所有 master 的 `INFO persistence`，检测到 `aof_rewrite_in_progress` / `rdb_bgsave_in_progress` / `aof_last_bgrewrite_status != ok` 即作废当前样本并重跑；另支持 `--persistence=disable` 窗口内临时关闭 AOF/RDB 并在 `defer` 还原。 |
| **P-05** 证据缺 `command` 与实际参数 | 每个 case 记录脱敏 `command`、主机和构建信息。样本记录实际工作负载和目标。只有能读取压测机上的 `bin_dir` 和仓库时才有对应指纹，远端部署需另核对制品。 |

---

## 3. 快速用法

### 3.1 查看帮助与测量项列表

```bash
kibikv-bench --help
kibikv-bench --list            # 默认 5 项核心测量
kibikv-bench --list --all      # 全部 11 项测量
```

### 3.2 对 KibiKV 集群运行（`cluster.json` 模式）

使用 [setup_cluster.py](../../scripts/validation/env/setup_cluster.py) 产出的清单，或按[手工集群清单示例](../../site/content/docs/operations/benchmark.md#先核对集群)填写组、实例、Proxy 和管理地址。压测工具不启动集群。

```bash
kibikv-bench --cluster /root/.runtime/realmachine/cluster.json --preflight --output /root/perf/preflight.json
```

#### slot 表与角色

- [拓扑解析](internal/cluster/topology.go)按清单顺序选择有 slot 的组，支持非连续 GID、交错分 slot、非等分和零 slot 备用组。配置 Dashboard 时查询 `GET /api/topom/stats/{xauth}`。当前主库取 `group.models[].servers[0].server`，地址必须在本组清单中。已完成的组内切主无需改旧 `role`。新主库不在清单内时，核实后更新清单。
- 要求 KibiKV 的 1024 个 slot 各出现一次。拒绝未分配、迁移、锁定、待补发、组提升、PITR、组未同步、Sentinel 主库不一致以及未纳管或待重新初始化的入口。配置了 Dashboard 就必须能读取有效快照，查询失败会中止。控制台分权签名当前未接入，不能用 TLS 替代签名。
- 不含 Dashboard 的静态清单可在顶层 `slots` 放 1024 条 `{"id":0,"group_id":7}` 形式的映射，或使用 `kibikv-admin --slots-status` 返回的数组（含 `backend_addr_group_id` 和 `backend_addr`）。主库按 `role=master` 或 `primary` 选择，未标角色时用第一台。只有省略 Dashboard 和 `slots` 才按建群脚本的初始连续等分推算，余数归最后一组，证据标为 `manifest.equal`。已重分片的集群须提供实际映射。
- [入口核对](internal/cases/preflight.go)会在写入前检查目标主库 `INFO replication` 和代理 `PING`。提供 `admin_addr` 时还读取 `/proxy` 对照产品、在线状态及每 slot 的 GID 和主库地址。在 Dashboard 和 Proxy 管理面都可用、代理正在执行 ACL 时核对账号的 DB 绑定。缺少管理端信息时无法确认该入口的本地路由、ACL 绑定或策略计数。
- [样本观测](internal/cluster/snapshot.go)在计时窗口外核对路由和进程，窗口内由后端 INFO 轮询检查角色、进程 ID 和持久化。各次读取不能构成原子快照，无法排除两次探测之间发生且已恢复的瞬时变更。测量期间应停止运维变更和其他流量。

#### 认证与传输

业务账号用 `--user` 和 `KIBIKV_BENCH_PASSWORD`。直连主库、预填充校验、持久化控制、校准、INFO 和 soak 后端采集用 `--backend-user` 和 `KIBIKV_BENCH_BACKEND_PASSWORD`。显式 `--password` 和 `--backend-password` 优先于环境变量，日志和 JSON 脱敏，但命令行仍可被系统进程列表读取。未指定任何后端凭据时沿用业务凭据。指定任一后端凭据即独立认证，可用 `--backend-password=` 显式关闭后端 AUTH。两侧使用同一个 `--db`。

四条链路分别配置信任。默认为明文。CA 可填 PEM 文件或 `system`，证书须包含目标 DNS 名或 IP。双向认证提供成对的客户端证书和私钥。

| 连接 | CA、证书和私钥 |
| --- | --- |
| Proxy 业务端及 `--target` | `--tls-ca-file`、`--tls-cert-file`、`--tls-key-file` |
| 清单中的后端 | `--backend-tls-ca-file`、`--backend-tls-cert-file`、`--backend-tls-key-file` |
| Dashboard | [管理端环境变量](../../doc/tls_zh.md) `KIBIKV_DASHBOARD_TLS_{CA,CERT,KEY}_FILE`，逐项兼容 `CODIS_DASHBOARD_TLS_*` |
| Proxy 管理端 | `KIBIKV_PROXY_ADMIN_TLS_{CA,CERT,KEY}_FILE`，启用时必须提供三项 |

#### 运行测量

```bash
# 核心 5 项（direct-master / direct-shards / proxy-single / proxy-multi / multikey）
kibikv-bench \
  --cluster /root/.runtime/realmachine/cluster.json \
  --allow-flushall=false --cpu-affinity 24-29 \
  --workers 8 --conns 8 --pipeline 16 \
  --keyspace 1000000 --value-size 32 \
  --ops get,set \
  --warmup 5 --duration 10 --samples 5 \
  --output /root/perf/head-32B-p16.json

# 指定单项（例如只跑 proxy-single + multikey + pprof）
kibikv-bench \
  --cluster /root/.runtime/realmachine/cluster.json \
  --only proxy-single,multikey,pprof \
  --pprof-seconds 30 --pprof-delay 3s \
  --allow-flushall=false --cpu-affinity 24-29 \
  --output /root/perf/proxy-pprof.json

# 先做压测端自校准，再执行测量（实测 RPS > 校准上限 70% 时自动标记 generator_limited）
kibikv-bench \
  --cluster /root/.runtime/realmachine/cluster.json \
  --calibrate --only proxy-single,proxy-multi \
  --allow-flushall=false --cpu-affinity 24-29 --target-rps 500000
```

### 3.3 独立直连模式（无需 `cluster.json`）

```bash
# 单个 Proxy，只读已准备的 cb: 键。跳过预填充后要看 read_misses。
kibikv-bench \
  --target 127.0.0.1:19000 \
  --only proxy-single --allow-flushall=false --skip-prepopulate \
  --ops get \
  --keyspace 1000000 --value-size 32 \
  --workers 8 --conns 4 --pipeline 16 \
  --output /tmp/bench.json
```

`--target` 只用业务连接设置。缺少主库清单，无法验证入口后方的真实拓扑。对独立 Valkey 可选 `--only direct-master`。多个独立主库可用逗号分隔并选择 `--only direct-shards`，按模拟等分 slot 表生成直连数据。不要将多个独立数据集当成等价 Proxy。

### 3.4 A/B 交替对比模式（ABAB）

同一二进制、同一参数、自动交替编排，内置两侧 `kibikv-proxy` / `kibikv-server` `sha256` 校验与基于离散度的显著性判定：

```bash
kibikv-bench \
  --cluster-a /root/p3/cluster-base.json --label-a base --repo-a /root/kibikv-baseline \
  --cluster-b /root/p3/cluster-head.json --label-b head --repo-b /root/kibikv \
  --ab-order ABAB \
  --only direct-master,proxy-single,proxy-multi,multikey \
  --allow-flushall=false --cpu-affinity 24-29 \
  --workers 8 --conns 8 --pipeline 16 \
  --keyspace 1000000 --value-size 32 \
  --ops get,set --warmup 5 --duration 10 --samples 5 \
  --output /root/perf/ab-32B-p16.json
```

---

## 4. 全部 11 个测量项说明

| Case ID | 语义 | 前置/还原说明 |
| --- | --- | --- |
| `direct-master` | 直连清单中第一个有 slot 的组的实时主库 | 默认先 `FLUSHALL` + 预填充并校验 `DBSIZE`/`SLOTSINFO` |
| `direct-shards` | 直连有 slot 的组的主库（`--shards-mode sequential\|parallel`） | 顺序模式记录分片结果、中位吞吐之和、最差 P99。并行模式记录同一窗口的总吞吐和各目标吞吐 |
| `proxy-single` | 单 Proxy 独立容量（仅打 proxy 0，其余空闲），记录 `capacity_mode="single-proxy"` | 校验 1024 slot 与各分片请求均衡 |
| `proxy-multi` | 全部 Proxy 并发（集群端到端容量），记录 `capacity_mode="all-proxies-concurrent"` 与总连接数 | 集群 `< 2` 个 proxy 时记 `blocked` |
| `multikey` | N 键 `MGET`/`MSET`（默认 `--multikey-batch 100`），通过 slot 交错表保证每批跨 slot / 跨分片 | 按真实归属选 slot，记录每命令平均 slot 数与组数、cmd/s 和 keys/s |
| `scenario-qps` | 通过 Dashboard API 动态开启 QPS 限流（`--scenario-qps-limit`），对比 off/on 并记录 `rejected_delta` | 已有限额或未同步时阻塞。还原前复查版本，QPS API 缺少条件写，要求独占变更窗口 |
| `scenario-acl` | 通过 Dashboard API 开启 KibiKV ACL，校验未认证被拒，再以随机 `perfbench_*` 临时账号认证压测对比 off/on | 已有 ACL、账号、角色或未完成的发布时阻塞。写入和还原都带 `expected_revision` |
| `scenario-hotkey` | 改写 proxy 0 TOML 开启 HotKeyCache 并重启，Zipf 热键 GET 对比 off/on，校验 `hot_key_cache.hits > 0` | `defer` 还原原 TOML 并重启 proxy |
| `scenario-mirror` | 启动一次性 `kibikv-server` 目标，改写 proxy 0 TOML 开启 Mirror 并重启，SET 对比 off/on，校验 `mirror.commands > 0` | `defer` 还原原 TOML、重启 proxy 并停止目标进程 |
| `soak` | 长稳浸泡（默认 `--soak-duration 30m`，采样间隔 `--soak-interval 30s`），记录吞吐稳定性、错误率、各入口的资源与会话、后端内存和连接数 | 任意错误判失败。入口重启、策略版本变化或主库进程变化时中止 |
| `pprof` | 负载窗口与 `/debug/pprof/profile?seconds=W` 对齐采集（预检、连接和认证完成后开始计算 `--pprof-delay`），同步抓 `allocs.pprof` 并落盘记录路径/字节数/pid/admin_addr 与 `go tool pprof -top` | 仅 loopback 可访问（非 200 记 `blocked`） |

---

#### 直连与多键口径的变化

- [直连计划](internal/engine/plan.go)以全局键空间建立只读编号索引，每个连接只抽取该主库所属 slot 的键。单主库和顺序模式只预填充对应子集。多组索引的主要存储为每键 8 字节，构建时间在测量窗口外。Zipf 在各组子集内采样。并行直连按键数分配连接，固定请求数也按键数分配。多 Proxy 尽量均分。各目标至少一个连接，固定请求数也必须覆盖全部目标。
- [预填充](internal/engine/populate.go)至多 16 个并发写连接。集群模式逐主库核对 `SLOTSINFO` 总数和 `DBSIZE` 及物理 slot 归属，按主库检查探针键。关闭清库时库中可能有额外键，校验数取下限，物理分布包含额外键。仅在独立目标没有 `SLOTSINFO` 时允许回退到按键计算的分布。
- [多键选取](internal/keyspace/keyspace.go)从前 65536 个编号内的非空 slot 构建索引，按实际归属分组后等距选 slot。多组场景保证每批至少跨两个组，不保证每批覆盖全部组。批量小于 2、键空间不能跨 slot 或无法覆盖有 slot 的组时中止。多键使用确定性轮转，不采用单键的 Zipf 分布。
- 旧版并行直连可能把读写送到非归属主库，单主库和顺序模式也曾在每个组写入完整键空间。请使用干净测试集群和同一版本工具重测 A/B。顺序结果之和不能解释为并发容量。任何一轮失败或阻塞时保留各轮证据，不生成跨轮显著性结论。
- 热键与镜像场景需本机验证配置和进程。仅支持回环业务与管理地址，改配置前核对 PID、产品及地址。远端不采集本机同 PID 的 RSS 和 FD。操作系统异常中断或管理面失联时仍须人工核对配置与进程。
- 重启 Proxy 时按 `setup_cluster.py` 的 `coordinator.connection_args` 选择上线方式。单独传入 etcd 地址的集群保留 `--etcd` 和 `--etcd-config`。参数和清单中的文件或地址不一致时，在改配置前阻塞。旧清单缺少该字段时沿用 Dashboard 和可选的 `config_file`。若 `features.proxy_online=true`，每次重启还要等到 `etcd_registration.registered=true`。

## 5. 关键参数速查

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--preflight` | `false` | 只读预检，支持集群、独立目标及 A/B 两侧，不压测和校准 |
| `--db` | `0` | 业务端和后端共用的 DB，非零时发送 SELECT |
| `--workers` / `--conns` / `--pipeline` | `8` / `4` / `16` | worker 组数 N × 每组连接数 M（总连接 `N*M`）× pipeline 深度 P |
| `--keyspace` / `--key-prefix` | `1000000` / `cb:` | 确定性键空间大小与前缀（禁止任何占位符） |
| `--key-dist` / `--zipf-s` | `uniform` / `1.1` | 键分布：`uniform` 或 `zipf` |
| `--value-size` / `--value-mode` | `32` / `fixed` | 值字节数；`fixed` 或确定性种子 `random` |
| `--ops` / `--rw-ratio` | `get,set` / `9:1` | 操作序列（`get` / `set` / `mixed`）；`mixed` 时的读写比 |
| `--warmup` / `--duration` / `--requests` | `5` / `10` / `0` | 预热秒数、每样本时长（秒）；设置 `--requests > 0` 时按固定请求数 |
| `--samples` / `--max-retries` / `--max-extra-samples` | `5` / `2` / `3` | 有效样本数、作废重试上限、超 CV 自动追加样本上限 |
| `--max-cv` / `--max-gen-cpu` | `0.05` / `0.80` | 噪声 CV 门限（5%）、压测端 CPU 饱和门限（80%） |
| `--persistence` | `keep` | `keep`（保留配置+干扰检测）或 `disable`（窗口内 `CONFIG SET` 关闭并在 `defer` 还原） |
| `--allow-flushall` / `--skip-prepopulate` | `true` / `false` | 预填充前是否清空各 master；或跳过预填充 |
| `--cpu-affinity` / `--gomaxprocs` | `""` / `0` | Linux 下通过 `sched_setaffinity` 对进程全线程绑核并校验生效结果 |
| `--calibrate` / `--calibrate-only` / `--calibrated-rps` | `false` / `false` / `0` | 自校准压测端 RPS 上限（超上限 70% 标记 `generator_limited`） |

---

## 6. 证据格式与退出码

- 输出严格兼容 `scripts/validation/vlib.py` 的 Evidence JSON 结构：
  - 顶层：`script` / `feature` / `scope` / `cluster` / `generated_at` / `host` / `head` / `status` / `error` / `notes` / `cases`
  - 单 case：`id` / `title` / `status` / `started_at` / `duration_sec` / `steps` / `data` / `error` / `reason`
  - `data.topology` 记录来源、各组实时主库、候选副本、slot 数和按 slot 号排列的 GID 数组的 SHA-256。静态清单记录声明值。
  - 样本中的 `per_target` 按连接地址统计成功数、错误数和吞吐。`read_misses` 按键统计空读，包括允许空读的校准和跳过预填充场景。`server_errors` 细分 `qps_limit`、`rate_limit`、`command_control`、`NOPERM`、`TRYAGAIN` 等。原始错误汇总仍在 `error_types`。
  - `proxy_before` 记录目标入口的进程和策略版本。`proxy_deltas` 按地址记录 QPS 拒绝、缓存命中与未命中、镜像命令、丢弃与丢失增量。已发布读策略时，通过 Dashboard 获取 `read_routing` 的规则计数增量，包括主库、副本、同机房、回主、降权和拒绝。计数包含同期其他流量，观察和执行规则可同时匹配，分片读计数不等于客户端命令数。缺字段表示没有采集，不能推断为零。
  - `avg_unique_shards_per_batch` 和 `avg_unique_slots_per_batch` 用于核验跨组多键负载。窗口中发现拓扑、进程、策略版本变化或计数回退时，保留无效样本并标记 `aborted`，停止后续负载。
  - `soak.intervals[].proxies` 按业务地址保存窗口结束时各个管理端上报的 `sessions`、`rusage`、`runtime` 和 PID。每个窗口重新建连，采集时压测连接已关闭，`sessions.alive` 不能反映峰值。只有本机回环地址和清单 PID 均核对通过时才附带 `process`，其中 FD 数仅 Linux 可用。原 `proxy_proc`、`proxy_goroutines`、`proxy_sessions` 和增长汇总仍指第一个入口。
  - 所有样本（含 `valid: false` 的作废样本及其 `invalid_reasons`、`error_types`、`interference`、`generator_cpu`、`slot_coverage`）全部保留，绝不静默丢弃。
- **不设性能 pass/fail 阈值**，脚本只测量与标注统计状态（`valid` / `noisy` / `generator_limited` / `insufficient_samples` / `all_invalid` / `aborted`；A/B 标注 `significant_improvement` / `significant_regression` / `inconclusive` / `invalid`），最终结论由人判定。
- **退出码**：
  - `0`：全部选中 case 有效通过
  - `1`：存在执行失败（如预填充校验不通过、soak 报错、还原配置失败等）
  - `2`：存在 `blocked` / `skipped`，重试后有效样本数仍不足，或命令行参数有误

---

## 7. 已知限制与明确不做的事

- **绑核平台差异**：`--cpu-affinity` 在 Linux 上通过原生 `sched_setaffinity` 对进程内全部 OS 线程生效并回读验证；macOS 内核不支持 `sched_setaffinity`，会如实记录 `supported: false` 而不中断运行。macOS 本地数据仅用于流程验证，不作为 Linux 真机性能结论。
- **不做自动调参**：N / M / P 与负载参数全部由人显式给定，工具只执行与如实记录。
- **不做跨机分布式压测**：当前口径为压测端与集群同机（配合 `--cpu-affinity` 核分区）或单压测机通过内网直连。
- **不做 HTML/图表报告**：仅输出可审计 JSON 证据与终端文本摘要。
- **不替代 Go 微基准**：包级微基准（V2）继续使用 `go test -bench`。
