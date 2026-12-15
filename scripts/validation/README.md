# KibiKV 真机验证脚本索引

`scripts/validation/` 存放 KibiKV 真机验证的可执行部分：环境采集、单机验证集群的搭建与清理、各能力场景脚本、Playwright 浏览器用例。它们与 [真机验证进度索引](../../doc/validation/README.md) 配套使用：脚本负责跑场景、留证据，结论和遗留项仍写回 `doc/validation/`。开机前按[真机验证部署契约](../../doc/validation/deployment_contract_zh.md)选择单机或三机。

约束：Python 3.10+ 兼容，Linux 真机（Ubuntu 22.04）与本地 macOS 都能直接运行，不修改被测代码。既有脚本仅依赖 Python 标准库；新增脚本（`valkey/run_valkey_engine.py`、`mirror/run_mirror.py`）按需使用官方 Python Redis SDK（`requirements.txt`：`pip3 install -r scripts/validation/requirements.txt`），缺失时以 `blocked`（退出码 2）显式提示安装命令。

## 用途与边界

按运维任务查找断言及缺失步骤，见[脚本覆盖复核](../../doc/validation/script_coverage_zh.md)。验收结论以对应版本的 Linux 记录为准。

验证进程只启动 Valkey 9.2.2。请先执行 `make kibikv-server`，复用构建目录时会校验服务端版本。Python 的 `redis` 依赖仅用作协议客户端。

