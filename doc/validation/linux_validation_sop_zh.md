# KibiKV Linux 真机功能验证 SOP

**执行 Agent 只按本文操作。** 交付物是本轮可追溯的结论、已脱敏的验证报告和资源处置记录。Linux 云主机、物理机或等价虚拟机可以签收，开发机脚本自测与离线页面测试单列。

| 任务 | 执行顺序 |
| --- | --- |
| 常规功能回归 | [开机前](#开机前) → [准备环境](#准备环境) → [单机验证](#单机验证) → [就绪核对](#就绪核对) → [远端浏览器](#远端浏览器) → [收尾](#收尾) → [报告](#报告) |
| 指定三机、跨机复制或 slot 迁移、整机故障、etcd 多数派 | 开机前 → 准备环境 → [三机部署](#三机部署) → 就绪核对 → [三机验证](#三机验证) → 按范围验证浏览器 → 收尾 → 报告 |
| 同时要求功能全量与三机专项 | 为两条路径分别分配 `RUN_ID`、独立集群与清单。可先在 host1 完成单机回归并拆除，再建三机。分别列结果，不能把 host1 本地用例算作跨机验证。 |

## 开机前

1. **锁定范围。** 记录任务、待测 commit、工作树差异、用例及通过条件、需重启或停写的对象、故障窗口、恢复方法、保留或释放要求。只用授权的一次性验证环境，不接生产或共享业务集群。资源创建、开公网入口、故障注入、销毁均以本轮授权为限。
2. **选定拓扑。** 常规默认 1 台。跨机或用户指定三机时用 3 台独立主机。默认 Ubuntu 22.04 LTS、`linux/amd64`、每台 4 vCPU / 8 GiB，三机同规格、同可用区、同私网。创建或复用前列出主机角色、区域、端口、入站来源、磁盘和数据目录。用户明确授权的偏离须在开机前写明差异、原因和受影响的验收项。条件不足先修复原拓扑，仍不可用记 `blocked`。
3. **划清边界。** [套件](../../scripts/validation/suite/run_suite.py)和[建群脚本](../../scripts/validation/env/setup_cluster.py)只编排单机。`--etcd-config` / `--etcd-endpoints` 只改变共用集群的协调器。三机逐台管理，禁止伪造 `cluster.json` 让脚本操作远端 PID、回环端口或文件。
4. **建立台账。** 从[环境记录](README.md#真机环境记录)分配未占用的 `ENV-xx`（含候选编号，不复用 ENV-04），核对保留环境的真实状态。每次执行生成新的 `RUN_ID`，重跑关联上次编号和问题 ID。记录开始 UTC、操作者、资产归属及费用资源清单。已有同轮环境续跑时核对角色、进程、目录、etcd cluster ID 和集群归属，跳过所有初始化动作。

## 准备环境

以下命令使用 Bash，在待测仓库根执行。每块按顺序检查退出码。发生异常转到[收尾](#收尾)，不要因终端退出而遗漏清理。真实地址、资源 ID、原始配置、日志和清单只存私有证据目录。口令、私钥和会话凭据不进命令行、报告或 Git，关闭 shell 跟踪。

**编号只生成一次**，在执行端生成并传给各机。每机将 `ROLE` 设为 `host1`、`host2` 或 `host3`，本地证据端用 `runner`。`H1`、`H2`、`H3` 仅在三机时填各机私网 IPv4。

```bash
RUN_ID="$(date -u +%Y%m%dt%H%M%Sz)-$(openssl rand -hex 4)"
```

各端在同版本的独立工作目录初始化。示例用 Git 检出目录，仅分发产物的主机以部署根为 `ROOT`，用分发清单和摘要代替两个 Git 命令。目录已存在时先核对是否错误复用。

```bash
set -eu -o pipefail
umask 077
: "${RUN_ID:?}" "${ROLE:?}"
ROOT="$PWD"
PRODUCT="kibikv-val-$RUN_ID"
OUT="$ROOT/.runtime/linux-validation/$RUN_ID/$ROLE"
mkdir -p "$(dirname "$OUT")"
mkdir "$OUT"
git rev-parse HEAD >"$OUT/commit.txt"
git status --porcelain >"$OUT/tree.before"
date -u +%FT%TZ >"$OUT/start.utc"
```

| 执行位置 | 开始前核对 |
| --- | --- |
| 每台 Linux | `uname -a`、`/etc/os-release`、CPU、内存、磁盘、时钟、文件描述符限制、`ss -ltnp`、遗留进程及服务自动重启策略。确认无端口冲突、无他人目录、无指向其他环境的代理或认证变量。记录仓库 SHA，dirty 时另存补丁、未跟踪文件清单与摘要。 |
| host1 构建与套件 | Git、Make、Go（根模块 `go 1.26.1`，当前 `toolchain go1.27.5`）、gcc、g++/C++17、autoconf、automake、libtool、gawk、Python ≥ 3.10 含 venv、OpenSSL、curl、tar。Linux 的 `make build-all` 准备 jemalloc。安全审计需 `govulncheck`、npm 及相应官方服务连通性。 |
| 协调器 | etcd 3.7.x，复现基准 3.7.4。准备同版 etcdctl，校验来源、版本、SHA256。单机用本地二进制，三机每台一份。清除无关的 `ETCD_*`、`ETCDCTL_*`、`KIBIKV_*`、`CODIS_*` 配置后仅注入本轮所需参数。 |
| 引擎 | 使用仓库 `extern/valkey-9.2.1/` 下的 Valkey **9.2.2**，核实二进制实际版本。不要替换成系统 Redis。TLS 另需 `libssl-dev` 或 `openssl-devel`。 |

各机有同版源码时，在各自仓库执行采集。只分发二进制的主机另存等价环境信息、unit、产物及配置摘要，并注明采集方式。三机逐台运行，省略 `--cluster`。

```bash
python3 -B scripts/validation/env/collect_env.py --output "$OUT/host.json"
```

host1 预检。三机只做手工专项时，按实际用到的脚本准备 Python 依赖。示例假设 etcd 已进 `PATH`，也可直接指定可执行文件的绝对路径。套件执行期间保持同一 shell 和虚拟环境。

```bash
export PATH="$HOME/go/bin:$PATH"
ETCD_BIN="$(command -v etcd)"
export ETCD_BIN
"$ETCD_BIN" --version
sha256sum "$ETCD_BIN" >"$OUT/etcd.sha256"
go version
python3 -m venv "$OUT/venv"
source "$OUT/venv/bin/activate"
python3 -m pip install -r scripts/validation/requirements.txt
python3 -m pip freeze >"$OUT/python-packages.txt"
python3 -B -m unittest -b scripts/validation/*/test_*.py
```

## 单机验证

**host1 布局。** 一个本地 etcd、一个 Core、一个 Console、两个 Proxy、两组各一主一副本。组 1 占 slot 0–511，组 2 占 slot 512–1023。默认回环监听、动态端口，启用 AOF/PITR、RDB 导出与 Proxy 在线注册。Core 按任务拉起 `kibikv-shake`，HA 只在最后的故障场景启动。以本轮脚本清单核对地址，不能套用三机端口。

### 独立运维验证

`operations` 默认覆盖控制台分权、审计、准入及路由、变更与回滚、计划切换、迁移续传、协调备份与隔离恢复、PITR 失败后的接管核对、诊断、监控及入口双向 TLS。`tls` 另验加密后端、外连信任与证书重载、外部端点迁移。两步按组串行自建回环集群和本地单成员 etcd，按需增加 Sentinel、镜像、迁移端点、空恢复目标。即使传 `--cluster` 或 `--keep-cluster` 也不复用或保留这些集群。

完整功能回归按以下示例同时选择两步。按范围准备 TLS 内核，先核对内嵌源码与 HEAD 一致。若有待测补丁，使用带补丁的干净源码副本，记录摘要，不能静默改测 HEAD。独立目录构建，避免覆盖默认内核。

```bash
TLS_DIR="$OUT/tls-src"
mkdir "$TLS_DIR"
git archive HEAD:extern/valkey-9.2.1 | tar -x -C "$TLS_DIR"
make -C "$TLS_DIR" -j4 PYTHON=python3 BUILD_TLS=yes >"$OUT/tls-build.log" 2>&1
export KIBIKV_TEST_TLS_SERVER="$TLS_DIR/src/valkey-server"
"$KIBIKV_TEST_TLS_SERVER" --version
sha256sum "$KIBIKV_TEST_TLS_SERVER" >"$OUT/tls.sha256"
```

只复测这两步时先 `make build-all`，再用 `python3 -B scripts/validation/suite/run_suite.py --only operations --only tls --etcd-bin "$ETCD_BIN"`。单项可用 `python3 -B scripts/validation/operations/run_operations.py --only ops-restore --only ops-archive`。独立脚本无筛选时选取两个分组的全部用例，使用 `--profile operations` 或 `--profile tls` 可按组选择。用 `--help` 查看实际用例 ID，断言边界见[对照表](script_coverage_zh.md)。本机 S3 小对象接收器、通知 Webhook 和移除流量入口的钩子只能证明对应本地链路。

### 执行套件

host1 先预览，再执行。以下按包含 TLS 的范围运行。若计划明确不含 TLS 后端，省去上面的独立构建及下方 `--with-tls`。选定后缺内核须记录阻塞。服务器不启用浏览器步骤。

```bash
suite=(python3 -B scripts/validation/suite/run_suite.py
       --product "$PRODUCT" --groups 2 --replicas 1 --proxies 2
       --etcd-bin "$ETCD_BIN" --with-tls --skip browser --stop-on-failure
       --output "$OUT/suite.json" --markdown "$OUT/suite.md")
"${suite[@]}" --list | tee "$OUT/plan.txt"
```

确认计划只包含下表中选定的步骤，构建、清理和集群均符合预期。预览和实跑生成的内部 ID 不同。

```bash
rc=0
"${suite[@]}" >"$OUT/suite.log" 2>&1 || rc=$?
printf '%s\n' "$rc" >"$OUT/suite.exit"
test -s "$OUT/suite.md"
python3 - "$OUT" "$PRODUCT" <<'PY'
import json, pathlib, sys
root, product = pathlib.Path(sys.argv[1]), sys.argv[2]
report = json.loads((root / "suite.json").read_text())
rc = int((root / "suite.exit").read_text())
if report["product"] != product or report["head"]["commit"] != (root / "commit.txt").read_text().strip():
    raise SystemExit("suite product or revision mismatch")
if {"passed": 0, "failed": 1, "blocked": 2}.get(report["status"]) != rc:
    raise SystemExit("suite status and exit code disagree")
print(report["run_id"], report["status"], report["totals"])
for row in report["steps"]:
    print(row["id"], row["status"], row["cases"], row["reason"] or row["error"] or "")
sys.exit(rc)
PY
```

核对返回码并按下表复核。非零、报告缺失或身份不符时先取证，再按[收尾](#收尾)处理。若启用 `set -e`，在独立会话中执行清理时须恢复本轮变量，不能重新生成编号。

| 阶段，按执行顺序 | 通过条件与需抄入报告的证据 |
| --- | --- |
| `env-host → build → gate → security` | 主机信息完整。`make build-all`、产物版本与默认配置、CLI、`make gotest`、同步与半异步迁移、Go 与前端审计逐项检查。单列 Go 顶层测试跳过理由和审计例外。 |
| `operations → tls` | 按选中清单核对全部 ID、拒绝原因、实际读回与清理记录。`ops-recovery` 须确认接管后可核对旧记录、维护保护与版本拒绝生效、归档未重放任务，主库进程与前后探针保持不变。确认隔离集群已回收。 |
| `setup → env-cluster` | 对照下方就绪表复核 `setup-<id>.json`、`env-cluster-<id>.json` 的身份、锁、租约和探针。 |
| `valkey → cluster → proxy` | 内核 A0–A8、入组拒绝、拓扑、真实单 slot 与范围迁移、再均衡、Proxy 摘除与重入。迁移键及范围外对照键核对主库和副本。`proxy-stateful` 的 `data.engines` 应含 `legacy` 和 `reactor`，核实无回退。 |
| `acl → qps → mirror` | 全新 ACL 修订，验证权限、撤权和重推。限流回执与主库实际增量一致，镜像异常隔离，恢复原配置。 |
| `pitr → rdb → migration` | PITR 会停主、截断 AOF，验证重启、主库和副本及解锁。RDB 核对多组与历史差异。迁移核对端点、终态逐键结果、差异反例及任务清理。 |
| `ha → teardown` | 先确认无其他 HA、复制追平、组已同步和探针已复制。验证主库进程故障、提升副本、错误窗口、原主库保留及人工恢复。最后核实拆除。 |

- `--stop-on-failure` 只在 `failed` 后停止后续业务步骤，`blocked` 仍可能继续。套件会对自建集群收尾。检查 `pre_steps` 中 HA 前的按需 `--resync-group --all`。中断或超时时独立运维脚本最多获得 120 秒清理时间，仍须检查残留。
- `--fast --only <步骤>` 适合定位，复用现有产物须先比对摘要。`--fast` 会裁剪构建和 gate，不能代替完整回归。`--with-gotest` 只为 build 增加一次重复测试，默认 gate 已执行。
- 自建集群默认拆除，组件日志随目录删除。需要现场取证时事先选 `--keep-cluster`，仅就绪的共用集群可保留。`--cluster` 只接收已核实归属且 `ready` 的一次性单机清单，套件跳过建群和拆除，执行者负责清理。共用脚本会改写配置、重启进程，不能并发执行。

## 三机部署

以下均使用私网地址。host1 原生 `make build-all`，将同批 `bin/kibikv-proxy`、`bin/kibikv-server`、`bin/valkey-cli`、`config/proxy.toml` 和 `config/valkey.conf` 分发到 host2、host3。先用 `sha256sum` 逐个对照原件，再分别修改实例副本。host1 留齐管理组件、`bin/assets`、工具和脚本。涉及三机时单独记录每台机器实际版本，不能只引用构建机的结果。

### 角色与端口

| 私网主机 | 常驻组件与 TCP 端口 | 额外职责 |
| --- | --- | --- |
| host1 / `H1` | etcd 2379/2380，Core 18080，Console 8080 | 构建、Admin、取证、业务探针。按场景起一个 HA 或由 Core 启动迁移 worker |
| host2 / `H2` | etcd 2379/2380，Proxy 1 业务 19000、管理 11080，组 1 主 6379，组 2 副本 6380 | 组 2 上游为 `H3:6379`，host1 故障时接管探针 |
| host3 / `H3` | etcd 2379/2380，Proxy 2 业务 19000、管理 11080，组 2 主 6379，组 1 副本 6380 | 组 1 上游为 `H2:6379` |

| 入站目标 | 限定来源 |
| --- | --- |
| 三台 2380（peer）、2379（client） | 本轮三台私网 IP |
| host1 18080、8080 | 18080 允许 Console、运维和两个 Proxy，8080 允许运维。远端浏览器临时规则见下文 |
| host2、host3 11080 | host1 的 Core 与运维工具 |
| host2、host3 19000 | host1 的验证客户端。测 host1 故障时临时加 host2 探针 |
| host2、host3 6379、6380 | 本轮三台私网 IP，支持管理、复制、双向 slot 迁移及取证 |
| SSH 22 | 优先已有私网通道。如需 EIP，仅 host1，来源限执行者当前出口 `/32`，由 host1 管理另外两机 |

除明确放行的 SSH、Console 和 Core 外均不开放公网。用私有文件保存运行配置，运行账号可读写实例目录和需要 `CONFIG REWRITE` 的文件。每进程一个本轮专属 systemd unit，记录 unit 名、启动参数、工作目录、重启策略、PID 与日志位置。unit 的 `WorkingDirectory` 设为本机 `ROOT`，`ExecStart` 使用下文命令展开后的绝对路径、实际 IP 与角色。Bash 数组不能直接写入 unit。按顺序以前台模式启动，逐步验收。

### 多节点 Core 专项的拓扑差异

仅在本轮明确批准多节点专项时使用以下差异，在报告登记拓扑覆盖。常规三机表不变。共享清单与身份先按[共享 Core 指南](../../site/content/docs/operations/managed-core.md)准备。一次场景只使用一种调度方式。

| 节点 | 角色和私网端口 | 就绪与互斥检查 |
| --- | --- | --- |
| H1、H2、H3 | 各运行一个同版本 Core，TCP 18080 对三台私网节点及指定管理客户端开放。H2 和 H3 的 Proxy 管理口允许三台 Core | 各节点 `/health/live` 与 `/health/ready` 可用。集群清单和策略一致，节点 ID、状态目录独立，均无独立 HA 服务及自动拉起 |
| 各受管集群 | 入口原生列出三个 Core 地址。各自保留原等价的组与入口角色 | `--leadership`、etcd 锁和各节点集群探针相符，同一集群只有一个 Master。在观察模式再次探测异常节点、确认无角色变更，其他集群持续读写 |
| 独立隔离环境 | 另行批准独占故障域、带外平台和原主库受限接入通道，不复用本表共址数据机断电 | 记录旧写连接、旁路、禁止自动重启、全入口排空、授权版本号、失证冻结、复制继承和新路由读回。平台未准入时停止在观察验证 |

分别记录进程故障、整机故障、租约与数据主故障的结果。用故障注入、原 Master 停写、新 Master 获得锁、受限接管、原主库隔离、候选复核、角色确认、路由确认及业务写读恢复的实际时刻区分耗时。自动提升副本未准入时不得按常规单机 HA 或本机模拟签收。

### 一、协调器

1. 各机 `ROLE` 为表中主机名，`SELF` 为对应私网 IP。三份 `initial-cluster` 和 token 完全一致。仅当三个数据目录全新且为空时，用以下参数启动三个 etcd 成员，不等待第一台独自选主。重启沿用已核实的成员身份及数据，禁止清空目录强行引导。

```bash
: "${H1:?}" "${H2:?}" "${H3:?}"
case "$ROLE" in
  host1) SELF="$H1" ;;
  host2) SELF="$H2" ;;
  host3) SELF="$H3" ;;
  *) exit 1 ;;
esac
C="$OUT/conf"
D="$OUT/data"
mkdir "$C" "$D" "$OUT/logs"
ETCD_BIN="$(command -v etcd)"
peers="host1=http://$H1:2380,host2=http://$H2:2380,host3=http://$H3:2380"
endpoints="http://$H1:2379,http://$H2:2379,http://$H3:2379"
etcd_args=(--name "$ROLE" --data-dir "$D/etcd" --auth-token simple
           --listen-client-urls "http://$SELF:2379" --advertise-client-urls "http://$SELF:2379"
           --listen-peer-urls "http://$SELF:2380" --initial-advertise-peer-urls "http://$SELF:2380"
           --initial-cluster "$peers" --initial-cluster-token "$RUN_ID" --initial-cluster-state new)
```

2. 在各机用 `"$ETCD_BIN" "${etcd_args[@]}"` 的展开结果配置 unit 并启动。示例沿用隔离私网 HTTP + simple token + RBAC。启用认证前建好管理员和角色账号，核对权限再启用。需要加密的环境按既定 CA、证书和 HTTPS 配置执行，禁止降级。每角色独立 `$C/etcd-<角色>.toml`，顶层 `endpoints` 为三个完整 client URL 组成的 TOML 字符串数组。`username` 和 `password` 成对写入，权限 `0600`。使用 mTLS 时配 `ca_file`、`cert_file` 和 `key_file`。
3. Core 读写 `/codis3/<product>/`，动态 Console 读取 `/codis3/` 发现信息，Admin 授予预检与查锁所需权限。各 Proxy 读取本集群 `online-proxies/` 前缀，读写自身 `online-proxies/<token>` 键。可在纳管后从 `--list-proxy` 核对 token 再完成精确授权，等后台注册成功。etcdctl 另用有检查权限的身份，凭据由受限环境注入。传给 Admin 的 `etcd-admin.toml` 与当前集群一致，避免同时设置其他预检身份。
4. host1 验证成员、端点和新集群命名空间。要求三成员健康、同一 cluster ID、唯一 leader、版本符合计划，且 `namespace_keys=0`。已有键、权限错误、结果未知均停止新建。不要关闭空前缀检查或自行删锁。

```bash
ec=(etcdctl --endpoints="$endpoints")
"${ec[@]}" member list >"$OUT/members.txt"
"${ec[@]}" endpoint health >"$OUT/health.txt" 2>&1
"${ec[@]}" endpoint status -w table >"$OUT/status.txt"
bin/kibikv-admin --etcd-config="$C/etcd-admin.toml" --etcd-preflight \
  --product="$PRODUCT" >"$OUT/preflight.json"
```

### 二、引擎与 Core

- host2、host3 先起两个 6379，再起两个 6380。每实例复制一份配置，分别设置 `bind` 为本机私网 IP、`port`、独立 `dir`、`pidfile` 和日志，`daemonize no`、`codis-enabled yes`、`cluster-enabled no`。四实例统一设置本轮 `requirepass` 和 `primaryauth`（旧称 `masterauth`）。仅 6380 写入 `replicaof <对侧私网 IP> 6379`。启动命令为 `bin/kibikv-server <该实例的配置文件>`。
- host1 把本轮后端口令放在仅运行账号可读的 `$C/backend.pass`。用 `VALKEYCLI_AUTH` 仅给单条后端 `bin/valkey-cli -h <IP> -p <端口>` 命令注入凭据，核对四个 `PING` 和 `INFO replication`。两个主库分别看到一个在线副本。两个副本的 `master_host`、`master_port` 与上表一致，`master_link_status:up`、`master_sync_in_progress:0`。
- 从默认模板生成各机配置副本。Core 与两台 Proxy 使用同一 `product_name`（`$PRODUCT`）、匹配的 `product_auth`，`backend_auth_password` 与后端口令一致。业务 `session_auth` 单独控制。Core 使用 `coordinator_name = "etcd"`、`admin_addr = "<H1>:18080"`，RDB 与迁移工作区指向本轮目录，`data_migration_shake_bin` 指向当前构建。三机保持 `pitr_enabled = false`，Core 与主库不共享本机 PID 和 AOF 文件。
- host1 启动唯一 Core。unit 命令为 `bin/kibikv-core --config="$C/core.toml" --host-admin="$H1:18080" --etcd-config="$C/etcd-core.toml"`。先用下列只读命令确认 API 可达、锁的 `product`、`admin_addr` 正确且 `owner_id`、`create_revision` 有效。若有其他持有者立即停止。

```bash
admin() { "$ROOT/bin/kibikv-admin" --core="$H1:18080" "$@"; }
admin --slots-status >"$OUT/slots-before.json"
bin/kibikv-admin --etcd-config="$C/etcd-admin.toml" --show-lock \
  --product="$PRODUCT" >"$OUT/lock-before.json"
```

### 三、初始化拓扑

在 host1 对空集群执行一次。每组先主后从，`--slots-assign` 仅用于空 slot 初始化。命令结果不明时先回读，避免重复提交。

```bash
admin --create-group --gid=1
admin --group-add --gid=1 --addr="$H2:6379"
admin --group-add --gid=1 --addr="$H3:6380"
admin --create-group --gid=2
admin --group-add --gid=2 --addr="$H3:6379"
admin --group-add --gid=2 --addr="$H2:6380"
admin --slots-assign --beg=0 --end=511 --gid=1 --confirm
admin --slots-assign --beg=512 --end=1023 --gid=2 --confirm
for addr in "$H2:6379" "$H3:6380" "$H3:6379" "$H2:6380"; do
  admin --sync-action --create --addr="$addr"
done
admin --resync-group --all
admin --group-status
admin --slots-status >"$OUT/slots-initial.json"
```

确认 slot 归属和复制收敛后再纳管 Proxy。等待期间可重读 `admin stats`，检查 `group.models`、`group.stats` 和 `slots`，不要重复创建同步动作。

### 四、Proxy 与 Console

host2、host3 的 `proxy.toml` 分别把 `proxy_addr`、`admin_addr` 绑定本机私网 19000 和 11080，设置 `etcd_register_online = true`、`cluster_nodes_compat = "all"`。每机各起一个 Proxy，最后在 host1 起 Console。以下为各 unit 对应命令，不在同一终端串行执行。

```bash
# host2 和 host3
bin/kibikv-proxy --config="$C/proxy.toml" --host-admin="$SELF:11080" \
  --host-proxy="$SELF:19000" --core="$H1:18080" --etcd-config="$C/etcd-proxy.toml"
# host1
bin/kibikv-console --listen="$H1:8080" --assets-dir="$ROOT/bin/assets" --etcd-config="$C/etcd-console.toml"
```

`--core` 用于上线，可与 `--etcd-config` 同用，不能同时指定 `--etcd` 自动上线。注册是异步的，进程存活不能代替发现和读写检查。

## 就绪核对

单机由脚本实时检查，Agent 按清单和子报告复核。三机在每次变更前后保存一组快照，使用不同阶段名。**任何一项未收敛，停止依赖该状态的操作。** 轮询须有截止时间，超时留存最后一次观测与日志，不用固定等待替代判断条件。

| 检查 | 就绪条件 | 证据 |
| --- | --- | --- |
| 身份与锁 | 版本、实际监听、通告地址、集群和拓扑符合计划。首次部署前缀为空。唯一 Core 持有当前集群的锁 | 单机建群清单中的 `coordinator.namespace_keys_before` 和环境报告中的 `runtime_config.coordinator.topom_lock`。三机保存成员表、端点状态、`--show-lock` |
| 组与 slot | 两组各一主一副本，顺序、上游和复制链路正确，无 `out_of_sync`，同步动作为空或 `synced`。1024 个不重复 ID 完整覆盖 0–1023，初始各组 512 个，无锁、无残留迁移 | `--group-status`、`admin stats`、`--slots-status` 的 `backend_addr_group_id`、`backend_addr`、`locked`、`migrate_from`，四节点 `INFO replication` |
| 双 Proxy | 两台均 `online=true`，两条不同 token 和地址的在线记录带有效租约。各自 `CLUSTER NODES` 列出两个已连接节点，只有本机标 `myself`。SDK 逻辑 slot 0–16383 无缺口或重叠，与 1024 个业务 slot 分开核对 | 单机 `registry.views`、`registry.leases`。三机保存 `--proxy-status`、各管理端 `/proxy/stats`、在线键与租约 |
| 业务与 Console | 每个 Proxy 各写读两个分属不同组的临时键，直连对应主库和副本核实值，删除探针。Console `/list` 包含本轮集群 | 单机 `status=ready`、4 条 `routing_checks` 和建群日志。三机保存每次探针的时间、入口、slot、落点与读回值 |

三机在 host1 保存基线。以下 `phase` 每轮更换，采样包括各主机的 `ss -ltnp`、unit 实况和日志。对照上表，不能只检查命令能否返回。

```bash
phase="$OUT/ready"
mkdir "$phase"
admin --group-status >"$phase/groups.txt"
admin --proxy-status >"$phase/proxies.txt"
admin stats >"$phase/stats.json"
admin --slots-status >"$phase/slots.json"
"${ec[@]}" get "/codis3/$PRODUCT/online-proxies/" --prefix -w json >"$phase/online.json"
curl -fsS --max-time 10 "http://$H1:8080/list" >"$phase/console.json"
for host in "$H2" "$H3"; do
  curl -fsS --max-time 10 "http://$host:11080/proxy/stats" >"$phase/$host-proxy.json"
  bin/valkey-cli -h "$host" -p 19000 --raw CLUSTER NODES >"$phase/$host-nodes.txt"
done
```

业务冒烟示例假设 Proxy 沿用无会话口令的隔离测试配置。后端口令仅从 host1 的受限文件 `$C/backend.pass` 读取。已配置会话认证时给业务命令单独注入相应身份。以下函数在 host1 定义，初始布局下对两入口各执行一次，动作和回执写入私有证据目录。

```bash
backend() {
  local host="$1" port="$2"
  shift 2
  VALKEYCLI_AUTH="$(cat "$C/backend.pass")" bin/valkey-cli --raw -h "$host" -p "$port" "$@"
}
probe() {
  local entry="$1" tag="$2" primary="$3" replica="$4" slot="$5"
  local key="sop:$RUN_ID:$entry:{$tag}" val="$RUN_ID-$entry-$slot"
  local cli=(bin/valkey-cli --raw -h "$entry" -p 19000)
  test "$(backend "$primary" 6379 SLOTSHASHKEY "$key")" = "$slot"
  test "$("${cli[@]}" SET "$key" "$val" EX 120)" = OK
  test "$("${cli[@]}" GET "$key")" = "$val"
  test "$(backend "$primary" 6379 GET "$key")" = "$val"
  for attempt in {1..20}; do
    if [[ "$(backend "$replica" 6380 GET "$key")" == "$val" ]]; then break; fi
    sleep 0.5
  done
  test "$(backend "$replica" 6380 GET "$key")" = "$val"
  test "$("${cli[@]}" DEL "$key")" = 1
  printf '%s %s slot=%s primary=%s replica=%s verified=%s\n' \
    "$(date -u +%FT%TZ)" "$entry" "$slot" "$primary" "$replica" "$val"
}
for entry in "$H2" "$H3"; do
  probe "$entry" 42 "$H2" "$H3" 136
  probe "$entry" 0  "$H3" "$H2" 801
done >"$phase/routing.txt" 2>&1
```

## 三机验证

在已通过就绪核对的环境执行选定项。三机没有一键编排器。按场景留存 `before / during / recovered` 三组证据，附每条操作的主机、UTC、退出码、回执和下一步判断条件。一次只引入计划内的一个变量，恢复初始布局并重新验收后再继续。

| 场景 | 操作与判断条件 |
| --- | --- |
| 跨机复制 | 按上表对照两组的实际落点，在另一 Proxy 读回同值。故障前确认探针已在目标副本可读。分别记录复制 ID、偏移、全量同步状态和恢复后读回值。 |
| 跨机 slot 迁移 | 以 `sop:$RUN_ID:{42}` 为例，先实测 slot 136 当前属于组 1，另置组 2 对照键。写完保留未改动的基准键，再执行 `admin --slot-action --create --sid=136 --gid=2`。等待动作清空、锁释放、归属为组 2 且连续稳定至少 1.5 秒，按需 `admin --resync-group --all`。两 Proxy 读值不变，目标主库和副本有键、源主库和副本无键、对照键不变。用同一命令改为 `--gid=1` 迁回，重新核验并只删除本轮测试键。禁止用 `--slots-assign` 代替带数据 slot 迁移。 |
| 数据节点故障 | 只在授权窗口操作。确认可隔离原主库，记录停止对象。事先调整目标 unit 重启策略，避免干扰观察窗口，无 Sentinel 时在 host1 单独运行 `bin/kibikv-ha --core="$H1:18080"`，确认已发现目标。先从存活入口探测两个组，再按计划停止一个主库进程或隔离一台数据主机，两种结果分开记。验证存活 etcd 多数派、受影响组的副本提升、另一组的读写、客户端换入口和原主库隔离。 |
| host1 整机故障 | 先让 host2 独立运行两入口探针并就地留证，确认恢复通道不依赖 host1。验证剩余两个 etcd 成员、已有 Proxy 路由、数据读写。单实例 Core、Console、HA 会随 host1 中断。恢复后先核实锁归属再恢复服务，取回 host2 时间线。 |
| etcd 三成员 A6 | 只在明确要求时逐项执行。① leader 切换，核对新 leader 与原锁。② 隔离一个成员的 peer 流量，保留客户端通路，观察多数派、在线租约及两入口读写。③ 失去多数派后恢复，核对依赖存储的操作有界失败、未出现第二个锁持有者、恢复后 owner 与创建修订符合预期。④ 正常退出放在最后，核对 Proxy 在线键撤销和 Core 锁释放。四项分别判定，单成员结果不能代替。 |

故障前确认可回滚，按场景设定收敛期限。观察到双主风险、归属不明、意外影响或无法取证时停止注入并隔离风险。记录最后一次成功、首个错误、选主、首次恢复和持续稳定的时间，以及失败、超时、错值和未确认写入。断连期间不能仅凭 Core 缓存读成功判定 etcd 健康。

**恢复顺序。** 先撤销本轮隔离，恢复协调器多数派。控制原主库不能独立接收写入，确认当前权威主库和数据差异，再恢复其他成员。当前 HA 会保留原主库，不能假定自动回挂。停本轮 HA，按已确认拓扑恢复副本关系并追平。需要切回时走经确认的计划切换，结果未知先读回。恢复 unit 原策略、两组位置和入口，重做就绪核对。未恢复的差异列入问题，不能开始下一个破坏性场景。

## 远端浏览器

**优先使用本机 Ego Lite（`ego-browser`）直连 Linux 的 Console 和 Core。** Playwright 仅作备用。ECS 不安装或启动浏览器，不做 SSH 端口转发。服务器端工具只用于构建、准备测试数据和核对结果。确认实际出口 IPv4，按授权仅对该 `/32` 临时开放 TCP 8080、18080，记录规则 ID 与撤销人。不能安全直连时记 `blocked`，不得改用开放全网或离线页面代签。

### host1 准备一次性集群

**三机跳过本节，直接使用已部署的 host1，转到[本地 runner 执行](#本地-runner-执行)。** 常规回归使用单独的全新集群。先确认端口空闲、主机防火墙和安全组默认拒绝其余外部入站。`--listen 0.0.0.0` 同时作用于 **Core、Console、Proxy 管理和业务端**，`--bind 127.0.0.1` 只约束 Server。不要放行随机 Proxy 端口。`--keep-cluster` 无法改变原回环监听。

```bash
python3 -B scripts/validation/env/setup_cluster.py --product "$PRODUCT-console" \
  --etcd-bin "$ETCD_BIN" --groups 2 --replicas 1 --proxies 2 --console \
  --listen 0.0.0.0 --bind 127.0.0.1 --console-port 8080 --core-port 18080 \
  --workdir "$OUT/console-work" --output "$OUT/console.cluster.json" >"$OUT/console-setup.log" 2>&1
python3 -B scripts/validation/env/collect_env.py --cluster "$OUT/console.cluster.json" \
  --output "$OUT/console-env.json"
ss -ltnp >"$OUT/console-listeners.txt"
```

复核就绪条件后，只在 host1 提取浏览器必要字段。原始清单包含凭据、PID 和工作目录，保留原件供拆除，不能直接覆盖地址。

```bash
python3 - "$OUT/console.cluster.json" "$OUT/browser-input.json" "$PRODUCT-console" <<'PY'
import json, pathlib, sys
src, dst, product = sys.argv[1:]
c = json.loads(pathlib.Path(src).read_text())
if c["status"] != "ready" or c["product"] != product or not c["features"]["pitr"]:
    raise SystemExit("wrong product, not ready or PITR disabled")
groups = [dict(gid=g["gid"], servers=[{k: s[k] for k in ("addr", "role", "aof")}
                                     for s in g["servers"]]) for g in c["groups"]]
with open(dst, "x") as out:
    json.dump(dict(product=product, groups=groups, features=dict(pitr=True)), out)
PY
```

### 本地 runner 执行

使用同版源码。默认流程不需要安装 Playwright 或另行下载 Chromium。按[准备环境](#准备环境)设置相同的 `RUN_ID` 和本地 `ROLE=runner`，设置 `EIP` 为本轮 host1 的可直连地址。清除其他 `KIBIKV_*`、`CODIS_*` 覆盖。按部署方式设置 `TOPOLOGY`，不要从文件是否存在猜测拓扑。

- 单机设 `TOPOLOGY=single`，将上一步 `browser-input.json` 安全复制到**本地** `$OUT`。本轮会改变 ACL、QPS 和任务状态，禁止同集群并发跑 Python 场景。
- 三机设 `TOPOLOGY=three`，使用现有 `$PRODUCT`，仅做 `console-smoke.spec.js` 页面冒烟。该结果不能计作全套联调。

先对两种工具做相同的身份检查。单机预期集群是 `$PRODUCT-console`，三机是 `$PRODUCT`。本地访问 Console 的 `/list` 和 Core 的 `/api/topom/model`，前者必须包含预期集群，后者的 `product_name` 要与它相同。单机还要对照脱敏清单。不要把临时账号、密钥或原始清单交给页面。若出现 503，分别保留静态资源和业务请求的状态、来源、正文类型及页面提示，脱敏后再与 ECS 回环响应对照。

#### 首选 Ego Lite

1. 本机使用 `ego-browser` 技能。先运行 `ego-browser skill`，读完当前版本指引，再按指引使用 `ego-browser nodejs`。同一任务复用同一任务空间及页面。不要在其中导入 Playwright。以实际页面快照、可用元素和网络结果判断下一步，不自动重放结果未知的写请求。
2. 以[用例清单](../../scripts/validation/browser/README.md)为准，按场景复现操作和断言。先核对资产、路由和集群，再检查操作前状态、点击反馈、请求结果、独立读回和复位。三机仅验五页冒烟时，PITR 关闭应显示未启用、禁止新建且无任务查询。离线 Mock、远端直连和附带服务器夹具的结果分开。
3. 七个 `@serverOnly` 用例需额外准备数据。仅在本轮单机临时集群上，用受限命令在 host1 读写测试键、准备 RDB 和临时迁移源。按清单核对端口及集群，上传仅传本轮样本。无需向公网开放 Redis、etcd 或源端。PITR、ACL、限流等写操作逐项复位。没有夹具时如实记跳过或阻塞，不能用 API 成功抵扣页面断言。
4. 按用例在 `$OUT/ego/` 留存运行编号、工具、场景、预期、实际、时间、状态、证据位置与清理结果。重试保留首次现场。检查失败先排查页面、服务和网络，禁止换工具掩盖失败。验证结束按技能指引在新一轮调用 `task.finish({ keep: [] })` 收尾，保留用户自己的页面。接管情形遵从技能指引。

#### 备用 Playwright

仅在 Ego Lite 不可用、无法完成必要步骤或用户明确指定时使用，记录原因和涉及用例。`run_suite.py --with-browser` 和 `--only browser` 显式选择 Playwright，不能用这两个选项启动 Ego Lite。用户限定工具时遵守指定范围。先核对先前操作是否已经生效，并恢复测试前提。只补缺少的用例，避免重复写入。Ego Lite 已完成的项目不再计数。

以下命令只用于备用路径，需开发机 Node.js 20+、npm 和仓库锁定版本。`KIBIKV_REMOTE=1` 仅作用于本次备用测试进程，不更改系统代理。显式指定远端地址，测试辅助函数按集群计算 xauth。

```bash
: "${EIP:?}" "${TOPOLOGY:?}"
pw_args=(--workers=1 --reporter=list,json --output "$OUT/playwright-artifacts")
unset KIBIKV_CLUSTER CODIS_CLUSTER KIBIKV_PRODUCT CODIS_PRODUCT
case "$TOPOLOGY" in
  single) export KIBIKV_PRODUCT="$PRODUCT-console" KIBIKV_CLUSTER="$OUT/browser-input.json" ;;
  three)  export KIBIKV_PRODUCT="$PRODUCT" KIBIKV_EXPECT_PITR=0
          pw_args+=(tests/console-smoke.spec.js) ;;
  *) exit 1 ;;
esac
cd "$ROOT/scripts/validation/browser"
npm ci
npx playwright install chromium
export KIBIKV_REMOTE=1
export KIBIKV_CONSOLE_URL="http://$EIP:8080" KIBIKV_CORE_ADDR="$EIP:18080"
curl --noproxy "$EIP" -fsS --max-time 10 "$KIBIKV_CONSOLE_URL/list" >"$OUT/console-list.json"
curl --noproxy "$EIP" -fsS --max-time 10 "http://$KIBIKV_CORE_ADDR/api/topom/model" >"$OUT/model.json"
python3 - "$OUT" "$KIBIKV_PRODUCT" "$TOPOLOGY" <<'PY'
import json, pathlib, sys
root, product, topology = sys.argv[1:]
def read(name):
    return json.loads((pathlib.Path(root) / name).read_text())
if topology == "single" and product != read("browser-input.json")["product"]:
    raise SystemExit("browser manifest product mismatch")
if (product not in read("console-list.json")
        or product != read("model.json")["product_name"]):
    raise SystemExit("Console or Core product mismatch")
PY
export PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/playwright.json"
rc=0
npx playwright test "${pw_args[@]}" \
  >"$OUT/playwright.log" 2>&1 || rc=$?
printf '%s\n' "$rc" >"$OUT/playwright.exit"
cd "$ROOT"
test -s "$OUT/playwright.json"
test "$rc" -eq 0
```

备用命令退出码非零或报告缺失时保留日志、撤销临时入口，转到[收尾](#收尾)。按实际 JSON 的 `suites` 和 `stats` 对账，报告中把 `tests/console.spec.js` 离线结果和远端用例分开。

#### 覆盖与计数

当前基线为离线 84 项、集群 17 项，其中普通远端可执行 10 项。另 7 项标记 `@serverOnly`，包括缓存规则 1、诊断 2、PITR 成功窗口 1、RDB 2、迁移 1，依赖集群机的本地文件或端口。逐条核实跳过原因，不能把筛掉的用例记通过。意外跳过、空报告、`unexpected` 或 `flaky` 必须追查。

## 收尾

**成功、失败、阻塞或中断都执行。** 先记录异常和现场，再处理本轮资源。无法证明归属的进程、目录、锁和云资源不动，报告具体遗留与责任人。

1. **保存证据。** 主机和 runner 各自保留 UTC 时间线、实际命令与退出码、版本、拓扑、测试前后状态和问题现场。套件的 `--output` / `--markdown` 仅指定汇总文件。读取 `suite.json` 的 `run_id`、`steps[].evidence` 和 `steps[].log`，从 `.runtime/realmachine/` 收齐同轮 `<step>-<id>.json`、日志及子报告引用的文件。自动拆除已删除的组件日志注明不可用。不要把 `--list` 的 ID、历史报告或其他集群的结果混入。
2. **关闭入口。** 远端浏览器完成或中断后立即按 ID 撤销本次添加的规则，核实不再可达。恢复临时网络和重启策略。保留主机不等于保留公网入口。
3. **拆除单机。** 自动拆除时复核 `teardown-<id>.json`，勿二次拆除。手动建群、选择保留后需释放或失败中断时，核对清单与工作目录标记、集群和 PID 身份。浏览器集群在 host1 用下方命令。保留的套件集群改用 `setup-<id>.json`，另指定输出名。清单不完整时先查组件日志和逐个进程，禁止按名称批量终止。独立运维环境另查 `notes`、`kibikv-ops-*` 私有目录、端口及额外进程。

```bash
python3 -B scripts/validation/env/teardown_cluster.py --cluster "$OUT/console.cluster.json" \
  --output "$OUT/console-cleanup.json"
```

4. **拆除三机。** 按台账停止探针、HA 与任务，确认无在途动作，再依次停 Console、两端 Proxy、Core、各副本和主库，最后停自建 etcd。协调器仍在线时确认两条在线键消失、`--show-lock` 返回 `null`。逐台核实 unit、PID 和端口，外部 etcd 不拆。没有明确授权不删除已有命名空间。
5. **核销资源。** 单机清理报告须对应原清单，`errors` 为空、`ports_released=true`、`workdir_removed=true`，核对 `stopped` 与实际监听。检查 `git status --porcelain` 与初值。将所需证据安全拉回本地 `.runtime/linux-validation/<RUN_ID>/` 按角色归档，核对可读性和 SHA256 后再释放机器。排除密钥、口令文件、虚拟环境和临时构建树。逐项核实本轮 ECS、云盘、EIP、带宽、安全组及规则、密钥对的释放或保留状态。授权保留时写明对象、目的、负责人、到期日与后续清理方法。未核实前不得登记“已销毁”。

## 报告

**每次运行都交付一份报告，包括未跑通的轮次。** 发现问题时先逐项记录原始失败和现场，本轮结束后按授权统一修复。用新的运行编号复测受影响用例，再补对应范围回归。保留首次失败、修复版本和复验结果，不能只摘最后一轮成功项。

### 判定口径

- 套件退出码 `0 / 1 / 2` 对应 `passed / failed / blocked`。先对照计划、退出码、`status`、`error`、`pre_steps`、`steps[]` 与 `notes`，再核对 `totals`。建群、证据或拆除可能失败，即使 `totals.failed=0`。报告缺失、过期、相互矛盾或清理失败均不能签通过。
- 场景脚本可能因跳过返回 2。默认 build 未额外选择 `gotest`、gate 复用 `build-all`、远端 `@serverOnly` 均按实际原因逐项记录。PITR 的 `pitr-cancel-in-truncate`（S17）需要在独立集群核对两个取消窗口，未执行时不得按固定例外放行。裁剪步骤、未选依赖和固定跳过不计通过。计划内项目因缺少环境未执行记 `blocked`。套件因前序失败跳过的项目写明依赖。
- 计数分开列 **套件用例、Go 顶层测试、浏览器离线、浏览器远端、三机手工场景**。同一用例重跑不累加。`cases[].status` 按四种状态计数，gate 中 `id=gotest` 的 `data.top_level_tests` 另列。记录实际使用的 Ego Lite 或 Playwright，工具切换列原因，按相同场景和用例 ID 去重。Ego Lite 逐项记录真实状态，备用 Playwright 逐文件分组，保留 `expected / unexpected / flaky / skipped`，复核跳过原因。脚本清单覆盖率不代表当前 Linux 实测。
- 总结论按本轮事先约定范围判定。必验项失败、证据失真或清理失败记**失败**。无失败但有必验项无法开展记**阻塞**，列出已完成部分。主要路径通过但有未接受缺口为**部分通过**。全部必验项有直接证据、例外有明确接受依据且收尾符合约定，方可写**通过**。无 Linux 实测写**未验证**。已有风险即使符合审计例外也单列。结论仅适用于执行时的版本、补丁和拓扑。

### 标准报告模板

复制以下 Markdown。缺项填“未执行 / 不适用 + 原因”，附相对证据路径，禁止填模拟结果。逐步表从真实汇总提取，计数固定按 `passed / failed / blocked / skipped` 排列，三机按实际场景增行。公开或入库前用角色名代替地址，移除真实公网和私网 IP、云资源和规则 ID、个人信息、凭据、token、xauth、含密 URL 以及可能还原上述内容的输出。

```markdown
# <ENV-xx> · <RUN_ID> · Linux 功能验证 · <单机/三机>

## 结论
- 结论与适用范围　<通过/部分通过/失败/阻塞/未验证>，<验证了什么，不能据此推断什么>
- 版本与时间　<仓库、分支、完整 SHA、dirty 与补丁摘要、UTC 起止、耗时、执行者>
- 计划与偏离　<必验项、选配、未选范围、授权偏离与影响、前次运行编号>
- 阻断项与风险　<问题 ID、影响、处置建议、负责人>
- 资源状态　<已销毁/已停机保留/运行中保留/清理异常，保留期限>

## 环境与部署
| 角色 | 系统/内核/架构 | CPU/内存/磁盘 | 组件、监听与通告端口 | 组、主库和副本、slot | 配置与产物摘要 | 环境证据 |
| --- | --- | --- | --- | --- | --- | --- |
| <hostN> | ... | ... | ... | ... | ... | ... |

- 区域与网络　<区域、可用区、私网、入口来源、隔离与变更范围>
- 工具链　<Go、编译器、Python/redis-py、Ego Lite 与 ego-browser、备用时的 Node/npm 和 Playwright/Chromium、审计工具>
- 组件　<Valkey 版本、构建方式、TLS、etcd 来源/版本/SHA256/成员与鉴权模式>
- 集群与清单　<集群别名、RUN_ID、suite.run_id、单机清单或三机 unit 清单路径>
- 就绪核对　<成员与锁、拓扑、复制、租约、两端发现、路由、Console 对应证据>

## 执行与结果
| 阶段或用例 ID | 位置 | 实际命令及参数（脱敏） | 退出码/状态 | 通过/失败/阻塞/跳过 | 时长 | 预期与实测 | 证据 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| <步骤> | <host1/host2/host3/runner> | ... | ... | ... | ... | ... | ... |

- 分项统计　<套件四态、Go 顶层、浏览器离线与远端、三机手工分别列出>
- 跳过与例外　<逐项 ID、理由、接受依据、覆盖缺口与后续动作>
- 故障时间线　<场景、注入与撤销、每组及每入口观测、错误窗口、数据核对、恢复后拓扑>

## 问题与复验
| 问题 ID/影响 | 首次失败版本与复现 | 预期/实际及证据 | 根因或待查点 | 修复 SHA | 复验 RUN_ID/结果 | 遗留与负责人 |
| --- | --- | --- | --- | --- | --- | --- |
| ... | ... | ... | ... | ... | ... | ... |

## 证据与回收
- 本地证据　<.runtime/ 下的归档根、文件清单与校验结果、缺失说明>
- 进程与数据　<逐机 PID/unit、端口、租约与锁、工作目录、配置复位、清理报告>
- 云与网络　<各类资源数量、规则撤销、释放或保留依据、核销证据、负责人和期限>
- 登记　<环境索引、报告链接、仍待验证的范围>
```

### 归档与维护

1. 本地私有报告存 `.runtime/linux-validation/<RUN_ID>/REPORT.md`，同目录按角色保存原始证据。回传前检查敏感信息，严禁把整个 `.runtime/` 加入 Git。
2. 按模板把脱敏报告追加到[回归记录](functional_regression_zh.md#6-验证记录长期追加)的下一编号，标题用 `### 6.<序号> <ENV-xx> · <RUN_ID>`，内部标题用四级。在[进度索引](README.md)登记 ENV、版本、拓扑、各能力结论、遗留和资源状态并链接本轮报告。已有专项记录仅在需要更多实测细节时补充，避免重复粘贴同一报告。历史轮次不改写。
3. **只有本文维护 Linux 执行规则、部署表、验收条件和报告模板。** 实现变化时先比对当前源码、命令 `--help`、套件 `--list` 与样例报告，再更新本文。脚本目录维护接口和开发说明，[覆盖表](script_coverage_zh.md)维护用例与能力的映射，索引与历次报告只登记事实。
