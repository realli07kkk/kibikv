# 文档 Review 记录

本页按轮次记录对两套文档（`doc/` 工程文档与 `site/content/docs/` 用户指南）的事实核对结果，目的是发现**文档漂移**：文档描述与当前代码、配置、脚本或构建产物不一致。每轮记录写明核对时的 commit、覆盖范围、通过项、发现的漂移与未覆盖项，供后续修复和下一轮复核使用。

维护约定：

- 只追加，不改写历史轮次的结论。历史条目中的 commit 与行号按当时状态保留，后续修复在下一轮记录为"已修复"或"仍存在"。
- 本页属于工程材料，只在 `doc/` 维护，不挂载到用户站点。用户可见的修复按[两套文档的维护机制](README.md#两套文档的维护机制)同步到 `site/content/docs/`。
- 发现的漂移**不在本页直接修复**。本页只登记问题、证据和建议，修复走正常变更并在下一轮登记结果。
- 核对以代码为准。文档与代码冲突时，先确认代码行为是否为预期；是则改文档，否则另提缺陷，不要为了"对齐文档"改代码。

## 核对方法

每轮按下表逐项执行，结果写入当轮记录。命令在仓库根目录运行。

| 步骤 | 做什么 | 怎么做 |
| --- | --- | --- |
| 1. 固定基线 | 记录 commit、分支、工作区状态 | `git log -1 --format='%H %ci %s'`、`git status --short`、`git rev-parse --abbrev-ref HEAD` |
| 2. 索引与链接 | 检查 `AGENTS.md`、`doc/`、各 README 和 `site/content` 的相对链接与页内锚点都能解析；Hugo 页面链接按页面 URL 规则解析 | 运行 `python3 doc/check.py` 检查工程内联链接、标题锚点、事项与归档；`python3 doc/portal/portal.py check` 检查内部阅读站。其他引用和用户站页内锚点另行核对；`site/content` 的 `/docs/...` 与 `../x/` 要按 Hugo 页面路径（叶子页 URL 带尾斜杠）解析，不能按文件相对路径 |
| 3. 站点门禁 | 用户站点构建、链接、搜索、Agent 输出、运维覆盖表与默认值 | `python3 site/check.py`，记录页数与任务数 |
| 4. 配置默认值 | 示例配置与 `DefaultConfig` 一致；`defaults.html` 列举字段存在且类型不变 | `go run ./cmd/core --default-config \| diff - config/core.toml`、`go run ./cmd/proxy --default-config \| diff - config/proxy.toml`；用 `tomllib` 按 [defaults.html](../site/layouts/_shortcodes/defaults.html) 的字段清单核对 |
| 5. 入口事实 | `AGENTS.md`、`doc/README.md`、顶层 README 的目录、Makefile 目标、Go 版本、组件数、引擎版本 | 对照 `go.mod`、`Makefile`、`extern/valkey-9.2.1/src/version.h`、`cmd/`、`pkg/`、`internal/` 实际内容 |
| 6. 代码地图 | [架构总览](architecture_zh.md#代码地图)、[构建指南](build_and_release_zh.md)与[引擎说明](valkey_kibikv_server_zh.md)中的路径、符号、常量、行号 | 提取反引号内的仓库路径逐个 `ls`；对标识符、数值和行号用 `grep -n` 核对。**行号锚点必须按符号名反查实际行号**（`grep -n '<symbol>' <file>`），只确认文件存在不算通过：`slots.c`、`slots_async.c` 等内核文件每有新提交就会整体偏移 |
| 7. 能力与命令 | [能力边界](capability_boundaries_zh.md)、[命令兼容表](shared/proxy_commands_zh.md)、[unsupported_cmds.md](unsupported_cmds.md)、[迁移 API 表](shared/migration_api_zh.md) | 开关名对照 `config/*.toml`；拒绝清单对照 `pkg/proxy/mapper.go` 与 `pkg/proxy/key_routes.go` 的 `FlagNotAllow`；路由对照 `pkg/topom/topom_api.go` |
| 8. 教程与 FAQ | 命令行参数、端口、默认值、slot 编号示例、重试次数 | 参数名在 `cmd/*/` 的 flag 定义中查找；数值在实现中查找；`CRC32(tag) % 1024` 用 `zlib.crc32` 复算 |
| 9. 历史引用 | 文档引用的 commit SHA 能否在当前历史中找到 | `git cat-file -e <sha>^{commit}`；找不到时用 `git log --all` 和相邻提交判断是否被改写 |
| 10. 用户页事实 | 用户指南中的开关、默认值与错误文案 | 优先依赖步骤 3；改动涉及的用户页按[运维覆盖清单](operations_coverage_zh.md)抽查 |

严重度定义：

| 级别 | 含义 |
| --- | --- |
| 高 | 文档陈述与当前行为相反或缺失关键前提，照做会失败、误操作或泄露凭据 |
| 中 | 描述过时、缺少当前已存在的限制或入口，影响理解与排障，但不直接导致误操作 |
| 低 | 行号偏移、指代不清、措辞不精确，事实方向正确 |
| 信息 | 覆盖差异、结构建议，不属于错误 |

## Review 记录

### 2026-12-17 · commit `4c6c8b3558ed48bb949a6a4f53a5b31035879608`

| 项 | 值 |
| --- | --- |
| 核对日期 | 2026-12-17 |
| commit | `4c6c8b3558ed48bb949a6a4f53a5b31035879608`（2026-12-15 23:55:10 +0800，`docs, validation: 精简工程文档，补齐运维指南与接管验证`） |
| 分支 / 工作区 | `master`，工作区干净 |
| 环境 | macOS arm64，Go 1.27.5，Hugo 0.171.0，Python 3 |

#### 范围

本轮做了链接与结构全量扫描，并按"入口 → 代码地图 → 能力边界 → 教程"的顺序深读了下列文档的事实陈述。未深读的专题文档见下方"未覆盖"。

- 全量扫描：`AGENTS.md`、`README.md`、`README_zh.md`、`doc/`（含 `shared/` 与 `validation/`）、`extern/README.md`、`pkg/shake/README.md`、`third_party/rdb/README.md`、`cmd/fe/assets/README.md`、`scripts/validation/README.md`、`tools/kibikv-bench/README.md`、`assets/brand/README.md`、`site/README.md`、`site/content/`，共 150 个 Markdown 文件。
- 深读核对：`AGENTS.md`、`doc/README.md`、[架构总览](architecture_zh.md)、[构建与发布](build_and_release_zh.md)、[能力边界](capability_boundaries_zh.md)、[命令兼容表](shared/proxy_commands_zh.md)、[unsupported_cmds.md](unsupported_cmds.md)、[迁移 API 表](shared/migration_api_zh.md)、[中文教程](tutorial_zh.md)、[中文 FAQ](FAQ_zh.md)、[英文 FAQ](FAQ_en.md)、[验证索引](validation/README.md)、`README_zh.md`、`site/content/docs/reference/defaults.md` 与 `defaults.html`、`site/hugo.yaml`。

#### 核对通过项

| 检查项 | 方法 | 结果 |
| --- | --- | --- |
| 相对链接与锚点 | 步骤 2，临时脚本 | 150 个文件 1778 个相对链接全部解析到现有文件，页内锚点均存在。注意：`site/content` 叶子页里的 `../groups/` 与 `site/README.md` 里的 `/docs/quick-start/` 是页面 URL，按文件相对路径解析会误报，必须按 Hugo 页面规则解析 |
| 目录链接 | `ls -d` | `doc/bench1/`、`doc/bench2/`、`pkg/sharding/`、`pkg/models/modelstest`、`pkg/proxy/etcdonline`、`pkg/proxy/internal/commandgen/`、`deploy/templates/`、`ansible/`、`scripts/validation/browser/tests/`、`doc/shared/` 均存在 |
| 站点门禁 | `python3 site/check.py` | 通过：168 页，首页与 74 个用户页，58 项运维任务与覆盖表一致，搜索、Agent 输出、站内链接正常 |
| Hugo 挂载源 | 对照 `site/hugo.yaml` | 2 个共享片段、2 份配置、4 张图片全部存在 |
| 示例配置 | 步骤 4 | `config/dashboard.toml`（178 行）与 `config/proxy.toml`（364 行）和 `--default-config` 输出逐字节一致 |
| `defaults.html` 字段 | 步骤 4，`tomllib` | proxy 62 个布尔/整数字段、18 个 dashboard 字段、7 个带格式校验的字符串字段全部存在且类型不变 |
| `AGENTS.md` 事实 | 步骤 5 | `go 1.26.1` / `toolchain go1.27.5`、`cmd/` 六个入口、`tools/kibikv-bench` 独立模块、`extern/valkey-9.2.1/` 为 Valkey 9.2.2（`version.h`）、`internal/jemalloc`、`third_party/jemalloc-5.2.1`、`third_party/rdb`、`vendor/` 与 `Godeps/` 已不存在、`make`/`gotest`/`gobench`/`kibikv-proxy`/`kibikv-dashboard`/`clean`/`distclean`/`jemalloc-config` 目标与描述一致、`TestFormatClientList` 与 `TestClientListRequiresAuth` 存在、提交示例 `7191a280` 与 `67c7cf57` 存在 |
| 构建文档事实 | 步骤 6 | `COMPONENTS` 八个组件、`TARGET_PLATFORMS` 默认矩阵、`deps/Makefile` 的 jemalloc `configure` 参数、8 个内嵌依赖、`commands.def` 规则位于 `src/Makefile:833`、`.gitignore` 的 `makefile` 规则与 `!extern/valkey-9.2.1/**/Makefile` 例外、`deps/jemalloc/configure` 已被 git 跟踪、`internal/jemalloc/darwin` 的 `LG_PAGE` 12/14、`run_build_contract.py` 的 8 个 case、`.travis.yml` 的 `KIBIKV_RELEASE_TOKEN`、AngularJS 1.8.3、`golang.org/x/net v0.64.0`、引用的 6 个验证脚本均存在 |
| 架构文档代码地图 | 步骤 6 | 96 个反引号路径锚点中 93 个存在，其余 3 个是文档明确声明"已删除"的 `pkg/models/{fs,zk,consul}`；`go.etcd.io/etcd/client/v3 v3.7.4`、`slots.o`/`slots_async.o`/`codis_rdb_export.o` 登记、26 个 `slot*.json` 命令文件、`ordered_index.c/.h` 存在；`third_party/rdb` 的 v13/v81/type 26/`HASH_2`/Path Hash/242 拒绝/243 与 244 跳过与解码器一致 |
| 能力边界数值 | 步骤 7 | `DeprecatedCoordinatorSHA` 一致；`pkg/consoleauth/roles.go` 五种角色；`ParameterLimits()` 为 5 个 proxy + 4 个 dashboard；`valkey_catalog.go` 38 项设置；Server 日志上限 100；`latencyMaxSlow = 128`；`MEMORY USAGE` 等待 30 秒；`ERR proxy qps limit exceeded`；HA 断链阈值 10 个周期且最少 1 秒 |
| 命令兼容表 | 步骤 7 | 表中 34 个 `snake_case` 开关全部存在于 `config/proxy.toml`；`cluster_nodes_compat` 默认 `disabled`、`proxy_unknown_commands` 默认 `legacy`、`mirror_mode` 默认 `write`、`mirror_trigger` 默认 `success` |
| `unsupported_cmds.md` 数值 | 步骤 7 | `SCRIPT EXISTS` 上限 256、RESTORE 载荷 16 MiB、LCS 64 KiB 与 2,097,152 格；拒绝清单与 `FlagNotAllow` 的对比见漂移 D-03 |
| 迁移 API 表 | 步骤 7 | 12 行与 `pkg/topom/topom_api.go` 注册的 12 条路由一一对应；`console_tail` 4096 字节、停止宽限 15 秒、`uuid.NewV7()` |
| 中文教程 | 步骤 8 | `CRC32("42") % 1024 = 136`、`CRC32("0") % 1024 = 801`；`session_*` 六个默认值、`cluster_nodes_refresh_period` 30s、`etcd_register_online` 默认 false；`coordinator_name` 默认 `etcd`、`coordinator_auth` 报错；Dashboard 锁冲突 2 秒 × 16 次；`--etcd-preflight`、`--show-lock`、`--remove-lock`、`--expected-revision`、`--confirm`、`--rebalance`、`--slots-status` 等 19 个参数存在；HA 阈值；`admin/kibikv-server-admin.sh` 的 `/tmp/valkey_6379.pid` 与 `kibikv-server.out` |
| README_zh | 步骤 8 | slot 编号示例一致；省略 `product_name` 时经 `compat.ImplicitProduct` 回落到 `codis-demo`，新示例显式 `kibikv-demo`；Go 版本一致 |
| FAQ | 步骤 8 | proxy 自动上线 10 次 × 3 秒、`--etcd` 30 次、Dashboard 16 次，中英文一致 |
| 验证索引 | 步骤 9 | `c99592b1`、`c667a504`、`21f0b174`、`4d9c56eb`、`0612fe3c`、`c635ade0` 均存在；`TestACLDBUnboundUserSelectTakesEffect`、`TestKeyRoutesMigration` 存在；引用的 §6.8/§6.9/§6.10、§13、§3、§5 锚点存在。`3a5890d4` 见 D-04 |
| 现行文档中的旧引擎表述 | `grep` | 当前专题中出现的"Redis 8"均为"已停用"或"RDB fork 可解析 v13"，无把 Redis 8 当作现行引擎的陈述 |

#### 发现的漂移

本轮没有发现高级别问题。下面 8 项中 4 项为低级别事实漂移，1 项为可追溯性问题，3 项为信息级。

| 编号 | 级别 | 位置 | 问题 | 证据 | 建议 |
| --- | --- | --- | --- | --- | --- |
| D-01 | 低 | [architecture_zh.md](architecture_zh.md) 第 85 行 | 写作 `getKVStoreIndexForKey()`，`src/db.c:247`。函数声明实际在第 249 行，第 247 行是其上方注释 | `grep -n getKVStoreIndexForKey extern/valkey-9.2.1/src/db.c` → 249 | 改为 `src/db.c:249`，或去掉行号只保留文件名与函数名 |
| D-02 | 低 | [data_migration_zh.md](data_migration_zh.md) 第 113 行 | `writer_parallel` 的校验锚点写作 `pkg/migration/spec.go:304-312`。该范围现在是 `source_reconnect_attempts` 的校验；`writer_parallel` 校验已移到第 340 行 | `grep -n validateParallelLimit pkg/migration/spec.go` → 340；同文件抽查的其余 5 个行号范围仍准确 | 更新为 `spec.go:340`；长期看该文件有 20 余处硬编码行号范围，建议改为"文件 + 标识符"引用 |
| D-03 | 低 | [unsupported_cmds.md](unsupported_cmds.md) 拒绝清单 | `POST` 与 `HOST:` 在 Proxy 中为 `FlagNotAllow`，但拒绝清单与[命令兼容表](shared/proxy_commands_zh.md)均未列出，`doc/` 与 `site/content/` 其他页面也没有说明。这是上游 Codis 为防跨协议攻击加的规则 | `pkg/proxy/mapper.go:85`、`:100`；引入提交 `7191a280`（2018-07-29） | 在 `unsupported_cmds.md` 的 Server 段补两行，注明"HTTP 方法名与 `Host:` 头形式命令一律拒绝，用于防止跨协议请求穿透" |
| D-04 | 低 | [validation/README.md](validation/README.md) 第 54 行、[functional_regression_zh.md](validation/functional_regression_zh.md) 第 98 行、[etcd_3_7_coordinator_a6_zh.md](validation/etcd_3_7_coordinator_a6_zh.md) 第 21 行、[etcd_3_7_implementation_record_zh.md](etcd_3_7_implementation_record_zh.md) 第 21、446、541 行 | ENV-02 执行时 HEAD 写作 `3a5890d4`（完整 SHA `3a5890d42a6366bddc86e1ed218081323600ae90`），该 SHA 不在当前任何引用的历史中，读者无法检出。按文档描述（`c635ade0` 之后"仅多契约文档"）对应的是 `f9d7524e`（`docs: add etcd 3.7 coordinator implementation contract...`，父提交 `c635ade0`，时间 2026-11-28 03:00:19） | `git cat-file -e 3a5890d4^{commit}` 失败；`git log --all` 无此 SHA；`git log --format='%h %p'` 显示 `f9d7524e c635ade0` | 历史记录不改写原 SHA。在 `validation/README.md` 的 ENV-02 行加一句"该 SHA 已随历史改写，当前对应 `f9d7524e`"，其他三处加同样注释或链接到该说明 |
| D-05 | 低 | [build_and_release_zh.md](build_and_release_zh.md) 第 59 行 | "修改版本时同步核对 `Makefile.in` 的 `C_SRCS`"中的 `Makefile.in` 没有路径。该句主语是 `internal/jemalloc/*.c`，但 `internal/jemalloc/` 下没有 `Makefile.in`；`C_SRCS` 定义在 `third_party/jemalloc-5.2.1/Makefile.in` | `ls internal/jemalloc/Makefile.in` 不存在；`grep -n C_SRCS third_party/jemalloc-5.2.1/Makefile.in` → 第 97 行 | 写成 `third_party/jemalloc-5.2.1/Makefile.in` 的 `C_SRCS` |
| D-06 | 信息 | [FAQ_en.md](FAQ_en.md) | 英文 FAQ 只有 8 个问题，中文有 18 个。英文缺少"能否直接迁移"、"与 Redis Cluster 区别"、"如何扩缩容"、"能否当队列"、"MSET/事务/Lua"、"故障与扩缩容影响"、"Dashboard Ops 为 0"、"崩溃后多久从 CLUSTER NODES 消失"、"编译或版本异常"、"性能"等条目 | `grep -c '^### ' doc/FAQ_en.md` → 8，`doc/FAQ_zh.md` → 18 | [doc/README.md](README.md) 将两者并列，建议要么补齐英文条目，要么在索引中标注"英文为子集" |
| D-07 | 信息 | [AGENTS.md](../AGENTS.md) 第 26 行 | "Recent history uses ... `utils: close redis connection immediately` and `fix issue #1453, ...`"。两个示例是上游 Codis 2018 年前后的提交；本仓库最近 15 个提交使用 `proxy, topom: …`、`validation: …` 这类带作用域的中文摘要 | `git log --format='%s' -15` | 保留示例但改为"历史沿用 Codis 的作用域摘要，近期提交多为 `scope: 中文摘要`"，或换成本仓库近期示例 |
| D-08 | 信息 | [pkg/shake/README.md](../pkg/shake/README.md) 第 16 行 | 写作"`cmd/shake --version` 打印 `redis-shake v4.8.0`"。实际输出为 `kibikv-shake version <v> (redis-shake v4.8.0, Git SHA: <sha>)`，包含该子串但格式不同 | `go run ./cmd/shake --version` | 写出完整格式，避免读者按精确字符串做断言 |

#### 未覆盖

- 下列专题文档只做了链接扫描，没有逐条核对正文事实：[runtime_and_recovery_zh.md](runtime_and_recovery_zh.md)、[proxy_stateful_zh.md](proxy_stateful_zh.md)、[read_routing_zh.md](read_routing_zh.md)、[proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md)、[proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md)、[proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md)、[proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)、[proxy_mirror_zh.md](proxy_mirror_zh.md)、[operations_coverage_zh.md](operations_coverage_zh.md)、[backup_zh.md](backup_zh.md)、[planned_failover_zh.md](planned_failover_zh.md)、[smart_balance_zh.md](smart_balance_zh.md)、[capacity_zh.md](capacity_zh.md)、[tasks_zh.md](tasks_zh.md)、[parameters_zh.md](parameters_zh.md)、[tls_zh.md](tls_zh.md)、[console_roles_zh.md](console_roles_zh.md)、[audit_zh.md](audit_zh.md)、[alerts_zh.md](alerts_zh.md)、[history_monitoring_zh.md](history_monitoring_zh.md)、[online_diagnostics_zh.md](online_diagnostics_zh.md)、[kibikv_acl_zh.md](kibikv_acl_zh.md)、[pitr_flashback_zh.md](pitr_flashback_zh.md)、[rdb_analysis_zh.md](rdb_analysis_zh.md)、[valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)、[kibikv_rename_migration_zh.md](kibikv_rename_migration_zh.md) 与三份 etcd 发布/实施文档。
- [tutorial_en.md](tutorial_en.md) 只核对了章节结构与版本边界段落，正文命令未逐条核对。
- `site/content/docs/` 的 74 个用户页只经过 `site/check.py` 的构建、链接、覆盖表与示例语法检查，正文中的开关名、默认值和错误文案未逐页抽查。
- [历史背景](README.md#历史背景)所列文档按约定保留原版本，本轮不做核对。
- 外部链接（`https://`）未检查可达性。

#### 后续动作

- D-01、D-02、D-05、D-08 为一行内的修正，可合并为一次文档变更。
- D-03 需同时更新 `doc/unsupported_cmds.md`；用户侧[命令参考](../site/content/docs/reference/commands.md)通过 `include` 共享兼容表，是否补入由修复者判断，补入后运行 `python3 site/check.py`。
- D-04 建议只在 `validation/README.md` 的 ENV-02 行加映射说明，其余三处链接过去。
- D-06、D-07 按维护者意愿处理。
- 下一轮复核时先确认上述各项状态，再按"核对方法"重新执行全量扫描。

### 2026-12-17（第二轮）· commit `4c6c8b3558ed48bb949a6a4f53a5b31035879608`

| 项 | 值 |
| --- | --- |
| 核对日期 | 2026-12-17 |
| commit | `4c6c8b3558ed48bb949a6a4f53a5b31035879608`（2026-12-15 23:55:10 +0800）；工作区另有第一轮产生的未提交文档（本记录及 `AGENTS.md`、`doc/README.md` 索引行） |
| 分支 / 工作区 | `master`；工作区有上述未提交文档，无代码改动 |
| 环境 | macOS arm64，Go 1.27.5，Hugo 0.171.0，Python 3 |

本轮是对第一轮"未覆盖"部分的全量补扫：不再依赖抽查，而是从代码与配置生成事实集合，对全部现行文档做逐类比对；同时深读了第一轮只做链接扫描的全部专题文档。

#### 范围

- 全量机器扫描（`doc/` 除历史归档外的 40 余份现行文档、`site/content/` 74 个用户页、`AGENTS.md`、`README*.md` 与各 README）：
  - 仓库路径与行号引用（含 `a.go:10-12,30` 形式）；
  - `snake_case` 配置键、点号标识符、驼峰标识符、反引号长标识符；
  - 配置键默认值陈述（"`key` 默认 `value`"）；
  - 反引号内的错误/提示文案；
  - HTTP 路由（`/api/topom/...`、`/api/proxy/...`）；
  - CLI 参数（`cmd/*` 的 flag 与 `scripts/validation/**/*.py` 的 `add_argument`）；
  - `make` 目标、`KIBIKV_*` 环境变量、`Test*` 测试名、coordinator 路径；
  - 带单位数值（秒/毫秒/微秒/分钟/小时/天/个/条/项/台/次/字节/KiB/MiB/GiB/百分比）按文档对应源码包的数值字面量集合比对；
  - 命令名与 `pkg/proxy/testdata/valkey_commands.tsv`、内核 `src/commands/*.json` 比对。
- 深读核对（第一轮未覆盖）：[runtime_and_recovery_zh.md](runtime_and_recovery_zh.md)、[proxy_stateful_zh.md](proxy_stateful_zh.md)、[read_routing_zh.md](read_routing_zh.md)、[proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md)、[proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md)、[proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md)、[proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)、[proxy_mirror_zh.md](proxy_mirror_zh.md)、[operations_coverage_zh.md](operations_coverage_zh.md)、[backup_zh.md](backup_zh.md)、[planned_failover_zh.md](planned_failover_zh.md)、[smart_balance_zh.md](smart_balance_zh.md)、[capacity_zh.md](capacity_zh.md)、[tasks_zh.md](tasks_zh.md)、[parameters_zh.md](parameters_zh.md)、[tls_zh.md](tls_zh.md)、[console_roles_zh.md](console_roles_zh.md)、[audit_zh.md](audit_zh.md)、[alerts_zh.md](alerts_zh.md)、[history_monitoring_zh.md](history_monitoring_zh.md)、[online_diagnostics_zh.md](online_diagnostics_zh.md)、[kibikv_acl_zh.md](kibikv_acl_zh.md)、[pitr_flashback_zh.md](pitr_flashback_zh.md)、[rdb_analysis_zh.md](rdb_analysis_zh.md)、[valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)、[kibikv_rename_migration_zh.md](kibikv_rename_migration_zh.md)、[etcd_3_7_release_notes_zh.md](etcd_3_7_release_notes_zh.md)、[tutorial_en.md](tutorial_en.md)。
- 引擎锚点专项：对 `valkey_kibikv_server_zh.md` 的 66 处 `*.c:N` 锚点按符号名反查实际行号。

#### 核对通过项

| 检查项 | 方法 | 结果 |
| --- | --- | --- |
| 相对链接与锚点 | 复用第一轮脚本 | 150 个文件 1778 个相对链接全部可解析；`site/README.md` 与叶子页的 `/docs/...`、`../groups/` 为 Hugo 页面 URL，按页面规则解析 |
| 站点门禁 | `python3 site/check.py` | 通过：首页和 74 个用户页，58 项运维任务与覆盖表一致，搜索、Agent 输出与站内链接正常 |
| 运维覆盖表自检 | `python3 -B -m unittest scripts/validation/operations/test_operations.py` | 10 项通过 |
| 配置键与默认值 | 机器扫描 + 人工复核 27 条"默认 `value`"陈述 | 全部与 `config/proxy.toml`、`config/dashboard.toml` 一致（`dedicated_*`、`mirror_*`、`backup_*`、`rdb_analysis_*`、`history_*`、`audit_*`、`proxy_*`、`cross_slot_*` 等） |
| 标识符 | `snake_case`、点号、驼峰、反引号长 token 全量比对 | 仅命中 3 处（N-02、N-03 及历史记录中明确写"已删除"的符号）；其余均有定义，如 `slotsmgrt_cached_clients`、`codis_rdb_export_probe`、`VALKEY008`/`VALKEZ081`（作为拒绝样本）、`PHPATHEXPIRE`（文中明确"没有"）、`vlib.restart_proxy`、`data.top_level_tests`、`namespace_keys_before`、`topom_lock`、`codis_dir` 等 Ansible 回退变量 |
| 错误文案 | 从反引号提取 25 条错误/提示文本，在 `pkg/`、`cmd/`、`extern/` 全文查找 | 全部存在；`invalid codis_scope` 带端点前缀、`codis slot keyspace mismatch` 是 Redis 8 历史对照列，均非漂移 |
| HTTP 路由 | 从文档提取 `/api/topom/...`、`/api/proxy/...` 与 `topom_api.go`、`proxy_api.go` 注册表比对 | 155 条注册路由覆盖文档全部具体路由（含 `access-preview`、`policies/{xauth}/{kind}`、`auth-guard`、`slots/inspect`、`slots/async`、`parameters/{valkey,functions,tls}`、`monitor/{capacity,balance,balance-effect,migration-pace}`、`rdb-analysis/{catalog,aggregate,compare}`、`diagnostics/{report,valkey,latency,traffic,trace,sessions,server-logs}`）；4 处未匹配均为前缀式表述（`/api/proxy/`、`/api/topom/data-migration/`） |
| CLI 参数 | 文档 `--flag` 对照 `cmd/*` flag 与验证脚本 `add_argument` | 全部存在，含 `--proxy-qps-limit` 路径、`--pitr-*`、`--acl-*`、`--only/--skip/--with-tls/--profile`、`--truncate-to-timestamp`（作为互斥说明）、`--fix`（作为互斥说明）；仅 `--pitr-` 为截断写法 |
| 命令注册 | 246 个文档命令名对照 Proxy `opTable`/`checkedCommands` 与内核 478 条 `commands/*.json` | 除 `ALL`、`ASK`、`CROSSSLOT` 等协议词与 `CLUSTER MIGRATESLOTS`/`CANCELSLOTMIGRATIONS`/`FLUSHSLOT`、`CLUSTERSCAN`（均为内核已注册子命令）外无未登记命令；`MEMORY PURGE`/`MALLOC-STATS`、`PFDEBUG`、`LOLWUT` 等拒绝描述与 `key_routes.go`/`mapper.go` 一致 |
| 命令矩阵计数 | 统计 `pkg/proxy/testdata/valkey_commands.tsv` | 478 行：数据节点 450、Proxy 扩展 2、Sentinel 专用 26，与 `valkey_kibikv_server_zh.md` 第 30 行一致；`slots*.json` 25 个文件（11 同步 + 14 异步），与文档一致 |
| 数值断言 | 数值字面量集合比对 | 第一轮未核对文档中带单位数字全部命中对应实现，包含：`mirror_queue_size=1024`/`mirror_max_pipeline=4096`/`mirrorMaxConsecutiveFailures=3`、`maxTransactionCommands=1024`/`maxTransactionKeys=16384`/`maxTransactionBytes=8 MiB`、`maxSubscriptions=256`/`maxPushBytes=4 MiB`、`dedicatedReplyBudget=64 MiB`/`maxDepth=32`、`scanPages=16384`/`scanLifetime=5m`/`scanMaxKeys=2048`/`scanMaxBytes=4 MiB`、`maxLCSCells=2<<20`、`cross_slot_*` 默认 32/8/10000/8mb/2s/8、`backup` 的 `maxSets=512`/`maxRestoreValue=64 MiB`/`functions 256 + 8 MiB`/`preflight 600s`/`maxPart=10000`/`5–5120 MiB`/`10–86400s`、`alerts` 的 128 规则/512 实例/512 记录/32 渠道/16 收件人/128 队列、`history` 的 `maxFrames=20000`/`maxSeries=4096`/`maxEvents=128`/`points 2–480`/`top 1–20`、`capacity` 的 96 桶/96 MiB/10–95%/1–90 天、`smart_balance` 的 1–64 个 slot/90 秒票据/32 票据/15 秒决策、`parameters` 的 32 台/16 项/4 度/64 KiB、函数库 512 节点/48 KiB/12s/4 写 8 读/2s、`console` 的 4096 会话/256 账号/128 授权/4096 授权/600000 轮/24 字节盐/65536 nonce/8 MiB 请求体、`tls` 的 128 握手/5s/30s TTL 等 |
| 教程与 FAQ 数值 | 复算与 grep | `SLOTSHASHKEY` 136/801、Dashboard 锁冲突 2s × 16 次后放弃（`i > 15`）、proxy 自动上线 10 次 × 3s、`--etcd` 30 次、FE 动态发现 3 次 × 2s、在线注册 30s lease（ttl/3 每 10s 校验）、`cluster_nodes_refresh_period=30s` 全部吻合 |
| 运维覆盖表 | 脚本 + 源码核对 | FE 侧栏 12 项菜单、`deploy/templates` 的 `kibikv_dashboard_<port>.service` 与 `Alias=codis_dashboard_<port>.service`、`admin/codis-*-admin.sh` 符号链接、`KIBIKV_ETCD_ENDPOINTS`/`KIBIKV_ETCDCTL_USER`/`KIBIKV_ETCD_SERVER_BINARY` 兼容名、基线提交 `d589584b` 存在 |
| 调用链与行为 | 深读 + grep | `runtime_and_recovery`（8 并发/5s/50ms DNS、route-journal 状态、ops 记录 256、接管 8 协程/4s）、`planned_failover`（4096 字节、90s 票据、64 组、TIMEOUT 10000、15s 保护期、`Index=-1`）、`pitr`（12 用例、`TestPitrCancelDuringTruncatePreservesEvidence`、`last_file`）、`backup`（S3 字段 12 项、`If-None-Match`、`Content-MD5`、`X-Codis-SHA256`、15s 调度 tick、5 分钟清理、`stale_export`）、`rdb_analysis`（8 用例、索引/联合上限）、`proxy_mirror`（6 用例、denylist、统计字段、失败计数 3）、`proxy_stateful`（dedicated 256/64/128/2m、阻塞/事务/订阅/RESP3/跟踪/Wait 全部开关与限值）、`tls`（握手 128/5s、`tls-cluster`、轮换 512/8 路/3s/10s/5 分钟、`RELOAD`/`applied`）、`kibikv_acl`（128 角色、96 字节名、256 规则、32 日志、8s 巡检、150s 复用、18 个脚本用例）、`proxy_qps_rate_limit`（12 用例、fanout 8/1s/3s、8 历史版本）、`online_diagnostics`、`proxy_hot_key_cache`、`parameters`、`alerts`、`history_monitoring`、`audit`、`smart_balance`、`capacity`、`proxy_protocol_extensions` 中的开关、路由、状态机与错误串与实现一致 |
| 引擎锚点符号 | `valkey_kibikv_server_zh.md` 66 处 `*.c:N` 按符号反查 | 66 处引用的符号全部存在（`getKVStoreIndexForKey`、`applyCodisRdbExportRateLimit`、`codisRdbExportTryHandle`、`clientMustStayOnMainThread`、`slotsmgrt_cleanup`、`codisTagIndexFind`、`fullScanIteratorHasPassedItem` 等），但行号已整体偏移，见 N-01 |

#### 发现的漂移

第一轮各项状态：D-01 仍存在（与 N-01 同源）、D-02 仍存在、D-03 仍存在、D-04 仍存在、D-05 仍存在、D-06 仍存在、D-07 仍存在、D-08 仍存在。第一轮后未做修复。

| 编号 | 级别 | 位置 | 问题 | 证据 | 建议 |
| --- | --- | --- | --- | --- | --- |
| N-01 | 中 | [valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)（全文 66 处 `*.c:N` 锚点，含配置表、命令表、Tag 索引、迁移、RDB 导出、IO 线程各节） | 所有 C 源码行号锚点都在提交 `a13e529d`（2026-12-15 20:40，`保证主库请求顺序…`）后整体偏移：`slots.c` +27/+28 行（`slotscheckCommand` 582→609、`slotshashkeyCommand` 414→441、`slotsrestoreCommand` 1195→1223、`slotsmgrtExecWrapperCommand` 1300→1350、`codisAclCheckBulkCommand` 356→383、`codisSlotsmgrt` 826→845、`codisSlotrestorePropagate` 1157→1185、CRC32 表 30→18 等）；`slots_async.c` +113 至 +125 行（`slotsmgrtOneAsyncCommand` 1006→1120、`slotsrestoreAsyncCommand` 1356→1477、`slotsrestoreAsyncAckCommand` 1509→1622、握手状态机 50-55→…、select ACL 1405-1420→…）；`db.c` +1/+2（`getKVStoreIndexForKey` 247→249、`getKVStoreIndexUsingCachedSlot` 255→256、`dbAddInternal` 236→214、`dbSwapDatabases` 1847→1868、`swapMainDbWithTempDb` 1898→1920、`swapdbCommand` 1953→1980、`dbExpandGeneric` 2349→2368）；`config.c` +0/+1（`applyCodisRdbExportRateLimit` 3468→3469、配置项 3525-3527→3527、3564-3566→3565、3714→3715、互斥 674-694→675-695）；`server.c` 6558-6560→6561-6562、3053-3071→…；`lazyfree.c:217/234/31`、`rdb.c:4252→4295`、`debug.c:894-906` 同向偏移；`codis_rdb_export.c` 224-234→218-229、701→694；`bgiteration.c` 610→598。文档第 3 行明确承诺"配置名、错误文本和 C 标识符与实际引擎保持一致"，而读者按行号打开会看到无关函数。 | `grep -n 'slotscheckCommand(' extern/valkey-9.2.1/src/slots.c` → 609；`grep -n 'slotsmgrtOneAsyncCommand(' extern/valkey-9.2.1/src/slots_async.c` → 1120；`grep -n 'getKVStoreIndexForKey(' extern/valkey-9.2.1/src/db.c` → 249；`grep -n 'codisRdbExportTryHandle' extern/valkey-9.2.1/src/codis_rdb_export.c` → 694；`git log -1 --format='%h %ci %s' -- extern/valkey-9.2.1/src/slots.c` → `a13e529d 2026-12-15 20:40:20` | 把该文档所有 `file.c:N` 锚点改为"文件 + 符号名"（如 `slots.c` 的 `slotscheckCommand`），或重建行号时以符号反查自动生成；D-01 的 `architecture_zh.md:85` 同批修正。建议在核对方法步骤 6 增加"符号反查行号"的说明 |
| N-02 | 低 | [kibikv_acl_zh.md](kibikv_acl_zh.md) 第 67 行 | 写作"服务账号由 `ensureBackendServiceUser` 每轮重设为 `+@all ~*`"。Go 源码中已无该符号，重设逻辑现内联在 `pkg/topom/topom_acl.go:534-538`（`aclServerCommands` 构造 `ACL SETUSER <user> reset on #<hash> +@all ~*`） | `grep -rn 'ensureBackendServiceUser' pkg cmd internal` 无结果；`grep -n '+@all' pkg/topom/topom_acl.go` → 537 | 去掉旧函数名，改为"服务账号在每轮 ACL 同步的生产命令中被重设为 `reset on #<hash> +@all ~*`（`pkg/topom/topom_acl.go`）" |
| N-03 | 低 | [proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md) 第 264 行 | 写作"`pkg/proxy/key_routes.go` 显式登记了 Hash 字段 TTL、`GETEX`、`GETDEL`、`DELEX`、`LPOS`、`SMISMEMBER`、`ZMSCORE`、`BITFIELD_RO` 等单键命令"。这些命令实际登记在自动生成的 `pkg/proxy/single_key_gen.go`（`singleKeyOps`，由 `pkg/proxy/internal/commandgen` 从内核生成，`pkg/proxy/mapper.go:60` 的 `go:generate` 驱动）；`key_routes.go` 只登记需要特殊键位解析的 `checkedCommands`（如 `SORT`、`MEMORY USAGE`、`OBJECT`、`PFDEBUG`） | `grep -n '"HGETEX"\|"GETEX"\|"LPOS"' pkg/proxy/key_routes.go` 无结果；同命令在 `pkg/proxy/single_key_gen.go:7-30`；`grep -n 'go:generate' pkg/proxy/mapper.go` → 60 | 改为"`pkg/proxy/single_key_gen.go`（由 `commandgen` 从内嵌内核生成）登记单键命令；需要特殊键位解析的命令在 `pkg/proxy/key_routes.go` 的 `checkedCommands` 中显式登记" |

#### 未覆盖

- `doc/validation/` 下的历史发布/实施/验证记录与 [functional_regression_zh.md](validation/functional_regression_zh.md) 只做了链接、路径与 commit 存在性扫描，未核对过程序行为陈述；属历史归档，按约定保留。
- [linux_validation_sop_zh.md](validation/linux_validation_sop_zh.md)、[scripts/validation/README.md](../scripts/validation/README.md) 只做了链接、标识符、参数与数值扫描，未逐步核对 SOP 流程。
- `site/content/` 的 74 个用户页经过路径、路由、配置键、错误串、标识符与数值字面量全量机器扫描，未逐页人工通读文案；屏幕截图与示例命令未实际执行。
- 历史背景文档（`redis8_*`、`valkey9_*_contract`、`*_implementation_record`、`performance_10x*`、`etcd_3_7_coordinator_contract`、`proxy_mirror_design` 等）按约定不核对。
- 引擎侧仅核对了符号与行号，没有重新构建 `kibikv-server` 或运行 Tcl/A0–A8 用例；Linux 真机结论仍以[验证索引](validation/README.md)为准。
- 外部链接未检查可达性。

#### 后续动作

- **N-01 优先**：`valkey_kibikv_server_zh.md` 的 66 处行号锚点建议一次性改为符号引用，避免每次内核提交后重复漂移；同批处理 D-01。
- N-02、N-03 各为一行修正，可与第一轮 D-01、D-02、D-05、D-08 合并为一次文档变更。
- D-03、D-04、D-06、D-07 按第一轮建议处理；处理后在下一轮"上一轮各项状态"中标记。

### 2026-12-17（修复复核）· 工作区基于 `4c6c8b3558ed48bb949a6a4f53a5b31035879608`

| 项 | 值 |
| --- | --- |
| 核对日期 | 2026-12-17 |
| commit | 尚未提交；基于 `4c6c8b3558ed48bb949a6a4f53a5b31035879608` |
| 分支 / 工作区 | `master`；工作区包含前两轮记录与本次修复的文档改动，无代码改动 |
| 环境 | macOS arm64，Python 3，Hugo 0.171.0 |

两轮记录的全部 11 项均已修复，仅改文档与 `pkg/shake/README.md` 的说明，未改任何代码、配置或脚本。

| 编号 | 状态 | 修复内容 | 复验 |
| --- | --- | --- | --- |
| D-01 | 已修复 | `architecture_zh.md` 去掉 `src/db.c:247`，只保留文件名与 `getKVStoreIndexForKey()` | `grep -nE '\.c:[0-9]' doc/architecture_zh.md doc/valkey_kibikv_server_zh.md` 无结果 |
| D-02 | 已修复 | `data_migration_zh.md` 的 `writer_parallel` 锚点改为 `pkg/migration/spec.go` 的 `validateParallelLimit` | `grep -n 'validateParallelLimit' pkg/migration/spec.go` → 361（调用在 340） |
| D-03 | 已修复 | `unsupported_cmds.md` 的 Server 段补入 `HOST:` 与 `POST` 一行，注明为防跨协议穿透一律拒绝；共享命令表与用户命令页未列 HTTP 方法名，`site/check.py` 通过 | `grep -n 'HOST:\|POST' doc/unsupported_cmds.md`；`pkg/proxy/mapper.go:85`、`:100` 为 `FlagNotAllow` |
| D-04 | 已修复 | `validation/README.md` 的 ENV-02 行加映射说明，另在 `functional_regression_zh.md`、`etcd_3_7_coordinator_a6_zh.md`、`etcd_3_7_implementation_record_zh.md`（3 处）为原 SHA 加"该 SHA 已随历史改写，当前对应 `f9d7524e`"注记；原 SHA 保留不改写 | `grep -rn '3a5890d4' doc/` 除本记录外均带"历史改写"注记；`git cat-file -e f9d7524e^{commit}` 通过 |
| D-05 | 已修复 | `build_and_release_zh.md` 改为指向 [Makefile.in](../third_party/jemalloc-5.2.1/Makefile.in) 的 `C_SRCS` | 链接目标存在；相对链接扫描通过 |
| D-06 | 已修复 | `doc/README.md` 的 FAQ 索引行标注英文为中文子集并列出缺少的条目 | 仅索引说明，链接不变 |
| D-07 | 已修复 | `AGENTS.md` 的提交约定改为"历史沿用 Codis 作用域摘要，近期多为 `scope: 中文摘要` 如 `proxy, topom: …`、`validation: …`" | `git log --format='%s' -15` 对照 |
| D-08 | 已修复 | `pkg/shake/README.md` 写出完整输出格式 `kibikv-shake version <v> (redis-shake v4.8.0, Git SHA: <sha>)` 并注明不是精确相等 | `cmd/shake/main.go:55` |
| N-01 | 已修复 | `valkey_kibikv_server_zh.md` 的 66 处 `*.c:N` 锚点全部改为文件名引用（`src/slots.c`、`src/slots_async.c`、`src/db.c`、`src/config.c`、`src/server.c`、`src/lazyfree.c`、`src/rdb.c`、`src/debug.c`、`src/bgiteration.c`、`src/ordered_index.c`、`src/io_threads.c`、`src/codis_rdb_export.c`），保留符号名 | `grep -nE '\.c:[0-9]' doc/valkey_kibikv_server_zh.md` 无结果；文中符号名均在对应 C 文件存在 |
| N-02 | 已修复 | `kibikv_acl_zh.md` 去掉 `ensureBackendServiceUser`，改为 `aclServerCommands`（[topom_acl.go](../pkg/topom/topom_acl.go)）每轮重设为 `reset on #<hash> +@all ~*` | `grep -rn 'ensureBackendServiceUser' doc/kibikv_acl_zh.md` 无结果；`pkg/topom/topom_acl.go:534-538` |
| N-03 | 已修复 | `proxy_protocol_extensions_zh.md` 改为单键命令登记在 `pkg/proxy/single_key_gen.go`（由 `pkg/proxy/internal/commandgen` 生成），特殊键位解析命令在 `pkg/proxy/key_routes.go` 的 `checkedCommands` | `pkg/proxy/single_key_gen.go:7-30`、`pkg/proxy/mapper.go:60` |

复验命令：`python3 site/check.py` 通过（首页与 74 个用户页，58 项运维任务与覆盖表一致）；相对链接与锚点扫描（67 个文件 1215 个相对链接）除已知目录误报外无断链；`python3 -B -m unittest scripts/validation/operations/test_operations.py` 10 项通过。

遗留说明：`doc/performance_10x_optimization_design_zh.md:379` 仍提到 `ensureBackendServiceUser`，该文是历史优化设计文档，按维护约定保留原版本，不计入本轮修复；如需同步，可在后续变更中处理。

### 2026-12-23 · ENV-05 真机验证状态核对

- **范围**　`master` 基线 `3733bc454163e9cd2d81c5d83eb602a352fa87a8` 加本次未提交修复。按工程索引核对现行专题的待验表述、脚本覆盖表与 [ENV-05 逐轮结果](validation/functional_regression_zh.md#615-env-05--三机保护与恢复)。仅复核验证状态，不重做全仓接口和默认值审查。
- **发现与处置**　引擎及能力边界仍标记 9.2.2 待验，镜像停在旧版本，架构说明未计入硬断电，脚本索引未区分已测复制恢复与未测安装包装。更新现行说明，历史页只补后续验证入口。手工演练未折算为脚本覆盖。
- **核对结果**　对照两轮套件子报告、Go 顶层事件、三机探针、浏览器明细及拆除记录，按步骤和用例 ID 合并后与[专题](validation/env05_linux_regression_zh.md)一致。`make gotest`、74 项 Python 脚本测试和 `site/check.py` 通过，站点 95 个用户页、63 项运维任务。
- **边界**　此次只整理已留存证据，没有再运行云端演练。保留 S17、历史公网故障、外部服务及性能等未决范围。

### 2026-12-25 · 工程文档交接抽查

- **范围**　`master` 基线 `acaa027e0caec47a2e459d184db123f811fb9072` 加未提交改动。沿 [工程索引](README.md) 对照 [etcd 实施记录](etcd_3_7_implementation_record_zh.md)与[共享 Core 第五阶段](managed_core_zh.md#第五阶段在线添加集群与值班视图)，核对规格、决策、验收和待办的入口。
- **通过项**　etcd 历史记录区分实施进度与验收状态，保留决策理由。共享 Core 专题区分本机控制面验证与 Linux 三机待验范围。`python3 site/check.py` 通过：首页和 96 个用户页、64 项运维任务，搜索、Agent 输出、站内链接及双版本切换检查正常。
- **待修复**　核对方法第 4 步仍引用不存在的 `cmd/dashboard`。现行命令应为 `go run ./cmd/core --default-config | diff - config/core.toml`。历史轮次按当时版本保留。
- **交接边界**　工程索引按专题组织，未见跨专题在办事项入口。第五阶段的 `cmd/core/catalog_test.go` 等文件尚未跟踪，仅检出基线不能复现该工作区。建议交接时标明可复现版本、未验项与下一步。不以旧版 ENV-05 结果代替本阶段验收。
- **未覆盖**　未全量复查工程链接、接口与历史引用，未执行共享 Core 联调或 Linux 验收，未检查仓库外的任务系统。

### 2026-12-25 · 规格与交接入口复核

- **基线**　`master` 的 `67a224ebb788515a57bf93ebdd123ec1cda1155b` 加文档工作区。第五阶段代码与测试现已入库，上一轮所述的未跟踪状态只适用于 `acaa027e` 当时的工作区。
- **修复**　核对方法第 4 步改用 Core 和 Proxy 现行路径，两份 `--default-config` 输出与示例逐字节一致。修正中文 FAQ 到共享 Core 指南的断链。[研发入口](README.md#研发与交接)现可按事项查设计依据、验收与下一步。
- **证据**　[外部资料清单](specs/core-ha/manifest.json)中 30 项原件及 25 个归档文件的摘要核对一致。工程检查与阅读站测试分别通过 24、11 项。内部站首页和 24 页构建通过；Ego Lite 在本机看到 5 个在办事项，搜索“目录同步落后”首条命中 KIBI-0002。公开站检查通过（96 个用户页、64 项运维任务），抽查产物与搜索、Agent 输出未见内部事项标识或归档附件。
- **边界**　未执行归档复现包，没有新增 Linux 或生产验收。三个问题的状态见[事项索引](issues/README.md)，不得从站点或链接检查推断业务已修复。

### 下一轮模板

复制下表到本节末尾，删除说明文字后填写。

```markdown
### YYYY-MM-DD · commit `<full sha>`

| 项 | 值 |
| --- | --- |
| 核对日期 | |
| commit | `<sha>`（提交时间，标题） |
| 分支 / 工作区 | |
| 环境 | |

#### 范围

- 全量扫描：
- 深读核对：

#### 核对通过项

| 检查项 | 方法 | 结果 |
| --- | --- | --- |
| | | |

#### 发现的漂移

上一轮各项状态：D-01 …（已修复 / 仍存在 / 不再适用）

| 编号 | 级别 | 位置 | 问题 | 证据 | 建议 |
| --- | --- | --- | --- | --- | --- |
| D-09 | | | | | |

#### 未覆盖

#### 后续动作
```
