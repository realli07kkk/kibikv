# Valkey 9.2.2 管控与 Proxy 本机验收

> 本页保留 2026-12-14 的本机结果与当时的复验计划。后续 Linux 真机结果见 [ENV-05 功能回归专题](env05_linux_regression_zh.md)，包括[双引擎与运维场景](env05_linux_regression_zh.md#单机功能覆盖)、[三机故障](env05_linux_regression_zh.md#高可用与恢复)和[控制台直连](env05_linux_regression_zh.md#控制台与公网访问)。

2026-12-14 在 macOS arm64、Go 1.27.4 上执行。对照基线 `d589584b`，实现截至 `0612fe3c`。两个内核都来自仓库的 [Valkey 9.2.2](../../extern/valkey-9.2.1/src/version.h)，一份常规构建、一份独立的 OpenSSL 构建。期间内核源码未变。etcd 3.7.4 从本机 Go 模块缓存构建，临时进程使用回环地址和独立数据目录。**Linux 真机状态仍为未验证**，历史环境见[验证索引](README.md)。

## 如何读命令覆盖

[命令契约](../../pkg/proxy/command_policy_test.go)逐项核对内核 JSON 与[路由清单](../../pkg/proxy/testdata/valkey_commands.tsv)。清单含 300 个内核顶层命令、176 个内核子命令和 `SLOTSMAPPING`、`INFO|AGGREGATE` 两项 Proxy 扩展。

- 只算内核 476 项，[离线预检](../../scripts/validation/proxy/check_commands.py)将 145 项归为单键路由、160 项要求复核、171 项在业务入口拒绝。复核范围包括拆分、脚本、同标签、受限子命令和有状态连接。所有这些分类都要服从[开关、权限和实际参数](../shared/proxy_commands_zh.md)。清单匹配不代表逐条执行过所有参数组合。
- [严格准入](../valkey_kibikv_server_zh.md#版本差异与严格准入)排除两个本地扩展和 26 项 Sentinel 专用命令，对照数据进程实际可查到的 450 项命令名与 arity。它验证节点具备哪些能力，不能据此给业务账号开放管理命令。
- [目标键回归](../../pkg/topom/proxy_destination_test.go)分别打开和关闭原始帧透传。在两个分片核对 `SORT STORE`、`GEORADIUS STORE`、`GEORADIUSBYMEMBER STOREDIST` 和 `SLOTSRESTORE` 第二个键。跨分片均返回 `CROSSSLOT`，两端均无误写。同标签覆盖已缓存的字符串后，列表或有序集合由 GET 返回 `WRONGTYPE`，批量恢复立即读到新值。

## 分模块验收入口

表中测试名均可在根模块用 `go test -count=1 ./pkg/topom -run '^测试名$'` 指定。先按下节准备本机二进制和环境变量。各行只列代表用例。

| 本地提交 | 重点行为与边界 | 代表回归 |
| --- | --- | --- |
| `ae26dde8` | [目标键、缓存和 MSETEX](../proxy_protocol_extensions_zh.md#同标签写入和单键恢复)，MSETEX 受 `same_tag_writes_enabled` 控制 | `TestProxyDestinationValkey` |
| `60077c59` | [slot 归属及异步批次](../online_diagnostics_zh.md#slot-归属巡检与异步批次)，按 DB 查错位、围栏和取消结果 | `TestSlotInspectionValkey`、`TestAsyncControlValkey` |
| `08b0acde` | [38 项参数](../parameters_zh.md#valkey-在线参数)逐节点变更、回读、重写和回滚 | `TestValkeyParameterBatch`、`TestValkeyReplicaRewrite` |
| `948133ef` | [命令发现与 SDK](../proxy_protocol_extensions_zh.md)，按开关过滤元数据、客户端筛选、Sentinel 发现 | `TestValkeyProxyCommandCatalog` |
| `59358fee`、`27e5cb35` | [ACL](../kibikv_acl_zh.md#原生角色与频道授权)角色和频道、托管对象漂移、脱敏记录与修复 | `TestACLRoleMembershipValkey`、`TestACLManagedInspectionAndRepair` |
| `f12d616e` | [内核诊断](../online_diagnostics_zh.md#valkey-内核诊断)、历史、延迟和复制压缩 | `TestEngineLatencyValkey`、`TestEngineMetricReplicationLZ4` |
| `b5feb8ef`、`64844212`、`b0f3c875` | [主动保存和恢复](../backup_zh.md)，单组 AOF 重写、跨组协调快照与隔离空产品恢复 | `TestActivePersistenceValkey`、`TestIsolatedRestoreValkey`、`TestCoordinatedRestoreValkey` |
| `90b47611` | [函数库版本](../parameters_zh.md#valkey-函数库)、灰度、校验、回滚及新主库补齐 | `TestFunctionLibraryRolloutValkey` |
| `48da48c7`、`14764cc8` | [外连 TLS](../tls_zh.md#后端连接)、双向认证、对端探测、重载、slot 迁移与复制 | `TestValkeyBackendTLS`、`TestValkeyBackendTLSMigration`、`TestValkeyBackendTLSSentinelAndReplication` |
| `0ff43059` | [重置与解除阻塞](../proxy_stateful_zh.md#会话重置和解除阻塞)，解除只认本机活动等待 | `TestResetConnectionValkey`、`TestClientUnblockValkey` |
| `0662773a` | [WAIT 与 WAITAOF](../proxy_stateful_zh.md#复制和落盘确认)，按已写主库分别确认并取最小值 | `TestWriteBarriersValkey`、`TestWriteBarrierDisconnectAndUnblock` |
| `0e3efd02` | [RESP3 客户端缓存](../proxy_stateful_zh.md#客户端缓存失效)，同连接推送、读模式和配额 | `TestClientTrackingModesValkey`、`TestClientTrackingReactorValkey` |
| `3019375e`、`0612fe3c` | [计划切换](../planned_failover_zh.md)，直连指定候选、Sentinel 协调选举及 slot 锁恢复 | `TestPlannedFailoverValkey`、`TestSentinelPlannedFailoverValkey`、`TestSentinelVoterReadiness` |
| `120df287` | [节点能力差异](../valkey_kibikv_server_zh.md#版本差异与严格准入)，识别改名、参数差异和不匹配节点 | `TestEmbeddedValkeyCapabilities`、`TestStrictValkeyAdmission` |
| `50399983`、`023882de` | [数据迁移](../data_migration_zh.md)的历史发布顺序、外部端点独立 CA 与工作进程校验 | `TestDataMigrationFinalStatePublishedAfterRegistry`、`TestValkeyExternalMigrationTLS` |

## 复现与结果

按[构建说明](../build_and_release_zh.md)准备常规 Server、CLI、Dashboard、Proxy、Admin、独立的 `BUILD_TLS=yes` Server 和 etcd 3.7.4。下例在仓库根目录执行，将变量中的示例绝对路径换成实际路径。浏览器用例依赖项目锁定的 Playwright 和本地 Chromium。

```sh
export KIBIKV_TEST_KIBIKV_SERVER="$PWD/bin/kibikv-server"
export KIBIKV_TEST_TLS_SERVER="/path/to/tls/valkey-server"
export KIBIKV_ETCD_SERVER_BINARY="/path/to/etcd"
make gotest
go vet -mod=readonly ./cmd/... ./pkg/... ./internal/...
go test -json -mod=readonly -race -count=1 -timeout=14m -p=2 ./cmd/... ./pkg/... ./internal/...
(cd third_party/rdb && go test -mod=readonly -race -count=1 ./core)
python3 -m unittest discover -s scripts/validation/proxy
python3 scripts/valkey9_local_validation.py --only e2e --etcd-bin "$KIBIKV_ETCD_SERVER_BINARY"
(cd scripts/validation/browser && ./node_modules/.bin/playwright test tests/console.spec.js --reporter=list)
python3 site/check.py
```

- 六个 Go 入口构建通过，Dashboard 与 Proxy 的 `--default-config` 输出和版本库示例逐字一致。`make gotest`、`go vet`、独立 RDB core 竞态检查及 4 条命令预检单测通过。
- 同时指定三份本机程序的全仓 `-race` 检查通过。按 Go JSON 结果只统计顶层测试，1,792 个通过、0 失败、12 个跳过。跳过项包括 9 个单独运行时跳过的子进程辅助入口，以及 FE 并发、Shake 扫描与写入吞吐 3 项独立测量。表中 30 个代表测试均有通过记录。
- 端到端脚本实际用 `--repo` 指向临时存放的同版构建和配置，Admin、Proxy 和 Dashboard 均携带 `0612fe3c`。两组主库、单成员 etcd 分别完成 `sync` 与 `semi-async` slot 迁移，前后业务读写和源目标物理键位置都通过。
- 离线 Chromium 控制台用例 76 条通过。用户站首页、73 个用户页面、链接、搜索和 Agent 输出通过检查。浏览器使用拦截请求的本地测试，控制台与远端实际环境的联调仍待执行。

### 验收中修正的两个时序问题

1. 迁移任务曾在替换 `jobs.json` 前暴露终态，立即重启可能把完成的任务标为中断。通过第二个任务阻塞快照收集可稳定复现，改前 3 次均失败。统一管理器与任务的加锁顺序后，新用例和原持久化用例在 `-race` 下连续 5 轮通过。磁盘写入失败仍需检查 Dashboard 警告。
2. Sentinel 新发现的成员尚未连通时 `CKQUORUM` 仍可能成功。改前 9 轮有 1 轮原主未变，发起者的两个同伴均标记 `disconnected`，日志记录 `-failover-abort-not-elected`。加入成员身份、互连状态与预检票据复核后，真实三 Sentinel 在 `-race` 下连续 10 轮通过。运行中断仍按[计划切换恢复步骤](../planned_failover_zh.md#持久化与恢复)处置。

## Linux 复验重点

按[Linux 真机功能验证 SOP](linux_validation_sop_zh.md)选择拓扑并记录版本，优先复跑跨机故障、断网及重启。保留以下边界。

1. 先以只读巡检核对节点、数据库数、slot 归属、命令和权限。验证严格准入前先检查重命名命令和监控账号对 CONFIG、COMMAND、SENTINEL 子命令的读权限。
2. 同时升级 Dashboard、Proxy、FE 和工作进程后再分批启用新开关。手填外部 TLS 需单独配置 CA。轮换只影响新连接，测试长连接排空与错误证书拒绝。
3. 在真实客户端负载下测量独享连接峰值、写确认延迟、失效推送积压、切主及断线恢复。WAIT 不提供跨组原子性。TRACKING 仅支持同连接 RESP3，未提供 REDIRECT。
4. 验证实际对象存储权限、故障恢复、容量与网络限制。协调快照须由应用先停写并排空，恢复使用可信归档和隔离空产品，保留原集群直至业务验收完成。本轮未操作生产系统、真实远程对象存储或进行容量压测。
