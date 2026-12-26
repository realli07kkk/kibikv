# KibiKV Linux 真机功能验证 SOP

**执行 Agent 只按本文操作。** 交付物是本轮可追溯的结论、已脱敏的验证报告和资源处置记录。Linux 云主机、物理机或等价虚拟机可以签收，开发机脚本自测与离线页面测试单列。

| 任务 | 执行顺序 |
| --- | --- |
| 常规功能回归 | [开机前](#开机前) → [准备环境](#准备环境) → [单机验证](#单机验证) → [就绪核对](#就绪核对) → [远端浏览器](#远端浏览器) → [收尾](#收尾) → [报告](#报告) |
| 指定三机、跨机复制或 slot 迁移、整机故障、etcd 多数派 | 开机前 → 准备环境 → [三机部署](#三机部署) → 就绪核对 → [三机验证](#三机验证) → 按范围验证浏览器 → 收尾 → 报告 |
| 同时要求功能全量与三机专项 | 为两条路径分别分配 `RUN_ID`、独立集群与清单。可先在 host1 完成单机回归并拆除，再建三机。分别列结果，不能把 host1 本地用例算作跨机验证。 |
| SPEC-0002 工程改进（KIBI-0007 至 0017） | 开机前 → [分轮与准入](#spec-0002-工程改进专项) → 准备环境 → 按所选轮次执行 → [专项复位与对账](#专项复位与对账) → 收尾 → 报告。多节点 Core、外部负载均衡、容量和性能分别确认范围。 |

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

仅在本轮明确批准多节点专项时使用以下差异，在报告登记拓扑覆盖。常规三机表不变。共享清单与身份先按[共享 Core 指南](../../site/content/docs/operations/managed-core.md)准备。一次场景只使用一种调度方式。复用下节的协调器准备后，转到[共享 Core 建群与就绪](#共享-core-建群与就绪)。下文单 Core 的初始化、`admin()`、就绪命令及独立 HA 步骤不适用于租约模式。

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

## SPEC-0002 工程改进专项

**待执行。** [SPEC-0002](../specs/0002-engineering-contracts.md#验收引用) 的 11 个事项、46 条条件和 5 个联合场景分别取证。本次本地提交的最终版本为 `26bf6f23517def58ed037999131e5e6f5634cec5`，比较起点为 `0f3636507a6b1b3737bb3674dffb739651a4cd9d`。开机前记录实际候选完整 SHA 和差异。构建机要能读取两次提交，分别用 `git rev-parse HEAD` 和 `git cat-file -e '0f3636507a6b1b3737bb3674dffb739651a4cd9d^{commit}'` 核实。只有源码压缩包不能完成两代验证。保留原始样本，禁止用当前输出来补历史基线。

| 建议顺序 | 本轮环境及选取条件 | 能签收的范围 |
| --- | --- | --- |
| 1. [单机原生回归](#单机原生回归) | 先按[开机前](#开机前)准备一台，常规功能、TLS、真实依赖和发布标签。安装 Node.js，核对 Go 模块缓存、CGO、磁盘和回环端口 | Linux 原生构建、回环进程、可控交错及兼容样本。覆盖 0007–0017 已实现部分，联合场景仍须核对跨机行为 |
| 2. [共享 Core 建群与就绪](#共享-core-建群与就绪) | 明确同意三机角色变更后，三成员 etcd、三个 Core、两个独立数据集群。运行[联合一至五](#五个联合场景)、[故障矩阵](#共享-core-故障矩阵)及页面和指标核对 | 多节点竞争、版本、授权、入口与真实进程故障。手工按场景登记，无一键执行入口 |
| 3. [负载均衡与停止时限](#负载均衡与停止时限) | 受控三机部署，另备真实私网负载均衡、独立客户端、服务管理权限和可回退制品。分开验证单 Core 滚动升级与共享 Core 退出 | 0016-D。缺外部入口或实际服务管理器时，只保留已测子项 |
| 4. [隔离环境专项](#隔离环境专项) | 容量、长稳、性能和带外隔离分别确定授权、拓扑、时长及资源上限。限额试点须先实现并通过评审 | 0015-B、0015-D、E41 及相应独立门槛。常规功能轮不带 `--with-benchmark`，不承诺生产自动切换 |

每轮分配独立 `RUN_ID`、数据目录、集群名和证据目录。复用主机先核实上一轮已拆除。各项事先登记负责人、前置检查、重复次数、采样间隔、截止、允许的故障和停止条件。记录真实参与方、故障对象和对照组。区分测试内的断点、进程级故障、整机故障。须有事件、回执或目标日志证明命中预定阶段。

功能轮建议从故障前 30 秒开始，每秒通过各个可用入口发一组低频探针，记录到复位后连续稳定 60 秒。验证负载均衡时客户端只走该入口，禁止绕过已经隔离的 Proxy。无中断时也保留逐次结果。长操作另设总截止，监控和告警覆盖其实际采集与判定窗口。这些建议用于安排采样，恢复时间按实测报告，不能据此设定服务承诺。

### 单机原生回归

1. 在 host1 按[准备环境](#准备环境)、[独立运维验证](#独立运维验证)和[执行套件](#执行套件)先保存计划再跑选定步骤。全量时保留 `operations`、`tls`、`proxy-stateful` 及清理证据。确认 `make build-all`、内核版本与 SHA256，不能混用非本轮的 `bin/`。浏览器按[远端浏览器](#远端浏览器)单独取证。
2. 在同一源码根按下列顺序串行执行。沿用上文开启 `pipefail` 的 Bash 和隔离的 TLS 内核。保存各命令退出码及输出，失败停止该组并按[收尾](#收尾)处理。`VM_BIN` 填入已核实版本和 SHA256 的 Linux VictoriaMetrics 单机版绝对路径，历史对照版本见[本机复测](../specs/0002-engineering-contracts.md#本机复测)。

```bash
export KIBIKV_ETCD_SERVER_BINARY="$ETCD_BIN"
export KIBIKV_TEST_KIBIKV_SERVER="$ROOT/bin/kibikv-server"
test -x "$KIBIKV_TEST_TLS_SERVER"
test -x "$KIBIKV_TEST_KIBIKV_SERVER"
test -x "$KIBIKV_ETCD_SERVER_BINARY"
go env GOOS GOARCH CGO_ENABLED GOVERSION
make jemalloc-config
make check-imports >"$OUT/imports-1.log" 2>&1
make check-imports >"$OUT/imports-2.log" 2>&1
go test -mod=readonly -count=1 ./scripts/validation/...
go run -mod=readonly ./scripts/validation/features
python3 -B -m unittest discover -s deploy -p test_render.py
python3 -B -m unittest scripts/validation/test_managed_ha.py scripts/validation/test_compatibility.py
make check-managed-ha | tee "$OUT/managed-plan.txt"
python3 -B scripts/validation/managed_ha.py --report "$OUT/managed.json" >"$OUT/managed.log" 2>&1
make check-compat >"$OUT/compat.log" 2>&1
node cmd/console/testdata/managed-console.cjs
go test -race -count=1 ./pkg/telemetry ./pkg/alert
python3 -B deploy/observability/dashboards.py --check
python3 -B -m unittest discover -s deploy/observability
test -x "$VM_BIN"
python3 -B deploy/observability/replay.py "$VM_BIN" >"$OUT/replay.log" 2>&1
```

3. 若套件的 Go 全量事件缺少真实依赖或命中缓存，在以上环境按[本机复测](../specs/0002-engineering-contracts.md#本机复测)的 `make gotest` 复跑参数保留版本信息和未缓存结果。将该节发布标签选择式原样赋给 `RUN_RE`，核对非空后执行下列命令。按包、顶层及子项分别对账，核实实际执行了分配释放、路由变更、会话、请求成本、停服与信号，不能凭包退出码验收空选择。

```bash
test -n "$RUN_RE"
go test -mod=readonly -tags cgo_jemalloc -race -p 2 -count=1 -json -run "$RUN_RE" \
  ./internal/jemalloc ./pkg/utils/unsafe2 ./pkg/proxy ./cmd/proxy >"$OUT/release-tests.jsonl"
```

| 事项 | 核对与通过条件 |
| --- | --- |
| [0017-A–D](../issues/0017-import-boundaries.md#验收标准) | 目标系统、架构和 CGO 与本机相符，默认与 `cgo_jemalloc` 均取得非空完整依赖图。两次比较排序后的规则结果、范围和最短链。隔离反例能检出直接、间接、特定标签和失效例外。取图前后源码、模块和生成物不变 |
| [0008-A–E](../issues/0008-conformance.md#验收标准) | 在准备好构建依赖后，用 `--report` 指定新文件，调用 `make test-managed-ha` 所用的[执行器](../../scripts/validation/managed_ha.py)。预检集合与 `selected` 一致，原漏选六项、E46 五个子项、`extra_required` 齐全。按[清单](../../scripts/validation/managed_ha.json)核对 `started` 与 `results`，每条均开始并 `pass`。`head`、平台、工具链、依赖摘要与本轮相符，`stage=passed`、`passed=true`、`unchanged=true`、`go_exit=0`、`deploy_ok=true`、`exceptions` 为空。用检查器测试核对漏选、缺依赖、跳过、截断与混轮不放行。保留 `profile=local` 及 `environments` 原值，Linux 实机结论另报，不套用 macOS 测试数量 |
| [0012-A–D](../issues/0012-compatibility.md#验收标准)、[0013-A–D](../issues/0013-feature-gates.md#验收标准) | 核对 9 类对象旧写新读、新写旧读、旧端回写后新端复读、新写新读。默认配置、别名、缺失值、精度、顺序和限制按样本比较。非法计划和丢限制的回写发布 0 次。核实两代进程、迁移及允许的版本回退、普通与协调备份交换、空目标恢复及损坏拒绝。四项能力核对缺省、关闭、合法启用、类型错误、未知、缺依赖及互斥，部署额外拒绝须与登记一致。再做联合四 |
| [0014-A–D](../issues/0014-metric-stability.md#验收标准) | 验证历史结构、单位、首次计数、重试、重置、缺测、标签预算和看板生成。回放 `previous / mixed / disabled` 三个窗口的五组历史查询，逐组对照预期。合成回放与[现场实收](#现场页面与指标)分列 |
| 0007、0009–0011、0015、0016 | 对照下文[五个联合场景](#五个联合场景)的确定性交错和[退出步骤](#负载均衡与停止时限)，留存相应测试名、事件、异常及恢复读回。仅可由测试夹具观察的内部计数或顺序单列，不能写成三机实测 |

### 共享 Core 建群与就绪

按[三机角色差异](#多节点-core-专项的拓扑差异)审批。仍用三台同规格 Ubuntu 22.04 LTS、linux/amd64、每台 4 vCPU / 8 GiB 作为功能起点。先核算两个集群、重建和观测的实际余量，资源不够先调整方案，不压缩故障安全余量。以下是待确认的部署清单，B 的端口是本专项建议值。私网地址、证书和安全组逐项登记。

| 位置 | 部署与端口 | 放行和验证 |
| --- | --- | --- |
| H1、H2、H3 | 三成员 etcd 按[协调器](#一协调器)准备。各分发同批 `kibikv-core` 和清单，节点 a、b、c 各监听 18080。H1 保留 Admin、Console 8080 和取证工具 | 三个 Core 互通，允许本轮 Console、Admin 和四个 Proxy 回调。管理 TLS 证书覆盖通告地址。每机独立 `state_dir`、运行账号和本轮 unit，暂停自动拉起 |
| H2、H3 的 A | 每机 Proxy 业务 19000、管理 11080，Server 6379、6380 | 组 1 主库 H2、副本 H3，组 2 主库 H3、副本 H2。每机前一端口为主库，后一端口为对侧组的副本。管理口允许三个 Core 和取证端，业务口仅对指定探针及获准的私网负载均衡开放 |
| H2、H3 的 B | 每机 Proxy 业务 19100、管理 11180，Server 6479、6480。与 A 同布局 | 独立数据、凭据、实例和地址别名，复制仅连 B。两个集群的 Server 口只允许对应业务、复制、管理与核验来源。保留一条独立业务探针持续核对非故障集群 |
| 取证端 | H1 常规采样，H1 故障改用 H2 或独立私网客户端。观测端另记部署位置、时钟、存储余量和协议 | 确认探针和证据存储不随故障对象一起丢失。仅对收集端放行所选 OTLP 入口。使用带外观察者时先登记路由和权限 |

1. **核对身份。** 取 `$PRODUCT-a`、`$PRODUCT-b` 两个未占用名称，逐个预检前缀。每个集群独立 UUID、正整数 `generation`、TOML、资源 ID、业务和服务凭据。同一 Console 信任域使用一致的网关密钥。逐资源核对 Server `run_id`、Proxy `token`、`start_time`、管理及业务别名。按[共享 Core 指南](../../site/content/docs/operations/managed-core.md)以 `issue-keys` 签发，Admin、Proxy 分角色分发，目录 0700、私有文件 0600。不同集群的同名测试键写不同值，串读或越权立即停测。
2. **建立持久模式基线。** 按[引擎与复制](#二引擎与-core)分别准备 A、B，先用一个 `ManagedPersistent` 共享节点和带 `/clusters/<名称>` 的签名管理地址初始化。在空拓扑按[分组及 slot 表](#三初始化拓扑)分配两组各 512 个 slot，纳管清单内的两个入口，验证复制和路由，备份。停写、清空迁移、提升、任务和维护，停原 Core、旧入口及自动拉起，禁用独立 `kibikv-ha` 和 Sentinel。逐集群用 `--cluster-op` 的 `status` 核对 `Active`、绑定 `Bound`、`lock_revision=0`。存量已登记的环境不得再次初始化。
3. **准备候选。** 按[租约接入](../../site/content/docs/operations/managed-core.md#6-多节点-core-演练)核对 `core_nodes`、唯一 `core_node_id`、`host_admin`、三机各自的 TLS 与状态目录，清单中每个集群的身份、资源、策略一致。建议本轮先固定租期 15 秒、续租截止 10 秒、重试周期 2 秒、排空 10 秒，核对实际生效值。容量按活动集群、Server、Proxy、同时恢复数分别计算，失去任一台后仍有完整放置方案。首次保持 `metadata_writes`、`rebalance_masters`、`shared_tasks`、`online_slot_moves` 关闭，`failover_mode` 用 `off` 或 `observe`。用 `python3 -B deploy/render.py --managed-core "$C/ha-node.json" --output-dir "$OUT/units"` 检查各机清单。渲染不安装服务，核对实际 unit 路径、账号和环境。模板使用 `Restart=on-failure`，故障轮先对本轮 unit 禁止自动拉起并保存原策略。
4. **切换管理方式。** 三台 Core 使用同一 etcd 集群，逐角色核对目录、控制记录、资源归属、租约、维护与事务权限。Proxy 使用本集群的只读核验身份，在线登记另限本实例。保留原 token 和地址，以 `--core-ha` 列出三地址、控制密钥，配 `--etcd-config` 和本集群 `KIBIKV_CORE_KEY_FILE` 启动，关闭缓存广播。核实新启动标识与控制协议，按绑定项 `revision` 执行 `refresh-boot`。逐集群重新 `status`，用该条记录的 `revision` 和已核实的隔离事实执行一次 `enable-lease`。操作文件交给 `bin/kibikv-core --clusters="$C/ha-node.json" --etcd-config="$C/etcd-core.toml" --cluster-op="$C/op.json"`。核对两边模式后各机不带 `--cluster-op` 启动。禁止手工改锁或使用 `--fillslots` 放行。
5. **启动客户端。** Console 启用登录目录和 `--core-endpoints`，不混用静态列表与 etcd 发现。权限按 `cluster:<UUID>` 分配。调用 Core 的进程按[管理 TLS](../../site/content/docs/security/tls.md)设置 `KIBIKV_CORE_TLS_CA_FILE`，双向认证另配 `KIBIKV_CORE_TLS_CERT_FILE` 和 `KIBIKV_CORE_TLS_KEY_FILE`。以下在 H1 按集群执行，`NAME` 为实际名称，`ADMIN_KEY` 是该集群 `codis-admin.key` 的私有绝对路径，`phase` 每轮取新的证据子目录名。故障期间逐次保留实际错误和退出码，不能因一个节点不可用丢掉另外两份样本。

```bash
CORES="$H1:18080,$H2:18080,$H3:18080"
test -n "$NAME" && test -n "$phase" || exit 1
sample="$OUT/$phase/$NAME"
mkdir -p "$OUT/$phase"
mkdir "$sample"
test -r "$ADMIN_KEY"
for host in "$H1" "$H2" "$H3"; do
  result=0
  KIBIKV_CORE_KEY_FILE="$ADMIN_KEY" bin/kibikv-admin --core="$host:18080" \
    --cluster="$NAME" --leadership >"$sample/$host.json" 2>"$sample/$host.err" || result=$?
  printf '%s %s %s\n' "$(date -u +%FT%TZ)" "$host" "$result" >>"$sample/status.txt"
done
```

**开始故障前和每次复位后，逐项通过以下检查。** 建议跨至少一次续租连续核对三次。未收敛先查拒绝原因与证据有效期，超过本轮登记截止即停止进入下一场景。

- 三成员健康、同一 etcd 身份且一个 etcd Leader。三节点 `/health/live` 和 `/health/ready` 成功。对每个数据集群，`/clusters/<名称>/health/leader` 稳定时恰一台 200。三份 `--leadership` 均 `confirmed=true`，`leader.node_id` 一致，`leader.epoch` 对应当前 `/codis3/<名称>/topom` 锁的创建版本和有效租约。Master 的 `leader.phase=ready`、`leader_ready=true`，只读配置的 `write_ready=false` 正常。备节点就绪不授予管理写权限。
- 对照[就绪核对](#就绪核对)的拓扑、在线记录和复制判据，按实际集群替换端口和凭据。两个入口均完成本次准入，核对当前启动标识、路由摘要与应确认数。每集群两入口分别探测两组，共 8 组写读，核实主库落点、副本追平、删除及另一集群值不变。分别保留新连接、原连接和直查证据。Console 按 UUID 列出授权集群，无权账号看不到详情。
- 记录 `before / during / recovered` 各阶段的 UTC、时钟偏差、进程启动标识、集群 ID、部署版本号、目录和记录版本、选主版本、路由与复制偏移。变化前后各做一次独立读回。写入按操作 ID 或探针序号关联，仅查询未知结果。没有可核对的原号或目标证据时保持受限。

### 五个联合场景

以下编号对应 [SPEC-0002 的联合验收](../specs/0002-engineering-contracts.md#验收引用)。每项单独复位。先做单机可控交错，再在三机验证可从部署侧观察的步骤。涉及开关变化时按[租约回退流程](../../site/content/docs/operations/managed-core.md#启用空分组增删与回退)核清未决记录、排空、切回持久模式、逐台预检并重新启用。禁止在线改写已发布控制计划。下文的多地址 Admin 参数均在本集群的 `KIBIKV_CORE_KEY_FILE` 和 TLS 环境下接在 `bin/kibikv-admin --core="$CORES" --cluster="$NAME"` 后。

#### 联合一 规划与交回

对应 [0007-A–D](../issues/0007-placement.md#验收标准)、0010-C、0013-C 和 E53。

1. 在 [placement_test.go](../../cmd/core/placement_test.go) 核对 18 个待接管集群的反例、打乱顺序、小规模穷举与极小预算。可行输入须有 18 个完整目标，版本与目标不随顺序变化。小预算未搜完返回 `search_exhausted`，只有穷尽才能判 `insufficient_capacity`。另验只占满恢复名额时不迁出。
2. 三机先关闭迁出。记录各候选已用和剩余容量、`candidate_ready`、无 Master 期间的 `placement_version`、`placement_steps`、`placement_reason` 和实际 `reservation_reason`。按事先复核的布局让另一集群先占用名额，再对目标候选做维护，最后释放名额并恢复候选。用预留、锁与选主历史确认旧计划新增预留和交回均为 0，输入变化后重新试排，未受影响的 Master 不变。不能在真实部署卡住试排与预留的间隙时，分列[事务回归](../../pkg/models/etcd/relocation_test.go)和现场现象。
3. **分开验证直接放置与迁出。** `TestSharedPlacementRemainingCapacity` 的 a、b 各余 60、40 份 Server 容量。需求 40 放 b、60 放 a，改变需求顺序不改变结果，迁出次数为 0。再看 [TestSharedFragmentedPlacement](../../cmd/core/election_integration_test.go)。各节点上限 8，a 已有需求 3 和 2，b 已有 4，原在 c 的 6 等待接管。c 可确认协议但未就绪。把 3 从 a 迁到 b 后，6 恰能落在 a，原 2 和 4 的锁不变。这些数字仅表示夹具中的容量输入，A、B 的实际资源按部署清单计算。
4. 三机正向迁出需另行确认可复现上述约束的多集群布局、实际资源清单和 N−1 预检。常规 A、B 对称配置只验普通选主和拒绝分支，不虚填资源需求或伪造探针。按[容量碎片](../../site/content/docs/operations/managed-core.md#处理容量碎片)逐台启用 `rebalance_masters`，查三个 `/health/ready` 的 `X-Kibikv-Placement-Protocol: 2` 和 `X-Kibikv-Placement-Boot`。未全开、目标重启、未决任务、旧锁或比较条件超限时无错误交回。满足全部条件时先预留、只迁出一个、各集群恢复唯一 Master。回执不明立即停止旧任发令，核对源锁修改版本与原记录。没有可行方案应明确阻塞。完成后关闭开关并复核。

#### 联合二 目录、任务与撤销

对应 [0010-A–E](../issues/0010-reconcile.md#验收标准)、[0011-A–D](../issues/0011-consistency.md#验收标准)、0009-A–C。

1. 单机用 [任务调度](../issues/0010-reconcile.md#证据)和[目录测试](../../cmd/core/catalog_test.go)的同步点复核。一次处理中连续 100 次同对象更新，释放后最多再处理一次并读到末版，同对象无并发。单工作者 A 持续就绪，B、C 在一轮内各有机会。多工作者不超两层上限，退避不占名额，溢出后补读，停止后占用归零。固定同一输入与基线比较完整读取及试排次数、最长等待、峰值和最终状态，相同输入只普通试排一次。阻塞普通工作者时，续租与身份核对仍可推进。
2. 目录场景使用单独准备的动态清单，A、B 不同时放入静态列表。按[在线添加集群](../../site/content/docs/operations/managed-core.md#7-在线添加集群)核对每机 `cluster_directory`、UUID 文件及 `preflight` 摘要，按初始或已登记状态处理，禁止重复 `register`。让一个备节点错过目录更新，保留多数派。对 A 按原号 `drain-lease → disable-lease → detach`，B 分两次提交获准的策略变化并保留两个独立任务窗口。策略变化需要维护时先完成旧窗口并核清通知。恢复 Watch，再实际重启错过更新的 Core。
3. 对齐权威目录、`catalog_observed_revision`、`catalog_applied_revision`、`confirmed_revision`、`applied_revision` 与两个执行记录。旧 A 加载不可发布或竞选，B 最终内容与相应权威版本一致，未变化实例不因全量读取重启。读取失败不能发布空目录，合法删除最后一项才可发布空列表。确认停止管理与撤销用户授权分别测。原身份恢复按 `reenroll → register → enable-lease` 逐步读取新版本。
4. 用[版本回归](../issues/0011-consistency.md#验收标准)固定已确认 105、本地 103、只读到 104、106 解码失败。只在原截止内补读一次，当前读达到下界才成功，截止耗尽时提交数为 0，损坏版本不发布。三机保留一个能在三个地址间切换的常驻客户端，切换 Master 并在读回时变更授权或地址。旧响应不得覆盖新身份或退回旧版。同版异文拒绝，缺证据、明确删除、落后及合法历史回执分别显示。不得用每次新建的 Admin 进程证明客户端跨请求保留了版本下界。

#### 联合三 排空与未知结果

对应 [0016-A–C](../issues/0016-shutdown.md#验收标准)、0010-D、0011-C/D、0013-D。

1. 先做正常对照。A 的 Master 就绪后读当前 `EPOCH`，仅执行一次 `--switch-master --record-epoch="$EPOCH" --confirm`。保留原身份和返回的操作 ID，随后只用 `--operation="$OPERATION_ID"`。核对 A 的选主版本上升，允许重新选中原节点，B 选主版本和两组主库不变。重复或过期条件不得产生第二次交回。
2. 按[共享任务](../../site/content/docs/operations/managed-core.md#共享任务和归档)核对 `tasks_enabled`、`shared_tasks`、并发和原队列。三台配置相同测试 Webhook，核对 `alerts_enabled`、`core_ha.task_channel` 与任务 `notify=true`。用 `--task-change=task.json` 提交一个一次性 `health`，以 `--tasks`、`--task-audit` 和目标日志区分定义提交、执行与通知。让独立的测试通知接收端在确认收到后暂不返回。用 `maintain-node` 暂停原节点或在单独一轮中断进程，换任后从另一地址查原号。保留通知已送达但结果未知的现场，禁止自动再投递。
3. 分别在交回提交后丢回复、排空中失权、排空超时和收尾被中断时复核。每个操作、阶段、目标的不可重放动作至多执行一次，旧任失权后新增发令为 0。`waiting` 可追踪，`committed` 与 `aborted` 互斥。404、冲突、过期、摘要不符、超时均不授权换号重发。未决任务、迁移、通知阻止不安全降级，原号仍可查。复位维护按原 `source_node`、原 `drain_id` 和最新记录版本 `resume-node`，旧号不能清除新维护。
4. 迁移分支另按联合五准备。在已受理后丢返回或切换执行节点，逐入口对照准入、阶段回执、冻结和实际路由，独立检查源与目标。前置证据不齐时保留锁或待核对状态，不擅自清源、重放写入或恢复旧入口。保留[停服回执](#负载均衡与停止时限)的独立证据。

#### 联合四 滚动升级与回退

对应 0009-C/D、0012-A–D、0013-A–D、0014-D。

1. 先通过单机两代检查。三机另建干净的混合版本环境，固定相同节点池和两代二进制、资产目录、样本与配置摘要。按[升级与回退](../../site/content/docs/operations/managed-core.md#升级授权和回退)先核实没有未决任务，逐台替换不承载 Master 的候选。记录每一步的 Core、Admin、Console、两个 Proxy 版本。无法安全退出的节点停止升级，不用手动解锁继续。
2. 旧 Console 与新 Core、新 Console 与仍缺字段的节点、不同版本 Proxy 分别读取同一集群，逐台核对实际进入服务的进程。复核集群 ID、部署版本号、路由、ACL 修订和受限账号选库、读写及拒绝删除。未知状态不显示为就绪，旧看板能读旧指标。能力按版本支持、配置意向、在线条件分列。对缺协议、换进程、撤权和开关不一致分别核实危险动作的首次提交与目标副作用均为 0，原有合法业务可用。
3. 混用期不执行节点维护、计划切换或依赖持久停服证明的动作。跨版本迁移仅在[明确支持的进程组合](../../cmd/core/compatibility_test.go)中验证原号、源空与目标内容。其余场景待全体升级且身份复核后再开放新动作。切换 Console 时整体更换静态资产，验证新会话。清空未决操作、移除旧端不能识别的新配置后才演练允许的回退，复查身份、权限、业务数据和历史查询。旧写端可能丢限制的组合必须在部署前排除。

#### 联合五 繁忙入口与请求成本

对应 [0015-A/C](../issues/0015-request-cost.md#验收标准)、0010-D、0011-C、0016-B/D。仅使用有限条数的功能探针。记录每轮输入序号、实际路由、返回顺序、错误、后端独立收件和[成本指标](../shared/otel_metrics_zh.md#proxy-请求成本)。

1. 列四行结果，`proxy_engine=legacy / reactor` 各配 Core 的 `migration_method=sync / semi-async`。Reactor 需 `proxy_engine_experimental=true`，在获准的隔离私网用不启用 Proxy 和后端 TLS 的专用测试配置，保留管理鉴权。核对[启动日志](../../pkg/proxy/proxy.go)中的实际引擎、reactors 数和监听。TLS 或创建失败引起的 Legacy 回退不能计作 epoll 通过。要求全程 TLS 的环境保留原配置，单列受阻组合。
2. 单机先跑 [TestRequestCostFanout 与断连用例](../../pkg/proxy/request_cost_test.go)。三机用已知分组的四键 `MGET`，先预热并确认命中，再分别验证无缓存命中时启用和关闭 `proxy_multikey_aggregate`。无故障时全命中 0，同一稳定连接聚合 1，两个可聚合目标 2，逐键或逐键打包 4。另验部分命中、重复键、缺键、写入顺序、错误及迁移回退。按同批次比较计划、实际接手、连接去重与辅助帧，前端 QPS 仍只计一次。断流时派发数不能推断执行数。
3. 一个连接跨组读，另一个连接读写单键对照。分别在入队前、部分接手后、后端完成但客户端未读时断开慢客户端，并穿插一次路由变化。以同步点和接收端日志核实顺序。后端占用至最后一帧完成才释放，前端未读只余前端字节。最终在途、管线、独享连接和 slot 引用回到基线，零负数、重复归还、乱序和重复写。高峰值按进程保留。核对同期 Core 续租、身份确认和失权停止发令。
4. 稳定路由与前台逐键迁移分别留证。单 Core 的迁移回退沿用[常规三机验证](#三机验证)或单机真实依赖用例。租约模式在线 slot 迁移是独立路径，不能用它证明前台逐键辅助帧数。按[隔离迁移前提](../../site/content/docs/operations/managed-core.md#在线-slot-迁移)核实全部入口 `slot_move_protocol=1`、两端受保护 Server 的私有套接字和 `kibikv_control_protocol:1`、DB 数一致、目标该 slot 所有 DB 为空、无淘汰风险和直写，禁止并行提升。备份后仅为本轮开启 `metadata_writes` 与 `online_slot_moves`。
5. 选仍属组 1 的 slot 136（标签 `{42}`），在不同 DB 预置带过期时间和不带期限的样本，组 2 的 801 做对照。读当前选主版本，执行一次 `--move-slot --sid=136 --gid-from=1 --gid-to=2 --record-epoch="$EPOCH" --confirm`，按原号轮询。`copying` 仅表示受理。核对排空、恢复、全体入口锁定目标、清源前核对副本、实际源空与发布回执。`committed` 后两入口路由均指向目标且解锁，值、类型、绝对过期时间和副本符合预期。未知或 `review_*` 保留原号和隔离，不能自动逆迁移。已核清才按新操作恢复初始布局。

### 现场页面与指标

- **页面与权限（[0009-A–D](../issues/0009-conditions.md#验收标准)）。** 由本地 runner 按[浏览器流程](#远端浏览器)用 Ego Lite 直连本轮登录版 Console，不在 ECS 起浏览器。共享模式先用受权会话与签名 Admin 核对同一 UUID、部署版本号、当前 Master、选主版本和数据来源。进「运维工具 → Core 高可用」，分别以读者、审计员和管理员验证可见性、确认框取消和相应服务端拒绝。实际切换仅用联合三的一次授权操作。撤权后重查原会话，403 不保留旧详情，重新授权需用新会话验证。
- **状态变化。** 在测试节点构造正常、明确 503、超时、样本过期和恢复。明确未就绪为未满足，超时或过期为未知。同一结论只更新采样，刷新不续期，换任后不继承旧变化时间。区分暂无 Master 与无法确认、只读与局部受限、入口 1/2 与 2/2、全部停服与缺回执。旧页面请求迟到不可覆盖另一集群。对照网络响应、截图、服务端审计与实际路由，无法从现有部署产生的未知枚举只记控制器覆盖。
- **指标实收（0014、0015）。** 按[监控接入](../../site/content/docs/monitoring/history.md)显式启用 `KIBIKV_OTEL_ENABLED=true`，记录实际协议、采集周期和进程实例。以私网 Collector → 独立时序库 → Grafana 为一条取证链。按字典核对[试排和任务](../shared/otel_metrics_zh.md#core-试排调度与准入)及[请求成本](../shared/otel_metrics_zh.md#proxy-请求成本)。分别保留原始增量、查询窗口、实际面板、告警触发与恢复。一次迁移结束只增加一次结果计数，两次轮询不重复累计。试排超限不冒充预算不足，普通领取和实际执行数量分开。按进程分段，不能把两任 Master 的当前值相加。
- **缺测与回滚。** 在独立告警通道按配置阈值和持续时间构造未启用、正常零值、缺测、告警、恢复、换任和停发，核对触发次数与恢复条件。对比历史回放中新增未派发路径序列的 0、5、0 与实收样本，实收只要求本轮实际路径。成本指标 `path` 只用字典五值，禁止新增键名、请求号、用户或地址。按[配套存储口径](../opentelemetry_zh.md#proxy-的采样口径)核对每进程至多新增 397 条序列。未经过的 Collector、存储、告警通道或浏览器单列。

### 共享 Core 故障矩阵

执行前为每行指定注入端、存活观察端、恢复人及自动撤销期限。按[共享 Core 的边界](../managed_core_zh.md#本地验证与生产准入)逐项注入，每次先留存稳定样本，再确认故障实际生效。结果按受影响集群、未受影响集群和实际丢失组件分别报告。以下 E 编号用于对照[冻结规格](../specs/0001-core-ha.md)，一行通过只支持所列断言。

| 场景 | 验证步骤 | 通过标准与复位 |
| --- | --- | --- |
| 进程停止与暂停（E01、E03、E04） | 分别正常维护、非正常退出当前 Master 进程、暂停超过实际租期再恢复。保留新任建锁前后的原进程、长连接及原回执 | 同时能发令的 Master 至多一个。新任以更高选主版本完成核对。恢复原进程或旧释放迟到不能改新锁、覆盖新记录或重复执行旧任务。逐台核对候选恢复 |
| 局部断网（E05） | 仅隔离目标 Core 到全部 etcd 客户端端点的路径，保留它到 Proxy、Server 的可达性。确认既有连接也被覆盖，旁机证明 etcd 多数派、同机 etcd peer 和数据链路仍正常。做不到进程级隔离则阻塞 | 对照旧任最后一次续租、身份确认、停止发令和新任接管。隔离前未决按原号核对，失权后新增外部发令为 0。对已隔离目标核验拒旧及两任命令的实际执行记录。撤销限制、等候选复入。只看到锁换手不能签 E05 |
| 协调器（E06、E07） | 分轮切换 etcd Leader、打断 Watch、隔离一成员的 peer、失去多数派再恢复。选取当前读、条件写和既有 Proxy 业务探针，分开记录 | 不确定时管理写有界失败，不能据本地租期覆盖锁。既有路由若仍服务，独立核对读写和限制。先恢复多数派，再确认同一 etcd 历史、重读、每集群唯一持有者与路由。身份变化或版本回退停止，转人工恢复 |
| 整机失联（E24） | 与进程退出分轮。优先选 H1 承载目标 Master 时从另一机取证，记录同时丢失的 Console 和 etcd 成员。H2/H3 故障会同时影响入口和数据，只在另获批准、有独立隔离与恢复通道时进行 | 核实剩余成员多数、各集群接管批次、最慢集群、阻塞与告警，逐一恢复原节点。涉及主库时先保护旧写路径，`observe` 不得自行提升。共址故障不能签收独立故障域或生产隔离 |
| 停服证明与重入（E32、E38） | 停一个 Proxy、切换 Master、以原地址重启新进程，分测有效、缺失和迟到回执。全部入口停服须独立停写窗口 | 只认可原启动标识和准入版本的有效证明。替换实例重核绑定和路由后方能接流。全部停服不能授权提升主库。核对接管历史、原号和两入口实际业务 |
| Sentinel 重叠（E12、E30、E40、E55） | 当前仅验互斥拒绝与[隔离进程联测](../../cmd/core/move_election_integration_test.go)，禁止在共享集群启动并行提升。支持后另分计划切换与内置 HA 同时冲突、Sentinel 失联与排空、提升与受限或维护重叠、迁移撤销时换任 | 逐组对照 Sentinel 配置版本、主库提升版本和选主版本，稳定路由只接受合法证据，冻结范围保留锁与新证据。无重复提升、跨代访问、反向覆盖、误删或误解锁。现行拒绝符合边界，重叠场景仍待验 |

按[恢复预算原文](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v4.md#77-端到端恢复时间预算)逐样本记时。采用实际事件时间，附取证端、时钟误差和关联标识。时刻可重叠，不能用日志入库时间相减。只切 Core 时没有主库切换的阶段写“不适用”，证据缺失写“未确认”，不能填 0。

| 时间点 | 事件和独立证据 |
| --- | --- |
| t0、t1、t2 | 注入实际生效、旧 Master 失去管理写资格、新锁创建。对照注入回执、旧任最后可写与首次拒绝、etcd 锁与创建版本 |
| t3、t4、t5 | 新任取得受限恢复许可、必需入口冻结且旧主库隔离均确认、最终候选复验。保存许可版本、逐入口排空、独立隔离证据、复制身份与真实断链时长 |
| t6、t7、t8 | 新主库角色确认、所有必需入口路由核对完成、业务探针首次写入并读回。保存角色、入口回执、落点与读回序号，未中断业务另记连续成功区间 |

另记首个管理条件写成功和全部范围恢复时刻。按故障类型分列接入、受限管理、完整管理和业务恢复的样本数、P50/P95/P99、最大值及未恢复数。列出自动提升成功数与适用总数，人工处理、超时、阻塞、错值、未知写和未恢复样本不得从原始分母消失。样本不足只列实测值。租期、示例推算和单次成功均不构成恢复承诺。

### 负载均衡与停止时限

[0016-D](../issues/0016-shutdown.md#验收标准) 需要真实入口、实际 unit 和独立客户端。先按常规三机角色准备两个健康 Proxy，同一时刻只维护一个。预先核实剩余节点可承载探针、回退制品、流量恢复人和故障中止条件。`operations` 的本地钩子只作前置检查。共享 Core 没有 Proxy 滚动发布入口，另按本节第 4 步验收。

1. **基线。** 保存负载均衡目标、健康阈值、摘除延迟、连接保留策略及所有直连和发现入口。单位时间固定少量新建连接，另保留能定位到目标 Proxy 的旧长连接。由客户端序号、负载均衡连接记录、两端会话及 `ss` 对照，预先证明两端都实际收过流量。取证者和受测进程分离。
2. **正常滚动。** 按[滚动升级](../../site/content/docs/operations/rollout.md)启用任务中心、管理分权和 `proxy_rollout_enabled`，核对受保护的 `proxy_rollout_file`、制品摘要、回退程序、排空及观察时限。先核清已完成的复制同步动作，存在未决动作时停止。两入口取 `min_online=1`，保留另一台。按 `prepare → withdraw → install → restore` 记录真实部署程序各次耗时和退出码，每次须在 60 秒内返回 0。`withdraw` 后必须证明流量入口和直连已隔离，在整个观察区间目标新增业务连接为 0，另一入口仍能写读。健康检查流量单列。核实旧连接处理结束、在途和路由引用释放，安装前再次核实原进程与本次排空凭据。新进程的版本、启动标识、注册、路由和双组读写通过后才恢复流量。观察新连接重新分布再换下一台。
3. **中断分支。** 分别让摘除失败、旧连接不退出、排空过期、安装前换进程、管理权丢失。拒绝或超时时不能继续安装或自动放流。另开隔离轮，在无外部业务时让慢读、半包、阻塞请求和路由更新交错，用 `systemctl stop "$UNIT"` 停止已核实的单个测试服务。对比第一次 SIGTERM、确认进入收尾后第二次终止、停止窗口不足。第二次信号和短窗口只用于已授权的异常分支，先关闭自动重启并记录原策略。未确认时保留原操作号、原部署与隔离，排查后重新预检。
4. **共享 Core。** 换回多节点拓扑。先用 `maintain-node` 按集群暂停同一候选，逐一确认新 Master、其他集群可用及无遗留任务，再停该 Core。故障轮另在任务提交、目录重读或交回过程中停止，观察拒绝新管理请求、不再发布候选、旧任不再发令。重新启动并确认就绪后逐个用原号 `resume-node`。Proxy 正常停服、回执丢失和旧地址重入另验，不能用单 Core 的发布钩子代替。
5. **计时。** 在停止前后各保存一次下面的状态，`UNIT` 限本轮清单中的单个 unit，`SINCE` 为本轮开始 UTC。另记操作发出、服务进程首个停止事件、最后一次接单、最后会话退出、进程退出和管理器结束的时刻。比对真实 `ExecStop`、信号、重启策略和超时处置。日志留在私有目录，报告按操作和进程别名引用。

```bash
systemctl show "$UNIT" -p MainPID -p ActiveState -p SubState -p TimeoutStopUSec \
  -p KillSignal -p KillMode -p Restart -p NRestarts -p Result -p ExecMainCode -p ExecMainStatus
journalctl --utc -u "$UNIT" --since "$SINCE" -o short-iso-precise --no-pager
ss -ltnp
ss -tnp
```

| 观察对象 | 正常路径通过条件 | 超时或中断时必须看到 |
| --- | --- | --- |
| [Proxy](../../pkg/proxy/shutdown.go) | `admission_closed → listeners_closed → sessions_closed`，会话、`in_flight`、`pending_bytes`、`reply_bytes`、`dedicated`、`waiting`、`blocked` 均归零。应发停服通知时，收到有效确认才有 `receipt_confirmed`，最后 `resources_closed`。旧业务和管理监听、旧连接、原 PID 均退出 | 首次关闭起会话等待与主动通知共用 10 秒，通知至多占剩余时间中的 1 秒。仍有占用或无余量时无成功证明。区分 `shutdown_unconfirmed`、`receipt_unconfirmed` 与被强制中断。普通 Core 只认 JSON 字符串 `"OK"`。丢回执不重复发动作 |
| [共享 Core](../../cmd/core/shutdown.go) | 停止接单、HTTP 关闭、资源释放各一次。按[选主清理](../../cmd/core/election.go)核对旧锁、新任、任务和审计。HTTP 等待自首次停止最多 10 秒，每集群清理截止从同一起点按 `drain_timeout_seconds + 2` 秒计算 | 释放与撤租共用剩余时间，最多 1 秒。耗尽后不再释放，等原租约过期再核对。`http_unconfirmed`、释放未确认或异常中断均不代表交回成功。重试、迟到回复与重复停止不延长截止 |
| 服务管理器与外部入口 | 正常轮在预登记的 `TimeoutStopSec` 内退出，未触发超时强杀、意外重启或过早恢复流量。列实际耗时和余量，含停止脚本与底层清理。回流后真实业务和日志闭合 | 短窗口样本须能从 unit 结果、信号和外部观察复原中断。无虚假完成、重复安装或旧进程重入。负向用例通过不抵扣正常窗口失败。内部等待上限不能直接当作整进程停止时限 |

### 隔离环境专项

这些轮次均不随功能回归自动启动。开始前填写版本、资源上限、采样周期、持续时长、重复次数、可接受差值、停止条件和恢复责任人。按冻结条款和事先确认的目标判定，不能在看到结果后倒推门槛。

| 事项 | 环境与操作 | 通过标准 |
| --- | --- | --- |
| E41 容量 | 单独授权的隔离三机。按[容量约束](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v4.md)先逐节点模拟 N−1，再令最大负载 Core 故障，同时触发连接重建、历史写盘及已批准的重型任务。记录各批接管顺序、最长等待、拒绝和回退。禁止用生产数据或在共享实例开启不支持的任务 | 各幸存节点按已有负载、接管增量、本批恢复峰值和选举探测预留合计。分别核对活动集群、Server、Proxy、恢复并发、建连速率、连接、文件描述符、CPU、内存和磁盘 I/O。超预算不接新集群，既有集群不级联失权，回落后分批恢复。未实施的资源保护列缺口，不能由试排成功推导 |
| 长稳 | 独立留足采集与归档空间。分空闲基线、多轮角色变化、恢复峰值、稳定观察。共同元数据异常仅在另获授权的可丢弃副本中演练，预先验证恢复副本可读 | 对齐相同负载、相同稳定区间的协程、FD、连接、租约、内存、队列、Watch 和拒绝原因曲线。无持续累积、双重执行或已撤销对象复活。时长不足及被迫中断单列 |
| [0015-D 计量开销](../issues/0015-request-cost.md#验收标准) | 独立客户端、Proxy 和后端分机，固定 CPU、内存、版本以外的配置、数据与输入序列。分别测基线和候选，按同等采集开关成对比较。预登记预热、采样、重复轮数、顺序轮换、单键与大请求比例、管线和后端延迟。依次测纯单键、混合、单连接持续跨组读、慢后端、恢复 | 相同输入量下分列单键成功吞吐、P95/P99、超时率，大请求完成率和拒绝率，以及 CPU、RSS、在途峰值与管线字节。保留全部错误和超时，逐轮及汇总与预登记容许差值比较。不能用关掉全部观测的差异归因于单个指标。仅测到计量开销时不签限额收益 |
| [0015-B 与 0015-D 限额对照](../issues/0015-request-cost.md#下一步) | **当前只有计量，没有可启用的后端额度。** 待限额与拒绝语义评审、实现后，在以上两版外加试点组。测额度恰好、差一份、超大、计划失效、部分已发和关闭限制。分别核对 Proxy、连接与实际后端收件 | 被拒普通读后端收件为 0，已发请求不重放，不影响重复键和跨组写入顺序，归还一次。关闭后旧占用归零、原语义恢复。小请求目标、大请求最低完成率、拒绝率及资源上限均达标才可评价隔离收益。不得用既有 QPS 限流代替 |
| 生产隔离与恢复 | 仅在[路线图](../roadmap_zh.md)要求的独立平台获准后另立故障窗口，先验证原主库重启仍无法写入、原连接与旁路均受控，再验入口冻结、外部隔离、复制继承、撤销及重新加入 | 缺任一证明时停止在观察与拒绝路径。不得把异步复制、入口 ACK、etcd 锁或进程退出推断为零丢失或生产自动切换通过 |

### 专项复位与对账

1. **止损。** 出现两个有效发令者、失权后新增动作、串集群、重复写、错值、未知归属、越界流量或失去取证能力，立即停止新注入与危险动作，保留原号、锁和受影响范围的隔离。先恢复多数派与可信读取，再核对执行端、复制、路由及结果。禁止清空协调器、强制解锁、自动重试未知写或用新操作覆盖现场。
2. **复位。** 撤销本轮网络故障和临时规则，逐集群复核未决任务、通知、迁移、维护与交回。只有确认安全才能用原号恢复候选、恢复 unit 策略和负载均衡。复跑[共享就绪检查](#共享-core-建群与就绪)。如需拆除，按[收尾](#收尾)逐实例执行，另核对测试 Webhook、采集端、混合版本目录、私网负载均衡、目标组和配套资源。保留待核对的私有副本，不将迁移明文快照、备份内容、密钥、签名或会话上传到报告。
3. **对账。** 用[事项索引](../issues/README.md)逐条列出 0007-A 至 0017-D 的实际 46 条条件，五个联合场景另列。每行关联本轮步骤、观察层次、预期、实测、证据和结论。列明未选、未实现、前提受阻、未命中时序或失败，不能以单项通过推导联合场景。按[专项清单](../../scripts/validation/managed_ha.json)核对 50 个已映射编号的具体子条件，另列 E05、E12、E30、E40、E41。完整 E01–E55、Linux、生产分别回填[母事项](../issues/0001-core-ha.md)对应证据，不改检查器的环境声明。
4. **签收。** 0016-D 需提供从负载均衡移除 Proxy、两个组件正常退出、异常中断及恢复的证据。0015-B、0015-D 按上表独立核对。制定计划时不登记实测轮次。实际执行后按[标准报告模板](#标准报告模板)和[归档规则](#归档与维护)登记，未覆盖项保留责任人和下一步。

## 远端浏览器

**优先使用本机 Ego Lite（`ego-browser`）直连 Linux 的 Console 和 Core。** Playwright 仅作备用。ECS 不安装或启动浏览器，不做 SSH 端口转发。服务器端工具只用于构建、准备测试数据和核对结果。确认实际出口 IPv4，按授权仅对该 `/32` 临时开放 TCP 8080、18080，记录规则 ID 与撤销人。不能安全直连时记 `blocked`，不得改用开放全网或离线页面代签。

**共享 Core 专项单独计数。** 沿用来源限制和[首选 Ego Lite](#首选-ego-lite)的取证要求，只开放本轮实际需要的入口。使用已部署的登录版 Console 和私网管理端，按[现场页面与指标](#现场页面与指标)核对身份。跳过下方一次性建群、单 Core 无前缀探测与脚本环境拼装，不把共享页面计入常规三机冒烟。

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
- 常规单 Core 三机设 `TOPOLOGY=three`，使用现有 `$PRODUCT`，仅做 `console-smoke.spec.js` 页面冒烟。该结果不能计作全套联调。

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

4. **拆除三机。** 按台账停止探针、HA 与任务，确认无在途动作，先停 Console、各集群 Proxy 和 Core，再停各副本和主库，最后停自建 etcd。协调器仍在线时，常规三机确认两条在线键消失、`--show-lock` 返回 `null`。共享模式先按[专项复位与对账](#专项复位与对账)处理未决项，停入口时保留 Core 查证停服记录。停完全部候选后，逐集群核对在线键与运行锁消失、`status` 的 `lock_revision=0`，不把保留的目录、归属和历史记录当作残留锁。逐台核实 unit、PID 和端口，外部 etcd 不拆。没有明确授权不删除已有命名空间。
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

## SPEC-0002 专项附表（按需）
| 事项及子条款或联合场景 | 执行层次与 RUN_ID | 集群与进程别名、版本 | 前提、变量与判据 | 实测与证据路径 | 结论、缺口与责任人 |
| --- | --- | --- | --- | --- | --- |
| <条款> | <单机、三机、外部入口或隔离环境> | ... | ... | ... | ... |

- 覆盖　<46 条逐条对账、五个联合场景、E 子条件与完整 E 结论分列，列出未选项>
- 选主与路由　<原操作别名、锁与选主版本、t0–t8 及误差、各入口确认、失败和未恢复分母>
- 负载均衡与停止　<目标与对照端新旧连接、停止窗口与实耗、回执或未决原因、重入和回退>
- 容量与性能　<预登记阈值、各版本和采集开关、每轮输入及分布、观测峰值、停止原因>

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
