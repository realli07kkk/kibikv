# KibiKV 功能回归记录

> 执行 Agent 请直接使用 **[Linux 真机功能验证 SOP](linux_validation_sop_zh.md)**。本页只归档实测结果。旧手册的部署与执行章节已合并到 SOP，保留下方编号以便追溯既有链接。

[环境与状态](README.md) · [历次记录](#6-验证记录长期追加) · [标准报告模板](linux_validation_sop_zh.md#标准报告模板)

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

- 带数据迁移必须走 `--slot-action --create` 或 `--slot-action --create-range`。`--slots-assign` 直接改映射，只用于初始化等无数据场景。提交后按目标归属等待 `wait_slot_actions_drained(expect=...)` 稳定 1.5 秒。范围用例在 32 槽中放 200 个键，其中 100 个只在迁移前写入，每个槽至少保留一个静态键。另有 100 个范围外对照键。读取必须等于最近写入的值，并直连全部主从验证内容与归属。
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

- 范围迁移通过 `--slot-action --create-range` 搬移槽 0–31，收敛前完成 252 轮读写，全程 504 轮零错误。100 个静态键覆盖全部迁移槽，另有 100 个动态键和 100 个范围外键，四个主从实例均完成逐键核对。
- 每个 Proxy 的 10 条 INCR 仅 1 条成功、9 条拒绝，全部主库合计增量为 1。全局查询命中两个不同主库。会话只在 Legacy 执行，Linux Reactor 仍待复验。
- PITR 成功后核对主从探针和 512 个维护槽，删除任务后确认解锁。RDB 两期总数相同，检测到新增、消失、增长各 1 个键。迁移校验在故意改动 1 个 Hash 字段后返回 299 相同、1 差异，报告拒绝通过，恢复后再验一致。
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
- `20261215T154117Z-f2e7c05f` 复测 `ops-rollout`、`ops-read-routing`、`ops-acl-roles`、`ops-recovery`，4 项通过。接管场景在锁槽后拒绝 SHUTDOWN，重启 Dashboard 后仍可读取旧任期记录。维护未解除、版本过期和重复确认均被拒绝。显式移除维护后，按原任期及版本归档，结果保持 `unknown`，主库进程与恢复点前后探针不变。
- 3 个独立产品均已拆除并核实端口释放。未验证实际停机后的跨机接管、生产摘流或 Linux 行为。
