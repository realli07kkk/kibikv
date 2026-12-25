# KibiKV 功能回归记录

> 执行 Agent 请直接使用 **[Linux 真机功能验证 SOP](linux_validation_sop_zh.md)**。本页只归档实测结果。旧手册的部署与执行章节已合并到 SOP，保留下方编号以便追溯既有链接。

[浏览器工具选择](linux_validation_sop_zh.md#本地-runner-执行)优先 Ego Lite，Playwright 备用。历史条目保留当时使用的工具。

[环境与状态](README.md) · [历次记录](#6-验证记录长期追加) · [标准报告模板](linux_validation_sop_zh.md#标准报告模板) · [ENV-05 专题与分轮对账](env05_linux_regression_zh.md)

## 5. 脚本实现观察（2026-12-15 归档）

以下是当时脚本的接口和排障笔记。当前接口以脚本源码及 [开发索引](../../scripts/validation/README.md) 为准。

### 5.1 `vlib.py` 共享 API

| 类别 | API |
| --- | --- |
| 证据与入口 | `Evidence(script, feature, scope, cluster_path)`、`Evidence.case(id, title)`、`Case`（`step` / `set` / `fail` / `blocked` / `skip`）、`main_guard(evidence, fn, output_path)`、`ValidationError` / `RedisError` |
| 拓扑与管理面 | `admin_cmd(repo, admin_port, *args)`（`check` / `etcd_config`）、`topom_json(cluster, method, path, body)`、`topom_stats(cluster)`、`slots_status(repo, admin_port)` |
| slot 时序 | `wait_slot_actions_drained(repo, admin_port, timeout, expect=...)`（settle 1.5s）、`group_problems(stats)`、`wait_groups_synced(cluster)` |
| proxy | `proxy_stats(admin_addr)`、`wait_proxy_online(admin_addr)`、`restart_proxy(cluster, cluster_path, index, repo)`、`rewrite_toml(path, set_values, append_lines)`、`restart_proxy_with_config(...)` |
| etcd | `find_etcd_binary`、`etcd_version`、`local_etcd_command`、`render_etcd_config`、`etcdctl`、`etcdctl_keys`、`etcd_health`、`etcd_endpoint_status` |
| 进程与网络 | `run(..., interrupt_grace=...)`、`ManagedProcess.start(env=...)`、`stop_pid`、`read_pidfile`、`wait_tcp` / `wait_port_closed` / `wait_http_ok`、`free_port`、`Resp(..., tls_context=...)`（可选双向 TLS）、`redis_cli` |
| 配置生成 | `render_redis_conf`、`render_dashboard_conf`、`render_proxy_conf`。`setup_cluster.py` 用 `--dashboard-extra` 和 `--proxy-extra` 追加非敏感 TOML 行，可重复传参，不重复定义已有字段。 |

### 5.2 etcd 接入

- 所有组件统一用 `--etcd-config <conf/etcd.toml>` 传入连接信息（凭据 / TLS）。proxy 的 `--dashboard` 与 `--etcd` 互斥，`--etcd-config` 可以和 `--dashboard` 同用。
- `setup_cluster.py` 通过 `kibikv-admin --etcd-preflight` 验证版本、集群 ID 和命名空间。`--no-namespace-check` 只跳过空前缀要求。自建 etcd 上通过本地 `/v3/kv/range` 核对每个 Proxy 的 token、地址和有效租约，无需 `etcdctl`。外部 etcd 通过组件配置预检，并用 Dashboard 和各 Proxy 的发现视图核对成员。

### 5.3 slot action 时序

- 带数据迁移必须走 `--slot-action --create` 或 `--slot-action --create-range`。`--slots-assign` 直接改映射，只用于初始化等无数据场景。提交后按目标归属等待 `wait_slot_actions_drained(expect=...)` 稳定 1.5 秒。范围用例在 32 个 slot 中放 200 个键，其中 100 个只在迁移前写入，每个 slot 至少保留一个静态键。另有 100 个范围外对照键。读取必须等于最近写入的值，并直连全部主从验证内容与归属。
- 迁移会把接收组标 `out_of_sync`，需 `kibikv-admin --resync-group --all` 清除，否则 `kibikv-ha` 的 precheck 拒绝。`setup_cluster.py`、`cluster/run_cluster_functions.py`（rebalance 之后）与 `ha/run_ha.py`（拓扑恢复之后）都会自己做这一步；套件在 `ha` 前仍会按需兜底一次。

### 5.4 proxy 行为

- `--remove-proxy` 会让 proxy 进程退出，RPC 可能先超时报 `shutdown failed`；用 `--force` 并确认 `/api/topom/stats` 的 `proxy.models` 已不含它。
- 已注册但失联的 proxy 会卡住所有 slot action；场景脚本的 precheck 会指出。
- 重启复用建群时的通告地址与 `--dashboard` 或 `--etcd` 参数。删除用例要求剩余节点视图收敛，失败时也会尝试恢复被移除的 Proxy。
- 配置文件级 proxy 功能（`hot_key_cache_*`、`session_auth_bruteforce_*`、`cluster_nodes_compat`、`codis_acl_enabled`、`session_auth`）通过改 TOML + `restart_proxy` 生效；case 结束时必须把原文件全文写回。

### 5.5 CLUSTER NODES / 拓扑视图

- CLUSTER NODES 视图按 `cluster_nodes_refresh_period` 刷新（验证集群 1s），断言前要轮询。
- 2 个节点时逻辑 slot 均分（`0-8191` / `8192-16383`），不要断言字面 `0-16383`。
- `/api/topom/model` 只是 dashboard 的描述符，不是集群视图：集群视图用 `/api/topom/stats/{xauth}`（字段 `group_id`）或 `kibikv-admin --slots-status`（字段 `backend_addr_group_id`）。

### 5.6 子进程 zombie

- `vlib.restart_proxy` 会 reap 自己启动的进程；`stop_pid` 把 `<defunct>` 视为已退出。手工排查时不要把 defunct 当成仍在运行。

### 5.7 数据迁移

- cluster-mode 源必须 `codis-enabled no` + 显式 `cluster-port`（macOS 临时端口 > 55535 时 bus 端口越界）。
- `ADDSLOTS` 之后 `cluster_state:ok` 需要轮询。
- 清理范围限定为带本轮随机前缀的任务，并发上限为 2。对单机迁入的三种模式交叉核对逐键校验与完成报告。scan 场景还会故意修改一个字段，检查报告拒绝通过后恢复并重验。

### 5.8 kibikv-ha

- 故障注入强制预检。已有其他 HA 进程、无副本、复制未就绪或启动失败时不终止主库。先确认探针已复制，再终止目标主库，验证升主和代理恢复。只停止本轮 HA 进程，按实际当选主库恢复旧主。恢复或清理失败会反映在退出码中。
- 更名前的报告包含旧版自动删除故障实例的行为。当前实现保留旧主等待人工核对，详见[故障切换约束](../tutorial_zh.md#34-valkey-后端高可用)。重新验收时区分故障转移和人工清理。

### 5.9 证据目录

- 套件在 `.runtime/realmachine/` 记录各步骤清单、证据和日志。`<suite-run-id>` 由 UTC 时间戳和随机串组成。Python 写出的清单与 JSON 证据以仅当前用户可读写的权限原子替换。仅使用新目录或空目录建群。旧清单没有目录标记时保留目录，停止实例依然需要核对进程身份。

## 6. 验证记录（长期追加）

第 6.2 至 6.7 节保留改名前的环境、命令和结果。标为 LOCAL 的记录仅为本地回归。

### 6.1 记录模板

新一轮在文末按编号追加，使用 SOP 中的[标准报告模板](linux_validation_sop_zh.md#标准报告模板)。报告内各级标题相应下移两级。历史命令、版本和跳过项只代表当轮。

### 6.2 ENV-01（2026-11-21，Linux 双机，filesystem coordinator）

- 环境：华为云 cn-east-3：ECS-A（4C/8G）/ ECS-B（2C/4G），Ubuntu 22.04 x86_64，Go 1.27.4，Redis 8.6.3。A：dashboard 18080、fe 8080、group1 master 6379、group2 replica 6382、group3 6383；B：proxy 19000/19001、group2 master 6380、group1 replica 6381。
- 执行时 HEAD：`c99592b1`。
- 命令：手工命令 + 手工 Playwright，未使用本套件（当时脚本尚未入库，非脚本结果）。
- 结果：

| 能力 | 结果 |
| --- | --- |
| Redis 8 内核接入（codis 模式、slot、同步 / 异步迁移、slotsrestore） | 已通过（功能）：`make gotest`、5 组 Tcl、e2e semi-async / sync、跨版本 3→8 成功 / 8→3 可观测失败（源 key 保留）、fork/RDB、复制断连恢复 PASS |
| RDB HTTP 导出 + 限速 | 已通过：Tcl `codis_rdb_export` 13 项 PASS；dashboard remote fetch PASS |
| RDB Analysis | 已通过：RDB v13 解析修复后 PASS |
| Codis ACL | 已通过：多账号、db 绑定、管理命令拒绝、revision 切换、`--acl-sync`；Playwright 新增 / 删除用户 |
| Proxy QPS 限流 | 已通过：两 proxy 各 5/20 accepted、reinit 重放、负值拒绝；Playwright 0→3→0 |
| PITR | 部分通过：happy path、并发锁、cancel-before、systemd `Restart=on-failure` PASS；truncate 中 cancel 终态为 `failed`（S17 未闭环） |
| Redis 3 移除 + 依赖安全扫描 | 已通过：govulncheck 无漏洞；go build / test PASS；npm audit 2→1 |
| FE 控制台（浏览器冒烟） | 已通过：总览 / 安全与限流 / RDB / PITR 四页加载无 console error |

- 证据路径：本地 `.runtime/state.md` 与各 `REPORT.md`（本地证据，不入库）。
- 实测差异 / 遗留：性能基线 SKIPPED；跨版本只有单向成功；`stepResync` 待核对；数据迁移页后加未覆盖；未跑 codis-ha。
- 结论：功能面已通过（当时脚本尚未入库，非脚本结果）。

### 6.3 ENV-02（2026-11-28，Linux 3 台 ECS，三成员 etcd 3.7 故障场景）

- 环境：华为云 cn-east-3a，3 台 ECS `c7.xlarge.2`（4C/8G），Ubuntu 22.04.5 x86_64（kernel 5.15.0-186），Go 1.27.4（host1 Linux 原生 `make`），etcd 3.7.4 官方 release 包三成员（HTTP + `--auth-token simple` + RBAC），Redis 8.6.3。host1：dashboard 18080；host2 / host3：codis-server 6379（slots 0–511 / 512–1023）+ codis-proxy 19000 / 11080（`etcd_register_online=true`、`cluster_nodes_compat=all`）。
- 执行时 HEAD：`3a5890d4`（该 SHA 已随历史改写，当前对应 `f9d7524e`，见[验证索引](README.md)的 ENV-02 行）+ 未提交工作树。
- 命令：A6 多机故障场景临时脚本（不在仓库内）。
- 结果：S-A leader 切换端到端 9.18s；S-B 隔离单成员 108s，负载 0 失败；S-C 失去 / 恢复多数派，错误返回不挂死、恢复 19.2s；S-D 正常退出，在线记录 ~0.2s 消失、锁 76ms 释放。
- 证据路径：本地 `.runtime/codis-a6/a6/`（`report.md` + `ev/`）；入库记录见 [etcd_3_7_coordinator_a6_zh.md](etcd_3_7_coordinator_a6_zh.md)。
- 实测差异 / 遗留：启动期建连 / 鉴权失败的非零退出、全隔离变体下 lease 按 TTL 过期，均按契约 v1.3 判为预期；**无仓库内真机脚本**。
- 结论：etcd 3.7 coordinator 的 A6 模块级验收通过（**非本套件**，属模块内部验证）。

### 6.4 LOCAL-2026-11-28（macOS arm64，脚本流程冒烟）

- 环境：macOS（arm64，python 3.14.10），etcd 3.7.4 darwin-arm64 单成员（本地临时端口）；product `codis-validation-suite`。
- 执行时 HEAD：`bcfc31e97eb8` + 未提交的脚本改动（`dirty`）。
- 命令：`python3 scripts/validation/suite/run_suite.py`（默认参数），退出码 0，总耗时 189.9s（约 3 分钟）。
- 结果（原文粘贴 `.runtime/realmachine/local-20261128-suite.md`）：

| 步骤 | 脚本 | 结果 | passed/failed/blocked/skipped | 耗时(s) | 证据 |
| --- | --- | --- | --- | --- | --- |
| env-host | `env/collect_env.py` | passed | 0/0/0/0 | 0.6 | `.runtime/realmachine/env-host-20261128T142003Z.json` |
| build | `build/run_build_contract.py` | passed | 7/0/0/1 | 42.0 | `.runtime/realmachine/build-20261128T142003Z.json` |
| redis8-gate | `redis8/run_functional_gate.py` | skipped | 3/0/0/1 | 45.5 | `.runtime/realmachine/redis8-gate-20261128T142003Z.json` |
| security | `security/run_dependency_audit.py` | passed | 6/0/0/0 | 12.3 | `.runtime/realmachine/security-20261128T142003Z.json` |
| setup | `env/setup_cluster.py` | passed | 0/0/0/0 | 16.4 | `.runtime/realmachine/setup-20261128T142003Z.json` |
| env-cluster | `env/collect_env.py` | passed | 0/0/0/0 | 0.5 | `.runtime/realmachine/env-cluster-20261128T142003Z.json` |
| cluster | `cluster/run_cluster_functions.py` | passed | 8/0/0/0 | 9.1 | `.runtime/realmachine/cluster-20261128T142003Z.json` |
| proxy | `proxy/run_proxy_functions.py` | passed | 7/0/0/0 | 6.2 | `.runtime/realmachine/proxy-20261128T142003Z.json` |
| acl | `acl/run_acl.py` | passed | 18/0/0/0 | 8.5 | `.runtime/realmachine/acl-20261128T142003Z.json` |
| qps | `qps/run_qps_limit.py` | passed | 11/0/0/0 | 3.0 | `.runtime/realmachine/qps-20261128T142003Z.json` |
| pitr | `pitr/run_pitr.py` | skipped | 11/0/0/1 | 12.1 | `.runtime/realmachine/pitr-20261128T142003Z.json` |
| rdb | `rdb/run_rdb_analysis.py` | passed | 7/0/0/0 | 1.1 | `.runtime/realmachine/rdb-20261128T142003Z.json` |
| migration | `migration/run_migration.py` | passed | 8/0/0/0 | 17.9 | `.runtime/realmachine/migration-20261128T142003Z.json` |
| browser | `browser/playwright` | skipped | 0/0/0/0 | 0.0 | `—` |
| benchmark | `perf/run_benchmark.py` | skipped | 0/0/0/0 | 0.0 | `—` |
| ha | `ha/run_ha.py` | passed | 4/0/0/0 | 13.4 | `.runtime/realmachine/ha-20261128T142003Z.json` |
| teardown | `env/teardown_cluster.py` | passed | 0/0/0/0 | 1.2 | `.runtime/realmachine/teardown-20261128T142003Z.json` |

- 补充：同一天另一轮 `--fast --with-browser --with-benchmark` 套件（`.runtime/realmachine/smoke-suite-fast.md`，product `codis-validation-suite2`）browser 14 用例全部通过、benchmark 4 case 通过；单次手工 `run_benchmark.py`（`.runtime/realmachine/smoke-perf.json`）GET 直连 909090 rps / 经 proxy 625000 rps（p99 0.151 ms / 0.415 ms）。这些数字只证明链路与编排可用，**不作为性能结论**。
- 证据路径：`.runtime/realmachine/local-20261128-suite.json` 与 `local-20261128-suite.md`（本地证据；子证据为同目录 `<step>-20261128T142003Z.json`）。
- 实测差异 / 遗留：`redis8-gate` 的 `build-all` 因套件传 `--skip-build` 而 skipped（预期）；`pitr` 因 S17 固定 skip 而整步显示 skipped；browser / benchmark 未开启；macOS 不走 Linux 的 cgo/jemalloc 构建，也没有 Linux 的 fork/RDB 与复制行为。
- 结论：脚本流程全部跑通；当时的 Linux 真机结论待记录，后续已在 §6.5–§6.7 补齐。

### 6.5 LINUX-2026-11-28-host1（阶段一：Linux 单机套件，浏览器待本地直连）

- 环境：华为云 cn-east-3 / AZ cn-east-3a，3 台按需 ECS `s7.xlarge.2`（4C/8G，Ubuntu 22.04.5，kernel 5.15.0-186，x86_64），EIP 按流量 300 Mbit/s 独享、随实例释放；本次只用 host1（`<host1-eip>`，私网 <host1-private-ip>），host2/host3 留给多机阶段。Go 1.27.4、gcc 11.4、tcl 8.6、python 3.10.12、govulncheck v1.10.0、etcd 3.7.4（OBS 包 `etcd-v3.7.4-linux-amd64.tar.gz`，sha256 `a0d47d07…` 与 GitHub 官方 v3.7.4 资产一致）。系统源 / Go proxy / npm 均为阿里云镜像（npm 为 `registry.npmmirror.com`）。
- 执行时 HEAD：`347748e0`（`git bundle` 上云，`rev-parse` 一致；`make build-all` 后工作树变脏，见问题 6）。
- 命令：`make build-all`（107s，jemalloc 启用，`codis-server v=8.6.3 sha=347748e0:0`）→ `PATH=$HOME/go/bin:$PATH python3 scripts/validation/suite/run_suite.py --skip browser --with-benchmark`，退出码 1，总耗时 231.5s（build 69.6s / gate 42.6s / benchmark 0.7s）。
- 结果（passed=92 failed=2 blocked=0 skipped=3）：

| 步骤 | 结果 | passed/failed/blocked/skipped | 耗时(s) |
| --- | --- | --- | --- |
| env-host | passed | 0/0/0/0 | 0.3 |
| build | passed | 7/0/0/1 | 69.6 |
| redis8-gate | skipped（3 个真实 case 全部 passed，见问题 1） | 3/0/0/1 | 42.6 |
| security | **failed**（npm-audit，见问题 2/4） | 5/1/0/0 | 33.1 |
| setup / env-cluster | passed | — | 15.0 |
| cluster | passed | 8/0/0/0 | 9.5 |
| proxy | passed | 7/0/0/0 | 6.0 |
| acl | passed | 18/0/0/0 | 7.0 |
| qps | passed | 11/0/0/0 | 2.8 |
| pitr | **failed**（pitr-lock-until-remove，见问题 3；1 固定 skip） | 10/1/0/1 | 13.3 |
| rdb | passed | 7/0/0/0 | 1.0 |
| migration | passed | 8/0/0/0 | 17.5 |
| browser | skipped（按规则从本地直连发起，阶段二） | — | — |
| benchmark | passed | 4/0/0/0 | 0.7 |
| ha | passed | 4/0/0/0 | 12.2 |
| teardown | passed | 0/0/0/0 | 0.9 |

- benchmark（loopback，`-n 100000 -c 50 -P 16`，只记录）：GET direct 1,428,571 rps / p99 1.079 ms，proxy 699,301 rps / p99 2.383 ms（比 0.490）；SET direct 552,486 rps / p99 2.079 ms，proxy 421,941 rps / p99 3.463 ms（比 0.764）。
- 证据路径（本地，不入库）：`.runtime/codis-val-1128/host1/`（`linux-20261128-host1-suite.{json,md,log}`、16 个步骤证据、`linux-20261128-host1-issues/`、`build-all.log`、`build-dirty-tree.txt`、`facts/`）。
- **问题清单（阶段一只记录，统一修复后在此追加修复记录）**：
  1. 【脚本】`redis8/run_functional_gate.py --skip-build` 时 `build-all` 为 skipped → exit 2 → 套件把整步标成 skipped，3 个真实 case 全 passed 却读作"跳过"。应与 `build/run_build_contract.py` 一致：操作者主动跳过不降级。
  2. 【脚本】`security/run_dependency_audit.py` 的 npm-audit 失败摘取只取 registry JSON 的 `summary/detail`，为空时显示 `<unknown>`，丢掉 npm stderr。
  3. 【脚本/产品语义】`pitr/run_pitr.py` 的 `pitr-lock-until-remove`：cancel 终态 `cancelled` 后 server 处于 shutdown、尚未被重启（`restart_kicked=null`）时立即断言 PING，2/2 失败；cleanup 阶段才拉起。属 S17（cancel 窗口语义未定稿）同一竞态，断言应等待重启或按 S17 处理，不能静默失败。
  4. 【环境】`registry.npmmirror.com` 未实现 audit 端点（`-/npm/v1/security/audits/quick` → 404 NOT_IMPLEMENTED），security 的 `npm-audit` 必然失败。audit 应显式走官方 registry，不可达时 blocked 而非 failed。
  5. 【环境】服务器残留 `scripts/validation/browser/node_modules` 与被中断的 `playwright install chromium` 进程（来自被中断的上一个子代理），违反"服务器不装 node/playwright"；已 kill 进程，node_modules 待清理。
  6. 【仓库卫生】`make build-all` 原地 configure in-tree jemalloc，污染工作树：15 个 `M third_party/jemalloc-go/jemalloc-5.2.1/**`（`configure~`、`jemalloc_internal_defs.h`、`private_namespace*.h` 等）+ `D third_party/jemalloc-go/je_zone_darwin.c`。构建产物未被 .gitignore 覆盖；darwin 专用源被构建脚本删除需查明。
  7. 【环境】安全组只放本机 /32 的 22 端口，FE/dashboard 端口未开放（阶段二按 2.5 开放并记录规则 ID）。
  8. 【脚本】`env/setup_cluster.py` 把 dashboard `admin_addr`、FE `--listen`、proxy `proxy_addr`/`admin_addr` 全部写成 `127.0.0.1`（产品默认配置是 `0.0.0.0:18080` / `0.0.0.0:19000`），`ss -ltnp` 无任何 0.0.0.0 监听，本地直连 `EIP:端口` 5s 超时——与 §7 规则 7 冲突，是阶段二的阻塞项。
  9. 【文档】`redis8_validation_zh.md` 只写"gate 的 build-all case 记 skipped"，未写整步会降级为 skipped（随问题 1 修复后更正）。
  10. 【真实用户访问】在当前产物下本地无法像真实用户访问 `EIP:端口`（问题 7 + 8 叠加）；不得用端口转发（规则），只能先修 8。
- 结论：Linux 单机功能面基本通过（cluster/proxy/ACL/QPS/RDB/迁移/HA/构建契约全绿），2 个失败均为脚本/环境问题而非产品回归（问题 2–4）；浏览器验证待阶段二。
- **修复记录（2026-11-28，统一修复后本地 macOS 验证，Linux 复验见下一条记录）**：
  - 问题 1：`redis8/run_functional_gate.py` 操作者主动跳过（`--skip-build`、`--only` 未选组）不再降级退出码，顶层 status=passed 并写 note。
  - 问题 2/4：`security/run_dependency_audit.py` 的 npm audit 显式走官方 registry；错误信息包含 npm stderr 与 JSON code/message；官方源不可达或镜像未实现 audit 端点 → blocked（不再是 failed / `<unknown>`）。
  - 问题 3：`pitr/run_pitr.py` 的 `pitr-lock-until-remove` 在 cancel 终态后等待 master 被 `pitr_restart_command` 拉起（≤120s）再断言；超时才 fail 并标明 S17 窗口。
  - 问题 5：host1 残留 node_modules 与 playwright 进程已清理。
  - 问题 6：根因是 Linux 专有的 `jemalloc-config` 目标原地 configure 覆盖 15 个已跟踪生成物，且 `third_party/jemalloc-go/help.mk` 的 `unlink` 顺带删除已跟踪的 `je_zone_darwin.c`（Linux 上该文件必须不存在，否则 `zone.c` 直接 `#error`）。修法：`help.mk` 按 `C_SRCS` 条件化删除，`Makefile` 新增 `jemalloc-source-restore` 在 cgo 编译完成后 `git checkout --` 还原这三个路径（`build-all`、`build-platform-artifact`、`build-no-redis-platform` 均挂载）；host1 复验构建后除待提交改动外零污染，`codis-server --version` 仍为 `malloc=jemalloc-5.3.0`，`go tool nm` 见 34 个 `je_malloc` 符号。
  - 问题 8：`env/setup_cluster.py` 新增 `--listen`（默认 `127.0.0.1`）、`--dashboard-port`、`--fe-port`；dashboard/FE/proxy 的监听地址随之配置，cluster.json 记录 `listen`；`vlib.connect_addr` 在连接侧把 `0.0.0.0` 解析为 `127.0.0.1`；`--listen 0.0.0.0 --dashboard-port 38080 --fe-port 38090` 本地验证 `*:38080/*:38090` 监听、FE 200；默认参数行为不变（browser 14 用例通过）。
  - 问题 7/9/10：7 与 10 在阶段二按 2.5 开放安全组后验证；9 随问题 1 修复更正文档。

### 6.6 LINUX-2026-11-28-host1（阶段二：复验修复 + 真实用户场景浏览器验证）

- 环境：同 6.5（host1）。执行时 HEAD：`92d01859`（含 6.5 修复记录的提交）。`make build-all` 后 `git status --porcelain` 为空（问题 6 修复生效），`codis-server v=8.6.3 sha=92d01859:0 malloc=jemalloc-5.3.0`。
- 套件（`run_suite.py --skip browser --with-benchmark`）：总耗时 225.9s，passed=92 failed=2 blocked=0 skipped=3。`redis8-gate` **passed**（3/0/0/1，问题 1 生效）、`security` **passed**（6/0/0/0，npm audit 走官方 registry；AngularJS 1.8.3 high 为已知残留）、`pitr` **failed**（见问题 11），其余与 6.5 一致全绿。
- 真实用户场景：`setup_cluster.py --product codis-val-real --groups 2 --replicas 1 --proxies 2 --fe --listen 0.0.0.0 --dashboard-port 18080 --fe-port 8080` → `ss -ltnp` 显示 `*:8080`（codis-fe）与 `*:18080`（dashboard，`admin_addr = "0.0.0.0:18080"`）。安全组新增 TCP 8080 / 18080 ← `<operator-egress-ip>/32`（规则 ID 见本地证据；验证后已撤销，复查仅剩 22 规则）。本地直连：`http://<host1-eip>:8080/` → 200；`http://<host1-eip>:18080/api/topom/xping/<xauth>` → `OK`。
- 本地 Playwright 直连（`CODIS_CLUSTER=<fe.url/dashboard.addr 改为 EIP 的 cluster.json> npx playwright test --grep-invert migration --reporter=list`）：`Running 12 tests`，8 passed / 2 failed / 1 skipped / 1 did not run（35s）。通过：acl 2、fe-smoke 4 页、pitr 非法 ts、qps 0→3→0。失败：`pitr.spec.js:169`（marker window）与 `rdb-analysis.spec.js:224`（remote fetch）→ `spawnSync <cluster-repo>/bin/redis-cli ENOENT`，补本地 redis-cli 后仍 `Could not connect to Redis at 127.0.0.1:<server port>`；`rdb-analysis.spec.js:177`（upload）skip：无本机 RDB 样本。
- 证据（本地，不入库）：`.runtime/codis-val-1128/host1/linux-20261128-host1-suite2.*`、`linux-20261128-host1-suite2-issues/`、`.runtime/codis-val-1128/real/`（cluster.remote/local.json、playwright.log、ss、curl、SG 建撤回显）。
- **问题清单（阶段二，待统一修复）**：
  11. 【脚本/竞态】`pitr/run_pitr.py` 的 `pitr-cancel-before`：cancel 落地时 job 已进入 `shutdown` 步骤（`shutdown ran before the cancel landed`），断言失败并级联 `pitr-lock-until-remove`（`produced no job to lock`）；同命令换集群复现全过（11 passed）。事实：cancel 与异步步骤推进存在时间窗；推断：断言把"cancel 一定早于 shutdown"当作前提。修法方向：cancel 的语义只断言终态 `cancelled` 与 server 最终可用，把到达的步骤列表作为数据记录；`pitr-lock-until-remove` 自建 job，不依赖前一个 case。
  12. 【浏览器用例】`pitr.spec.js`（marker window）与 `rdb-analysis.spec.js`（remote fetch）依赖服务器侧 `cluster.repo/bin/redis-cli` 与 `127.0.0.1:<server port>` 直连，本地直连模式必然失败（`helpers.js:173` 用 `cluster.repo` 拼 redis-cli 绝对路径；cluster.json 的 servers/proxies 是 127.0.0.1）。修法方向：这类用例打 `@serverOnly` 标签，远端模式（`cluster.listen == 0.0.0.0` 或 `CODIS_REMOTE=1`）显式 skip 并写明原因，本地直连只跑 FE/dashboard HTTP 可完成的用例。
  13. 【浏览器用例/命令】`--grep-invert migration` 把 `fe-smoke.spec.js` 的"migration page"用例一并排除（标题含 migration），实跑 12 而非 13。修法方向：用标签（`@serverOnly`）而不是标题关键字排除；手册 2.5 命令同步更正。
  14. 【浏览器用例/证据】命令行 `--reporter=list` 覆盖了 playwright.config 的 json reporter，`test-results/results.json` 未生成。修法方向：远端运行用 `--reporter=list,json`（或 `PLAYWRIGHT_JSON_OUTPUT_NAME`），套件的 browser 步骤读取该文件。
  15. 【浏览器用例】`rdb-analysis.spec.js` upload 用例在远端模式因无本机 RDB 样本而静默 skip；修法方向：提供一个仓库内的小样本 RDB（或 `CODIS_RDB_FILE` 指引）并在文档写明。
- 结论：真实用户场景（本地直连 EIP:端口）**已打通**，FE 与 dashboard API 流程类用例可从本地验证；依赖服务器侧工具的 3 个用例需按 12–15 调整后才能在本地直连模式下给出明确结论。

- **修复记录（11–15）**（本地修复后在 host1 复验；HEAD `75069dca` + 本地工作区改动，未提交）：
  - 11. `pitr/run_pitr.py`：`pitr-cancel-before` 不再断言"cancel 一定早于 shutdown"——cancel 后只要求终态 `cancelled`、失败步骤为空、master 重新可用（复用 `wait_master_restart_after_cancel`，即 cancel 落到 `shutdown` 之后时由 `pitr_restart_command` 拉起），到达的步骤列表写入 `case.data.steps` 作为数据；`pitr-lock-until-remove` 改为自建 job（create → 立即 cancel → 等终态 → 断言 800 `is locked by pitr job` 且点名该 job → remove → 再 create 成功），不再依赖前一个 case，且对 cancel 落在 `shutdown` 窗口产生的 `cancelled/succeeded/failed` 终态都容忍（该 case 只验锁），随后同样等待 master 可用/副本 resync。
  - 12/13. `browser/tests/helpers.js` 新增远端判定（`cluster.listen == "0.0.0.0"` 或 `CODIS_REMOTE=1` → `ctx.remote`）与 `CODIS_REDIS_CLI` 覆盖；`pitr.spec.js`（marker-window）、`rdb-analysis.spec.js`（upload、remote-fetch）、`migration.spec.js` 标题加 `@serverOnly`，用例内在远端模式 `test.skip(true, "server-only: needs redis-cli and server ports on the cluster host; run with --grep-invert @serverOnly")`；本地命令恢复为 `npx playwright test`（不再 `--grep-invert migration`，`fe-smoke` 的 migration page 用例回到运行）。
  - 14. `browser/playwright.config.js` 里 `PLAYWRIGHT_JSON_OUTPUT_NAME` 默认指向 `test-results/results.json`（`--reporter=list,json` 会整体替换 config 的 reporter，CLI 版 json reporter 默认写 stdout），因此远端命令 `npx playwright test --reporter=list,json` 一定落盘。
  - 15. 新增 `browser/fixtures/sample.rdb`（`bin/codis-server` 在临时目录 `SAVE` 产生，5 个 key、RDB 版本 `REDIS0013`、404 字节；原生 Redis 8.4+ 会写 version 15，dashboard 的 `third_party/rdb` 解析器只到 13，不能用它生成）。`helpers.js` 在 `CODIS_RDB_FILE` 未设且拿不到 master RDB（远端模式或被删了 `dir`/`conf`）时回退到该样本；`scripts/validation/.gitignore` 用 `!browser/fixtures/*.rdb` 放行（仓库根 `.gitignore` 忽略所有 `*.rdb`）。
  - 本地复验（macOS，`setup_cluster.py --groups 2 --replicas 1 --proxies 2 --fe` 新集群）：`run_pitr.py` 连续 3 次均 **11 passed / 1 skipped（固定 S17）**，exit 2；`npx playwright test --reporter=list,json` **14 passed / 0 skipped**，`test-results/results.json` 生成；teardown 后无残留进程。
  - host1 复验（`setup_cluster.py --product codis-val-pitr3 --groups 2 --replicas 1 --proxies 1 --no-fe` 新集群）：`run_pitr.py` 连续 3 次均 **11 passed / 1 skipped**（其中 2 次的 `pitr-cancel-before` 实际到达了 `shutdown` 步骤却仍判定通过，正对应问题 11）。中途曾出现（既有竞态，非本次改动引入）：cancel 落在 `shutdown` 时 dashboard 的 `SHUTDOWN` 读超时（5s）导致 job `failed` 且 master 短暂下线，紧接着的下一次 run 会在 precheck 里 `Connection refused`；复验时在每次 run 前等待 4 个 server `PING` 就绪即可稳定 3/3。
  - 远端浏览器复验（`setup_cluster.py --product codis-val-real2 ... --fe --listen 0.0.0.0 --dashboard-port 18080 --fe-port 8080`，`ss -ltnp` 显示 `*:8080` / `*:18080`）：本地 `npx playwright test --reporter=list,json` → **10 passed / 4 skipped**（skipped 全是 `@serverOnly`，`results.json` 里带原因文案）；pass 的 10 个含 fe-smoke 5 页（含 migration page）、acl 2、qps、pitr 非法 ts、pitr 不存在的 server。证据：`.runtime/codis-val-1128/real2/`（cluster.remote/local.json、playwright.log、results.json、sg_rule_*.json、sg_after_revoke.json）。
  - 安全组：本次出口 IP 与 6.6 记录时不同（以 `curl https://ipinfo.io/what-is-my-ip` 的当次结果为准，不要复用历史 IP），故新增规则按当次 IP：TCP 8080 与 TCP 18080 ← 当次出口 /32；另外原 TCP/22 规则只放行旧出口 /32，为进入 host1 临时开放 TCP/22 ← 当次出口 /32，用完即撤。全部验证后均已撤销，`ShowSecurityGroup` 复查只剩原 22 规则 + 同组规则 + 出方向规则；所有规则 ID 只记录在本地证据（`.runtime/codis-val-1128/real2/sg_rule_*.json`）。

### 6.7 LINUX-2026-12-04-ENV-03（Valkey 9.2.1 + Proxy 命令镜像一期全量回归，4 轮收敛）

- 环境：华为云 `cn-east-3a` `s7.xlarge.2`（4C/8G，Intel Xeon Platinum 8378C @ 2.80GHz），Ubuntu 22.04.5 LTS x86_64（kernel `5.15.0-186-generic`），Go 1.27.4（`CGO_ENABLED=1`），gcc 11.4.0，Python 3.10.12，`redis-py 8.1.0`，etcd 3.7.4，Valkey 9.2.1（`bin/codis-server`，`malloc=jemalloc-5.3.0`）。单机验证集群（product `codis-validation-suite`，2 group × 1 master + 1 replica、2 proxy、FE + 本地单成员 etcd）；真实 IP / 云资源 ID / 安全组规则 ID 仅保留在本地证据。
- 执行时 HEAD：`c667a50432de` + 本轮修复与脚本工作树（含 `extern/valkey-9.2.1/src/slots_async.c`、`pkg/proxy/mapper.go`、`scripts/validation/{valkey,mirror}`）；两处产品修复在执行时尚未提交，入库后须回填实际 commit。
- 命令：`PATH="$HOME/go/bin:$PATH" python3 scripts/validation/suite/run_suite.py --skip browser --skip benchmark`（第 4 轮整轮耗时 222.8s；按要求跳过性能测试）。
- 四轮收敛与关键修复：
  - 第 1 轮（57 passed / 49 failed，1094.9s）：暴露 2 处真实产品缺陷——① `extern/valkey-9.2.1/src/slots_async.c` 事件回调内 `alsoPropagate` 未刷出导致 `blocked.c:431 'server.also_propagate.numops == 0'` 断言中止，引发 `cluster` 及后续步骤连锁失败；② `pkg/proxy/mapper.go` 未禁止 `HELLO`，导致 `redis-py 8.1.0` 透传 `HELLO 3` 切换共享后端连接为 RESP3（`bad resp type <unknown-0x25>`）。另暴露新增 `valkey`/`mirror` 脚本漏调 `ManagedProcess.start()`。
  - 第 2 轮（97 passed / 9 failed，337.7s）：两处产品修复在真机全部确认生效——`codis-server` 0 崩溃，`cluster`/`proxy`/`acl`/`qps`/`migration`/`ha` 全绿，FE 远端直连 Playwright 10 passed / 4 `@serverOnly` skipped / 0 failed；剩余 8 处为新脚本断言细节（A2 密码探测、A3 二进制 `-DUMP`、A5 不可压缩载荷限速、A6 `INFO server` 段、A7 `expect` callable、`mirror` proxy 三元组 xauth 与 ACL 同步判定）+ 1 处既有 Linux flaky。
  - 第 3–4 轮（103/3 → **105 passed / 1 failed / 4 skipped**，222.8s）：补齐 A3 同 tag 种子键 `{fence}:other` 与 `mirror-acl-linkage` 对 `redis-py 8.x` `NoPermissionError` 兼容后，`valkey` 10/10、`mirror` 6/6 全绿；快速复验（`--fast --only valkey --only mirror`）16/16 `EXIT=0`。
- 第 4 轮整轮结果（原文自 `.runtime/codis-val-1204/round4/suite/suite-20261204T152914Z.md`）：

| 步骤 | 脚本 | 结果 | passed/failed/blocked/skipped | 耗时(s) |
| --- | --- | --- | --- | --- |
| env-host | `env/collect_env.py` | passed | 0/0/0/0 | 0.3 |
| build | `build/run_build_contract.py` | passed | 7/0/0/1 | 66.6 |
| gate | `redis8/run_functional_gate.py` | failed（既有 Linux flaky） | 2/1/0/2 | 29.6 |
| security | `security/run_dependency_audit.py` | passed | 6/0/0/0 | 23.5 |
| setup / env-cluster | `env/setup_cluster.py` / `collect_env.py` | passed | 0/0/0/0 | 13.8 |
| valkey | `valkey/run_valkey_engine.py` | passed | 10/0/0/0 | 11.7 |
| cluster | `cluster/run_cluster_functions.py` | passed | 8/0/0/0 | 9.5 |
| proxy | `proxy/run_proxy_functions.py` | passed | 7/0/0/0 | 6.0 |
| acl | `acl/run_acl.py` | passed | 18/0/0/0 | 7.9 |
| qps | `qps/run_qps_limit.py` | passed | 11/0/0/0 | 2.8 |
| mirror | `mirror/run_mirror.py` | passed | 6/0/0/0 | 6.9 |
| pitr | `pitr/run_pitr.py` | skipped（S17 固定 skip） | 11/0/0/1 | 14.9 |
| rdb | `rdb/run_rdb_analysis.py` | passed | 7/0/0/0 | 1.0 |
| migration | `migration/run_migration.py` | passed | 8/0/0/0 | 14.5 |
| browser | `browser/playwright` | skipped（Round 2 本地直连 10/0/0/4 已验） | 0/0/0/0 | 0.0 |
| benchmark | `perf/run_benchmark.py` | skipped（按要求不测性能） | 0/0/0/0 | 0.0 |
| ha | `ha/run_ha.py` | passed | 4/0/0/0 | 12.7 |
| teardown | `env/teardown_cluster.py` | passed | 0/0/0/0 | 1.1 |

- 浏览器与发布产物：第 2 轮（已含全部产品修复）本地 Playwright 直连 `EIP:8080/18080` **10 passed / 4 `@serverOnly` skipped / 0 failed**，`fe-remote-stats.txt` 确认显示 `server_name=valkey valkey=9.2.1`，临时安全组规则已撤销；`make build-platform-artifact` 已校验 `bin/linux-amd64/` 完整目录结构（第一轮留证 `phase3-artifact.txt`）。
- 证据路径（本地，不入库）：`.runtime/codis-val-1204/ROUND4.md`、`round4/suite/`（46 个证据与日志）、`round2/browser/`、`phase3-artifact.txt`、`fe-remote-stats.txt`、`RELEASED.md`（环境已销毁，远端 187 个文件已保全至 `released/realmachine/`）。详细专项记录见 [valkey9_codis_server_zh.md](valkey9_codis_server_zh.md) 与 [proxy_mirror_zh.md](proxy_mirror_zh.md)。
- 实测差异 / 遗留：
  - 唯一失败为 `gate` → `make gotest` → `TestACLDBUnboundUserSelectTakesEffect`（`pkg/proxy/acl_db_routing_test.go:226`），对照实验在同机纯 HEAD 与修复树各跑 10 次均 7 过 3 败（macOS 20/20 全过），确认系既有 Linux flaky，单开 issue 追踪；
  - 性能测试、Mirror 延迟对比、A6 30 分钟长稳压测本轮按要求未执行；`linux/arm64` 与多机跨网段布局未覆盖。
- 结论：**功能与集成面通过**（产品零崩溃，所有功能脚本与远端浏览器均通过）。

### 6.8 LOCAL-2026-12-15

本轮为 macOS 本地复核，HEAD `8a4d0c0a` 加工作区改动，未登记为 Linux 验收。按[运维任务覆盖表](script_coverage_zh.md)统计，默认场景触达 25/57 项，开启浏览器与基础压测后为 28/57 项。每项至少有一个现场断言，具体缺口见表。

- 采用单机布局，所有服务仅监听回环地址，使用临时端口，无云主机或安全组变更。Apple M2 Pro，12 逻辑 CPU、16 GiB 内存，Darwin 27.2.0 arm64。两组各一主一从，两个 Proxy、Dashboard、FE 和单成员 etcd。
- 根模块用 Go 1.27.5、`golang.org/x/net v0.64.0` 构建，保留 `go 1.26.1`。仓库 Valkey 9.2.2，另从同版本源码在临时目录构建启用 TLS 的测试服务端。etcd 3.7.4 来自本机 Go 模块源码，单独用 Go 1.27.4 编译，二进制 SHA-256 为 `874f1c4a8c803f6cbb010a970f5054154bf9951c2586f230df6045bd25b6fc09`。
- Python 3.15.2、redis-py 8.2.1、Node.js 26.14.0。Playwright 在本机驱动 Chromium，76 项离线用例和 17 项集群用例均通过，未执行远端 EIP 模式。
- 本地证据为 `.runtime/realmachine/suite-20261215T030300Z-c01d5bc7.json`、同名 Markdown 和各步骤 JSON。执行前已准备二进制、Python 依赖、Playwright 及独立的 TLS 服务端。下例中 `ETCD_BIN` 和 `KIBIKV_TEST_TLS_SERVER` 指向相应可执行文件。

```bash
PATH="$HOME/go/bin:$PATH" GOFLAGS=-count=1 \
KIBIKV_TEST_KIBIKV_SERVER="$PWD/bin/kibikv-server" \
KIBIKV_ETCD_SERVER_BINARY="$ETCD_BIN" KIBIKV_TEST_TLS_SERVER="$KIBIKV_TEST_TLS_SERVER" \
python3 -B scripts/validation/suite/run_suite.py --etcd-bin "$ETCD_BIN" \
  --product kibikv-review-final --with-gotest --with-browser --with-benchmark \
  --benchmark-n 20000 --benchmark-c 12 --benchmark-pipeline 4 --benchmark-keyspace 2000
```

整套用时 860.4 秒，210 项通过，0 项失败，0 项阻塞，2 项跳过。构建已执行，gate 跳过重复构建。PITR 的 S17 仍未定义截断期间取消的验收语义，保留跳过。环境采集、建群和拆除按步骤计，不产生用例数。

| 步骤 | 状态 | 通过 | 跳过 | 秒 |
| --- | --- | ---: | ---: | ---: |
| `env-host` | passed | 0 | 0 | 0.7 |
| `build` | passed | 8 | 0 | 203.6 |
| `gate` | passed | 3 | 1 | 136.1 |
| `security` | passed | 6 | 0 | 137.4 |
| `setup` | passed | 0 | 0 | 13.3 |
| `env-cluster` | passed | 0 | 0 | 0.6 |
| `valkey` | passed | 11 | 0 | 13.2 |
| `cluster` | passed | 8 | 0 | 10.2 |
| `proxy` | passed | 10 | 0 | 8.4 |
| `acl` | passed | 18 | 0 | 8.4 |
| `qps` | passed | 12 | 0 | 4.4 |
| `mirror` | passed | 6 | 0 | 21.8 |
| `pitr` | skipped | 11 | 1 | 13.2 |
| `rdb` | passed | 8 | 0 | 1.8 |
| `migration` | passed | 8 | 0 | 12.8 |
| `browser` | passed | 93 | 0 | 260.5 |
| `benchmark` | passed | 4 | 0 | 0.6 |
| `ha` | passed | 4 | 0 | 12.0 |
| `teardown` | passed | 0 | 0 | 1.1 |

**核对结果**

- 范围迁移通过 `--slot-action --create-range` 搬移 slot 0–31，收敛前完成 252 轮读写，全程 504 轮零错误。100 个静态键覆盖全部迁移 slot，另有 100 个动态键和 100 个范围外键，四个主从实例均完成逐键核对。
- 每个 Proxy 的 10 条 INCR 仅 1 条成功、9 条拒绝，全部主库合计增量为 1。全局查询命中两个不同主库。会话只在 Legacy 执行，Linux Reactor 仍待复验。
- PITR 成功后核对主从探针和 512 个维护 slot，删除任务后确认解锁。RDB 两期总数相同，检测到新增、消失、增长各 1 个键。迁移校验在故意改动 1 个 Hash 字段后返回 299 相同、1 差异，报告拒绝通过，恢复后再验一致。
- HA 注入故障后约 2.03 秒观测到升主，5 次探测中 3 次发生错误，随后代理读写恢复，旧主重新挂为副本。用例验证恢复能力，切换窗口存在请求错误。清理报告确认 9 个进程已处理，端口释放且工作目录已删除。

**复现与补充验证**

- 旧脚本曾因缺少 `etcdctl` 和启动日志截断误报。旧范围用例仅改映射，持续写入还可能掩盖数据丢失。新脚本分别核对本地注册租约、完整启动拒绝原因及真实数据迁移结果。
- 原工具链下 `govulncheck` 报告 6 项。只更换 Go 后仍有 [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051)。更新根模块依赖后复测输出 `No vulnerabilities found.`。npm 审计仍有一项 AngularJS 1.8.3 已登记的高危风险。
- 前一轮 `20261215T025011Z` 的 `TestRawRefcountBackendClose` 出现负数。最小用例复现了上一轮异步释放误扣下一轮诊断计数。隔离计数后通过 100 次最小用例、30 轮关闭场景及 3 轮目标竞态测试。单键原始帧微基准仍为 0 allocs/op。最终 gate 的 `make gotest` 有 1859 个顶层测试通过，9 个子进程辅助入口和 3 个独立测量跳过，均不重复计入套件合计。
- `20261215T025921Z` 将建群超时设为 3 秒，套件按预期失败并清理 5 个已启动进程。`20261215T030548Z-fdee8446` 用单组、单 Proxy、无 FE 复核缺少条件的情形，返回 2 并拆除。`20261215T031626Z-a3917fa7` 用 Python 3.10.22 运行迁移、集群、代理、QPS、RDB 与 HA 子集，44 项通过。
- 独立扩展压测包含 memtier 2.6.2，15 项测量流程通过。本地证据 `.runtime/validation-review/perf-1797303234.json.result.json`。使用小规模负载，与其他验证共享本机资源。吞吐与延迟不作为正式基线。
- 进程身份检查收紧后，`20261215T032056Z-af2bfb58` 用 `--fast --skip security --with-benchmark` 复跑功能与拆除，107 项通过、4 项跳过、无失败和阻塞，12 个端口均释放。另在一次性集群预先启动 HA，实测 `--only ha-promotes-replica` 被预检拦住，两个原进程均存活。随后用 `--keep-dir` 停机并保留目录，再次拆除成功。
- 脚本单测在 Python 3.10、3.11、3.12、3.14 和 3.15 上均通过 63 项。20 个命令入口通过 `--help` 检查。Go 1.26.1 的只读模块构建与诊断计数回归通过，Go 1.27.5 的 `go vet ./...`、分配器标签测试和模块校验通过。

### 6.9 LOCAL-2026-12-15

新增 29 项独立验证，按[清单](script_coverage_zh.md)逐项绑定用例。与 6.8 相同的 Mac 和本地工具链，HEAD `8a4d0c0a` 加工作区改动。独立场景只监听回环地址，临时产品和单成员 etcd 由脚本管理，未创建云主机或修改外部集群。本次不登记为 Linux 验收。

- 首次合跑 `20261215T040457Z-027b2139` 通过 28 项。限速用例以目标首次看见数据为计时起点，首批刷写晚于获得额度，后续 57 个键只计入 2.600 秒，产生误报。
- 复测改为全量一致后从源端发起 60 次增量 SET，检查提交足够快，再等目标端 60 个值全部更新。四个写入车道共享每秒 20 次额度，第一条可立即发送，下限为 2.950 秒。单项复测 `20261215T040940Z` 实测 2.956 秒。随后断开复制连接，核对部分续传、无重复 INCR 和 62 个键的终态报告。
- `ops-archive` 以真实 Dashboard 读写回环对象接收器。单项复测 `20261215T040816Z` 另在隔离目录模拟两套归档过期，确认只清理旧集、保护最新完整集并拒绝窗口外操作。未检查云厂商兼容性、分片上传和跨机恢复。
- 第一轮全量套件 `20261215T041022Z-d6b23e37` 通过 239 项，失败和阻塞均为 0，跳过 2 项。Python 3.10.22 独立复跑 `20261215T041504Z-8dbb10aa` 的 29 项全部通过。
- 宿主机遗留的 `KIBIKV_DASHBOARD_KEY_FILE` 指向无效文件时，管理 CLI 读取失败导致临时集群等待 90 秒后报错。在独立脚本内隔离宿主的管理身份和 etcd 配置后，`20261215T042252Z-2fcc3e1e` 带无效测试配置通过 29 项。另在未提供 TLS 内核时只选 `tls`，返回 2，3 项均为 `blocked`。
- 原超时路径会强制终止独立脚本，未运行清理逻辑。修复后在建群第 6 秒分别触发 `operations` 超时（`20261215T042506Z-7f9d3e7b`）和 `tls` 中断（`20261215T042513Z-8c90fd5b`），两次均返回 1。逐一检查当时清单中的 5 个进程和 6 个端口，均已释放，私有目录已删除。
- 收紧错误分支后单独复测 10 项，全部通过。业务拒绝同时核对 HTTP 800 和错误原因。对下游只返回统一错误的 Proxy 证书重载，另核对无效证明和旧代际请求均未改变生效身份。

完整套件执行命令使用本地单机环境，`ETCD_BIN` 和 `KIBIKV_TEST_TLS_SERVER` 为已准备的二进制绝对路径。

```bash
PATH="$HOME/go/bin:$PATH" GOFLAGS=-count=1 \
KIBIKV_TEST_KIBIKV_SERVER="$PWD/bin/kibikv-server" \
KIBIKV_ETCD_SERVER_BINARY="$ETCD_BIN" KIBIKV_TEST_TLS_SERVER="$KIBIKV_TEST_TLS_SERVER" \
python3 -B scripts/validation/suite/run_suite.py --etcd-bin "$ETCD_BIN" \
  --product kibikv-ops-final --with-gotest --with-browser --with-benchmark --with-tls \
  --benchmark-n 20000 --benchmark-c 12 --benchmark-pipeline 4 --benchmark-keyspace 2000
```

最终套件 `20261215T042931Z-2d0454cd` 耗时 1079.2 秒，退出码 0。21 个步骤合计通过 239 项，失败 0 项，阻塞 0 项，跳过 2 项。gate 复用 build 的构建结果，PITR 在截断期间取消的 S17 语义尚未定稿。两项跳过均在既有清单内。

本地证据保存在 `.runtime/realmachine/`，汇总文件为 `suite-20261215T042931Z-2d0454cd.json` 和同名 Markdown。按 `<step>-20261215T042931Z-2d0454cd.json` 读取各步骤明细。

| 步骤 | 状态 | 通过 | 跳过 | 耗时（秒） |
| --- | --- | ---: | ---: | ---: |
| `env-host` | passed | 0 | 0 | 0.4 |
| `build` | passed | 8 | 0 | 156.3 |
| `gate` | passed | 3 | 1 | 129.2 |
| `security` | passed | 6 | 0 | 133.1 |
| `operations` | passed | 26 | 0 | 249.2 |
| `tls` | passed | 3 | 0 | 28.4 |
| `setup` | passed | 0 | 0 | 13.4 |
| `env-cluster` | passed | 0 | 0 | 0.6 |
| `valkey` | passed | 11 | 0 | 14.1 |
| `cluster` | passed | 8 | 0 | 11.4 |
| `proxy` | passed | 10 | 0 | 8.7 |
| `acl` | passed | 18 | 0 | 7.6 |
| `qps` | passed | 12 | 0 | 4.1 |
| `mirror` | passed | 6 | 0 | 21.9 |
| `pitr` | skipped | 11 | 1 | 13.1 |
| `rdb` | passed | 8 | 0 | 1.2 |
| `migration` | passed | 8 | 0 | 13.1 |
| `browser` | passed | 93 | 0 | 262.0 |
| `benchmark` | passed | 4 | 0 | 0.6 |
| `ha` | passed | 4 | 0 | 9.6 |
| `teardown` | passed | 0 | 0 | 1.2 |

**核对结果**

- 将本次通过的步骤、用例 ID 和 Playwright 各文件结果与 57 行任务逐条核对。默认步骤对应 51 行，另有 TLS 后端 3 行、浏览器 2 行和基础压测 1 行。新增 29 项全部通过，93 项浏览器用例包含 76 项离线测试及 17 项集群测试。离线测试不计入运维任务的联调覆盖。
- `ops-migration-tuning` 的 60 次增量写耗时 2.966 秒，部分续传 1 次，最终 62 个键一致。两组各完成一次计划切换，其中一组由 3 个同机 Sentinel 协调。HA 另行模拟主库故障，约 1.54 秒观测到升主，4 次探测中 1 次发生错误，随后恢复。
- Python 3.10.22 的 `20261215T043029Z-1ec20312` 使用 `ETCD_BIN`、`--tls-server` 和无效的宿主管理配置执行 29 项。全部通过，增量写耗时 2.955 秒。Python 3.10、3.11、3.12、3.14 和 3.15 各通过 74 项脚本单测，21 个命令入口通过 `--help` 检查。
- gate 的 `make gotest` 通过 1859 个顶层测试，跳过 12 个（9 个子进程辅助入口及 3 个独立测量）。`govulncheck ./...` 未报告漏洞。`npm audit` 仍报告 AngularJS 1.8.3 的 1 项高危风险，按既有例外处理。
- 两步独立验证共回收 11 个临时产品，包含空恢复目标。共用集群拆除报告处理 9 个进程，12 个端口已释放，工作目录已删除。指标、Webhook、S3 接收器和摘流钩子都在本机。未验证外部负载均衡、跨版本替换、远端通知或多机故障，基础压测不作为 Linux 性能基线。

### 6.10 LOCAL-2026-12-15

macOS arm64，`eb8aa95c` 加本轮文档和验证脚本改动，Go 1.27.5，etcd 3.7.4，仓库构建的 Valkey 9.2.2。仅验证本机单成员协调器和回环集群。

- 覆盖表一致性单测改前发现缺少“接管核对、未完成记录与确认归档”。补齐 `ops-recovery` 和对应行后通过。首次联调发现 Admin 输出被日志长度限制截断，改为解析完整 JSON 后单项通过。
- `20261215T154117Z-f2e7c05f` 复测 `ops-rollout`、`ops-read-routing`、`ops-acl-roles`、`ops-recovery`，4 项通过。接管场景在锁定 slot 后拒绝 SHUTDOWN，重启 Dashboard 后仍可读取接管前的记录。维护未解除、版本过期和重复确认均被拒绝。显式移除维护后，按原锁版本和记录版本归档，结果保持 `unknown`，主库进程与恢复点前后探针不变。
- 3 个独立产品均已拆除并核实端口释放。未验证实际停机后的跨机接管、生产摘流或 Linux 行为。

### 6.11 ENV-05 · 单机首轮

#### 结论

**失败**。host1 单机首次全量，套件 01:43:53–01:50:17，耗时 383.4 秒。版本为 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8`。原始工作树干净，无产品补丁。以下均为 2026-12-23 UTC，计数按通过 / 失败 / 阻塞 / 跳过排列。排除压测与性能验收。构建及本地端到端通过，Python 覆盖清单与 Go 超时重试指标检查失败。后续独立执行见 6.12。

#### 环境与部署

三台临时 Linux ECS 位于同一可用区、同一子网，集群通信走私网。每台 4 vCPU、8 GiB 内存、40 GiB 系统盘，无独立数据盘。§6.11–6.22 按场景标识各轮验证，原始运行编号和资源清单仅保存在私有归档中。测试结束后已[释放三机及配套资源](env05_linux_regression_zh.md#云资源释放核验)。

Ubuntu 22.04.5 x86_64，内核 5.15.0-186-generic。host1 使用 Go 1.27.5、GCC 11.4.0、Make 4.3、Python 3.10.12 和 redis-py 8.1.0。原生 Valkey 9.2.2，Proxy / Server SHA256 前 12 位为 `6b6c2debe955` / `1bcfbc7c7b37`。各机直接下载 etcd 3.7.4 及同版 etcdctl，包的 SHA256 为 `a0d47d07d081c12611fe69dc81a16ae8dd758401c0fe3a83d508823a1dac558e`，已对照上游清单。单独编译 `BUILD_TLS=yes` 内核，SHA256 前 12 位 `345ea5b8a215`。host2、host3 此时未启动业务。host1 产品别名 A，本轮套件未进入共用集群建群步骤，布局、租约、锁、跨机故障与 HA 均未在此套件验收。

#### 执行与结果

host1 以 `run_suite.py --product <A> --groups 2 --replicas 1 --proxies 2 --etcd-bin <etcd> --with-tls --skip browser --skip benchmark --stop-on-failure` 执行。套件退出 1，合计 **9 / 1 / 0 / 2**。下表 Python 和 Go 独立计数，不重复加入套件。

| 阶段 | 执行点与命令 | 退出码或状态 | 通过 / 失败 / 阻塞 / 跳过 | 用时 | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- | --- |
| Python 预检 | host1 · `python3 -B -m unittest -b scripts/validation/*/test_*.py` | 1 | 73 / 1 / 0 / 0 | 1.24 s | 63 项运维矩阵中有 3 项证据为空占位 | `unittest.log` |
| env-host | host1 · `collect_env.py` | 0 | 0 / 0 / 0 / 0 | 0.11 s | 已采集构建前环境 | `env-host-*.json` |
| build | host1 · `run_build_contract.py` | 0 | 7 / 0 / 0 / 1 | 179.48 s | 原生构建、CLI、配置和无系统 Redis 环境通过，未重复 gotest | `build-*.json` |
| gate | host1 · `run_functional_gate.py --skip-build` | 1 | 2 / 1 / 0 / 1 | 203.76 s | 复用 build-all，产物及 e2e 通过，gotest 失败 | `gate-*.json` |
| Go 顶层 | host1 · `make gotest` | 2 | 2094 / 1 / 0 / 14 | 含于 gate | 见 A02 | `gotest.log` |

Go 顶层跳过 14 项。9 项为 Admin 拓扑错误、Dashboard 启动、FE 契约与启动、Proxy 启动、两项注册崩溃、K5 写错误、迁移辅助进程。另有仅非 Linux 的 `TestReactorNonLinuxFallback`、仅 Mac 的 `TestMacSharedPair` 及未开启的 `TestV8FEConcurrentProxy`、`TestScanV7Measurements`、`TestK5ThroughputMeasurement`。逐项名称见 gate 子报告 `gotest.data.top_level_tests.skipped`。 gate 后 security 至 migration 以及 HA 受停止条件影响。teardown 无共用集群，浏览器另设一次性产品，未运行 benchmark。

#### 单独产品的浏览器复核

本轮使用 Ego Lite（`ego-browser`）执行浏览器检查，未运行 Playwright。独立脚本沿用仓库锁定版本的操作和断言，网络观察、时钟和选择器与原运行器存在差别。下表按最后一次逐例核对结果计数，原始异常另留记录，不提供 Playwright 的 flaky 统计。

| 范围 | 通过 / 失败 / 阻塞 / 跳过 | 实测与限制 | 证据 |
| --- | --- | --- | --- |
| 离线控制台 | 83 / 0 / 0 / 0 | 同版静态资源与回环模拟响应。虚拟时钟用例改用实际观察窗口。CSV 导出和任务页收起记录的指针路径受阻，键盘操作通过，原鼠标路径待查 | 离线交互记录 |
| 远端一次性产品 | 10 / 0 / 0 / 7 | 直连 host1 的 8080、18080，核对产品名。5 页、ACL 增删、限流设置与撤销、PITR 非法时间与失败任务清理。首次有 503，重试后仍缺 tasks.js，以上仅为对应交互断言，完整无错加载未通过 | 单机页面记录 |

一次性产品 A-FE 单独建群，开启 AOF 和 PITR，Dashboard、FE 与两 Proxy 监听所有网卡，后端仅回环。4 条路由、2 条租约就绪，结束后按原始清单拆除 9 个进程，错误列表为空，工作目录和端口已释放，见 `fe-cleanup.json`。7 个 `@serverOnly` 依赖服务器本地端口或文件，分别为缓存 1、诊断 2、PITR 成功窗口 1、RDB 2、迁移 1。离线结果不外推 Linux 实测。三机页面单列在 6.13。

#### 问题与复验

| 编号 | 原始失败与影响 | 复现及证据 | 处置与复验 | 遗留与负责人 |
| --- | --- | --- | --- | --- |
| A01 | 运维任务证据列禁止空值和占位符 | `test_operations.py:28`。当版 `script_coverage_zh.md` 第 38、86、87 行为 `—` | 保留首次失败，未修改表或断言 | 验证维护者应补实测证据并统一覆盖规则 |
| A02 | `TestOTelBackendTimeoutAndRetry` 未收齐超时或重连指标 | `telemetry_io_test.go:35` 报 `missing timeout or reconnect` | 6.12 同版单项 5/5 通过，第二次整套中该项通过 | 间歇性，未锁定根因。Proxy 维护者跟踪 |

#### 证据与回收

host1 的单机证据包已与远端比对 SHA256 并解包核查。保留 `suite.json`、`suite.log`、`plan.txt` 和版本摘要。本轮未提交修复。

### 6.12 ENV-05 · 单机续跑

#### 结论

**失败**。6.11 失败后的独立单机续跑，01:51:16–02:04:27，791.8 秒。版本为 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8`。原始工作树干净，无产品补丁。以下均为 2026-12-23 UTC，计数按通过 / 失败 / 阻塞 / 跳过排列。排除压测与性能验收。复核五项分发摘要后复用 6.11 同批构建与独立 TLS 内核，未启用 fast。整套中 gate 与 security 失败。运维、TLS、引擎及主集群业务场景有直接实测，PITR 仍有一项未执行。

#### 环境与部署

沿用 §6.11 的三台主机和私网拓扑。

Ubuntu 22.04.5 x86_64，内核 5.15.0-186-generic。host1 使用 Go 1.27.5、GCC 11.4.0、Make 4.3、Python 3.10.12 和 redis-py 8.1.0。原生 Valkey 9.2.2，Proxy / Server SHA256 前 12 位为 `6b6c2debe955` / `1bcfbc7c7b37`。各机直接下载 etcd 3.7.4 及同版 etcdctl，包的 SHA256 为 `a0d47d07d081c12611fe69dc81a16ae8dd758401c0fe3a83d508823a1dac558e`，已对照上游清单。依赖审计使用 host1 的 govulncheck 1.11.0 和 npm 8.5.1（Node 12.22.9）。使用独立产品 A2。单机回环动态端口，一个本机 etcd、Dashboard、FE、两 Proxy、两组各一主一副，slot 0–511 与 512–1023。建群前键数 0，环境报告含本轮产品锁，两个发现视图、两条租约和 4 条路由检查均就绪。独立运维与 TLS 使用各自新产品。此轮不证明跨机故障恢复。

#### 执行与结果

执行 `run_suite.py --product <A2> --groups 2 --replicas 1 --proxies 2 --etcd-bin <etcd> --with-tls --skip build --skip browser --skip benchmark`，保留各项原断言，允许独立步骤在前项失败后继续。退出 1，**132 / 3 / 0 / 2**。去重后与 6.11 的构建步骤合计 145 条记录，按第二次 gate 统计为 **139 / 3 / 0 / 3**。两次门禁各有一项不同的 Go 顶层失败，两条均按失败留档。

| 阶段 | 执行点与命令 | 退出码或状态 | 通过 / 失败 / 阻塞 / 跳过 | 用时 | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- | --- |
| env-host | host1 · `collect_env.py` | 0 / passed | 0 / 0 / 0 / 0 | 0.34 s | 采集干净 HEAD 与构建环境 | `env-host-*.json` |
| gate | host1 · `run_functional_gate.py --skip-build` | 1 / failed | 2 / 1 / 0 / 1 | 188.72 s | gotest 失败，产物和 e2e 通过，复用构建 | `gate-*.json` |
| security | host1 · `run_dependency_audit.py` | 1 / failed | 4 / 2 / 0 / 0 | 183.87 s | Go 漏洞与另跑 go test 失败，npm 例外 | `security-*.json` |
| operations | host1 · `run_operations.py --profile operations` | 0 / passed | 27 / 0 / 0 / 0 | 259.62 s | 分权、准入、任务、均衡、备份、恢复与选举等 | `operations-*.json` |
| tls | host1 · `run_operations.py --profile tls` | 0 / passed | 3 / 0 / 0 / 0 | 28.83 s | 后端、证书重载、迁移端点 | `tls-*.json` |
| setup | host1 · `setup_cluster.py` | 0 / passed | 0 / 0 / 0 / 0 | 12.17 s | 2 组各 1 副本、2 Proxy，4 路核对 | `setup-*.json` |
| env-cluster | host1 · `collect_env.py` | 0 / passed | 0 / 0 / 0 / 0 | 0.39 s | 产品锁与运行态采集 | `env-cluster-*.json` |
| valkey | host1 · `run_valkey_engine.py` | 0 / passed | 11 / 0 / 0 / 0 | 25.79 s | A0–A8 功能范围 | `valkey-*.json` |
| cluster | host1 · `run_cluster_functions.py` | 0 / passed | 8 / 0 / 0 / 0 | 10.80 s | 拓扑、slot 迁移、均衡与注册 | `cluster-*.json` |
| proxy | host1 · `run_proxy_functions.py` | 0 / passed | 10 / 0 / 0 / 0 | 8.57 s | 发现、协议、会话、鉴权与缓存 | `proxy-*.json` |
| acl | host1 · `run_acl.py` | 0 / passed | 18 / 0 / 0 / 0 | 7.22 s | 授权、拒绝与同步 | `acl-*.json` |
| qps | host1 · `run_qps_limit.py` | 0 / passed | 12 / 0 / 0 / 0 | 3.94 s | 限流、重放及后端写入计数 | `qps-*.json` |
| mirror | host1 · `run_mirror.py` | 0 / passed | 6 / 0 / 0 / 0 | 21.60 s | 过滤、故障、背压与 ACL 联动 | `mirror-*.json` |
| pitr | host1 · `run_pitr.py` | 2 / skipped | 11 / 0 / 0 / 1 | 14.19 s | 主流程通过，截断中取消未执行 | `pitr-*.json` |
| rdb | host1 · `run_rdb_analysis.py` | 0 / passed | 8 / 0 / 0 / 0 | 1.96 s | 导出、分析、历史与清理 | `rdb-*.json` |
| migration | host1 · `run_migration.py` | 0 / passed | 8 / 0 / 0 / 0 | 12.28 s | 扫描、RDB、增量与反向迁移等 | `migration-*.json` |
| ha | host1 · `run_ha.py` | 0 / passed | 4 / 0 / 0 / 0 | 10.62 s | 进程、升主与拓扑恢复 | `ha-*.json` |
| teardown | host1 · `teardown_cluster.py` | 0 / passed | 0 / 0 / 0 / 0 | 0.85 s | 停止 9 个进程，释放端口和目录 | `teardown-*.json` |

- Go 顶层 2094 / 1 / 0 / 14。Go 顶层跳过 14 项。9 项为 Admin 拓扑错误、Dashboard 启动、FE 契约与启动、Proxy 启动、两项注册崩溃、K5 写错误、迁移辅助进程。另有仅非 Linux 的 `TestReactorNonLinuxFallback`、仅 Mac 的 `TestMacSharedPair` 及未开启的 `TestV8FEConcurrentProxy`、`TestScanV7Measurements`、`TestK5ThroughputMeasurement`。逐项名称见 gate 子报告 `gotest.data.top_level_tests.skipped`。 另一次 security 中的 go test 单列，不累计。
- gate 的 `build-all` 复用，PITR 的 `pitr-cancel-in-truncate` 因 S17 行为未定固定跳过。6.11 的构建中另有一次可选 gotest 未选。未运行 benchmark，QPS 只验功能。浏览器使用 ego-browser，详见 6.11 的独立产品记录。
- 单机 HA 四项通过，覆盖主库进程故障、升主和人工恢复。故障窗口见 `ha-*.json` 与日志。无整机或三成员断多数派注入。独立运维覆盖直接与同机 Sentinel 协调切换、回环归档和恢复，未验证云端 S3 服务。

#### 问题与复验

| 编号 | 原始失败与影响 | 复现及证据 | 处置与复验 | 遗留与负责人 |
| --- | --- | --- | --- | --- |
| A02 | 首轮 OTel 指标采样不全 | `focus.log` 和第二次 gate | 同一 SHA，单项 `-count=5` 与本次 gate 中该用例均通过 | 无修复 SHA，保留首轮失败 |
| A03 | Legacy 丢失写确认后首次 GET 返回连接重置 | `TestEngineContractLostWriteReply/legacy`，后端仅记录一条 SET，Reactor 通过 | 单独 `-count=5` 为 5/5，见 `lost.log` | 不足以判重放，重连时序待 Proxy 维护者复核 |
| A04 | 安全步骤的 Go 测试出现源目标未收敛 | `TestScanReaderKSNConsistency` 30.24 s 失败，k:150 源为 burst:7、目标为 burst:6 | 单独 `-count=3` 为 3/3，见 `ksn.log` | 数据一致性风险，Shake 维护者跟踪 |
| A05 | govulncheck 返回 3，报告 3 个可达公告 | [GO-2026-6615](https://pkg.go.dev/vuln/GO-2026-6615)、[GO-2026-6508](https://pkg.go.dev/vuln/GO-2026-6508)、[GO-2026-6505](https://pkg.go.dev/vuln/GO-2026-6505) | 涉及 OTel 日志 SDK、日志及 trace 导出器，未改依赖 | 需依赖维护者修复并复审。npm 审计另有 AngularJS 1.8.3 一条 high，仅按仓库既有例外通过 |

#### 证据与回收

单机续跑的证据包与远端 SHA256 一致，含套件汇总、日志、预览及各步骤子报告。自动拆除报告中 `errors` 为空，`ports_released` 与 `workdir_removed` 均为 true。独立运维目录、端口和进程已核对，工作树未变。自动删除的临时组件目录未另留全量日志。

### 6.13 ENV-05 · 三机故障首轮

#### 结论

**失败**。三机专项按独立场景计 8 / 1 / 0 / 0，组 1 在 host2 整机故障时未在 90 秒内自动升主。人工恢复后才执行下一项。浏览器另计 4 / 1 / 0 / 0。版本为 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8`。原始工作树干净，无产品补丁。以下均为 2026-12-23 UTC，计数按通过 / 失败 / 阻塞 / 跳过排列。排除压测与性能验收。部署与故障验证 02:18:59–02:35:36，约 16 分 36 秒。离线预置及事后取证另计。本轮沿用 6.11 构建，以独立产品 B 逐台运行，未用单机清单驱动远端进程。

#### 环境与部署

沿用 §6.11 的三台主机和私网拓扑。

Ubuntu 22.04.5 x86_64，内核 5.15.0-186-generic。host1 使用 Go 1.27.5、GCC 11.4.0、Make 4.3、Python 3.10.12 和 redis-py 8.1.0。原生 Valkey 9.2.2，Proxy / Server SHA256 前 12 位为 `6b6c2debe955` / `1bcfbc7c7b37`。各机直接下载 etcd 3.7.4 及同版 etcdctl，包的 SHA256 为 `a0d47d07d081c12611fe69dc81a16ae8dd758401c0fe3a83d508823a1dac558e`，已对照上游清单。各机测试服务以前台方式运行，未启用自动重启和开机自启。组内无 Sentinel。用 HTTP、simple token 与独立角色 RBAC。独立会话口令和后端口令。Dashboard 按恢复需求开启计划切换，按 SOP 关闭 PITR。每台主机使用独立测试目录，三台主机位于同一可用区。

| 主机 | 私网组件与端口 | 业务初始布局 | 证据 |
| --- | --- | --- | --- |
| host1 | etcd 2379/2380、Dashboard 18080、FE 8080，按需 HA | Admin、构建和探针 | `host.json`，各阶段 unit 状态 |
| host2 | etcd 2379/2380、Proxy 1 业务 19000 / 管理 11080 | 组 1 主 6379、组 2 副本 6380，接管探针 | `config-*.out`、本机验证记录 |
| host3 | etcd 2379/2380、Proxy 2 业务 19000 / 管理 11080 | 组 2 主 6379、组 1 副本 6380 | `config-*.out`、本机验证记录 |

- 逐机核对构建摘要与版本。`--cluster-plan` 离线和在线均通过。Dashboard 和两个 Proxy 的 `--deployment-preflight=development` 通过，Proxy 为收尾时对照起始配置摘要后补验。TLS、管理认证、协调器链路和备份有预检提示，开发级通过不能推定生产准入。
- 首次三成员同一 cluster ID、唯一 leader host3，未授权读失败，产品前缀为 0。唯一 Dashboard 锁创建修订为 2。组 1 slot 0–511，组 2 slot 512–1023。核对 1024 个业务 slot、每入口 0–16383 SDK slot 连续覆盖、唯一自身节点、两个在线键及对应正值租期、FE 产品、复制 ID 和偏移。前置脚本初次按大写 TTL 取字段失败，按实测小写 `ttl` 和 `id` 重新核验后通过，未重建集群。
- 以 `--probe=keys` 对应的两个只读核对键和 `--probe=sample` 检查双入口。另做 4 路写入、两入口交叉读回、主从落点与删除验证。故障监测用预先复制的固定键。探针单次超时 3 秒，逐入口、逐组串行观察，轮间隔 1 秒。切换期间的错误窗口受采样粒度限制。

#### 执行与结果

以下为 9 项手工场景和 5 项额外页面检查。命令退出码及起止 UTC 见各机 `*.meta`、阶段 `events.log` 和关机、开机任务回执。

| 阶段 | 执行点与命令 | 退出码或状态 | 通过 / 失败 / 阻塞 / 跳过 | 用时 | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- | --- |
| 交叉复制 | host1 · `INFO replication`、SET / GET / DEL | 0 | 1 / 0 / 0 / 0 | 02:20:55 起 | 双向 4 路与主从数据均相符 | `initial-ready`、`move-before` |
| 跨机 slot 迁移 | host1 · `--slot-action --create --sid=136 --gid=2` 后迁回 1 | 0 | 1 / 0 / 0 / 0 | 02:21:56–02:22:11 | 实测标签 42、0 对应 136、801。两次稳定至少 1.5 s，目标主从有值，源端无残留，对照不变 | `move-to2`、`move-home`、`move-after` |
| 主库进程 | host2 · `systemctl stop <主库服务>` | 0 | 1 / 0 / 0 / 0 | 02:23:14–02:23:47 | 组 1 提升至 host3:6380，旧主受管，计划切回成功 | `process*` |
| 数据机 | host2 · 软关机后开机 | 云任务 SUCCESS，升主检查 1 | 0 / 1 / 0 / 0 | 02:24:11–02:29:45 | 剩余多数派和组 2 存活，组 1 未自动接管 | `data-during`、`data-proxyback`、`data-manual`、`data-after` |
| 控制机 | host1 · 同上，host2 独立采样 | SUCCESS | 1 / 0 / 0 / 0 | 02:30:02–02:31:44 | 剩余成员分别线性读成功，管理中断，两组读写正常 | host2 的 `control*`、`relock` |
| A6 ① | host1 · `etcdctl move-leader` | 0 | 1 / 0 / 0 / 0 | 02:33:01–02:33:10 | host3 转 host1，原锁与租约核对通过 | `leader-*` |
| A6 ② | host3 · nft 只隔离其与另两机的 TCP 2380 | 0 | 1 / 0 / 0 / 0 | 02:33:25–02:33:31 | 四条计数器命中，2379 可连接，另两成员健康，两入口读写正常，隔离已撤销 | `peer-*`、host3 的 `peer-end.txt` |
| A6 ③ | host2、host3 · 停两个 etcd 后原盘恢复 | 场景 0，查锁预期 1 | 1 / 0 / 0 / 0 | 02:33:55–02:34:15 | 线性读有界失败，Admin 查锁约 5.01 s 返回失败。数据面读写成功，恢复后原锁及租约核对通过 | `majority-*` |
| A6 ④ | FE、两 Proxy、Dashboard、两副本、两主、三成员依次退出 | 0 | 1 / 0 / 0 / 0 | 02:35:10–02:35:36 | 在线键撤销，锁返回 null，三机监听与进程无残留 | `exit-*` |
| FE 页面 | ego-browser 直连三机 FE，复核 5 页 | 失败 | 4 / 1 / 0 / 0 | 分次执行 | 概览、安全、RDB、迁移通过，PITR 页不符断言。未执行单机交互全套 | 三机页面记录 |

#### 故障与复验

- 进程故障于 02:23:17 停组 1 原主。两个入口在 02:23:18 各收到一次错误回复，未见错值。02:23:19 再读正常，02:23:20 确认新主。116 次读取中 114 次成功。旧主先以副本重入，再用直接计划切换的 check、start 和 verify 复核恢复，追平后配置落盘。
- 数据机故障 02:24:22 提交关机，02:24:43 云任务成功。组 1 的两个入口最后成功约 02:24:23，首次异常 02:24:24，自动切换等待 90 秒失败。故障机入口的组 2 自 02:27:15 恢复，存活入口组 2 始终可读。整机故障窗口 376 次读取，225 正常、36 不可达、43 错误、72 超时。旧主始终隔离，存活副本与故障前数据相符。
- 02:26:53 开机任务成功。02:27:14 恢复协调器，02:27:15 仅启动缺席的 Proxy。02:29:16 确认旧主进程停止无自启、512 个 slot 受锁、进程与复制历史匹配、候选偏移 5179 不低于基准 4642、故障前两类探针均可读。已停 HA，对唯一候选执行一次 `REPLICAOF NO ONE`，由 Dashboard 复核。两入口组 1 于 02:29:18 读回，02:29:20 读写恢复。两条复制链追平，02:29:40 完成计划切回，02:29:45 初始拓扑再验通过。未见错误值或缺键，未采集全量独立写流水，无法据此判定 RPO。
- host1 于 02:30:34 关机成功，02:31:14 开机成功。host2 的 388 次读取全部成功。Dashboard、FE、HA 随整机中断，旧锁正常释放。先复核原 etcd 成员与空锁，再恢复唯一 Dashboard。新 owner 的创建修订为 240。A6 前后三次扰动与最终退出前共 7 次核验 owner 与创建修订一致，未观察到第二持有者。leader、peer、失去多数派场景的 24、44、84 次读取均成功。失去多数派只测试有界存储读和查锁，未提交不确定的拓扑写入。

| 编号 | 原始失败与影响 | 复现及证据 | 处置与复验 | 遗留与负责人 |
| --- | --- | --- | --- | --- |
| B01 | 丢失一台兼任 Proxy 的数据机时组 1 无法自动恢复 | Dashboard 日志中离线 Proxy 多次 resync slots failed，`pkg/topom/topom_group.go` 的准备阶段下发失败回退。入口回来后已在 prepared，实测断链 292 s 超过 max_down 50 s，`pkg/topom/ha_candidate.go` 复核返回 HA promotion no longer confirmed | 人工恢复并完整复验，未改代码，未放宽检查 | Topom / HA 维护者需处理离线入口与候选复核的联动，修复后重跑整机场景 |
| B02 | 三机 PITR 页未出现“任务摘要” | 两次浏览器检查均见 HTTP 503。直连内网 FE 与 Dashboard 请求任务接口均为 HTTP 800、pitr is disabled。页面仅在加载成功后渲染摘要 | 保持三机 PITR 关闭，保留失败。浏览器另有 change-record.js、slot-inspection.js 静态加载 503 | 验证维护者需区分关闭态与开启态预期。公网链路异常独立跟踪，未证明是相同原因 |

#### 证据与回收

三台主机的证据包均已与远端校验，另存探针汇总与收尾快照。临时网络隔离和回滚定时器已撤销，业务端口已关闭，测试服务未设置开机自启。当时保留测试数据、配置、日志和 etcd 命名空间，供故障复核。

覆盖限于本轮角色、同一子网及软关机。未验证跨区、硬断电、多候选抢占、异机灾备、外部负载均衡、真实云 S3 分片、外部 OTel 告警闭环和跨版本回退。本轮三机未启用 mTLS，后续验证见[三成员换证](env05_linux_regression_zh.md#加密传输与三成员换证)。

### 6.14 ENV-05 · 故障修复复验

#### 结论

- **修复专项通过，未重做全量验收。** 复用 §6.13 的三台 ECS。在 host2 同时承载旧主与 Proxy 的情况下完成一次软关机自动升主。停机时使用存活入口读写两个组，开机后旧主受控回挂、追平，再执行计划切回。未人工提升，未放宽 50 秒候选断链上限。
- 版本为 master `3733bc454163e9cd2d81c5d83eb602a352fa87a8` 加未提交补丁。Linux 运行包见 `final.tgz`，38 个变更文件的清单 `final.sha256` 摘要前 12 位为 `dfe38bb42751`。最后另以 Go 测试文件映射增加全入口停服的拒绝断言，产品二进制未变。本轮于 2026-12-23 02:49:25–03:31:57 UTC 执行，约 43 分钟。
- 对照 §6.11–6.13 的 A01–A05、B01–B02。只复验受影响项目，未启动完整单机套件，未重跑原 ego-browser 路径、控制机关机、A6 扰动或性能测试。TLS 专项另行验证。没有套件级总数或可用来替代首次验收的全量结论。
- 测试服务和临时 unit 已清理，三台主机供后续复验使用。

#### 环境与部署

沿用 §6.13 的三台 Ubuntu 22.04.5 amd64 主机和私网拓扑。本轮另建产品、数据目录与 unit，不复用上轮命名空间。

| 角色 | 服务与端口 | 初始布局 | 证据 |
| --- | --- | --- | --- |
| host1 | etcd 2379/2380，Dashboard 18080，FE 8080，按需启用 HA，无 Sentinel | 构建、Admin、故障探针 | `host.json` 为构建前快照，产物见 `gate-env-*.out` |
| host2 | etcd 2379/2380，Proxy 19000/11080 | 组 1 主 6379，组 2 副本 6380 | 本机验证记录、`postboot-*.out` |
| host3 | 同 host2 | 组 2 主 6379，组 1 副本 6380 | 本机验证记录、host1 的 `data-during` |

- host1 使用 Go 1.27.5、GCC 11.4.0、Python 3.10.12，原生构建 Valkey 9.2.2。Server、Proxy、Dashboard 的 SHA256 前 12 位分别为 `49c58011403b`、`37507aa2789d`、`22132127e23d`。三机未启用 mTLS，Go 门禁复用已校验的上轮 TLS 测试二进制。本轮浏览器使用 Playwright 和 Chromium。
- 复用各机上轮已校验的 etcd 3.7.4，二进制摘要前 12 位 `6fcf4a133e47`，新三成员集群使用 HTTP + RBAC。初始前缀为空，未授权读失败，leader 为 host3。建群期间更换 Dashboard 前确认锁已释放，锁创建修订从 2 变为 33。关机前、故障中、回切后核实同一持有者和修订 33。
- 初始组 1 覆盖 slot 0–511，组 2 覆盖 512–1023。核对两个在线键及租约、各入口发现的 16384 个 SDK slot、FE 产品、两组主从复制 ID、偏移和四路读写，见 `initial`、`data-before`、`data-after`。三机场景、Linux 最终门禁与依赖审计分别归档。

#### 执行与结果

| 阶段 | 位置与实际检查 | 退出码或状态 | 通过 / 失败 / 阻塞 / 跳过 | 时长或 UTC | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- | --- |
| Python 预检 | host1 · `python3 -B -m unittest -b scripts/validation/*/test_*.py` | 0 | 74 / 0 / 0 / 0 | 1.25 s | 覆盖表检查恢复 | `python.log` |
| Linux Go 门禁 | host1 · `run_functional_gate.py --only gotest` | 0 | 2 / 0 / 0 / 0 | 184 s | gotest 和 gate-artifacts 通过 | `gate-final.json` |
| Go 顶层 | host1 · `make gotest`，启用真实依赖 | 0 | 2100 / 0 / 0 / 14 | 同上 | 按顶层事件去重，不和门禁相加 | `gotest.log` |
| 依赖审计 | host1 · `run_dependency_audit.py --skip-npm` | 2，skipped | 5 / 0 / 0 / 1 | 174 s | Go 扫描、构建、测试、Redis 3 移除和 Server 版本通过 | `security-final.json`、`audit` |
| 重点重复 | host1 · `go test -count=12`，Proxy、Shake 和 Topom 10 项 | 0 | 10 / 0 / 0 / 0 | 21 s | 120 次执行通过，不并入门禁 | `focused-summary.json` |
| 离线页面 | runner · Playwright `console.spec.js` | 0 | 84 / 0 / 0 / 0 | 259 s | 含 PITR 未启用路径，flaky 为 0 | `offline.json` |
| 三机页面 | runner · 直连 `fe-smoke.spec.js`，`KIBIKV_EXPECT_PITR=0` | 0 | 5 / 0 / 0 / 0 | 16 s | 概览、安全、分析、闪回、迁移，flaky 为 0 | `three-direct.json` |
| 主机软关机及恢复 | host2 · 软关机后开机 | 均 SUCCESS | 1 / 0 / 0 / 0 | 03:20:28–03:24:13 | 自动提升和人工回挂、计划切回均通过 | `data*`、`probe-summary.json` |
| 清理 | 三机 · 分批停止本轮服务并核对锁、租约和监听 | 0 | 1 / 0 / 0 / 0 | 03:24:38–03:25:24 | 在线键清空、锁为 null，12 个测试 unit 已移除 | `exit-*`、各机 `units-retired-*.out` |

- Go 顶层 14 项跳过与 §6.12 相同。9 个子进程辅助入口、2 项其他平台专用测试和 3 个未开启的独立测量，逐项名称见 `gate-final.json`。浏览器三机只选 5 页，未选的单机交互项不计跳过。
- 本轮跳过 npm 审计，未变更前端依赖。保留 §6.12 中 AngularJS 1.8.3 的 high 例外，不能将本轮审计记为全通过。后续审计结果见 §6.16。

#### 故障与恢复

1. 03:20:28 开始串行监测两入口和两组的已复制固定键，轮间隔 1 秒，单次超时 3 秒。03:20:47.618 提交关机，云端 03:20:52.252 开始，03:21:12.939 完成。host3 组 1 最后正常读为 03:20:52.511，03:20:53.517 起两次错误回复，03:20:55.534 恢复并连续正确。约 2 秒为采样观测值，不能据此承诺 RTO。
2. 03:20:55 Dashboard 记录一个入口已确认停服，准备和完成路由下发。组 1 主库变为 host3:6380，旧主仍在组内且未启用副本读。两个 etcd 成员健康，1024 个 slot 无锁，host3 入口两组读写删除通过。路由日志中有 1 个覆盖 512 个 slot 的待核对批次，存活入口 `confirmed`、退出入口 `not_sent`，见停机时的 `routes.json`。
3. 03:22:15 提交开机，03:22:39 云任务成功。核对启动标识变化且无测试服务自启。恢复原 etcd 成员，复核当前主库，停本轮 HA，旧主仅按副本身份接入。两组复制和数据追平后启动 host2 Proxy，03:23:10.955 两组均已读回。全量初始化后待核对批次清零，见重新接入后的 `routes.json`。
4. 03:23:54 开始计划切回，直接模式验证为 `switched`，配置已落盘，03:24:13 完成初始拓扑复验。两个入口各读两组、每组 121 次，共 484 次。host3 组 1 成功 119、错误 2，组 2 全部成功。host2 两组各成功 72，其余合计 69 次不可达和 29 次超时。未见错值或缺值，存活端临时写均有回执并按物理主库核对。未测试持续业务写入或异步复制的丢失量。

#### 问题与复验

以下各项修复均在上述未提交补丁中，本节编号为复验编号。首次失败记录与日志仍保留。

| 编号 | 现象与根因 | 修复与复验 | 遗留 |
| --- | --- | --- | --- |
| B01 | 软关机后 slot 锁仍等待离线 Proxy。该入口恢复时，候选断链已经超过允许时长 | Proxy 关闭服务后回报进程凭证，仅无 Sentinel 的自动提升可延后向该进程下发。故障中核对了具体路由日志，重入后已清零 | 硬断电、无回执、网络分区、Dashboard 重启或无存活入口均不可由本轮推定会自动提升。未覆盖多候选 |
| B02 | 关闭 PITR 仍请求任务列表，首次冒烟还收到了中间节点返回的错误页 | 关闭态明确提示、禁止新建，不请求任务列表。直连模式按开关分别断言。私网逐项读取 51 个首页资源，均为 200 且与源码一致，见 `assets-internal.json` | 公网逐个新建连接时 33 项成功、18 项连接中断，见 `assets.json`。首次页面请求超时，保留 `three.json`。直连五页通过不能确定上轮 503 的全部来源，网络路径仍待复查 |
| A01 | 联调证据列的 3 个占位符被预检拒绝 | 按原口径明确写出没有真机联调断言，保留缺口，74 项通过 | 未增加脚本覆盖声明 |
| A02、A03 | 重试计数先于握手完成，丢失写回执时旧写端清理可能误伤紧接着的 GET | 用真实成功回读确认重连，保留指标断言。先退出旧写端、清完旧队列再交付断流错误，不重放写。两项原用例及写端退出时序均通过 12 轮 | 丢失确认的写仍需业务核对 |
| A04 | KSN 同键的扫描、通知和删除可能乱序，旧值覆盖新值或残留 | 按 DB 和键分配连接，缺键时按序补删，限定队列总容量。收敛检查允许观察到删除中间态，最终仍逐键核对。修正子进程回收后连续 60 轮及最终 12 轮通过 | 首轮诊断出现的无报错提前退出未单独定因。未验证长稳及其他读取器 |
| A05 | §6.12 记录了 3 条可达 OTel 公告 | 升级 OTel 至 1.47.0，日志导出器至 0.23.0。Linux `govulncheck@v1.11.0 ./...` 未报告可达漏洞，`go mod verify` 通过 | 结论仅对该次数据库与依赖有效 |
| C01 | 本轮建群时一个已准备动作因同组副本入队而被判 `stale replication action`，状态滞留 `syncing` | 改为复核动作序号、节点、位置和上游。先确认两组物理复制，新 Dashboard 接管后仅移除已中断动作的失败标记。未重放复制命令。排队及替换保护复测 12 轮通过 | 旧动作状态不明时仍需人工核对 |
| C02 | 本轮未注入完整实机依赖的 Go 检查有 2057 通过、1 失败、55 跳过，粗时钟断言受调度延迟影响 | 用可控时钟逐周期精确断言，保留迟到 tick 路径。完整门禁和 12 次定点复验通过 | 不据此评价时延性能 |

#### 证据与回收

- 三台主机的 `evidence-b.tgz` 和 host1 的 `evidence-final.tgz` 已核对远端 SHA256 并解包。归档排除配置和密钥。原始版本、重试与失败结果独立保存。预检、非门禁试跑与后续复测分开统计。
- 仅删除本轮测试键。停探针、HA、FE、Proxy、Dashboard、副本、主库和三成员 etcd。协调器在线时复核在线键为空、锁为 null。清理本轮专用 unit 后，在两轮 Go 测试和重点复测结束时逐机再查无测试进程与端口残留，见 `after-tests-*.out`。当时保留隔离的测试目录、配置、构建产物和日志供复核。
- 收尾快照确认三台主机和监控正常，随后复用该环境开展 §6.15 的验证。

### 6.15 ENV-05 · 三机保护与恢复

#### 结论

**通过本轮三机功能和故障保护验证。** 软关机后自动提升，硬关机后缺少停服证据且断链超时，保护生效，需人工核对并恢复。硬关机期间受影响组不可用。不能据此承诺硬断电自动切换或零数据损失。

- 2026-12-23 03:42:00–04:08:06 UTC，含准备，共 26 分 6 秒。在 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8` 上验证未提交改动，含 §6.14 的修复、复制动作精确匹配及监控补充。59 份变动文件的清单 `final.sha256` 摘要前 12 位为 `2e810fb786ba`，另存补丁及两个未跟踪文件。构建后只补了指标字典、演示数据及其检查，核实构建输入未变。
- 复用原三机，集群走同子网私网。逐项验证进程故障、两台主机分别关机、host2 强制关机、停服证据丢失、管理链路隔离、Dashboard 重启和三成员 A6。每项恢复原布局后再开始下一项。未做性能测试，独立套件和后置 TLS 分开登记。

#### 环境与部署

Ubuntu 22.04.5，Linux 5.15.0-186-generic，amd64，主机规格同 §6.11。host1 使用 Go 1.27.5、GCC 11.4、Python 3.10.12。三机沿用已校验的 etcd 3.7.4，摘要前 12 位 `6fcf4a133e47`。HTTP + RBAC，新数据目录、产品和命名空间，初始 0 键，匿名读被拒。未启用 Sentinel、PITR 或三机 mTLS。

| 角色 | 组件及私网端口 | 部署和证据 |
| --- | --- | --- |
| host1 | etcd 2379/2380、Dashboard 18080、FE 8080、按场景启动 HA | 原生 Valkey 9.2.2，Server / Proxy / Dashboard 二进制摘要前 12 位为 `d2b3bea89059` / `1b120ad4c585` / `2d6a4cddc1f1`。见 `build.sha256` |
| host2 | etcd 2379/2380、Proxy 1 管理 11080、业务 19000、G1 主 6379、G2 副本 6380 | 校验分发清单与配置。见本机的验证记录 |
| host3 | etcd 2379/2380、Proxy 2 同端口、G2 主 6379、G1 副本 6380 | 两组均跨机复制。见本机的验证记录 |

#### 执行与结果

证据按主机和场景归档。计数依次为通过 / 失败 / 阻塞 / 跳过。三机场景按预期安全行为和恢复结果判定，客户端错误另计。

| 项目 | 位置与操作 | 状态 | 计数 | UTC 窗口 | 核对结果与证据 |
| --- | --- | --- | --- | --- | --- |
| 构建与预检 | host1 `go mod verify`、`make -j4 build-all`，三机 `--cluster-plan`、`--deployment-preflight=development` | 0 | 1 / 0 / 0 / 0 | 03:50:18–03:53:42 | 新建产品前核对 3 份开发级配置。见 `build.log`、`pre-*.json`、两数据机 `proxy-profile.json`，不代表生产准入 |
| 建群和复制 | host1 `--sync-action --create`、`--resync-group --all` | 0 | 1 / 0 / 0 / 0 | 03:53:43–03:54:30 | 四动作均为 `synced`。核对成员、锁、主从偏移、两条不同在线租约、1024 个业务 slot、16384 个逻辑 slot、两入口各两组读写，见 `first`、`baseline` |
| 带数据 slot 迁移 | host1 `--slot-action --create --sid=136` 往返 | 0 | 1 / 0 / 0 / 0 | 03:54:30–03:54:45 | 组 1 → 组 2 → 组 1，源主从无残留、目标主从同值、slot 801 保持不变，见 `move-*` |
| 三机页面 | ego-browser 直连，按 `fe-smoke.spec.js` 验收 | 通过 | 5 / 0 / 0 / 0 | 03:54:49–03:55:02 | 核对 FE 清单与 Dashboard 产品身份，概览、安全、分析、恢复和迁移通过，PITR 关闭态无任务查询。见三机页面复验记录 |
| G1 主进程 | host2 停 6379，HA 提升 | 0 | 1 / 0 / 0 / 0 | 03:55:14–03:55:30 | 两入口 G1 约 2 秒恢复，见 `process*` |
| 数据机 | 对 host2 执行 SOFT 停机和开机 | SUCCESS | 1 / 0 / 0 / 0 | 03:56:35–03:58:17 | 收到停服回执。存活入口 G1 在 03:56:40.538 首次失败，03:56:42.556 读回。离线入口 512 个 slot 为 `not_sent`，另一个入口已确认，重入后清零。见 `data-proof`、`data-rejoined` |
| 控制机 | 对 host1 执行 SOFT 停机和开机 | SUCCESS | 1 / 0 / 0 / 0 | 03:58:25–03:59:34 | host2 独立探针 276/276，存活两成员线性一致读和双入口读写通过。旧锁为空后新持有者创建修订 2 → 102。见 host2 的 `control*`、`relock` |
| 回执丢失 | 暂阻 host2 → host1:18080，停 Proxy 1 及 G1 主进程 | 通过 | 1 / 0 / 0 / 0 | 03:59:54–04:00:37 | 回执发送失败，停在 `preparing`，G2 仍可读。恢复入口后完成提升，见 `receipt-guarded` |
| 管理链路分区 | 暂阻 host1 → host2:11080，停 G1 主进程 | 通过 | 1 / 0 / 0 / 0 | 04:01:46–04:02:32 | Proxy 1 仍有租约，G2 可读，G1 未误提升。撤销规则后恢复。见 `partition-guarded` |
| 提升中换任 | 同上，暂停 HA，重启 Dashboard | 通过 | 1 / 0 / 0 / 0 | 04:02:40–04:03:04 | 创建修订 102 → 165，原候选、复制历史、限制和状态不变。解除隔离后继续原操作，见 `resume-guarded`、`resume-new-owner` |
| 数据机硬断电 | 对 host2 执行 HARD 停机后开机 | SUCCESS，人工恢复 | 1 / 0 / 0 / 0 | 04:03:24–04:06:19 | 断链 51 秒后仍为副本，入口返回后 512 个 slot 保护，另组正常。候选与探针核对后只提交一次人工提升。见 `hard-*` |
| A6 选主 | `etcdctl move-leader` | 0 | 1 / 0 / 0 / 0 | 04:06:36–04:06:40 | host3 → host1，锁未变，读取 20/20。见 `leader-during` |
| A6 peer 隔离 | host3 只隔离 2380，保留 2379 | 0 | 1 / 0 / 0 / 0 | 04:06:47–04:06:55 | 两成员多数派、在线租约和业务核对通过，读取 36/36。见 `peer-during`、host3 计数 |
| A6 多数派丢失 | 停 host2、host3 的本次 etcd 后恢复 | 0 | 1 / 0 / 0 / 0 | 04:07:02–04:07:21 | 存储读失败，查锁在 5.01 秒退出 1，业务读取 80/80，恢复后同一 owner 和修订 165。见 `majority-during`、`majority-after` |
| A6 正常退出 | 先停入口，再停 Dashboard，确认后停数据服务及协调器 | 0 | 1 / 0 / 0 / 0 | 04:07:29–04:08:06 | 在线键已清空，锁为 null，见 `exit-*`、三机 `units-retired-*.out` |

- 以上 14 个三机场景和 5 个页面单列。10 个探针窗口共 1,488 次 GET，正确 1,199、不可达 129、错误回复 114、超时 46，未见错值和缺键。样本逐入口顺序读取，观察窗口不代表精确停服时长。没有在结果未知时重放写入。各入口、组、最后成功、首错、首次和持续恢复见 `probe-summary.json`，原始序列见各场景 `watch.jsonl`。
- 涉及提升的六轮均先保持旧主停服，确认权威主库后仅作为副本回挂，核对复制与探针，取得计划切换票据后单次切回。每轮重做就绪并清理测试键。

#### 问题与复验

| 问题 | 首次现象和根因 | 本轮处理与核对 | 遗留 |
| --- | --- | --- | --- |
| B03 同步动作残留 | §6.14 后发现切换副本读策略改变节点结构，原实现把路由字段纳入动作身份，导致同一动作的执行或终态补记被丢弃 | 保留组、位置、操作序号、上游、主库证据、目标地址和动作内容，排除读策略及机房。新增准备后、执行前、单节点及全组补记四种交错，旧版四项均失败，修复后连续 12 轮通过。补记不重发命令，不覆盖新策略。见 `sync-{before,after}.log`、`topom-race2.log` | 故障注入在 Go 用例，三机实测建群与恢复。新增 `kibikv_dashboard_replication_actions` 观察发布的拓扑，不推断后端命令运行时长 |
| B01 硬关机 | 按 19 秒等待进入 `preparing` 的首次检查失败。实际副本仍报 `master_link_status=up`，HA 无确认候选。未再次关机，按预案先开机，只恢复 etcd | 04:04:34 时实际断链计数 5 秒，04:05:20 已为 51 秒。无回执时拒绝跳过离线入口，重入后仍报 `HA promotion no longer confirmed`。核实锁、双入口、原主未启动、候选进程和复制历史、已确认值。基线偏移 15313，候选 15327，断链计数 94 秒。04:06:03 经核对人工提升，存活入口 G1 04:06:05.596 读回。见 `hard-view-*.out`、`verified.json` | 未修改 50 秒限制。停机任务开始与副本首次报断链时间不同，硬断电期间存在服务中断 |
| B02 FE 公网 | §6.11 页面快照记录到连接超时，§6.14 逐资源新建公网连接曾中断 | 对当前首页全部 51 个引用分别经私网、公网复用、公网新建连接校验 200 和源码 SHA256，各 51/51。三机 ego-browser 首次页面加载未报 HTTP 错，见 `assets-private.json`、`assets-{reuse,fresh}.json`、`loads.jsonl` | 本轮三机未复现，历史 503 缺少逐请求证据，来源未确定 |

#### 证据与回收

- 三台主机的 `evidence-b.tgz` 已逐机校验 SHA256。云端三次关机和三次开机任务均为 SUCCESS。远程连接延迟时先复核已运行的读探针与未注入状态，再继续原窗口。
- 仅清本轮键和测试服务。核实测试进程、监听、隔离表和回滚定时器均已撤销，12 个专用临时 unit 经路径、内容和状态核对后移除。host1 首次目录检查仅多出本轮静态检查脚本，核验后移入证据目录，复核工作区清单及 59 份变动文件通过。独立目录留证。
- 本轮未覆盖真实业务流量、整网分区、跨区或多候选抢占。分区与多候选的后续补验见[分区恢复与高可用](env05_linux_regression_zh.md#分区恢复与高可用)。

### 6.16 ENV-05 · 单机全量

#### 结论

**主套件首次执行失败，唯一失败为并发用例未达到覆盖次数。** 2026-12-23 04:08:16–04:23:47 UTC，约 931 秒。原始记录 **138 / 1 / 0 / 3**。套件完成全部选定步骤和拆除，原始状态及退出码 1 保留。后续测试协调修复和后置 TLS 见 §6.17，不能把跨轮去重结果当成首次执行结果。

- 基于 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8`，与 §6.15 使用相同的 59 份变动文件。浏览器、S17 补查与测试协调修复另记，证据以 2026-12-23 UTC 为准。未启用压测、吞吐测量或浏览器服务端运行器。
- 复用 host1。单机脚本自建回环产品，和三机专项分开。工具链与配置见 `env-host-*.json`。

#### 环境与部署

| 角色 | 系统与资源 | 部署、凭据和证据 |
| --- | --- | --- |
| host1 | Ubuntu 22.04.5 amd64，Linux 5.15.0-186-generic，规格同 §6.11 | Go 1.27.5、GCC 11.4、Python 3.10.12、redis-py 8.1.0。单成员 etcd 3.7.4、Dashboard、两 Proxy、四个 Server。独立产品和数据目录，临时端口及配置见建群清单，凭据不入库 |
| 浏览器运行器 | Ego Lite（`ego-browser`） | 直连 host1 的 FE 和 Dashboard。沿用仓库场景和断言，离线使用回环响应，时钟用实际等待。未运行 Playwright |

原生 Valkey 9.2.2。Server / Proxy / Dashboard 二进制摘要前 12 位为 `b708d363bfd7` / `ba8db981e204` / `7b64a5a45079`。Python 预检 74/74。主套件使用 `run_suite.py`，两组各一个副本、两个 Proxy、指定既有 etcd，显式排除 browser、benchmark、tls，未使用 fast。允许独立步骤在失败后继续，记录每个退出码。独立运维脚本自带入口 TLS，后端 TLS 放到 §6.17。

#### 执行与结果

主表均在 host1 执行。逐步命令、参数和返回码见 `suite.json`，原始子报告按步骤归档。计数为通过 / 失败 / 阻塞 / 跳过。

| 步骤 | 命令 | 退出码 / 状态 | 计数 | 秒 | 核对结果 |
| --- | --- | --- | --- | --- | --- |
| env-host | `collect_env.py` | 0 / passed | 0 / 0 / 0 / 0 | 0.12 | 硬件、系统、工具链与版本 |
| build | `run_build_contract.py` | 0 / passed | 7 / 0 / 0 / 1 | 159.44 | 原生构建、平台与 CLI 契约，额外 gotest 未选 |
| gate | `run_functional_gate.py` | 1 / failed | 2 / 1 / 0 / 1 | 201.77 | 并发路由用例未达最少切换次数，slot 迁移端到端通过 |
| security | `run_dependency_audit.py` | 0 / passed | 6 / 0 / 0 / 0 | 178.52 | 官方 npm 有一项既有例外，Go 扫描通过 |
| operations | `run_operations.py` | 0 / passed | 27 / 0 / 0 / 0 | 258.06 | 含入口双向 TLS、接管、变更、归档和恢复 |
| setup | `setup_cluster.py` | 0 / passed | 0 / 0 / 0 / 0 | 12.19 | 两组各一主一副本、两入口，4 路读写 |
| env-cluster | `collect_env.py` | 0 / passed | 0 / 0 / 0 / 0 | 0.40 | 锁、租约与清单身份核对 |
| valkey | `run_valkey_engine.py` | 0 / passed | 11 / 0 / 0 / 0 | 25.78 | Valkey A0–A8 |
| cluster | `run_cluster_functions.py` | 0 / passed | 8 / 0 / 0 / 0 | 10.79 | 入组、slot 迁移、再均衡与入口重入 |
| proxy | `run_proxy_functions.py` | 0 / passed | 10 / 0 / 0 / 0 | 8.58 | 有状态会话覆盖 legacy 与 reactor |
| acl | `run_acl.py` | 0 / passed | 18 / 0 / 0 / 0 | 8.43 | 用户、角色、权限拒绝与撤销 |
| qps | `run_qps_limit.py` | 0 / passed | 12 / 0 / 0 / 0 | 3.95 | 限流及实际后端写入计数 |
| mirror | `run_mirror.py` | 0 / passed | 6 / 0 / 0 / 0 | 21.59 | 过滤、背压与故障隔离 |
| pitr | `run_pitr.py` | 2 / skipped | 11 / 0 / 0 / 1 | 13.95 | S17 固定跳过，另作专项观察 |
| rdb | `run_rdb_analysis.py` | 0 / passed | 8 / 0 / 0 / 0 | 2.26 | 导出、分析、历史对比与清理 |
| migration | `run_migration.py` | 0 / passed | 8 / 0 / 0 / 0 | 12.08 | 扫描、增量、校验、反向迁移及清理 |
| ha | `run_ha.py` | 0 / passed | 4 / 0 / 0 / 0 | 11.63 | G1 进程故障、提升与恢复 |
| teardown | `teardown_cluster.py` | 0 / passed | 0 / 0 / 0 / 0 | 1.06 | 9 进程，端口和工作目录释放 |

- `ops-recovery` 涉及 512 个 slot 锁，锁创建版本从 2 变为 45，未确认记录归档为 closed，保留 unknown 结果。脚本覆盖维护保护、过期版本拒绝和无重放。单机 HA 在 5 次探测中有 3 次错误，记录提升用时 2.02 秒，恢复原角色与链路。不能合并为整机故障数据。
- 首轮 Go 顶层 2097 通过、1 失败、18 跳过。跳过包括 9 个子进程辅助入口、非 Linux 和 macOS 专用各 1 个、3 个测量项，以及尚未启用 TLS 测试内核的 4 项。逐项名称见 `go-skip.json`。主套件内跳过另计，分别为 build 的重复 gotest、gate 的重复 build-all 和 PITR S17。
- Linux 的 Shake KSN 一致性用例单独 60/60。另 12 个重点用例各 12 次，144/144，覆盖前轮 10 项及本次同步身份、监控状态计数。见 `ksn-summary.json`、`focused-summary.json`。另在已停服的 Linux 构建目录验证 ACL 未绑定 DB 的 SELECT、两种迁移转发、PITR 取消留证和复制告警、并发 slot 迁移各 12 轮。路由用例使用测试后端，不代表每条命令均在真实 slot 迁移中逐条核对。

| 浏览器范围 | 方式与位置 | 计数 | UTC | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- |
| 离线控制台 | ego-browser，`console.spec.js` 场景 | 84 / 0 / 0 / 0 | 04:17:07–04:23:11 | 完整复验一轮通过。首次 80 项通过，4 项需复核，保留各轮明细 | 离线复验记录 |
| 真实一次性 FE | ego-browser，host1 单机产品 | 10 / 0 / 0 / 7 | 04:26:03–04:26:14 | 概览、安全、分析、恢复、迁移，ACL 创建与删除，限流启停，PITR 非法时间与失败任务清理。50 项 Resource Timing 返回 200 且有正文，favicon 单独读取 200 | 单机直连记录 |

远端未执行的 7 项标记为 `@serverOnly`，缓存规则 1、延迟和热点诊断 2、PITR 成功窗口 1、RDB 2、迁移 1。依赖服务器本地文件、CLI 或回环端口。没有给服务器安装浏览器，也未扩大端口暴露。

#### 问题与复验

| 问题 | 复现和处置 | 本轮结果及限制 |
| --- | --- | --- |
| A06 并发路由覆盖不足 | 首轮 `TestStripeSnapshotConcurrentMigration` 中 8 个会话各完成 300 次读时仅有 7 次路由更新，断言要求至少 10 次。独立运行原版 60 次未复现，单独把测试更新间隔改为 15 ms 时 3/3 复现。测试修复后从首次读成功开始计数，每个会话至少读 300 次，变更数不足时继续读并检查回复，保留最小次数、错误与排空断言 | 受控延迟复验 3/3、常规 Linux 60/60、本地竞态 12/12。仅改 `pkg/proxy/slots_rcu_test.go`，未改运行代码。记录在 §6.15 目录的 `stripe-*`、`stripe-updated-*.out`。完整门禁另见 §6.17 |
| A07 PITR S17 | 主脚本对截断中取消固定 skip。首次补充驱动把建群和探针放在同一进程，触发 `PITR process exit unconfirmed`，拆除后用独立建群进程重测。真实 `valkey-check-aof` 已完成文件截断，测试包装程序延后向 Dashboard 返回，取消时状态仍为 truncating | 04:25:24 原段从 1502 字节缩至 979 字节。截点前 5 个键仍在，截点后 5 个键仅在原快照。任务和该步骤均为 failed，未触发重启，主库停服，重复提交 HTTP 800 且锁拒绝。移除后清理成功。见 `observed.jsonl`、`terminal.json`。仅验证结果尚未确认的窗口，未判定所有取消应返回哪种状态 |
| A08 离线交互 | 300 轮采样窗口检查受单次浏览器求值超时限制，改为等待同一异步结果。CSV 和收起记录按钮中心曾在视口外或被遮挡，核实事件未触发后移到可见位置，仍用指针点击。Valkey 参数用例先核实选框稳定、勾选生效再预览 | 最终轮保留 180 个采样，首末值 120 和 299。CSV 一次、收起记录 12 次，每个操作恰触发一次点击。见 `refresh.json`、`pointer.jsonl`、`checks.jsonl`。未替换为键盘操作或放宽页面断言 |
| A05 依赖审计 | Go 扫描通过。对 `cmd/fe/assets` 的锁定依赖执行 npm 审计。原命令返回 1，1 项直接依赖 angular 为 high，critical 为 0 | 按仓库既有 AngularJS 1.8.3 例外判定步骤通过，风险仍由维护者跟踪。没有自动升级前端依赖。见 `security-*.json` |

#### 证据与回收

host1 主套件与 FE 证据包均已核验 SHA256。主套件与 FE 产品各拆除 9 个进程，两个 S17 测试目录也都按清单拆除，无监听残留。归档后复核工作区状态和源文件摘要，结果一致。

### 6.17 ENV-05 · 门禁与后置加密验证

#### 结论

**后置 Linux 门禁及 TLS 专项通过。** 2026-12-23 04:27:33–04:32:12 UTC，含独立构建共 279 秒。退出码 0。§6.16 与本轮按步骤和用例 ID 去重为 **142 通过、0 失败、0 阻塞、3 跳过**。共 145 条，复验覆盖起初失败的同一项，原始失败仍保留。没有声称 145 项在同一次运行全部通过。

- 基于 `master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8` 加 §6.15 的工作区修复。相对 §6.16，额外变更仅为并发测试文件，SHA256 前 12 位 `20634417cf45`，运行程序未变。未执行性能测试。
- 仍有 AngularJS high 例外、PITR S17 尚未定稿的取消语义、历史公网中断原因和 7 个浏览器本机依赖场景。HARD 超过保护窗口需要人工恢复。

#### 环境与部署

| 角色 | 系统与组件 | 范围与证据 |
| --- | --- | --- |
| host1 | Ubuntu 22.04.5 amd64，Go 1.27.5、GCC 11.4、Python 3.10.12 | 复用 §6.16 的已校验产物，在独立目录构建 Valkey 9.2.2 TLS 内核，链接 libssl.so.3，SHA256 前 12 位 `5fb28cad468a`。单机本地端点和 etcd 3.7.4，未接入原三机命名空间 |
| host2、host3 | 已恢复原机 | 无本轮测试服务，未执行三成员 mTLS 验收 |

#### 执行与结果

在 host1 执行。选择 `--only gate --only tls --skip build --with-tls`，明确排除浏览器和基准测试。没有使用 fast。脚本按需创建本地产品，未创建共享集群。

| 阶段 | 位置与实际操作 | 状态 | 通过 / 失败 / 阻塞 / 跳过 | 时长 | 核对与证据 |
| --- | --- | --- | --- | --- | --- |
| 准备 | host1 核对内嵌源码，独立 `BUILD_TLS=yes` | 0 | 单列 | 约 58 秒 | `tls-build.log`、`tls.sha256`，前后复核 `reuse.sha256` |
| gate | host1 `run_functional_gate.py --skip-build` | 0 | 3 / 0 / 0 / 1 | 192.55 秒 | 复用 build-all。完整 gotest、产物和同步、半异步迁移端到端通过。见 `gate-*.json` |
| Go 顶层 | host1 `make gotest`，真实 Valkey、etcd 和 TLS 内核 | 0 | 2102 / 0 / 0 / 14 | 包含在 gate | 按顶层事件统计。新增同步与指标用例、并发路由、后端 TLS、加密 slot 迁移、Sentinel 与复制、外部迁移 TLS 均通过，见 `gotest.log` |
| tls | host1 `run_operations.py --profile tls` | 0 | 3 / 0 / 0 / 0 | 28.06 秒 | `tls-backend` 核对 mTLS、复制、Sentinel、镜像、slot 42 与 HTTPS RDB。伴随 `tls-reload` 检查证书重载，`tls-migration` 核对 2 个端点、1 个键和错误 CA 拒绝。见 `tls-*.json` |

- 两轮原始用例计数分别为 138 / 1 / 0 / 3 和 6 / 0 / 0 / 1。去重时只替换重复的 4 个 gate 条目，再增加 3 个 TLS 用例。仍跳过 `build/gotest`、`gate/build-all` 两个重复执行项和 `pitr/pitr-cancel-in-truncate`。前两项对应行为已在其他步骤执行，第三项补查见 §6.16。对账明细见 §6.16 的 `reconciled.json`。
- Go 14 个跳过不并入套件数字。9 个辅助进程入口、仅非 Linux 的 Reactor 回退、仅 macOS 的共享连接对、3 个未开启的测量项。见 `go-skip.json`。浏览器、定点重复和三机故障不并入 Go 或主套件计数。

#### 问题与复验

A06 首轮少于 10 次变更的覆盖问题已修正，原断言阈值仍为 10，受控延迟、Linux 定点、竞态与完整门禁均已通过。测试调整不改运行协议及指标，无独立提交。此次未重跑未受影响的整套业务步骤。入口双向 TLS 已在前一轮的 `ops-ingress-tls` 测试，后端专项不外推到跨机 HTTPS/mTLS 或证书生产运维。

#### 证据与回收

host1 后置门禁与 TLS 证据包已校验 SHA256。复查三台机器无 KibiKV、Valkey、etcd 测试进程、专用 unit、定时器、隔离表或对应监听残留。已清两处本轮失败的 transient unit 状态，保留原始失败日志。结果见各机 `closing-check-*.out` 和 `closing.json`。三机环境随后用于 §6.18–6.22。

### 6.18 ENV-05 · 三机分区补验

#### 结论与部署

2026-12-23 04:55 UTC 起复用原三台 Ubuntu 22.04.5 ECS，Linux 5.15.0-186-generic、amd64，规格同 §6.11。`master` 的 `3733bc454163e9cd2d81c5d83eb602a352fa87a8` 加工作区变更，Go 1.27.5、Valkey 9.2.2、etcd 3.7.4。应用走同可用区私网。独立服务和命名空间。三成员 HTTP + RBAC，host1 管理面，两台数据机交叉主从、双入口，每组 512 个 slot。后续四节沿用此构建根目录，各自隔离产品和证据。

#### 执行、问题与复验

- 多候选、全入口停服保护、三机 Sentinel 选举及计划切回通过。首轮发布模板的孤立主库指令阻止启动，修复后用发布模板重验。原拓扑检查、候选偏移和故障期间不可用次数见[故障现场](env05_linux_regression_zh.md#分区恢复与高可用)。
- 分区解除后出现 `prepared` slot 锁不退出。先核实身份与数据，再隔离原主、完成候选提升、回挂和切回。补上命令发送前标记和发布失败重试保护。先验受控分区，最终三机复验见 6.22。
- [数据面与迁移](env05_linux_regression_zh.md#数据面与迁移)另验跨机缓存广播、命令及自动缓存灰度、独立镜像产品。异机 Dashboard 接管核对 1024 个 slot 保护和原数据，见[接管证据](env05_linux_regression_zh.md#闪回与恢复)。

#### 证据与回收

已归档命令结果、补丁、清单和探针统计，三台主机证据包均已核验 SHA-256。已撤销网络隔离、恢复超时和原拓扑，停止测试服务，核对在线记录和锁释放。未做压测。

### 6.19 ENV-05 · 业务首轮与专项补验

#### 执行、问题与复验

同一工作区在 host1 独立建群，2 组、每组 1 副本、2 个 Proxy。05:21 UTC 运行 `run_suite.py`，耗时 173.012 秒，退出码 1，95 通过、2 失败，无阻塞或跳过。只读协调器检查把取消误记为失败，导致 `pitr-cancel-before` 及随后 `pitr-lock-until-remove` 失败。修复和复验见 6.20。另用独立产品完成 S17 两个窗口和首次非 TLS 运维 26 项。

单列专项包括[迁移及协议](env05_linux_regression_zh.md#数据面与迁移)、[异机恢复](env05_linux_regression_zh.md#闪回与恢复)、[部署与观测](env05_linux_regression_zh.md#部署与观测)、[ego-browser 七项](env05_linux_regression_zh.md#控制台七项补验)。InfluxDB 拒收和业务 HTTP 800 被中间节点替换两项已增加回归、修复和实测。静态脚本间歇性 503 仍保留为外部链路问题。

#### 证据与回收

`evidence-a.tgz` 内含套件、首轮错误、独立运维和临时 FE 拆除记录。异机恢复结果见 host3 的 `drrestore-*.out`，未在 host3 跑第二套主套件。另存七份页面结果。保留此前失败和重试记录。临时产品、Webhook、独立接收器、浏览器测试源和任务空间均已关闭。

### 6.20 ENV-05 · 业务修复复验

05:26 UTC，按 6.19 的业务选择重建 host1 独立产品。耗时 173.026 秒，退出码 0，97 通过、0 失败、0 阻塞、0 跳过。PITR 12/12，含[两个截断取消窗口](env05_linux_regression_zh.md#闪回与恢复)。保留停服与截断不确定时的失败语义，未放宽拒绝条件。`evidence-after.tgz` 的 SHA-256 匹配，自动拆除无错误、端口释放、工作目录移除。该次专门复跑未执行打包、页面及 TLS。

### 6.21 ENV-05 · 最终构建与业务

#### 最终非 TLS 整轮

05:53:58 至 06:02:22 UTC。以最终实现重新构建，host1 临时产品与 6.19 同布局。主套件与运维分别执行，均退出 0。未启用 fast、浏览器、压测和外部审计步骤。入口 TLS 放入 6.22。

| 阶段 | 通过 / 失败 / 阻塞 / 跳过 | 验收要点 |
| --- | --- | --- |
| 构建 | 7 / 0 / 0 / 1 | 宿主构建、产物版本、发布配置、CLI 契约和无内核包。gotest 留给门禁 |
| 业务 | 97 / 0 / 0 / 0 | valkey 11、cluster 8、proxy 10、acl 18、qps 12、mirror 6、pitr 12、rdb 8、migration 8、ha 4 |
| 非 TLS 运维 | 26 / 0 / 0 / 0 | `run_operations.py --profile operations --skip ops-ingress-tls`，包括升级、策略、观测、均衡、恢复和接管 |

套件耗时 262.936 秒，独立运维约 240 秒。`evidence-all.tgz` 中 `suite.json`、各步骤子报告和 `operations.json` 可对账。清理报告 `errors=[]`、`ports_released=true`、`workdir_removed=true`。构建及配置文件清单比对见 6.22。

### 6.22 ENV-05 · 最终门禁与加密验证

#### 最终 TLS 与三机复核

§6.21 完成后，于 06:02:34 UTC 开始执行。host1 用相同内嵌源码独立构建 `BUILD_TLS=yes`，不替换业务内核。使用 `run_functional_gate.py --skip-build` 与入口、后端、外连重载和端点迁移四项 TLS。两者均退出 0。三机另以私网 mTLS 集群验证协调器。

| 阶段 | 通过 / 失败 / 阻塞 / 跳过 | 证据 |
| --- | --- | --- |
| gate | 3 / 0 / 0 / 1 | `gate.json`。复用 6.21 的 build-all，gotest 197.811 秒，产物检查与迁移端到端通过 |
| Go 顶层 | 2111 / 0 / 0 / 14 | `gotest.log`，9 个辅助入口、2 个平台专用项、3 个测量项未运行 |
| 后置 TLS | 4 / 0 / 0 / 0 | `tls.json`。`ops-ingress-tls`、`tls-backend`、`tls-reload`、`tls-migration` 全部通过 |
| 三机手工 | 单列 | [同 CA 逐台换证和 9 项拒绝检查](env05_linux_regression_zh.md#加密传输与三成员换证)、两端口指纹、Tracking 断连、完整私网 TCP 分区和原主路由恢复 |

#### 证据与回收

- [最终对账](env05_linux_regression_zh.md#最终对账与收尾)只累计 6.21、6.22 的非重复业务和门禁明细。本次未重跑上轮安全审计，AngularJS high 例外保留。未做性能或长稳测试。
- 各机 `evidence-t.tgz` 已核对 SHA-256。`end-code.sha256` 随 §6.18 的证据归档。受测时比对 1295 项源码、配置和验证文件，全部与当时工作区一致。两份验证 README 另列。此后仅调整浏览器指引和套件提示文字，明确优先使用 Ego Lite，未改变测试调度与断言。默认程序和独立 TLS 内核摘要复核通过。
- 已核对两条租约及锁释放、临时 TLS 私钥移除。06:08 UTC 各机检查测试进程、专用服务、监听和隔离表均为零。
- 2026-12-23 06:53 UTC，完成三台 ECS 及配套资源的[释放核验](env05_linux_regression_zh.md#云资源释放核验)。核验回执仅在私有归档中保存。