- 覆盖：环境采集与集群生命周期、构建与 CLI 契约、Valkey 9.2.2 功能 gate、依赖与供应链安全扫描、独立运维验证、集群基础功能（拓扑 / 路由 / slot 迁移 / rebalance / 在线注册）、Proxy 能力（CLUSTER NODES / CLIENT LIST / Stream / 热 key 缓存 / AUTH 防暴破 / SDK 发现 / 全局查询 / 有状态会话）、KibiKV ACL、Proxy QPS 限流、PITR 数据闪回、RDB Analysis、数据迁移控制台、kibikv-ha、性能基线（`valkey-benchmark` 基础 4 case，`--extended` 追加多分片直连 / 单·多 Proxy 容量 / pprof / 100-key MGET·MSET / QPS·ACL·HotKeyCache·Mirror 场景矩阵，只记录不判阈值）、FE 浏览器用例，以及把它们串起来的一键套件。
- 不覆盖：多机部署、coordinator 故障注入、性能阈值判定、Linux 专属行为（fork/RDB、复制）、多平台交叉构建与发布目录结构。完整清单见[限制](#限制)。
- 脚本只做单机布局：dashboard、fe、proxy、kibikv-server、etcd（本地模式时）全部同机，coordinator 统一为 etcd 3.7（也可以用 `--etcd-endpoints` / `--etcd-config` 接外部 etcd）。ENV-01 那种双机布局没有脚本化。
- 证据是本地 JSON 文件，默认落在 `.runtime/`（已 gitignore）；入库的只有文档，以及文档里引用的证据路径。

## 目录结构

```text
scripts/validation/
├── README.md                    # 本文件：脚本总索引
├── requirements.txt             # Python SDK 依赖（官方 redis-py，供 valkey / mirror 使用）
├── vlib.py                      # 共享库（进程/RESP/HTTP/证据/配置生成），不直接运行
├── env/
│   ├── collect_env.py           # 采集 8 类环境字段 -> env-<run-id>.json
│   ├── setup_cluster.py         # 拉起单机验证集群（本地或外部 etcd）-> <workdir>/cluster.json
│   └── teardown_cluster.py      # 停进程（pidfile 兜底）、等端口释放、删 workdir -> <workdir>.cleanup.json
├── build/
│   └── run_build_contract.py    # build-all / 二进制 --version / 默认配置逐行一致 / CLI 契约 / 可选 gotest
├── security/
│   └── run_dependency_audit.py  # govulncheck / go build / go test / npm audit / Redis 3 移除断言
├── operations/
│   └── run_operations.py        # 独立运维 26 项，另有 TLS 后端 3 项
├── valkey/
│   ├── run_functional_gate.py   # build / gotest / gate-artifacts / e2e
│   └── run_valkey_engine.py     # Valkey 9.2 引擎专项验收 A0-A8（使用 redis-py），11 个 case
├── cluster/
│   └── run_cluster_functions.py # 拓扑 / 路由 / slot 迁移（含负载）/ rebalance / 在线注册，8 个 case
├── proxy/
│   ├── check_commands.py       # 离线检查命令名或 INFO commandstats，无需连接集群
│   └── run_proxy_functions.py   # 兼容、发现、缓存、认证、全局查询与有状态会话，10 个 case
├── acl/
│   └── run_acl.py               # KibiKV ACL，18 个 case
├── qps/
│   └── run_qps_limit.py         # Proxy QPS 限流，12 个 case
├── mirror/
│   └── run_mirror.py            # Proxy 命令镜像（Mirror 一期，使用 redis-py），6 个 case
├── pitr/
│   └── run_pitr.py              # PITR 数据闪回，12 个 case
├── rdb/
│   └── run_rdb_analysis.py      # RDB Analysis，8 个 case
├── migration/
│   └── run_migration.py         # 数据迁移控制台，8 个 case
├── ha/
│   └── run_ha.py                # kibikv-ha 故障切换与拓扑恢复，4 个 case
├── perf/
│   └── run_benchmark.py         # valkey-benchmark 性能基线（只记录不判阈值）：4 个基础 case + 11 个 --extended 扩展 case
├── suite/
│   └── run_suite.py             # 一键套件：起集群 -> 按序跑全部脚本 -> 汇总 JSON + Markdown
└── browser/
    ├── README.md                # Playwright 工程说明（中文）
    ├── package.json             # @playwright/test 固定 1.65.1
    ├── playwright.config.js     # 串行 chromium，list + json reporter
    └── tests/
        ├── helpers.js           # 上下文/环境变量解析、FE 导航、dashboard API、页面错误采集
        ├── console.spec.js      # 离线 Mock、静态资源和交互
        ├── diagnostics.spec.js  # 在线诊断与热点采样
        ├── cache-rules.spec.js  # 热点候选、灰度缓存与撤销
        ├── fe-smoke.spec.js     # 总览、安全、RDB、PITR 和迁移页面加载
        ├── acl.spec.js          # 新增 + 删除 ACL 用户
        ├── qps-limit.spec.js    # 限流 0 -> 3 -> 0
        ├── pitr.spec.js         # 非法 ts、成功任务 9 步、不存在 server、删除
        ├── rdb-analysis.spec.js # upload + remote fetch
        └── migration.spec.js    # 数据迁移列表反映任务终态
```

浏览器目录有 9 个 spec，含 76 个离线用例和 17 个集群用例。`vlib.py` 为 Python 脚本提供进程管理、RESP 客户端、HTTP、证据和配置生成能力。

## 快速开始

当前构建默认提供 `kibikv-*` 及相对路径的旧命令链接。场景脚本会在标准文件缺失时查找同目录的旧名称。构建契约仍要求实际提供新产物、兼容命令及许可文件。验证环境变量优先使用非空的 `KIBIKV_*`，保留对应的 `CODIS_*` 作为回退。历史证据字段、迁移类型 `codis` 与 `/codis3/` 不变。详见[改名说明](../../doc/kibikv_rename_migration_zh.md)。

建群前需要重新构建 `bin/kibikv-admin`。脚本通过 `--etcd-preflight` 复用组件的 TOML、认证和 mTLS 解析，对每个端点检查可达性、cluster ID 和 3.7.x 版本。首次建群需成功查到空的 product 前缀。`--no-namespace-check` 仅跳过键数检查，并在 `cluster.json` 记录。缺失工具、权限错误、超时、配置冲突和已有数据都将阻止启动业务服务。

仅传 `--etcd-endpoints` 时为全部组件生成统一地址文件。仅传 `--etcd-config` 时使用文件中的外部地址。若两者同时给出，文件中的非空地址必须与命令行一致。文件仅含认证或证书时，配合 `--etcd-endpoints` 使用，此时 Proxy 用 `--etcd` 上线，需要读本 product 的 `topom`。优先在连接文件中配置账号，临时预检身份可由环境变量 `KIBIKV_ETCDCTL_USER` 提供。避免在命令行中传入密码。

前置：Python ≥ 3.10、git、Go 工具链与 make（`make build-all`）、`gcc`、`govulncheck` 在 `PATH`（本机实测在 `~/go/bin`，用 `PATH=$HOME/go/bin:$PATH`）；etcd 3.7.x 可通过 `--etcd-bin` / `ETCD_BIN` / `PATH` / `.runtime/tools/etcd-v3.7.x-linux-<arch>/etcd` 自动发现。浏览器用例另需 Node.js 20+（Playwright 1.65.1 的 `engines` 要求）与 Chromium。审计需要 npm 和官方漏洞库的网络访问。功能套件另需安装 `scripts/validation/requirements.txt`。

准备好仓库源码后，可以先运行与 CI 相同的脚本单测。它们覆盖清单与进程归属、异常退出、协议断言、计量和报告校验。

```bash
python3 -B -m unittest -b scripts/validation/*/test_*.py
```

### 一键套件（推荐）

```bash
cd <repo>
PATH=$HOME/go/bin:$PATH python3 scripts/validation/suite/run_suite.py
```

先完成独立运维验证，再自建共用的一次性集群（product `kibikv-validation-suite`，2 group × 1 master + 1 replica、2 proxy、带 FE），按固定顺序跑全部场景脚本，最后自动拆集群，产物 `.runtime/realmachine/suite-<run-id>.json` 与 `suite-<run-id>.md`。常用开关：`--fast`、`--with-tls`、`--with-browser`、`--with-benchmark`、`--with-gotest`、`--skip/--only <step>`、`--stop-on-failure`、`--cluster <cluster.json>`、`--keep-cluster`、`--etcd-endpoints`/`--etcd-config`、`--no-fe`、`--list`。步骤顺序、参数与结果解读见[真机整体功能回归手册](../../doc/validation/functional_regression_zh.md)第 4 节。

- `--only browser`、`--only benchmark` 和 `--only tls` 启用相应步骤。只选环境采集 `env-host`、构建、功能 gate、安全审计或独立运维步骤时省去共用集群。gate 和运维场景会分别启动本地 etcd。
- `--cluster` 只接受 `ready` 清单。套件不会拆除外部集群，场景仍会改写数据、重启进程和触发故障切换。请始终使用一次性环境。
- `setup_cluster.py --workdir` 需使用新目录或空目录。建群时逐个记录 PID，清单先标为 `starting`，就绪后改为 `ready`。保留 `.kibikv-validation` 标记以便按清单拆除。停机失败或端口未释放时保留现场。旧版清单缺少标记时仅停止匹配实例，保留目录供核对。

#### Valkey 功能 gate

`gate-artifacts` 检查 `bin/kibikv-server`、`bin/valkey-cli`、`bin/valkey-benchmark` 和 `config/valkey.conf`，缺项会失败。`run_suite.py --list` 只打印计划、产物和命令。套件仍接受 `--gate valkey`，省略它即可。Redis 8 基线和对应的 Tcl 步骤已停用。

### 独立运维验证

[运维入口](operations/run_operations.py)用独立单成员 etcd 和随机产品串行运行各组场景。默认套件执行 `operations` 的 26 项。使用 `--with-tls` 或 `--only tls` 追加 3 项加密后端验证。具体操作、断言及未覆盖分支见[任务对照表](../../doc/validation/script_coverage_zh.md)。

先在仓库根目录执行 `make build-all`，准备本机 etcd 3.7.x、Python 3.10 以上和 `openssl`。升级用例会用 Go 工具链从相同源码编译不同构建 ID 的临时 Proxy，Linux 需要已配置的 jemalloc。证书验证不改系统信任库。TLS 内核需从仓库内嵌的同一版本单独构建，参考[构建依赖](../../doc/build_and_release_zh.md)。例如在备有 OpenSSL 开发包的 Linux 上可用以下命令准备 HEAD 版本，未提交的内核补丁须另行同步。

```bash
mkdir -p .runtime
tls_dir=$(mktemp -d "$PWD/.runtime/tls-validation.XXXXXXXX")
git archive HEAD:extern/valkey-9.2.1 | tar -x -C "$tls_dir"
make -C "$tls_dir" -j4 PYTHON=python3 BUILD_TLS=yes
export KIBIKV_TEST_TLS_SERVER="$tls_dir/src/valkey-server"

# 只跑这 29 项。可给套件加 --etcd-bin /absolute/path/to/etcd
python3 scripts/validation/suite/run_suite.py --only operations --only tls

# 独立执行时可按用例 ID 反复传 --only 或 --skip
python3 scripts/validation/operations/run_operations.py --only ops-restore --only ops-archive
python3 scripts/validation/operations/run_operations.py --only tls-reload
```

- 独立脚本不传筛选条件时选择全部 29 项。传 `--profile operations` 或 `--profile tls` 可只跑一组。可用 `--tls-server` 指定内核文件，套件指定该参数会启用 TLS 步骤。缺本地 etcd、缺相应的 OpenSSL 命令或未提供可执行的 TLS 内核会记录 `blocked`。提供了不支持 TLS 的普通二进制会在启动或握手时失败。
- 上述步骤只监听回环地址，不接收 `--cluster`、外部协调器或业务凭据。套件的 `--product`、`--groups`、`--no-fe` 与 `--keep-cluster` 等共用集群选项不改变它们。每组从单机双组、每组一主一副本和双 Proxy 开始，按需增加 Sentinel、迁移端点、镜像与新组。恢复目标是另一个空产品，不接入 Proxy、副本或 Sentinel。
- 独立脚本忽略宿主机的 Dashboard 签名和 TLS 身份、Proxy 管理身份、etcd 服务配置及 etcdctl 凭据。保留 `ETCD_BIN` 和 `KIBIKV_TEST_TLS_SERVER`，为回环地址绕过 HTTP 代理。共用集群仍按各自的参数和环境运行。
- 数据和进程只属于本轮。用例会切主、停写、替换进程、生成私有证书及账号，完成后检查端口和工作目录。套件遇到步骤超时或 Ctrl-C 时先中断独立脚本，最多等待 120 秒让它回收资源。中断、超时或清理失败都会使步骤失败，按日志中的路径复核遗留进程，保留的目录含临时密钥。TLS 编译目录由执行者管理，可在验证完成后单独清理。
- 归档通过真实 Dashboard 访问本机 S3 小对象接收器，核对条件写、Content-MD5、SHA-256、清单和损坏拒绝。保留期仅调整归档副本的创建时间。通知与 JSON 指标仅发到回环接收器，滚动升级通过临时本地钩子模拟外部入口。未覆盖云厂商、外部负载均衡及跨机部署。

### 真机（Linux），分步执行

```bash
cd <repo>
make build-all   # 产出 bin/kibikv-*、bin/valkey-cli、bin/valkey-check-aof；Linux 构建依赖见 doc/build_and_release_zh.md

python3 scripts/validation/env/collect_env.py
python3 scripts/validation/env/setup_cluster.py --groups 2 --replicas 1 --proxies 2 --fe
# setup_cluster.py 在 stderr 打印 cluster.json 路径，例如
#   /path/to/kibikv/.runtime/realmachine/20261124T120000Z/cluster.json

python3 scripts/validation/valkey/run_valkey_engine.py    --cluster <cluster.json>
python3 scripts/validation/cluster/run_cluster_functions.py --cluster <cluster.json>
python3 scripts/validation/proxy/run_proxy_functions.py   --cluster <cluster.json>
python3 scripts/validation/acl/run_acl.py                 --cluster <cluster.json>
python3 scripts/validation/qps/run_qps_limit.py           --cluster <cluster.json>
python3 scripts/validation/mirror/run_mirror.py           --cluster <cluster.json>
python3 scripts/validation/pitr/run_pitr.py               --cluster <cluster.json>
python3 scripts/validation/rdb/run_rdb_analysis.py        --cluster <cluster.json>
python3 scripts/validation/migration/run_migration.py     --cluster <cluster.json>

# 性能基线：默认只跑 4 个基础 case；--extended 追加 V0-Pre/V3 矩阵
# （会临时开关 ACL / QPS、重启 proxy 0 注入 HotKeyCache / Mirror 配置，故放在功能步骤之后、ha 之前）
python3 scripts/validation/perf/run_benchmark.py          --cluster <cluster.json>
python3 scripts/validation/perf/run_benchmark.py          --cluster <cluster.json> --extended --pprof-seconds 30

python3 scripts/validation/ha/run_ha.py                   --cluster <cluster.json>   # 必须最后

python3 scripts/validation/env/teardown_cluster.py --cluster <cluster.json>
```

不依赖验证集群、可以单独执行的脚本：

```bash
python3 scripts/validation/build/run_build_contract.py      # build-all / 二进制版本 / 默认配置 / CLI 契约
python3 scripts/validation/valkey/run_functional_gate.py   # build / gotest / artifacts / e2e
python3 scripts/validation/security/run_dependency_audit.py # govulncheck / go build+test / npm audit / Redis 3 移除断言
```

`run_functional_gate.py` 顺序执行 `make build-all`、`make gotest`、产物检查和 [本地迁移验证](../valkey9_local_validation.py)。使用 `--skip-build` 可复用已构建的产物，`--only e2e` 仅检查产物并验证半异步和同步迁移。每个场景会启动独立的单成员 etcd。通过 `--etcd-bin` 指定本地 etcd 3.7.x。gate 为 `make gotest` 传入实际 Valkey 和可用的 etcd 路径，按顶层测试记录通过数和跳过、失败列表。可用 `KIBIKV_TEST_TLS_SERVER` 提供单独构建、启用 TLS 的同版本 Valkey。复核 `gotest` 的 `data.top_level_tests` 时请留意环境相关跳过项。

### 本地 macOS 冒烟

命令与上面完全一致（etcd 用 darwin 包，放 `PATH` 或 `.runtime/tools/` 即可）。`make build-all` 在 macOS 产出 darwin 二进制，e2e 与各场景脚本同样可跑；但按[口径](../../doc/validation/README.md#口径)，macOS 结果只是本地回归，不能计入真机验证结论。2026-11-28 的本地记录见[手册第 6 节](../../doc/validation/functional_regression_zh.md#6-验证记录长期追加)。

### 浏览器用例（Playwright）

规则：浏览器验证一律从**本地开发机**用 Playwright 发起，直连集群的真实地址（远端真机用 `EIP:端口`，安全组对本机 `/32` 开放 FE 与 dashboard 端口），**不在服务器内运行、不走 SSH 端口转发**；详见 [手册 2.5](../../doc/validation/functional_regression_zh.md)。

```bash
cd scripts/validation/browser
npm install
npx playwright install chromium
KIBIKV_CLUSTER=<cluster.json> npx playwright test
# 远端（本地直连 EIP）带 JSON 证据：
KIBIKV_CLUSTER=<本地改写为 EIP 的 cluster.json> npx playwright test --reporter=list,json
```

`KIBIKV_CLUSTER` 提供 FE、产品、Dashboard、RDB 和 PITR 等信息。只对一次性验证集群执行。远端（`cluster.listen == "0.0.0.0"` 或 `KIBIKV_REMOTE=1`）下，标有 `@serverOnly` 的 7 个用例按环境跳过。单独运行时 JSON 报告写入 `test-results/results.json`。套件按本轮清单绑定 FE、Dashboard、产品和 PITR 目标，使用独立的 `browser-<suite-run-id>.json`。环境变量与逐项约束见[浏览器说明](browser/README.md)。

## 运行约定

| 约定 | 内容 |
| --- | --- |
| 工作目录 | 默认 `<repo>/.runtime/realmachine/<run-id>/`。`vlib.new_run_id()` 生成 UTC 时间戳，如 `20261124T120000Z`。套件的 `<suite-run-id>` 在时间戳后追加短随机串，避免同秒冲突。`setup_cluster.py --workdir` 可覆盖工作目录。 |
| 证据文件 | 默认 `<repo>/.runtime/realmachine/<脚本名>-<run-id>.json`，`--output` 可覆盖；各脚本默认名见下表 |
| 场景脚本参数 | 使用共用集群的场景传 `--cluster <cluster.json>`。独立运维入口自行建群，`perf/run_benchmark.py --list` 仅打印列表。`--output <evidence.json>` 和 `--repo` 可选。 |
| 完整参数 | 每个脚本都支持 `--help`，以它为准；例如 `run_acl.py --skip-restart`、`run_pitr.py --timeout`、`run_functional_gate.py --only / --skip-build`、`perf/run_benchmark.py --extended / --list` |
| 退出码 | 场景脚本以 0 表示通过、1 表示失败、2 表示阻塞或跳过。构建与功能 gate 允许主动跳过构建项。套件对操作者选择和固定 S17 例外保留跳过记录，所选场景出现其他未执行项时标记阻塞。证据缺失、退出码与内容矛盾、拆除失败均按失败处理。 |
| 证据结构 | 顶层 `script` / `feature` / `scope` / `cluster` / `generated_at` / `host` / `head` / `status` / `notes` / `cases[]`；每个 case 有 `id` / `title` / `status` / `steps` / `data` / `error` / `reason` / `duration_sec` |
| 状态复位 | 场景脚本在 `finally` 中复位自己改动的状态（ACL 关闭、QPS 限流归 0、PITR/RDB 任务删除）；集群进程由 `teardown_cluster.py` 收尾 |

默认证据文件名：

| 脚本 | 默认路径（相对 `.runtime/realmachine/`） |
| --- | --- |
| `env/collect_env.py` | `env-<run-id>.json` |
| `env/setup_cluster.py` | `<run-id>/cluster.json`（工作目录内） |
| `env/teardown_cluster.py` | `<run-id>.cleanup.json`，指定 `--keep-dir` 时为 `<run-id>/cleanup.json` |
| `build/run_build_contract.py` | `build-contract-<run-id>.json`（套件内为 `build-<suite-run-id>.json`） |
| `valkey/run_functional_gate.py` | `valkey-gate-<run-id>.json`，套件内为 `gate-<suite-run-id>.json` |
| `security/run_dependency_audit.py` | `security-audit-<run-id>.json` |
| `operations/run_operations.py` | `operations-<run-id>.json`，套件内按步骤分为 `operations-<suite-run-id>.json` 和 `tls-<suite-run-id>.json` |
| `valkey/run_valkey_engine.py` | `run_valkey_engine-<run-id>.json` |
| `cluster/run_cluster_functions.py` | `run_cluster_functions-<run-id>.json` |
| `proxy/run_proxy_functions.py` | `run_proxy_functions-<run-id>.json` |
| `acl/run_acl.py` | `run_acl-<run-id>.json` |
| `qps/run_qps_limit.py` | `run_qps_limit-<run-id>.json` |
| `mirror/run_mirror.py` | `run_mirror-<run-id>.json` |
| `pitr/run_pitr.py` | `run_pitr-<run-id>.json` |
| `rdb/run_rdb_analysis.py` | `run_rdb_analysis-<run-id>.json` |
| `migration/run_migration.py` | `run_migration-<run-id>.json` |
| `ha/run_ha.py` | `run_ha-<run-id>.json` |
| `perf/run_benchmark.py` | `run_benchmark-<run-id>.json`（工作目录 `run_benchmark-<run-id>/` 存每条 benchmark 日志；`--extended` 另存 `proxy-<i>-cpu.pprof` / `proxy-<i>-allocs.pprof`） |
| `suite/run_suite.py` | `suite-<run-id>.json` + `suite-<run-id>.md`（子证据为 `<step>-<suite-run-id>.json`） |

`cluster.json` 的关键字段：`product`、`workdir`、`xauth`、`bin_dir`、`coordinator`、`dashboard`、`fe`、`proxies[]`、`groups[].servers[]`、`features{aof, rdb_export, pitr}`。清单含访问凭据，按当前用户私有权限写入，不要上传。清理报告记录每个进程的停止结果、端口是否释放、workdir 是否删除，用于回填 ENV 的"已销毁"状态。场景脚本按 `features` 做整体前置检查：`--no-aof` 会让 PITR 脚本整体 blocked，`--no-rdb-export` 会让 RDB 脚本整体 blocked。

## 能力 ↔ 文档 ↔ 脚本总表

| 能力域 | 对应文档 | 真机脚本 | 浏览器用例 | 备注 |
| --- | --- | --- | --- | --- |
| 环境采集 · 集群搭建 · 清理 | [validation/README.md](../../doc/validation/README.md)（ENV 登记） | `env/collect_env.py`、`env/setup_cluster.py`、`env/teardown_cluster.py` | — | collect_env 覆盖 8 类字段（含 etcd 版本 / 健康 / 命名空间 / 拓扑锁探测）；setup 默认开启 aof / rdb-export / pitr，起本地单成员 etcd 或接 `--etcd-endpoints` / `--etcd-config` |
| 构建与 CLI 契约 | [build_and_release_zh.md](../../doc/build_and_release_zh.md) | `build/run_build_contract.py` | — | build-all / 各二进制 `--version` / `--default-config` 与 `config/*.toml` 逐行一致 / `--help` 无旧 coordinator 选项 token / `--filesystem`、`--zookeeper` 等已移除选项被拒 / host 平台 no-redis 产物；`gotest` 需 `--with-gotest` |
| Valkey 功能 gate | [构建与发布](../../doc/build_and_release_zh.md) | `valkey/run_functional_gate.py` | — | 构建、Go 测试、产物检查和两种迁移模式的端到端验证 |
| 依赖与供应链安全 | [build_and_release_zh.md](../../doc/build_and_release_zh.md) | `security/run_dependency_audit.py` | — | govulncheck / go build / go test / npm audit / Redis 3 移除断言 / kibikv-server 版本 |
| 独立运维场景 | [57 项任务对照](../../doc/validation/script_coverage_zh.md) | [operations/run_operations.py](operations/run_operations.py) | — | 26 项，覆盖分权、治理、配置、切换、滚动升级、迁移、备份恢复、诊断、监控及多入口双向认证 |
| 加密后端 | [TLS](../../doc/tls_zh.md)、[迁移](../../doc/data_migration_zh.md) | `operations/run_operations.py --profile tls` | — | 3 项，覆盖后端、镜像、Sentinel、外连重载和外部端点校验 |
| Valkey 9.2 引擎专项（A0–A8） | [valkey_kibikv_server_zh.md](../../doc/valkey_kibikv_server_zh.md)、[valkey9_codis_server_contract_zh.md](../../doc/valkey9_codis_server_contract_zh.md) | `valkey/run_valkey_engine.py` | — | `redis-py` 驱动的 11 项用例包括 A0 配置与互斥、A1 1000-key 对拍 / DB15 / SWAPDB / swapdb 全量同步、A2 同步迁移与 wrapper、A3 异步迁移、围栏、ACK 拆包与断连恢复、A4 `SLOTSRESTORE` 7 类型与 AOF 绝对 TTL、A5 混合 v81 RDB 导出分析、A6 `io-threads 4` 功能共存、A7 14 条 Valkey 新命令与 `MSETEX` 拒绝、A8 裸 Valkey 准入拒绝 |
| 集群基础功能 | [architecture_zh.md](../../doc/architecture_zh.md)、[tutorial_zh.md](../../doc/tutorial_zh.md) | `cluster/run_cluster_functions.py` | — | 8 项，含主从就绪、拓扑、路由、单槽与 32 槽带负载迁移、再均衡、在线记录与摘除重入。每个迁移槽保留静态探针，逐库复核迁移前后键值 |
| Proxy 能力 | [proxy_protocol_extensions_zh.md](../../doc/proxy_protocol_extensions_zh.md)、[proxy_hot_key_cache_zh.md](../../doc/proxy_hot_key_cache_zh.md)、[proxy_session_auth_bruteforce_zh.md](../../doc/proxy_session_auth_bruteforce_zh.md) | `proxy/run_proxy_functions.py` | — | 10 项，含兼容模式、默认拒绝、CLIENT、Stream、跨 Proxy 缓存失效、AUTH 防暴破，以及开启后的 SDK 发现、同标签写与跨组查询、[有状态会话](../../doc/proxy_stateful_zh.md) |
| KibiKV ACL | [kibikv_acl_zh.md](../../doc/kibikv_acl_zh.md) | `acl/run_acl.py` | [tests/acl.spec.js](browser/tests/acl.spec.js) | 18 个 case；浏览器覆盖新增 / 删除用户 |
| Proxy QPS 限流 | [proxy_qps_rate_limit_zh.md](../../doc/proxy_qps_rate_limit_zh.md) | `qps/run_qps_limit.py` | [tests/qps-limit.spec.js](browser/tests/qps-limit.spec.js) | 12 项，含逐 Proxy 对照 INCR 接受数、主库 commandstats 增量和键值。浏览器验证 0 → 3 → 0 |
| Proxy 命令镜像（Mirror 一期） | [proxy_mirror_zh.md](../../doc/proxy_mirror_zh.md)、[proxy_mirror_design_zh.md](../../doc/proxy_mirror_design_zh.md) | `mirror/run_mirror.py` | — | 6 个 case（使用 `redis-py`）：未启用隐身 / 自回环拒绝 / 密码脱敏、零丢失写入与多 DB 基线、过滤/触发模式与热 key 缓存、`SIGKILL` 故障隔离与恢复、`SIGSTOP` 背压与超时、ACL `NOPERM` 与 `ForcedDB` 联动 |
| PITR 数据闪回 | [pitr_flashback_zh.md](../../doc/pitr_flashback_zh.md) | `pitr/run_pitr.py` | [tests/pitr.spec.js](browser/tests/pitr.spec.js) | 12 项，含恢复后主从数据与维护槽的锁定、解除。`pitr-cancel-in-truncate` 固定 skipped（S17） |
| RDB Analysis | [rdb_analysis_zh.md](../../doc/rdb_analysis_zh.md) | `rdb/run_rdb_analysis.py` | [tests/rdb-analysis.spec.js](browser/tests/rdb-analysis.spec.js) | 8 项，含导出、远端读取、上传、工作区、双组聚合与两期快照对比、拒绝和清理 |
| 数据迁移控制台 | [data_migration_zh.md](../../doc/data_migration_zh.md) | `migration/run_migration.py` | [tests/migration.spec.js](browser/tests/migration.spec.js) | 8 项，含本轮任务清理、逐键校验与差异反例、参数拒绝、standalone → codis（scan/rdb/sync）、codis → standalone、cluster-mode → codis、任务生命周期与并发上限 |
| kibikv-ha | [tutorial_zh.md](../../doc/tutorial_zh.md)（HA）、[architecture_zh.md](../../doc/architecture_zh.md) | `ha/run_ha.py` | — | 4 项，预检通过才注入主库故障，验证升主和旧主重新挂载。已有 HA 进程会阻止运行，务必放在最后 |
| 性能基线 | [benchmark.md](../../doc/benchmark.md)、[performance_10x_zh.md](../../doc/validation/performance_10x_zh.md) | `perf/run_benchmark.py` | — | 4 个基础 case（`perf-precheck` / `perf-direct` / `perf-proxy` / `perf-summary`）默认即跑，只记录吞吐与 p99 不判阈值；`--extended` 追加 11 个 opt-in case：`perf-direct-shards`（逐 group master + 聚合）、`perf-proxy-single` / `perf-proxy-multi`（`capacity_mode` 区分 Proxy 自身极限与集群端到端）、`perf-pprof`（proxy admin 的 `cpu.pprof` / `allocs.pprof` + `go tool pprof -top`）、`perf-multikey-100`（redis-py 的 100-key MGET/MSET，含预热成本）、`perf-scenario-qps` / `perf-scenario-acl`（topom API 动态开关并复位）、`perf-scenario-hotkey` / `perf-scenario-mirror`（静态配置 + 重启 proxy 0，`finally` 还原）、`perf-memtier`、`perf-extended-summary` |
| FE 浏览器回归 | [浏览器说明](browser/README.md) | 环境由 `env/setup_cluster.py --fe` 提供 | [9 个 spec](browser/tests/) | 76 个离线用例，17 个集群用例。远端模式跳过 7 个 `@serverOnly` 用例。 |
| 一键套件 | [validation/functional_regression_zh.md](../../doc/validation/functional_regression_zh.md) | `suite/run_suite.py` | 经 `--with-browser` 或 `--only browser` 触发 | 起一次性集群按序跑上述脚本，产出 `suite-<run-id>.json` + `.md` |

## 环境字段与证据

- `env/collect_env.py` 输出 8 类环境字段，包括`repo`（仓库版本）、`os`（操作系统）、`hardware`（硬件）、`toolchain`（构建工具链）、`backend_binary`（后端二进制）、`runtime_config`（运行配置）、`test_resources`（测试资源）、`cleanup`（清理结果）。
- `collect_env.py` 会尽量完成所有采集。平台不支持的可选字段保留缺失说明。采集器抛出异常、集群 ID 变化、拓扑锁缺失或归属错误时，证据记录 `errors`，并返回 1。
- 登记真机环境时，在 `doc/validation/README.md` 引用本地环境报告路径和关键字段。销毁后核对清理报告的 `stopped`、`ports_released` 和 `workdir_removed`，再更新状态。
- 场景脚本的 evidence 里同时带 `head`（commit / branch / dirty）和 `host`（hostname / OS / arch 等），详细文档引用时把这两项和 `cluster.json` 路径一起写出，避免"结论对哪次 HEAD 负责"说不清。

## 实测与文档差异

下表是脚本在真机上实测到、与现有能力文档不一致或文档未写的行为。脚本按实测实现；对应能力文档的"真机验证脚本"一节也标注了这些差异。

| # | 能力 | 文档说法 | 实测行为 | 出现位置 |
| --- | --- | --- | --- | --- |
| 1 | ACL | 规则表只写 `>明文密码` 会被拒绝，未给文案 | 实际文案是 `acl user <name>: plain password token is not allowed`（不是 `plaintext ...`） | `acl/run_acl.py` 的 `acl-reject-plaintext` |
| 2 | ACL | 文档写 Redis 重启后命令返回 `NOPERM` | 重启后 runtime ACL 丢失，proxy 上该用户 `AUTH` 仍成功，但后续命令返回 `ERR handle response, backend conn failure, EOF`：proxy 为 ACL 用户单独建后端连接并以该用户认证，连 Redis 的 AUTH 就失败；`kibikv-admin --acl-sync` 后恢复 | `acl/run_acl.py` 的 `acl-redis-restart-resync` |
| 3 | QPS | 文档把 `proxy_sync_failed:<token>` 列为 `sync_status` 的取值之一 | `PUT /api/topom/proxy/qps-limit/{xauth}` 成功时一律返回 `sync_status="ready"`；`proxy_sync_failed:<token>` 只能通过随后的 GET 观测。另：proxy stats 无 xauth 路径是 `GET /proxy/stats`，带 xauth 才是 `/api/proxy/stats/{xauth}` | `qps/run_qps_limit.py` |
| 4 | QPS | 文档只列 `AUTH`、`QUIT`（和 admin HTTP API）不限流 | `AUTH` / `QUIT` 确实豁免，但 `PING`、`ACL WHOAMI`、`INFO`、`SELECT`、`CLIENT LIST` 等本地命令都会消耗预算并被限流 | `qps/run_qps_limit.py` 的 `qps-auth-quit-exempt`、`qps-burst-*` |
| 5 | PITR | 文档只写 `pitr_enabled=false` 时 `/api/topom/pitr/*` 返回 `pitr is disabled` | 实际是 HTTP 800 + `{"Cause":"pitr is disabled"}`，不是 503 | `pitr/run_pitr.py` 的 `pitr-precheck` 前置检查 |
| 6 | PITR | 文档未写 create 的返回码 | 非 master / 不存在的 server 不是 create 阶段 800：create 返回 200 + job_id，随后在 `validate` 步失败、`state=failed`。同步拒绝只有 `truncate_ts<=0`、锁冲突、并发上限、`valkey-check-aof` 缺失 | `pitr/run_pitr.py` 的 `pitr-reject-non-master`、`pitr-reject-unknown-server` |
| 7 | PITR | 文档只要求 `truncate_ts` 落在最后一个 segment 的 `#TS:` 范围内 | `#TS:` 注解只在该秒有写入时才产生，`truncate_ts=int(time.time())` 在空闲 ≥ 1s 后会落在区间之外；脚本用 before → marker → ts → after → marker 构造合法点，或取扫描区间的 max | `pitr/run_pitr.py` 的 `pitr-happy-path` |
| 8 | RDB | 文档未说明非法 regex 的报错阶段 | 不是 create 阶段 800，而是 job `status=error`、`error="illegal regex expression: ..."`；导出端在首次 `SAVE` 之前返回 404 | `rdb/run_rdb_analysis.py` 的 `rdb-rejects`、`rdb-export-direct` |
| 9 | 性能 / pprof | 文档只说明 proxy / dashboard 用 `_ "net/http/pprof"` 注册了 pprof | 路由由 `r.Any("/debug/{rest...}", utils.ServeDebugHTTP)` 提供，但 `ServeDebugHTTP` 只放行 loopback：非 loopback 客户端统一 HTTP 403 + `debug endpoints are only available from loopback`。`cluster.listen=0.0.0.0` 时从远端直连取不到 profile，必须在集群机上跑 `perf/run_benchmark.py --extended`；`perf-pprof` 会先探测 `/debug/pprof/`，非 200 时记 `blocked` 并写出确切状态码与响应体 | `perf/run_benchmark.py` 的 `perf-pprof` |

## 限制

- 只覆盖单机布局（所有组件同机）；ENV-01 那种多机 / 双机布局未脚本化，多机结论要单独记录。
- 不做 coordinator 故障注入：etcd 3.7 的 leader 切换、隔离成员、失去 / 恢复多数派、正常退出属于模块级验收（A6），见 [etcd 3.7 发布说明](../../doc/etcd_3_7_release_notes_zh.md) 与 [A6 真机验证](../../doc/validation/etcd_3_7_coordinator_a6_zh.md)，不在本目录脚本里。
- 不判性能阈值：`perf/run_benchmark.py` 只记录吞吐、p50/p99 与场景前后比值，没有 pass/fail 门槛；正式 Linux 性能基线需要固定机器与基线另行记录。`--extended` 补齐了 V0-Pre/V3 的测量面（多分片直连、单/多 Proxy 容量、pprof、100-key MGET/MSET、QPS/ACL/HotKeyCache/Mirror 场景），但**不包含** ABAB 交替编排、`taskset` 绑核、30 分钟长稳与误差剔除，这些仍靠人工按 [performance_10x_zh.md](../../doc/validation/performance_10x_zh.md) §3/§5 执行。
- `--keyspace` 默认 10000，同时作用于 valkey-benchmark 的 `-r` 和可选 memtier 键范围。套件用 `--benchmark-keyspace` 传递。吞吐缺失、基础用例没有可解析的延迟分位数等情况会导致测量失败。
- `--extended` 的静态配置场景（`perf-scenario-hotkey`、`perf-scenario-mirror`）会改 `cluster.json` 里 proxy 0 的 TOML 并重启它，`finally` 里写回原始 TOML 再重启；`perf-scenario-mirror` 还会在 run 工作目录里起一个一次性 `kibikv-server` 作为镜像目标。只对一次性验证集群运行。
- `perf-memtier` / `perf-multikey-100` 依赖外部能力：`memtier_benchmark` 不在 `PATH`（或 `MEMTIER_BENCHMARK`）时记 `blocked`；`redis-py` 缺失时 `perf-multikey-100` 记 `blocked` 并给安装命令。`perf-proxy-multi` 需要 ≥ 2 个 proxy，否则记 `blocked`。
- 不覆盖 Linux 专属行为：fork/RDB、复制断连恢复与部署包装仍需在 Linux 真机确认（cgo/jemalloc 构建与发布目录结构已由 ENV-03 的 `build` 步骤和 `make build-platform-artifact` 覆盖）；多平台交叉构建（`linux/arm64`）不在脚本里。macOS 结果只证明脚本流程。
- `pitr-cancel-in-truncate` 固定 skipped：S17 的取消语义未定稿，脚本不把"failed"当成稳定契约。
- 场景脚本与浏览器用例会真实改状态：浏览器用例真实创建 / 删除 ACL 用户、改限流、创建 PITR 任务（真实 `SHUTDOWN NOSAVE` 并截断 AOF）、创建 RDB 与数据迁移任务；`perf/run_benchmark.py --extended` 会临时开关 ACL / QPS 限流、重启 proxy 0 注入 HotKeyCache / Mirror 配置并写回原配置。只能对一次性验证集群运行，不能指向业务集群。
- 脚本只验证"功能与契约"，不做容量、稳定性或长稳压测；`head.dirty` 为 true 时证据只对工作区状态负责。

## 一键套件

`suite/run_suite.py` 的顺序为 `env-host / build / gate / security / operations / [tls] / setup / env-cluster / valkey / cluster / proxy / acl / qps / mirror / pitr / rdb / migration / [browser] / [benchmark] / ha / teardown`。独立运维场景在共用集群建群前执行。报告为 `suite-<run-id>.json` 与 `suite-<run-id>.md`。`--list` 仅打印计划和参数。

```bash
PATH=$HOME/go/bin:$PATH python3 scripts/validation/suite/run_suite.py [--fast] [--with-tls] [--with-browser] [--with-benchmark] [--with-gotest] [--list] [--skip <step>] [--only <step>] [--cluster <cluster.json>]
```

`ha` 固定在最后（会 SIGKILL 一个 Group Master）；`browser` 在 `ha` 之前（用例会在集群里种数据）。迁移 / rebalance 会把接收组标 `out_of_sync`，套件在 `ha` 前按需执行 `kibikv-admin --resync-group --all` 并记录在 `pre_steps`。完整参数、步骤原因与结果解读见[真机整体功能回归手册](../../doc/validation/functional_regression_zh.md)，每次真机运行的记录也追加在那份手册的第 6 节。

## 维护规则

1. 新增脚本必须同时改四处：本 README 的"能力 ↔ 文档 ↔ 脚本总表"加一行；对应能力文档加/更新 `## 真机验证脚本` 一节；`doc/validation/README.md` 的"脚本索引"同步；[真机整体功能回归手册](../../doc/validation/functional_regression_zh.md) 第 3 节总表同步。
2. 修改 `vlib.py` 后，先跑全部脚本的 `--help`（确认参数与 import 没坏），再完整跑一次 e2e（`setup_cluster.py` -> 任一场景脚本 -> `teardown_cluster.py`）。
3. 新增或改名 case 时保持 case id 稳定（详细文档和 ENV 记录会引用 case id）；默认证据文件名跟随脚本名，改名脚本要同步本 README 的默认证据文件表。
4. 浏览器 spec 变更时同步 [browser/README.md](browser/README.md) 的"每个 spec 做什么"和本 README 总表。
5. 脚本实测行为与文档冲突时以实测为准：在能力文档写实测值，并更新本 README 的"实测与文档差异"表；不要让脚本为迁就旧文案而断言错误行为。
6. 每次真机回归运行后，在[真机整体功能回归手册](../../doc/validation/functional_regression_zh.md) 第 6 节追加一条记录；新增能力时同时更新该手册第 3 节总表。
