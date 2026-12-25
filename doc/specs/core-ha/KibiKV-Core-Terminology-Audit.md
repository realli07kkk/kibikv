# Core 与运维界面用词核查

> 来源：`KibiKV-Core-Terminology-Audit.html`（静态 HTML，无等价 Markdown 稿）。本文件为去除脚本后的静态可读提取，保留原页面的核查建议、范围和候选词索引；原页面的交互筛选、分页、样式与脚本未保留。
>
> 页面头部：KIBIKV　 /　 2026.12.24　 /　 acaa027e + 当前工作区
> 统计：4,713 个可读文本文件 ／ 47 组核查建议 ／ 10 组涉及操作判断 ／ 0 处仓库内旧称命中
> 文内路径均为仓库根目录相对路径，行号从 1 开始。

优先处理可能让人选错节点、误判状态或漏看操作后果的提示。其余建议用于统一界面、监控和操作指南中的名称。所有改写均为建议。

## 建议的基本用词

- **Core 用 Master**：同一套 Core 可管理多个集群。每个集群分别选主。跨页面可写“Core Master”明确对象。
- **数据用主库、副本**：切换动作写“切换主库”。有争议时明确标注拓扑配置、Sentinel 报告或节点自报的角色。
- **操作说明用集群**：界面、帮助、看板统一使用“集群”。保留旧配置键、参数名、API 和指标字段。

## 核查建议

### 01　角色与操作（优先）

- **原文或现有显示**：切换 Master
- **建议写法**：Core 页保留“切换 Master”。分组概览改成“正在切换分组主库，请关注拓扑变化”。
- **说明**：前者触发 Core 重新选主，后者取自分组的提升状态。重新选主后可能仍由当前 Core 担任 Master。
- **位置**：`cmd/console/assets/core-ha.js:136` `cmd/console/assets/overview.js:817`

### 02　角色与操作（优先）

- **原文或现有显示**：该任务会停止目标 Master 并截断 AOF
- **建议写法**：将停止目标分组的主库并截断 AOF。确认框列出分组和目标地址，保留 SHUTDOWN NOSAVE、外部恢复和失败风险说明。
- **说明**：PITR 操作的是数据节点。“目标 Master”容易被理解成 Core。
- **位置**：`cmd/console/assets/pitr.js:220` `cmd/console/assets/pitr.js:992`

### 03　角色与操作（优先）

- **原文或现有显示**：Logical Master / HA real master / Promote
- **建议写法**：拓扑中的主库 ／ Sentinel 报告的主库 ／ 提升为主库。移除前列出两者的地址和冲突风险。
- **说明**：前者来自分组配置，后者来自 Sentinel。两者可能不一致，不能把任一报告直接写成“真实主库”。
- **位置**：`cmd/console/assets/resource-detail.js:459` `cmd/console/assets/resource-detail.js:466` `cmd/console/assets/resource-detail.js:800` `cmd/console/assets/resource-detail.js:873` `cmd/console/assets/resources.js:181`

### 04　任务与恢复（优先）

- **原文或现有显示**：已隔离原执行节点，确认归档？
- **建议写法**：请确认原执行节点已隔离，并核实操作结果后再归档。归档不会重发操作或解除维护锁。
- **说明**：用户需要先在系统外核实隔离。任务确认会提交 isolation_confirmed，文案不能让人误以为系统已完成隔离。
- **位置**：`cmd/console/assets/core-ha.js:140` `cmd/console/assets/tasks.js:137` `pkg/ops/shared.go:372` `pkg/models/etcd/work.go:62` `site/content/docs/operations/managed-core.md:314`

### 05　任务与恢复（优先）

- **原文或现有显示**：取消未发送窗口
- **建议写法**：取消本次执行并停止后续调度。保留“已提交的任务无法取消”的说明。
- **说明**：后端同时将任务定义设为已取消。现有副文案提示了后续影响，按钮和标题却只提到一次执行。
- **位置**：`cmd/console/assets/tasks.js:110` `cmd/console/assets/tasks.js:140` `pkg/ops/shared.go:352` `pkg/ops/shared.go:371`

### 06　任务与恢复（优先）

- **原文或现有显示**：核对并归档
- **建议写法**：如果任务本身待核对，明确提示“归档后将停止这个任务的后续计划”。若仅通知结果未知，单独说明归档通知的影响。
- **说明**：任务和通知的归档分支不同，不能给两种情况相同承诺。
- **位置**：`cmd/console/assets/tasks.js:138` `pkg/ops/shared.go:380` `site/content/docs/operations/managed-core.md:314`

### 07　Core 状态（优先）

- **原文或现有显示**：元数据写入 · 就绪
- **建议写法**：空分组增删 · 可用 ／ 暂不可用 ／ 未启用。提示中说明仅适用于无 slot 引用的空分组。
- **说明**：write_ready 仅表示这项管理权限，无法据此判断业务写入、迁移或主库切换是否可用。
- **位置**：`cmd/console/assets/core-ha.js:26` `cmd/core/election.go:278` `cmd/core/leadership_http.go:385` `doc/shared/otel_metrics_zh.md:80` `site/content/docs/operations/managed-core.md:326`

### 08　Core 状态（优先）

- **原文或现有显示**：上次切换原因
- **建议写法**：本节点上次退出 Master 的原因。保留节点名，并注明仅记录本次启动后的情况。
- **说明**：last_loss 取自被查询进程。新 Master 上可能没有旧 Master 的退出记录，无法代表整个集群最近一次切换。
- **位置**：`cmd/console/assets/core-ha.js:50` `cmd/core/leadership_http.go:284` `cmd/core/election.go:108` `cmd/core/election.go:203`

### 09　Core 状态（优先）

- **原文或现有显示**：ownership_changed → Master 已切换
- **建议写法**：本节点已停止担任 Master，请刷新查看当前 Master。
- **说明**：触发条件包括控制记录变化或无法继续推进。单靠这个原因不能推断新 Master 已就绪。
- **位置**：`cmd/console/assets/core-ha.js:92` `cmd/core/election.go:379`

### 10　集群命名（优先）

- **原文或现有显示**：每个产品只运行一个活动 Core
- **建议写法**：明确区分部署模式。单节点模式下每个集群只运行一个管理实例。多节点模式下，一套 Core 可管理多个集群，每个集群同时最多有一个 Master。
- **说明**：部署总览的这句话容易被理解成每个集群都必须单独部署一套 Core。
- **位置**：`site/content/docs/deployment/_index.md:38` `site/content/docs/operations/managed-core.md:143`

### 11　集群命名（统一）

- **原文或现有显示**：产品选择器 ／ 按产品分配角色
- **建议写法**：在“当前集群”中选择集群 ／ 按集群分配角色。
- **说明**：导航、授权说明和用户实际看到的控件应一致。
- **位置**：`cmd/console/assets/shell.js:51` `site/content/docs/console/_index.md:7` `site/content/docs/security/_index.md:42` `doc/console_roles_zh.md:1` `cmd/console/assets/README.md:71` `cmd/console/assets/README.md:77`

### 12　集群命名（统一）

- **原文或现有显示**：当前 product ／ Group Master
- **建议写法**：当前集群 ／ 分组主库。将字段说明改为“目标地址必须属于当前集群，且对应分组主库”。
- **说明**：PITR 任务总数和填写提示中仍有英文旧名称，单搜中文容易遗漏。保留 server_addr 字段名。
- **位置**：`cmd/console/assets/pitr.js:198` `cmd/console/assets/pitr.js:434` `cmd/console/assets/data-migration.js:311` `cmd/console/assets/data-migration.js:385`

### 13　集群命名（统一）

- **原文或现有显示**：Grafana 的“产品”筛选和“切换产品”
- **建议写法**：集群 ／ 切换集群。
- **说明**：只改标签和操作说明。保留变量 product、查询表达式和 kibikv.product。所有生成的看板按源模板统一处理。
- **位置**：`deploy/observability/dashboards.py:19` `deploy/observability/dashboards.py:55` `deploy/observability/dashboards.py:184` `deploy/observability/dashboards.py:428`

### 14　集群命名（统一）

- **原文或现有显示**：产品名长度 ／ print product names ／ product name
- **建议写法**：集群名称长度 ／ print cluster names ／ cluster name。兼容参数在帮助中标为旧名称。
- **说明**：命令参数、脚本输入、输出字段和已有的长度限制保持不变。
- **位置**：`cmd/admin/probe.go:171` `deploy/observability/timeline.py:158` `cmd/admin/main.go:102` `cmd/admin/args.go:198` `cmd/proxy/main.go:42`

### 15　集群命名（统一）

- **原文或现有显示**：unknown product ／ invalid product or role ／ unexcepted product name
- **建议写法**：面向用户显示“找不到该集群”“集群名称或角色无效”“集群名称不匹配”。
- **说明**：先在显示层解释。服务端原始响应可能被脚本匹配。最后一条日志还有拼写错误。
- **位置**：`cmd/console/console.go:303` `cmd/console/console_users.go:99` `cmd/proxy/main.go:427`

### 16　集群命名（统一）

- **原文或现有显示**：按产品隔离 ／ 按产品和节点隔离
- **建议写法**：按集群隔离 ／ 按集群和节点隔离。
- **说明**：配置注释要跟随界面。product_name 是兼容键，保留原名。
- **位置**：`pkg/topom/config.go:85` `pkg/topom/config.go:114` `pkg/proxy/config.go:250` `config/core.toml:49` `config/proxy.toml:210`

### 17　角色与操作（统一）

- **原文或现有显示**：Master 内存 ／ 监控 Master ／ 异常 Master
- **建议写法**：主库内存 ／ 监控的主库数 ／ 异常主库数。
- **说明**：这几项都在描述数据节点和 Sentinel 观察结果。
- **位置**：`cmd/console/assets/overview.js:762` `cmd/console/assets/overview.js:833` `cmd/console/assets/overview.js:854`

### 18　角色与操作（统一）

- **原文或现有显示**：主副本权重 ／ 主副本分布 ／ 主副本回执
- **建议写法**：主库和副本的读权重 ／ 主库和副本的转发命令数 ／ 各主库和副本的执行结果。
- **说明**：“主副本”可被误读为一个角色。策略分布按转发的命令数统计，不能改成客户端请求数。
- **位置**：`cmd/console/assets/policies.js:10` `cmd/console/assets/policies.js:212` `cmd/console/assets/function-libraries.js:102`

### 19　角色与操作（统一）

- **原文或现有显示**：主副本复制积压 ／ 主副本切换
- **建议写法**：副本复制落后 ／ 主库切换。涉及指标时注明落后字节数。
- **说明**：告警描述的是复制进度差。切换动作需要明确谁被替换。
- **位置**：`pkg/alert/guides.json:3` `site/content/docs/operations/ha.md:2`

### 20　角色与操作（统一）

- **原文或现有显示**：选举代际 ／ 同代际主地址冲突 ／ 选举版本
- **建议写法**：Sentinel 配置版本（config-epoch） ／ 同一配置版本报告了不同的主库地址。
- **说明**：与 Core 的选主版本、部署版本号分开。保留 Sentinel 原生命令及输出字段。
- **位置**：`cmd/console/assets/guides.js:19` `site/content/docs/operations/ha.md:26` `site/content/docs/operations/resilience.md:20` `pkg/models/master.go:13`

### 21　角色与操作（统一）

- **原文或现有显示**：正在切主或恢复 ／ 登记主节点未报告主角色
- **建议写法**：正在切换或恢复主库 ／ 拓扑中登记的主库当前未报告主库角色。
- **说明**：健康诊断由 Go 返回。只改前端词条会遗漏这些提示。
- **位置**：`pkg/topom/health_report.go:196` `pkg/topom/health_report.go:241`

### 22　Core 状态（统一）

- **原文或现有显示**：部署代次 ／ 启动身份
- **建议写法**：部署版本号（generation） ／ 进程启动标识。涉及具体服务时标出 start_time、Run ID 等实际字段。
- **说明**：目录版本用于识别目录变更，选主版本用于识别一次选主。进程重启和重新选主是不同事件。
- **位置**：`cmd/console/assets/core-ha.js:11` `cmd/console/assets/core-ha.js:24` `doc/managed_core_zh.md:11` `site/content/docs/operations/managed-core.md:120` `site/content/docs/operations/managed-core.md:135`

### 23　Core 状态（统一）

- **原文或现有显示**：距上次控制器自检
- **建议写法**：距上次自检或恢复进展。
- **说明**：progress_age_ms 还会随恢复步骤推进而更新。
- **位置**：`cmd/console/assets/core-ha.js:49` `cmd/core/election.go:238` `cmd/core/election.go:444` `cmd/core/election.go:495`

### 24　Core 状态（统一）

- **原文或现有显示**：备节点
- **建议写法**：保留角色名，状态列单独写“在线状态未核实”，或沿用“候选节点”并标出当前 Master。
- **说明**：候选清单不含逐节点在线探测结果。现有表格下方已说明这一点，不能推断所有备节点都健康。
- **位置**：`cmd/console/assets/core-ha.js:39` `cmd/console/assets/core-ha.js:43`

### 25　Core 状态（统一）

- **原文或现有显示**：仅允许恢复核对
- **建议写法**：正在恢复，部分操作受限。按实际权限列出可核对、可归档和可取消的任务。
- **说明**：操作可用性取决于是否启用共享任务、用户角色和任务状态。
- **位置**：`cmd/console/assets/core-ha.js:98` `cmd/console/assets/tasks.js:19` `cmd/core/work_http.go:45` `cmd/core/work_http.go:107`

### 26　Core 状态（统一）

- **原文或现有显示**：判据 ／ primary_still_linked ／ replica_too_old
- **建议写法**：检查结果 ／ 副本仍连接原主库 ／ 副本与主库断开时间超过上限。
- **说明**：正常、存在候选副本和无法判断都可能出现在同一列。显示中文结论，详情保留原始代码。
- **位置**：`cmd/console/assets/core-ha.js:59` `cmd/console/assets/core-ha.js:60` `pkg/topom/failover_controller.go:110` `pkg/topom/failover_controller.go:148`

### 27　Core 状态（统一）

- **原文或现有显示**：probe_inconclusive ／ history_conflict ／ no_candidate
- **建议写法**：无法确认主库状态 ／ 副本的复制历史不一致 ／ 未找到符合条件的副本。
- **说明**：探测没有结论时，不能直接显示节点故障。
- **位置**：`cmd/console/assets/core-ha.js:60` `pkg/topom/failover_controller.go:117` `pkg/topom/failover_controller.go:143`

### 28　Core 状态（统一）

- **原文或现有显示**：接管核对 ／ 当前没有可确认的接管快照
- **建议写法**：接管后待核对事项 ／ 暂未获取接管记录。无权限、读取失败和确实没有待处理项应分开提示。
- **说明**：没有拿到数据时，避免显示“一切正常”。受限时直接说明可见范围。
- **位置**：`cmd/console/assets/core-ha.js:65` `cmd/console/assets/core-ha.js:68` `cmd/console/assets/core-ha.js:83`

### 29　Core 状态（统一）

- **原文或现有显示**：worker_and_destination_unverified ／ origin_only
- **建议写法**：尚未确认迁移进程状态和目标端写入结果 ／ 文件仅可在原节点查看。
- **说明**：限制原因、文件状态和审计动作的显示层保留原码作为排查依据。
- **位置**：`cmd/console/assets/core-ha.js:71` `cmd/console/assets/core-ha.js:78` `pkg/ops/report.go:55`

### 30　任务与恢复（统一）

- **原文或现有显示**：查看任务窗口 ／ 待核对窗口 ／ 窗口版本
- **建议写法**：查看执行记录 ／ 待核对的执行记录 ／ 执行记录版本。
- **说明**：一条记录对应一个任务的一次计划执行。保留维护窗口、时间窗口和滑动窗口等已有明确含义的用法。
- **位置**：`cmd/console/assets/core-ha.js:66` `cmd/console/assets/core-ha.js:69` `cmd/console/assets/tasks.js:100` `cmd/console/assets/tasks.js:139`

### 31　任务与恢复（统一）

- **原文或现有显示**：claimed ／ submitted ／ skipped ／ not_sent
- **建议写法**：已领取 ／ 已提交 ／ 已跳过 ／ 未发送。
- **说明**：共享任务表格复用了普通任务状态表，这几种状态没有相应的中文显示。
- **位置**：`cmd/console/assets/tasks.js:105` `cmd/console/assets/tasks.js:150` `pkg/ops/shared.go:17` `pkg/ops/evidence.go:50`

### 32　任务与恢复（统一）

- **原文或现有显示**：confirmed ／ unknown ／ 通知状态原码
- **建议写法**：结果已确认 ／ 结果未知。通知单独显示“发送结果已确认”或“发送结果未知”等对应状态。
- **说明**：是否确认和是否成功是两个维度。只在明确有成功结果时显示“成功”。
- **位置**：`cmd/console/assets/tasks.js:105` `cmd/console/assets/tasks.js:106` `pkg/ops/windows.go:240` `pkg/ops/windows.go:248`

### 33　任务与恢复（统一）

- **原文或现有显示**：原执行者 ／ 人工核清 ／ 未决操作
- **建议写法**：原执行节点或进程 ／ 人工核实执行结果和影响范围 ／ 结果尚未确认的操作。
- **说明**：核对通知时还应明确通知接收方。已排队、执行中和结果未知应分别表达。
- **位置**：`site/content/docs/operations/managed-core.md:314` `site/content/docs/operations/managed-core.md:328`

### 34　任务与恢复（统一）

- **原文或现有显示**：整批终态 ／ 非终态任务 ／ 非终态 Action
- **建议写法**：整批最终状态 ／ 尚未结束的任务 ／ 未结束的迁移操作。
- **说明**：已结束还包括失败和取消。保留具体结果，不把“已结束”统一改成“成功”。
- **位置**：`cmd/console/assets/data-migration.js:41` `cmd/console/assets/data-migration.js:789` `cmd/console/assets/slots.js:377` `cmd/console/assets/backups.js:129`

### 35　任务与恢复（统一）

- **原文或现有显示**：逐台摘流 ／ 恢复入口
- **建议写法**：逐台从流量入口移除 Proxy ／ 恢复向该 Proxy 分配流量。
- **说明**：从入口移除、等待已有会话退出和请求处理完成是先后两个步骤。
- **位置**：`cmd/console/assets/tasks.js:58` `cmd/console/assets/tasks.js:218` `pkg/topom/rollout.go:137` `pkg/topom/rollout.go:142` `cmd/console/assets/guides.js:16`

### 36　告警与监控（统一）

- **原文或现有显示**：内置 HA 缺少新鲜巡检，请核对集群恢复与复探
- **建议写法**：内置 HA 暂无巡检结果或结果已过期。请检查 Core 接管状态和节点连通性。
- **说明**：缺少样本不能推断数据节点故障。复探用于描述对异常节点再次探测。
- **位置**：`deploy/observability/rules.py:98` `doc/shared/otel_metrics_zh.md:82`

### 37　告警与监控（统一）

- **原文或现有显示**：切换排空未确认 ／ 未决升主
- **建议写法**：尚未确认所有 Proxy 已停止转发并处理完已有请求。另一个告警应写明“请确认原主库仍被隔离，并检查副本是否已提升为主库”。
- **说明**：区分入口状态与数据节点角色。两种异常需要不同的检查步骤。
- **位置**：`deploy/observability/rules.py:99` `deploy/observability/rules.py:100` `doc/shared/otel_metrics_zh.md:83` `doc/shared/otel_metrics_zh.md:84`

### 38　告警与监控（统一）

- **原文或现有显示**：恢复核对受阻 ／ 准入回执 ／ 未决记录
- **建议写法**：接管尚未完成。检查节点身份、复制状态、路由和 Proxy 返回的确认结果。任务容量告警单独写“请检查尚未确认执行结果的记录”。
- **说明**：明确谁无法继续、需要查哪个对象。
- **位置**：`deploy/observability/rules.py:103` `deploy/observability/rules.py:108`

### 39　告警与监控（统一）

- **原文或现有显示**：新鲜 ／ 无未决 ／ 新鲜度上限
- **建议写法**：巡检结果有效 ／ 无待确认项 ／ 样本最长有效时间。
- **说明**：无待确认项不代表隔离成功或排空成功。缺失和过期要与正常状态区分。
- **位置**：`deploy/observability/dashboards.py:319` `deploy/observability/dashboards.py:320` `pkg/topom/report_metrics.go:88` `cmd/admin/cluster_plan.go:414`

### 40　操作说明（润色）

- **原文或现有显示**：有协调证据 ／ 本集无远端证据 ／ 尚无独立回读证据
- **建议写法**：有各组同时停写的记录 ／ 该备份集尚未确认 S3 清单 ／ 尚未确认独立读取校验结果。
- **说明**：说明核实了什么，区分未核实、验证失败和对象不存在。
- **位置**：`cmd/console/assets/backups.js:28` `cmd/console/assets/backups.js:29` `cmd/console/assets/backups.js:30`

### 41　操作说明（润色）

- **原文或现有显示**：持久化回执 ／ 节点回执 ／ 入口回执不全
- **建议写法**：各分组的持久化结果 ／ 节点返回的结果 ／ 部分 Proxy 尚未确认。
- **说明**：能说明具体内容时优先写具体结果。审计中的原始回执仍可以保留技术名。
- **位置**：`cmd/console/assets/backups.js:128` `cmd/console/assets/change-record.js:46` `cmd/console/assets/change-record.js:10`

### 42　操作说明（润色）

- **原文或现有显示**：逐分片水位 ／ 水位未知
- **建议写法**：各分片的同步进度 ／ 无法确认同步进度。若直接展示 offset，则用“复制偏移量”。
- **说明**：迁移进度、复制偏移量、容量阈值是不同含义，不宜全局替换“水位”。
- **位置**：`cmd/console/assets/change-record.js:30` `cmd/console/assets/change-record.js:31`

### 43　操作说明（润色）

- **原文或现有显示**：非归属键 ／ 有效归属 ／ 可归属流量
- **建议写法**：不属于本分组的键 ／ 已有效分配的 slot ／ 可按 slot 统计的流量。
- **说明**：保留常用的 slot 归属关系。表头或提示中要说明归到哪个对象。
- **位置**：`cmd/console/assets/slot-inspection.js:26` `cmd/console/assets/health-report.js:32` `cmd/console/assets/balance.js:15` `cmd/console/assets/balance.js:22`

### 44　操作说明（润色）

- **原文或现有显示**：开写和回退 ／ 排空号
- **建议写法**：启用空分组增删与回退 ／ 排空操作 ID（drain_id）。
- **说明**：保留指令和原 ID。重试需沿用同一个 ID，避免误解为新建操作。
- **位置**：`site/content/docs/operations/managed-core.md:322` `site/content/docs/operations/managed-core.md:326` `site/content/docs/operations/managed-core.md:329`

### 45　操作说明（润色）

- **原文或现有显示**：动态纳管 ／ 退管 ／ 复入
- **建议写法**：在线添加受管集群 ／ 停止管理集群 ／ 原主库通过隔离检查后重新加入。
- **说明**：集群重新登记与隔离后重新加入数据节点属于两条流程。停止管理不会删除数据，也不会自动允许单机写入。
- **位置**：`site/content/docs/operations/managed-core.md:332` `site/content/docs/operations/managed-core.md:362` `site/content/docs/operations/managed-core.md:363` `doc/managed_core_zh.md:124`

### 46　操作说明（润色）

- **原文或现有显示**：禁写和重启闭锁
- **建议写法**：确认原主库无法写入，且重启后仍不能自行恢复写入。
- **说明**：保留生产自动切换的外部隔离要求。无法连接原主库不能证明隔离成功。
- **位置**：`site/content/docs/operations/managed-core.md:237` `doc/managed_core_zh.md:122`

### 47　操作说明（润色）

- **原文或现有显示**：恢复门禁 ／ 运维手顺
- **建议写法**：恢复前的检查条件 ／ 运维步骤。
- **说明**：主要在工程文档中。协议名、历史引用、过往验收记录单列保留。
- **位置**：`doc/architecture_zh.md:273` `doc/pitr_flashback_zh.md:132`


## 候选词逐文件索引

136 个匹配词，共涉及 444 个文件。按“词语、来源、文件”归并。这里只供排查，含正确用法、注释、测试和历史记录，不能按表批量替换。

行号从 1 开始。搜索框可输入词和文件名，例如“产品 dashboards.py”。为避免重复，这里略去外部依赖和生成的看板。只列检索位置，未附上整行源码或配置内容。

以下由原页面内嵌的候选词索引数据展开为静态表，共 1935 行，涉及 136 个匹配词、444 个文件；按主题分组，组内保持原数据顺序。

### Core 状态

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| 上次切换原因 | Console | `cmd/console/assets/core-ha.js` | 50 |
| 仅允许恢复核对 | Console | `cmd/console/assets/core-ha.js` | 98 |
| 元数据写入 | Console | `cmd/console/assets/core-ha.js` | 26 |
| 准入 | Console | `cmd/console/assets/engine-capabilities.js` | 28 |
| 准入 | Console | `cmd/console/assets/mock-api.js` | 1050 |
| 准入 | Console | `cmd/console/assets/policies.js` | 21, 132, 192 |
| 判据 | Console | `cmd/console/assets/core-ha.js` | 59 |
| 接管快照 | Console | `cmd/console/assets/core-ha.js` | 68 |
| 接管核对 | Console | `cmd/console/assets/core-ha.js` | 65 |
| 接管证据 | Console | `cmd/console/assets/core-ha.js` | 83 |
| 确认 Master 身份 | Console | `cmd/console/assets/core-ha.js` | 48 |
| 管理写入 | Console | `cmd/console/assets/core-ha.js` | 136 |
| 资格 | Console | `cmd/console/assets/policies.js` | 190 |
| 距上次控制器自检 | Console | `cmd/console/assets/core-ha.js` | 49 |
| 选主版本 | Console | `cmd/console/assets/core-ha.js` | 24, 76, 136, 141 |
| 选主版本 | Console | `cmd/console/assets/guides.js` | 35 |
| 选主版本 | Console | `cmd/console/assets/tasks.js` | 20, 101, 139, 141 |
| 部署代次 | Console | `cmd/console/assets/core-ha.js` | 11 |
| 上次切换原因 | 指南 | `site/content/docs/operations/managed-core.md` | 268 |
| 代次 | 指南 | `site/content/docs/operations/managed-core.md` | 15, 28, 268, 344, 363 |
| 元数据写入 | 指南 | `doc/shared/otel_metrics_zh.md` | 80 |
| 元数据写入 | 指南 | `site/content/docs/monitoring/grafana.md` | 153 |
| 准入 | 指南 | `site/content/docs/deployment/_index.md` | 71 |
| 准入 | 指南 | `site/content/docs/faq/_index.md` | 15 |
| 准入 | 指南 | `site/content/docs/monitoring/trace.md` | 23 |
| 准入 | 指南 | `site/content/docs/operations/_index.md` | 37 |
| 准入 | 指南 | `site/content/docs/operations/auth-guard.md` | 29 |
| 准入 | 指南 | `site/content/docs/operations/auto-cache.md` | 4, 15, 24 |
| 准入 | 指南 | `site/content/docs/operations/backup.md` | 68 |
| 准入 | 指南 | `site/content/docs/operations/groups.md` | 11 |
| 准入 | 指南 | `site/content/docs/operations/managed-core.md` | 149 |
| 准入 | 指南 | `site/content/docs/operations/migration-pace.md` | 28 |
| 准入 | 指南 | `site/content/docs/operations/parameters.md` | 49 |
| 准入 | 指南 | `site/content/docs/operations/policies.md` | 14, 19 |
| 准入 | 指南 | `site/content/docs/operations/proxies.md` | 8 |
| 准入 | 指南 | `site/content/docs/operations/recovery.md` | 39 |
| 准入 | 指南 | `site/content/docs/operations/server.md` | 2, 5, 21 |
| 准入 | 指南 | `site/content/docs/troubleshooting/access.md` | 17 |
| 准入 | 指南 | `site/content/docs/troubleshooting/control.md` | 13 |
| 判据 | 指南 | `site/content/docs/quick-start/console.md` | 23 |
| 启动身份 | 指南 | `site/content/docs/operations/managed-core.md` | 120, 135, 257, 312 |
| 启动身份 | 指南 | `site/content/docs/operations/proxies.md` | 10 |
| 启动身份 | 指南 | `site/content/docs/troubleshooting/failover.md` | 15, 18, 24 |
| 开写 | 指南 | `site/content/docs/operations/managed-core.md` | 216, 278, 322 |
| 持有者 | 指南 | `doc/shared/otel_metrics_zh.md` | 124, 125 |
| 持有者 | 指南 | `site/content/docs/deployment/discovery.md` | 33 |
| 持有者 | 指南 | `site/content/docs/faq/_index.md` | 36 |
| 持有者 | 指南 | `site/content/docs/operations/_index.md` | 62 |
| 持有者 | 指南 | `site/content/docs/operations/admin.md` | 62 |
| 持有者 | 指南 | `site/content/docs/operations/managed-core.md` | 121 |
| 持有者 | 指南 | `site/content/docs/operations/metadata.md` | 20, 25, 27 |
| 持有者 | 指南 | `site/content/docs/operations/recovery.md` | 5, 10, 20 |
| 持有者 | 指南 | `site/content/docs/operations/resilience.md` | 18 |
| 持有者 | 指南 | `site/content/docs/troubleshooting/control.md` | 17, 18, 23, 27 |
| 接管容量 | 指南 | `doc/shared/otel_metrics_zh.md` | 93 |
| 接管容量 | 指南 | `site/content/docs/monitoring/availability.md` | 75 |
| 接管核对 | 指南 | `site/content/docs/deployment/upgrade.md` | 33 |
| 接管核对 | 指南 | `site/content/docs/migration/_index.md` | 28 |
| 接管核对 | 指南 | `site/content/docs/migration/troubleshooting.md` | 24 |
| 接管核对 | 指南 | `site/content/docs/monitoring/grafana.md` | 168 |
| 接管核对 | 指南 | `site/content/docs/monitoring/history.md` | 98 |
| 接管核对 | 指南 | `site/content/docs/operations/_index.md` | 62 |
| 接管核对 | 指南 | `site/content/docs/operations/ha.md` | 46, 50 |
| 接管核对 | 指南 | `site/content/docs/operations/managed-core.md` | 271, 312 |
| 接管核对 | 指南 | `site/content/docs/operations/metadata.md` | 27 |
| 接管核对 | 指南 | `site/content/docs/operations/proxies.md` | 35 |
| 接管核对 | 指南 | `site/content/docs/operations/read-routing.md` | 41 |
| 接管核对 | 指南 | `site/content/docs/operations/recovery.md` | 3 |
| 接管核对 | 指南 | `site/content/docs/troubleshooting/routing.md` | 12 |
| 旧身份 | 指南 | `site/content/docs/operations/acl.md` | 54 |
| 旧身份 | 指南 | `site/content/docs/security/tls.md` | 53 |
| 确认 Master 身份 | 指南 | `doc/shared/otel_metrics_zh.md` | 95 |
| 确认 Master 身份 | 指南 | `site/content/docs/monitoring/grafana.md` | 153 |
| 禁写 | 指南 | `site/content/docs/operations/managed-core.md` | 237 |
| 禁写 | 指南 | `site/content/docs/troubleshooting/failover.md` | 16 |
| 管理写入 | 指南 | `site/content/docs/operations/managed-core.md` | 270 |
| 纳管 | 指南 | `site/content/docs/operations/_index.md` | 36 |
| 纳管 | 指南 | `site/content/docs/operations/admin.md` | 46 |
| 纳管 | 指南 | `site/content/docs/operations/ha.md` | 44 |
| 纳管 | 指南 | `site/content/docs/operations/managed-core.md` | 4, 66, 104, 147, 332 |
| 纳管 | 指南 | `site/content/docs/operations/pitr.md` | 23 |
| 纳管 | 指南 | `site/content/docs/operations/proxies.md` | 5, 20, 23 |
| 纳管 | 指南 | `site/content/docs/operations/proxy-qps.md` | 32 |
| 纳管 | 指南 | `site/content/docs/operations/rollout.md` | 33, 51 |
| 纳管 | 指南 | `site/content/docs/operations/server.md` | 14 |
| 资格 | 指南 | `site/content/docs/operations/ha.md` | 52 |
| 资格 | 指南 | `site/content/docs/operations/managed-core.md` | 256 |
| 退管 | 指南 | `site/content/docs/operations/managed-core.md` | 357, 359, 362, 363 |
| 退管 | 指南 | `site/content/docs/operations/metadata.md` | 18 |
| 选主版本 | 指南 | `doc/shared/otel_metrics_zh.md` | 159 |
| 选主版本 | 指南 | `site/content/docs/console/_index.md` | 29 |
| 选主版本 | 指南 | `site/content/docs/operations/admin.md` | 14 |
| 选主版本 | 指南 | `site/content/docs/operations/managed-core.md` | 257, 268, 270, 271, 283, 302, 320, 357 |
| 选主版本 | 指南 | `site/content/docs/operations/tasks.md` | 9, 12 |
| 选主版本 | 指南 | `site/content/docs/security/_index.md` | 28 |
| 选主版本 | 指南 | `site/content/docs/security/audit.md` | 7 |
| 部署代次 | 指南 | `site/content/docs/operations/managed-core.md` | 282 |
| 闭锁 | 指南 | `site/content/docs/operations/managed-core.md` | 237 |
| 闭锁 | 指南 | `site/content/docs/troubleshooting/failover.md` | 18 |
| 准入 | 告警 | `deploy/observability/rules.py` | 103 |
| 接管容量 | 告警 | `deploy/observability/rules.py` | 97 |
| 资格 | 告警 | `pkg/alert/guides.json` | 3 |
| 选主版本 | 告警 | `deploy/observability/rules.py` | 96 |
| 代次 | 代码 | `cmd/core/node.go` | 129 |
| 代次 | 代码 | `pkg/failover/fence.go` | 200, 225 |
| 代次 | 代码 | `pkg/failover/migration.go` | 47 |
| 代次 | 代码 | `pkg/models/master.go` | 49 |
| 代次 | 代码 | `pkg/proxy/backend_output.go` | 39 |
| 代次 | 代码 | `pkg/proxy/proxy.go` | 665 |
| 代次 | 代码 | `pkg/proxy/slot_dependencies.go` | 5 |
| 代次 | 代码 | `pkg/topom/config.go` | 135 |
| 元数据写入 | 代码 | `pkg/balance/plan.go` | 1 |
| 准入 | 代码 | `cmd/core/node.go` | 38 |
| 准入 | 代码 | `pkg/balance/plan.go` | 343 |
| 准入 | 代码 | `pkg/models/etcd/failover.go` | 131 |
| 准入 | 代码 | `pkg/models/failover.go` | 166 |
| 准入 | 代码 | `pkg/models/store.go` | 537 |
| 准入 | 代码 | `pkg/proxy/auth_bruteforce.go` | 132, 174 |
| 准入 | 代码 | `pkg/proxy/buffered_commands.go` | 8 |
| 准入 | 代码 | `pkg/proxy/connection_policy.go` | 111 |
| 准入 | 代码 | `pkg/proxy/cross_lcs.go` | 200 |
| 准入 | 代码 | `pkg/proxy/parameters.go` | 27 |
| 准入 | 代码 | `pkg/proxy/policy.go` | 194 |
| 准入 | 代码 | `pkg/proxy/reactor_client.go` | 196 |
| 准入 | 代码 | `pkg/proxy/session.go` | 220 |
| 准入 | 代码 | `pkg/proxy/shared_pipeline.go` | 22 |
| 准入 | 代码 | `pkg/proxy/split_pipeline.go` | 90 |
| 准入 | 代码 | `pkg/proxy/trace.go` | 268 |
| 准入 | 代码 | `pkg/proxy/traffic_keys.go` | 5 |
| 准入 | 代码 | `pkg/topom/health_report.go` | 163 |
| 准入 | 代码 | `pkg/topom/topom_action.go` | 21 |
| 准入 | 代码 | `pkg/topom/topom_admission.go` | 23 |
| 判据 | 代码 | `pkg/ops/report.go` | 41 |
| 启动身份 | 代码 | `pkg/failover/guard.go` | 14 |
| 启动身份 | 代码 | `pkg/models/etcd/failover.go` | 230 |
| 启动身份 | 代码 | `pkg/topom/failover_controller.go` | 340 |
| 复入 | 代码 | `pkg/failover/fence.go` | 200 |
| 复入 | 代码 | `pkg/models/etcd/failover.go` | 230 |
| 复入 | 代码 | `pkg/topom/lease_view.go` | 176 |
| 持有者 | 代码 | `pkg/models/etcd/election.go` | 28 |
| 接管核对 | 代码 | `pkg/proxy/rollout.go` | 37 |
| 控制面写 | 代码 | `cmd/core/work.go` | 61 |
| 控制面写 | 代码 | `cmd/core/work_http.go` | 181 |
| 确认 Master 身份 | 代码 | `pkg/topom/lease_view.go` | 296 |
| 签收 | 代码 | `pkg/models/etcd/term_store.go` | 373 |
| 签收 | 代码 | `pkg/topom/lease_view.go` | 164 |
| 纳管 | 代码 | `cmd/ha/main.go` | 474 |
| 纳管 | 代码 | `pkg/models/etcd/resources.go` | 162 |
| 纳管 | 代码 | `pkg/models/proxy.go` | 13 |
| 纳管 | 代码 | `pkg/topom/route_journal.go` | 120 |
| 纳管 | 代码 | `pkg/topom/topom_proxy.go` | 370 |
| 资格 | 代码 | `cmd/core/election.go` | 334 |
| 资格 | 代码 | `pkg/models/etcd/managed.go` | 217 |
| 资格 | 代码 | `pkg/models/etcd/term_store.go` | 158 |
| 资格 | 代码 | `pkg/ops/queue.go` | 396 |
| 资格 | 代码 | `pkg/proxy/cache_budget.go` | 140 |
| 资格 | 代码 | `pkg/proxy/mapper.go` | 161 |
| 资格 | 代码 | `pkg/proxy/master_route.go` | 282 |
| 资格 | 代码 | `pkg/proxy/session.go` | 976 |
| 资格 | 代码 | `pkg/topom/topom_stats.go` | 314 |
| 退管 | 代码 | `cmd/core/catalog.go` | 199 |
| 退管 | 代码 | `pkg/models/etcd/catalog.go` | 37 |
| 退管 | 代码 | `pkg/models/etcd/managed.go` | 168, 205 |
| 选主版本 | 代码 | `pkg/consoleauth/leadership.go` | 21 |
| 选主版本 | 代码 | `pkg/failover/fence.go` | 110 |
| 选主版本 | 代码 | `pkg/models/etcd/election.go` | 222 |
| 选主版本 | 代码 | `pkg/models/failover.go` | 159 |
| 选主版本 | 代码 | `pkg/ops/shared.go` | 37 |
| 选主版本 | 代码 | `pkg/ops/windows.go` | 89 |
| 选主版本 | 代码 | `pkg/proxy/control.go` | 19, 90 |
| 选主版本 | 代码 | `pkg/proxy/control_route.go` | 15 |
| 选主版本 | 代码 | `pkg/proxy/master_route.go` | 15 |
| 选主版本 | 代码 | `pkg/proxy/proxy_api.go` | 541 |
| 选主版本 | 代码 | `pkg/proxy/router.go` | 549 |
| 选主版本 | 代码 | `pkg/route/contract.go` | 15 |
| 选主版本 | 代码 | `pkg/topom/lease_view.go` | 164 |
| 部署代次 | 代码 | `pkg/consoleauth/proof.go` | 75 |
| 闭锁 | 代码 | `pkg/failover/fence.go` | 38 |
| 上次切换原因 | 文档 | `doc/managed_core_zh.md` | 209 |
| 代次 | 文档 | `doc/console_roles_zh.md` | 7 |
| 代次 | 文档 | `doc/managed_core_zh.md` | 38, 54, 106, 119, 122, 130, 138, 144, 186, 223, 224 |
| 代次 | 文档 | `doc/opentelemetry_zh.md` | 65 |
| 代次 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 352 |
| 代次 | 文档 | `doc/planned_failover_zh.md` | 3 |
| 代次 | 文档 | `doc/runtime_and_recovery_zh.md` | 16, 17, 20, 42, 54 |
| 元数据写入 | 文档 | `doc/opentelemetry_zh.md` | 65 |
| 准入 | 文档 | `doc/README.md` | 56, 57 |
| 准入 | 文档 | `doc/architecture_zh.md` | 18, 72, 104 |
| 准入 | 文档 | `doc/audit_zh.md` | 37 |
| 准入 | 文档 | `doc/backup_zh.md` | 112 |
| 准入 | 文档 | `doc/build_and_release_zh.md` | 7 |
| 准入 | 文档 | `doc/capability_boundaries_zh.md` | 101 |
| 准入 | 文档 | `doc/console_roles_zh.md` | 30 |
| 准入 | 文档 | `doc/managed_core_zh.md` | 31, 65, 69, 83, 100, 115, 132 |
| 准入 | 文档 | `doc/online_diagnostics_zh.md` | 83, 158 |
| 准入 | 文档 | `doc/operations_coverage_zh.md` | 13, 25, 28, 46, 47, 74 |
| 准入 | 文档 | `doc/parameters_zh.md` | 65 |
| 准入 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 29, 487, 537 |
| 准入 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 5, 15, 16 |
| 准入 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 286 |
| 准入 | 文档 | `doc/proxy_qps_rate_limit_zh.md` | 141, 145, 180 |
| 准入 | 文档 | `doc/proxy_stateful_zh.md` | 39 |
| 准入 | 文档 | `doc/read_routing_zh.md` | 32 |
| 准入 | 文档 | `doc/runtime_and_recovery_zh.md` | 26, 84, 101 |
| 准入 | 文档 | `doc/smart_balance_zh.md` | 43 |
| 准入 | 文档 | `doc/tls_zh.md` | 19, 64 |
| 准入 | 文档 | `doc/valkey9_codis_server_contract_zh.md` | 62, 129, 130, 169, 193, 211 |
| 准入 | 文档 | `doc/valkey9_implementation_record_zh.md` | 281, 308, 309, 341 |
| 准入 | 文档 | `doc/valkey_kibikv_server_zh.md` | 25, 28, 30, 36, 277, 296 |
| 准入 | 文档 | `site/README.md` | 15, 18 |
| 判据 | 文档 | `doc/README.md` | 20, 90 |
| 判据 | 文档 | `doc/data_migration_zh.md` | 213 |
| 判据 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 515 |
| 判据 | 文档 | `doc/opentelemetry_zh.md` | 63 |
| 判据 | 文档 | `doc/operations_coverage_zh.md` | 27, 95 |
| 判据 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 498, 506, 535, 537, 541, 592, 692 |
| 启动身份 | 文档 | `doc/managed_core_zh.md` | 22, 31, 33, 69, 130, 171 |
| 复入 | 文档 | `doc/managed_core_zh.md` | 107, 109, 124, 137, 145, 148 |
| 复入 | 文档 | `doc/planned_failover_zh.md` | 5 |
| 复入 | 文档 | `doc/runtime_and_recovery_zh.md` | 7 |
| 恢复门禁 | 文档 | `doc/architecture_zh.md` | 273 |
| 持有者 | 文档 | `doc/FAQ_zh.md` | 55 |
| 持有者 | 文档 | `doc/architecture_zh.md` | 269, 273 |
| 持有者 | 文档 | `doc/data_migration_zh.md` | 427 |
| 持有者 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 162 |
| 持有者 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 424, 433 |
| 持有者 | 文档 | `doc/kibikv_rename_migration_zh.md` | 88 |
| 持有者 | 文档 | `doc/managed_core_zh.md` | 21 |
| 持有者 | 文档 | `doc/online_diagnostics_zh.md` | 106 |
| 持有者 | 文档 | `doc/runtime_and_recovery_zh.md` | 60, 61, 82, 101 |
| 持有者 | 文档 | `doc/tasks_zh.md` | 42 |
| 持有者 | 文档 | `doc/tutorial_zh.md` | 253 |
| 接管核对 | 文档 | `doc/README.md` | 40 |
| 接管核对 | 文档 | `doc/architecture_zh.md` | 273 |
| 接管核对 | 文档 | `doc/capability_boundaries_zh.md` | 134 |
| 接管核对 | 文档 | `doc/console_roles_zh.md` | 36 |
| 接管核对 | 文档 | `doc/operations_coverage_zh.md` | 65 |
| 接管核对 | 文档 | `doc/runtime_and_recovery_zh.md` | 1, 5, 60 |
| 接管核对 | 文档 | `doc/tasks_zh.md` | 21 |
| 接管核对 | 文档 | `site/README.md` | 21 |
| 无权解除 | 文档 | `doc/managed_core_zh.md` | 122 |
| 旧身份 | 文档 | `doc/kibikv_acl_zh.md` | 219 |
| 旧身份 | 文档 | `doc/managed_core_zh.md` | 136 |
| 旧身份 | 文档 | `doc/opentelemetry_zh.md` | 63 |
| 确认 Master 身份 | 文档 | `doc/opentelemetry_zh.md` | 65 |
| 签收 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 5, 181, 196 |
| 签收 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 5, 15, 415, 427, 532, 534, 573, 576 |
| 签收 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 71, 74 |
| 签收 | 文档 | `doc/managed_core_zh.md` | 116, 130 |
| 管理写入 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 87, 88, 100 |
| 管理写入 | 文档 | `doc/tutorial_zh.md` | 253 |
| 纳管 | 文档 | `doc/README.md` | 63 |
| 纳管 | 文档 | `doc/architecture_zh.md` | 7, 104, 178 |
| 纳管 | 文档 | `doc/capability_boundaries_zh.md` | 7 |
| 纳管 | 文档 | `doc/console_operations_zh.md` | 5 |
| 纳管 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 68, 102, 128, 169, 193 |
| 纳管 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 402, 427, 526 |
| 纳管 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 24 |
| 纳管 | 文档 | `doc/kibikv_acl_zh.md` | 145 |
| 纳管 | 文档 | `doc/managed_core_zh.md` | 14, 26, 31, 34, 106, 195, 204, 215, 231 |
| 纳管 | 文档 | `doc/operations_coverage_zh.md` | 17, 44 |
| 纳管 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 106 |
| 纳管 | 文档 | `doc/proxy_mirror_design_zh.md` | 46 |
| 纳管 | 文档 | `doc/proxy_qps_rate_limit_zh.md` | 29, 134, 137 |
| 纳管 | 文档 | `doc/runtime_and_recovery_zh.md` | 70 |
| 纳管 | 文档 | `doc/tasks_zh.md` | 49, 60 |
| 纳管 | 文档 | `doc/tutorial_zh.md` | 155, 259, 267, 319 |
| 纳管 | 文档 | `site/README.md` | 14 |
| 纳管 | 文档 | `tools/kibikv-bench/README.md` | 75 |
| 资格 | 文档 | `doc/architecture_zh.md` | 7 |
| 资格 | 文档 | `doc/data_migration_zh.md` | 427 |
| 资格 | 文档 | `doc/managed_core_zh.md` | 55 |
| 资格 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 17, 48, 52 |
| 资格 | 文档 | `doc/runtime_and_recovery_zh.md` | 114 |
| 资格 | 文档 | `doc/smart_balance_zh.md` | 24 |
| 进入恢复 | 文档 | `doc/managed_core_zh.md` | 66 |
| 退管 | 文档 | `doc/capability_boundaries_zh.md` | 7 |
| 退管 | 文档 | `doc/console_roles_zh.md` | 11 |
| 退管 | 文档 | `doc/managed_core_zh.md` | 56, 111, 202, 204, 215 |
| 退管 | 文档 | `doc/runtime_and_recovery_zh.md` | 7, 9 |
| 退让 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 162 |
| 退让 | 文档 | `doc/tutorial_zh.md` | 327 |
| 选主版本 | 文档 | `cmd/console/assets/README.md` | 7 |
| 选主版本 | 文档 | `doc/architecture_zh.md` | 79 |
| 选主版本 | 文档 | `doc/console_operations_zh.md` | 5 |
| 选主版本 | 文档 | `doc/console_roles_zh.md` | 11 |
| 选主版本 | 文档 | `doc/managed_core_zh.md` | 46, 55, 60, 65, 69, 74, 82, 83, 107, 124, 143, 156, 160, 162, 170, 203, 215 |
| 部署代次 | 文档 | `doc/managed_core_zh.md` | 11, 172, 204 |
| 闭锁 | 文档 | `doc/managed_core_zh.md` | 116, 122, 137, 144, 148 |
| 隔离代次 | 文档 | `doc/managed_core_zh.md` | 107 |
| 隔离代次 | 文档 | `doc/runtime_and_recovery_zh.md` | 7 |
| 代次 | 其他 | `config/core.toml` | 99 |
| 代次 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 177 |
| 代次 | 测试 | `pkg/proxy/slot_dependencies_test.go` | 135 |
| 代次 | 测试 | `pkg/topom/master_election_test.go` | 10 |
| 准入 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 46, 77, 79 |
| 准入 | 测试 | `doc/validation/functional_regression_zh.md` | 447, 498, 630 |
| 准入 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 79, 177, 179 |
| 准入 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 149 |
| 准入 | 测试 | `doc/validation/realmachine_checklist_zh.md` | 23 |
| 准入 | 测试 | `doc/validation/script_coverage_zh.md` | 12, 16, 27, 45, 46, 73 |
| 准入 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 12, 34, 69 |
| 准入 | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 64 |
| 准入 | 测试 | `pkg/proxy/auth_bruteforce_test.go` | 425 |
| 准入 | 测试 | `pkg/proxy/buffered_commands_test.go` | 177 |
| 准入 | 测试 | `pkg/topom/migration_recovery_test.go` | 60, 76, 294 |
| 准入 | 测试 | `scripts/validation/README.md` | 177 |
| 准入 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1893, 1917 |
| 判据 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 113 |
| 判据 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 271, 330, 332, 521 |
| 判据 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 115 |
| 判据 | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 46 |
| 判据 | 测试 | `doc/validation/performance_10x_zh.md` | 5, 103, 121, 139, 172, 184, 194, 259, 260, 261, 412, 435, 527, 599, 603, 605, 621, 629, 640, 644, 651, 671, 681, 699, 721 |
| 判据 | 测试 | `doc/validation/script_coverage_zh.md` | 26 |
| 判据 | 测试 | `scripts/validation/README.md` | 232 |
| 启动身份 | 测试 | `doc/validation/script_coverage_zh.md` | 63 |
| 复入 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 177 |
| 持有者 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 57, 67 |
| 持有者 | 测试 | `doc/validation/functional_regression_zh.md` | 524, 557, 636 |
| 持有者 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 223, 338 |
| 接管核对 | 测试 | `doc/validation/functional_regression_zh.md` | 374, 778 |
| 接管核对 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 79 |
| 接管核对 | 测试 | `doc/validation/script_coverage_zh.md` | 3, 64 |
| 接管核对 | 测试 | `scripts/validation/README.md` | 175 |
| 接管证据 | 测试 | `doc/validation/functional_regression_zh.md` | 778 |
| 签收 | 测试 | `doc/validation/README.md` | 11 |
| 签收 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 7, 131 |
| 签收 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 3, 179 |
| 签收 | 测试 | `doc/validation/realmachine_checklist_zh.md` | 11, 30, 54, 149 |
| 纳管 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 35, 109 |
| 纳管 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 206, 253 |
| 纳管 | 测试 | `doc/validation/script_coverage_zh.md` | 43, 46 |
| 纳管 | 测试 | `pkg/topom/ha_shutdown_test.go` | 190 |
| 纳管 | 测试 | `scripts/validation/vlib.py` | 1604 |
| 退管 | 测试 | `cmd/core/catalog_test.go` | 58 |
| 选主版本 | 测试 | `cmd/console/testdata/managed-console.cjs` | 42, 52, 74 |
| 选主版本 | 测试 | `cmd/core/election_integration_test.go` | 290 |
| 闭锁 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 177 |

### 任务与恢复

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| 任务窗口 | Console | `cmd/console/assets/core-ha.js` | 66 |
| 切流 | Console | `cmd/console/assets/change-record.js` | 28, 30 |
| 切流 | Console | `cmd/console/assets/data-migration.js` | 151, 152, 962 |
| 切流 | Console | `cmd/console/assets/migration-check.js` | 177 |
| 切流 | Console | `cmd/console/assets/mock-api.js` | 2845 |
| 取证 | Console | `cmd/console/assets/tls.js` | 11 |
| 已核对并归档 | Console | `cmd/console/assets/tasks.js` | 151 |
| 已隔离原 | Console | `cmd/console/assets/core-ha.js` | 140 |
| 已隔离原 | Console | `cmd/console/assets/tasks.js` | 138 |
| 待核对操作 | Console | `cmd/console/assets/core-ha.js` | 69 |
| 待核对窗口 | Console | `cmd/console/assets/core-ha.js` | 69 |
| 恢复入口 | Console | `cmd/console/assets/tasks.js` | 58 |
| 执行窗口 | Console | `cmd/console/assets/migration-pace.js` | 64 |
| 执行窗口 | Console | `cmd/console/assets/tasks.js` | 97, 98, 100 |
| 接流 | Console | `cmd/console/assets/change-record.js` | 21 |
| 摘流 | Console | `cmd/console/assets/guides.js` | 16 |
| 摘流 | Console | `cmd/console/assets/tasks.js` | 46, 58, 218 |
| 未发送窗口 | Console | `cmd/console/assets/tasks.js` | 110, 140 |
| 核对并归档 | Console | `cmd/console/assets/tasks.js` | 109 |
| 窗口版本 | Console | `cmd/console/assets/tasks.js` | 139 |
| 终态 | Console | `cmd/console/assets/backups.js` | 129 |
| 终态 | Console | `cmd/console/assets/data-migration.js` | 791, 2013, 2031, 2036 |
| 终态 | Console | `cmd/console/assets/pitr.js` | 402, 1081, 1097, 1102 |
| 结果不明 | Console | `cmd/console/assets/tasks.js` | 20, 65 |
| 结果未知 | Console | `cmd/console/assets/acl.js` | 876 |
| 结果未知 | Console | `cmd/console/assets/alerts.js` | 113 |
| 结果未知 | Console | `cmd/console/assets/backups.js` | 137, 182, 220 |
| 结果未知 | Console | `cmd/console/assets/function-libraries.js` | 60 |
| 结果未知 | Console | `cmd/console/assets/guides.js` | 36 |
| 结果未知 | Console | `cmd/console/assets/monitor-status.js` | 68 |
| 结果未知 | Console | `cmd/console/assets/qps-limit.js` | 379 |
| 结果未知 | Console | `cmd/console/assets/sessions.js` | 150 |
| 结果未知 | Console | `cmd/console/assets/valkey-parameters.js` | 65 |
| 认领 | Console | `cmd/console/assets/alerts.js` | 45, 46, 114 |
| 认领 | Console | `cmd/console/assets/guides.js` | 14 |
| 非终态 | Console | `cmd/console/assets/change-record.js` | 63 |
| 非终态 | Console | `cmd/console/assets/data-migration.js` | 41, 789, 2002 |
| 非终态 | Console | `cmd/console/assets/pitr.js` | 32, 400, 435, 1069 |
| 非终态 | Console | `cmd/console/assets/slots.js` | 377, 896, 1183 |
| 任务窗口 | 指南 | `site/content/docs/operations/managed-core.md` | 271 |
| 共享窗口 | 指南 | `doc/shared/otel_metrics_zh.md` | 89 |
| 共享窗口 | 指南 | `site/content/docs/operations/managed-core.md` | 310, 314 |
| 切流 | 指南 | `site/content/docs/deployment/upgrade.md` | 7 |
| 切流 | 指南 | `site/content/docs/migration/_index.md` | 4, 21 |
| 切流 | 指南 | `site/content/docs/migration/cutover.md` | 24, 26 |
| 切流 | 指南 | `site/content/docs/migration/rdb.md` | 13 |
| 切流 | 指南 | `site/content/docs/migration/tuning.md` | 23 |
| 切流 | 指南 | `site/content/docs/operations/backup.md` | 81 |
| 切流 | 指南 | `site/content/docs/operations/metadata.md` | 51 |
| 切流 | 指南 | `site/content/docs/operations/resilience.md` | 21 |
| 切流 | 指南 | `site/content/docs/quick-start/console.md` | 32 |
| 恢复入口 | 指南 | `site/content/docs/operations/rollout.md` | 33 |
| 执行窗口 | 指南 | `site/content/docs/operations/migration-pace.md` | 14 |
| 执行窗口 | 指南 | `site/content/docs/operations/recovery.md` | 8 |
| 执行窗口 | 指南 | `site/content/docs/operations/tasks.md` | 11, 12 |
| 执行窗口 | 指南 | `site/content/docs/troubleshooting/control.md` | 7 |
| 执行者 | 指南 | `site/content/docs/operations/managed-core.md` | 314 |
| 排空号 | 指南 | `site/content/docs/operations/managed-core.md` | 329, 361 |
| 排空号 | 指南 | `site/content/docs/operations/metadata.md` | 18 |
| 接流 | 指南 | `site/content/docs/console/records.md` | 23 |
| 接流 | 指南 | `site/content/docs/deployment/plans.md` | 37 |
| 接流 | 指南 | `site/content/docs/operations/recovery.md` | 27 |
| 摘流 | 指南 | `site/content/docs/deployment/upgrade.md` | 28 |
| 摘流 | 指南 | `site/content/docs/operations/_index.md` | 36 |
| 摘流 | 指南 | `site/content/docs/operations/admin.md` | 56 |
| 摘流 | 指南 | `site/content/docs/operations/discovery.md` | 26 |
| 摘流 | 指南 | `site/content/docs/operations/ha.md` | 82 |
| 摘流 | 指南 | `site/content/docs/operations/proxies.md` | 44 |
| 摘流 | 指南 | `site/content/docs/operations/proxy-tuning.md` | 31, 47 |
| 摘流 | 指南 | `site/content/docs/operations/read-routing.md` | 38 |
| 摘流 | 指南 | `site/content/docs/operations/rollout.md` | 4, 31, 40 |
| 摘流 | 指南 | `site/content/docs/reference/commands.md` | 27 |
| 摘流 | 指南 | `site/content/docs/troubleshooting/control.md` | 19 |
| 旧执行 | 指南 | `site/content/docs/operations/managed-core.md` | 147, 203, 328, 362 |
| 旧执行 | 指南 | `site/content/docs/operations/tasks.md` | 13 |
| 旧窗口 | 指南 | `site/content/docs/operations/managed-core.md` | 308 |
| 未决 | 指南 | `site/content/docs/monitoring/availability.md` | 73 |
| 未决 | 指南 | `site/content/docs/operations/managed-core.md` | 136, 147, 256, 320, 328, 354 |
| 未决 | 指南 | `site/content/docs/operations/slots.md` | 8 |
| 未决 | 指南 | `site/content/docs/troubleshooting/control.md` | 13 |
| 未知窗口 | 指南 | `site/content/docs/operations/managed-core.md` | 324 |
| 核对并归档 | 指南 | `site/content/docs/operations/tasks.md` | 13 |
| 核清 | 指南 | `site/content/docs/operations/managed-core.md` | 282, 314 |
| 窗口版本 | 指南 | `site/content/docs/operations/managed-core.md` | 302 |
| 终态 | 指南 | `doc/shared/migration_api_zh.md` | 6, 11, 12 |
| 终态 | 指南 | `doc/shared/otel_metrics_zh.md` | 88 |
| 终态 | 指南 | `site/content/docs/migration/_index.md` | 27, 28 |
| 终态 | 指南 | `site/content/docs/operations/pitr.md` | 39 |
| 终态 | 指南 | `site/content/docs/reference/defaults.md` | 21 |
| 结果不明 | 指南 | `site/content/docs/operations/ha.md` | 50, 83 |
| 结果不明 | 指南 | `site/content/docs/operations/managed-core.md` | 270 |
| 结果不明 | 指南 | `site/content/docs/operations/migration-pace.md` | 28 |
| 结果不明 | 指南 | `site/content/docs/operations/tasks.md` | 43 |
| 结果不明 | 指南 | `site/content/docs/reference/agent.md` | 19 |
| 结果未知 | 指南 | `doc/shared/otel_metrics_zh.md` | 84, 90, 100, 121, 354 |
| 结果未知 | 指南 | `site/content/docs/monitoring/alerts.md` | 7, 49 |
| 结果未知 | 指南 | `site/content/docs/monitoring/grafana.md` | 100, 165 |
| 结果未知 | 指南 | `site/content/docs/operations/admin.md` | 14 |
| 结果未知 | 指南 | `site/content/docs/operations/backup.md` | 20 |
| 结果未知 | 指南 | `site/content/docs/operations/managed-core.md` | 264, 305 |
| 结果未知 | 指南 | `site/content/docs/operations/metadata.md` | 26 |
| 结果未知 | 指南 | `site/content/docs/operations/recovery.md` | 55 |
| 结果未知 | 指南 | `site/content/docs/operations/resilience.md` | 38 |
| 结果未知 | 指南 | `site/content/docs/operations/rollout.md` | 47 |
| 结果未知 | 指南 | `site/content/docs/operations/slots.md` | 40 |
| 结果未知 | 指南 | `site/content/docs/operations/tasks.md` | 13 |
| 结果未知 | 指南 | `site/content/docs/troubleshooting/_index.md` | 8, 18 |
| 结果未知 | 指南 | `site/content/docs/troubleshooting/control.md` | 2, 23 |
| 认领 | 指南 | `site/content/docs/monitoring/alerts.md` | 4, 43, 49 |
| 认领 | 指南 | `site/content/docs/monitoring/availability.md` | 82 |
| 重投 | 指南 | `site/content/docs/operations/tasks.md` | 39 |
| 非终态 | 指南 | `doc/shared/migration_api_zh.md` | 12 |
| 非终态 | 指南 | `doc/shared/otel_metrics_zh.md` | 462, 491 |
| 非终态 | 指南 | `site/content/docs/console/records.md` | 21 |
| 非终态 | 指南 | `site/content/docs/reference/defaults.md` | 21 |
| 切流 | 告警 | `pkg/alert/guides.json` | 20, 22 |
| 执行窗口 | 告警 | `deploy/observability/rules.py` | 101 |
| 未决 | 告警 | `deploy/observability/dashboards.py` | 320, 321 |
| 未决 | 告警 | `deploy/observability/rules.py` | 100, 108 |
| 结果未知 | 告警 | `deploy/observability/rules.py` | 101 |
| 结果未知 | 告警 | `pkg/alert/guides.json` | 32 |
| 切流 | 代码 | `pkg/shake/reader/resume.go` | 42 |
| 切流 | 代码 | `pkg/shake/reader/sync_standalone_reader.go` | 824 |
| 切流 | 代码 | `pkg/topom/operation_workers.go` | 11 |
| 切流 | 代码 | `pkg/topom/topom_data_migration.go` | 1386 |
| 取证 | 代码 | `pkg/topom/failover_controller.go` | 215 |
| 取证 | 代码 | `pkg/topom/ha_candidate.go` | 12 |
| 恢复入口 | 代码 | `pkg/topom/rollout.go` | 41, 154, 156, 158 |
| 执行者 | 代码 | `pkg/backup/restore.go` | 88 |
| 执行者 | 代码 | `pkg/failover/fence.go` | 200 |
| 执行者 | 代码 | `pkg/models/etcd/failover.go` | 34 |
| 执行者 | 代码 | `pkg/models/etcd/managed.go` | 162, 183 |
| 排空号 | 代码 | `pkg/models/etcd/election.go` | 28 |
| 接流 | 代码 | `cmd/admin/cluster_plan.go` | 361 |
| 摘流 | 代码 | `pkg/proxy/rollout.go` | 98 |
| 摘流 | 代码 | `pkg/topom/rollout.go` | 40, 41, 124, 135, 137, 139, 142 |
| 旧窗口 | 代码 | `pkg/ops/import.go` | 86 |
| 未决 | 代码 | `pkg/models/etcd/managed.go` | 162 |
| 未决 | 代码 | `pkg/ops/shared.go` | 290 |
| 未决 | 代码 | `pkg/proxy/master_route.go` | 86 |
| 未收敛 | 代码 | `pkg/route/journal.go` | 14 |
| 核对并归档 | 代码 | `pkg/ops/queue.go` | 321 |
| 终态 | 代码 | `pkg/models/etcd/term_store.go` | 158, 417 |
| 终态 | 代码 | `pkg/models/etcd/work.go` | 116 |
| 终态 | 代码 | `pkg/ops/queue.go` | 440 |
| 终态 | 代码 | `pkg/ops/shared.go` | 290 |
| 终态 | 代码 | `pkg/shake/reader/sync_standalone_reader.go` | 819 |
| 终态 | 代码 | `pkg/topom/topom_data_migration.go` | 1354 |
| 终态 | 代码 | `pkg/topom/topom_group.go` | 902 |
| 结果不明 | 代码 | `pkg/models/etcd/resources.go` | 144 |
| 结果不明 | 代码 | `pkg/ops/evidence.go` | 106 |
| 结果未知 | 代码 | `pkg/models/etcd/client.go` | 685 |
| 结果未知 | 代码 | `pkg/models/etcd/failover.go` | 132 |
| 结果未知 | 代码 | `pkg/models/group.go` | 22 |
| 结果未知 | 代码 | `pkg/ops/windows.go` | 59 |
| 结果未知 | 代码 | `pkg/proxy/transaction.go` | 337 |
| 结果未知 | 代码 | `pkg/topom/engine_nodes.go` | 85 |
| 结果未知 | 代码 | `pkg/topom/route_journal.go` | 70 |
| 认领 | 代码 | `cmd/core/local_scope.go` | 15 |
| 认领 | 代码 | `pkg/models/etcd/failover.go` | 231 |
| 非终态 | 代码 | `pkg/ops/evidence.go` | 106 |
| 任务窗口 | 文档 | `doc/runtime_and_recovery_zh.md` | 3 |
| 共享窗口 | 文档 | `doc/managed_core_zh.md` | 171 |
| 切流 | 文档 | `doc/FAQ_zh.md` | 47 |
| 切流 | 文档 | `doc/data_migration_zh.md` | 96, 413, 423, 444, 450, 494 |
| 切流 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 43 |
| 切流 | 文档 | `doc/pitr_flashback_zh.md` | 50 |
| 取证 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 253 |
| 恢复入口 | 文档 | `doc/tasks_zh.md` | 13, 50, 59, 60 |
| 执行窗口 | 文档 | `cmd/console/assets/README.md` | 7 |
| 执行窗口 | 文档 | `doc/managed_core_zh.md` | 75 |
| 执行者 | 文档 | `doc/planned_failover_zh.md` | 5 |
| 执行者 | 文档 | `doc/valkey_kibikv_server_zh.md` | 5 |
| 排空号 | 文档 | `doc/managed_core_zh.md` | 56 |
| 接流 | 文档 | `doc/cluster_plans_zh.md` | 8 |
| 接流 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 319, 320 |
| 接流 | 文档 | `doc/tasks_zh.md` | 54 |
| 摘流 | 文档 | `doc/FAQ_zh.md` | 76 |
| 摘流 | 文档 | `doc/kibikv_rename_migration_zh.md` | 90, 94 |
| 摘流 | 文档 | `doc/tasks_zh.md` | 13, 41, 47, 58, 59, 64 |
| 旧执行 | 文档 | `doc/managed_core_zh.md` | 54, 174 |
| 旧执行 | 文档 | `doc/runtime_and_recovery_zh.md` | 18, 44 |
| 旧窗口 | 文档 | `doc/managed_core_zh.md` | 176, 191 |
| 未决 | 文档 | `doc/documentation_review_zh.md` | 215 |
| 未决 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 15 |
| 未决 | 文档 | `doc/managed_core_zh.md` | 60, 106, 130, 164, 173 |
| 未决 | 文档 | `doc/opentelemetry_zh.md` | 63 |
| 未决 | 文档 | `doc/runtime_and_recovery_zh.md` | 9 |
| 未收敛 | 文档 | `doc/runtime_and_recovery_zh.md` | 63 |
| 窗口版本 | 文档 | `doc/managed_core_zh.md` | 171, 211, 215 |
| 终态 | 文档 | `cmd/console/assets/README.md` | 71 |
| 终态 | 文档 | `doc/alerts_zh.md` | 3 |
| 终态 | 文档 | `doc/architecture_zh.md` | 106 |
| 终态 | 文档 | `doc/backup_zh.md` | 99 |
| 终态 | 文档 | `doc/data_migration_zh.md` | 48, 49, 175, 280, 282, 299, 311, 392, 442, 446, 459, 463, 562 |
| 终态 | 文档 | `doc/managed_core_zh.md` | 75, 163, 173 |
| 终态 | 文档 | `doc/pitr_flashback_zh.md` | 82, 109, 122, 133, 134 |
| 终态 | 文档 | `doc/tasks_zh.md` | 27 |
| 结果不明 | 文档 | `doc/capability_boundaries_zh.md` | 29 |
| 结果不明 | 文档 | `doc/managed_core_zh.md` | 32 |
| 结果不明 | 文档 | `doc/smart_balance_zh.md` | 44 |
| 结果不明 | 文档 | `doc/tasks_zh.md` | 26 |
| 结果未知 | 文档 | `doc/FAQ_zh.md` | 66 |
| 结果未知 | 文档 | `doc/alerts_zh.md` | 3, 58 |
| 结果未知 | 文档 | `doc/architecture_zh.md` | 262 |
| 结果未知 | 文档 | `doc/capability_boundaries_zh.md` | 13 |
| 结果未知 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 79, 87, 191 |
| 结果未知 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 326, 383, 401, 425, 512, 571 |
| 结果未知 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 22, 45, 69 |
| 结果未知 | 文档 | `doc/managed_core_zh.md` | 54, 85, 162 |
| 结果未知 | 文档 | `doc/online_diagnostics_zh.md` | 116 |
| 结果未知 | 文档 | `doc/proxy_stateful_zh.md` | 87, 106 |
| 结果未知 | 文档 | `doc/tutorial_zh.md` | 253, 293 |
| 认领 | 文档 | `doc/alerts_zh.md` | 5, 16, 70, 74 |
| 认领 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 161 |
| 认领 | 文档 | `doc/managed_core_zh.md` | 124 |
| 认领 | 文档 | `doc/tutorial_zh.md` | 323 |
| 重投 | 文档 | `doc/managed_core_zh.md` | 162 |
| 非终态 | 文档 | `doc/architecture_zh.md` | 86, 87, 168 |
| 非终态 | 文档 | `doc/data_migration_zh.md` | 49, 173, 296, 312, 364, 392, 463, 508 |
| 非终态 | 文档 | `doc/pitr_flashback_zh.md` | 62, 134 |
| 取证 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 29 |
| 取证 | 测试 | `doc/validation/functional_regression_zh.md` | 484 |
| 取证 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 130, 144, 154, 164, 340 |
| 取证 | 测试 | `doc/validation/proxy_mirror_zh.md` | 7 |
| 已核对并归档 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1222 |
| 恢复入口 | 测试 | `doc/validation/functional_regression_zh.md` | 637 |
| 执行窗口 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1320 |
| 执行者 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 144, 165, 480 |
| 接流 | 测试 | `scripts/validation/proxy/run_proxy_functions.py` | 406 |
| 摘流 | 测试 | `doc/validation/README.md` | 19 |
| 摘流 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 79, 185 |
| 摘流 | 测试 | `doc/validation/functional_regression_zh.md` | 368, 376 |
| 摘流 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 93 |
| 摘流 | 测试 | `doc/validation/script_coverage_zh.md` | 63, 94 |
| 摘流 | 测试 | `pkg/topom/rollout_test.go` | 247 |
| 摘流 | 测试 | `scripts/validation/operations/console.py` | 147 |
| 未决 | 测试 | `cmd/admin/admin_batch_test.go` | 627, 641 |
| 未收敛 | 测试 | `doc/validation/functional_regression_zh.md` | 473 |
| 未收敛 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 271 |
| 未收敛 | 测试 | `pkg/proxy/master_route_test.go` | 92 |
| 未收敛 | 测试 | `pkg/topom/sync_recovery_test.go` | 84, 158 |
| 窗口版本 | 测试 | `cmd/console/testdata/managed-console.cjs` | 42 |
| 终态 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 121 |
| 终态 | 测试 | `doc/validation/functional_regression_zh.md` | 89, 170, 182, 196, 204, 316, 653 |
| 终态 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 139 |
| 终态 | 测试 | `doc/validation/script_coverage_zh.md` | 78 |
| 终态 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 62 |
| 终态 | 测试 | `pkg/topom/operation_ledger_test.go` | 123 |
| 终态 | 测试 | `pkg/topom/sync_recovery_test.go` | 140, 143, 173 |
| 终态 | 测试 | `scripts/validation/README.md` | 79 |
| 终态 | 测试 | `scripts/validation/browser/README.md` | 213, 266 |
| 终态 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 304 |
| 终态 | 测试 | `scripts/validation/migration/run_migration.py` | 377 |
| 终态 | 测试 | `scripts/validation/operations/outbound.py` | 176 |
| 结果不明 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 234 |
| 结果不明 | 测试 | `pkg/topom/migration_recovery_test.go` | 111 |
| 结果不明 | 测试 | `pkg/topom/topom_pitr_test.go` | 863, 864 |
| 结果未知 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 110 |
| 结果未知 | 测试 | `doc/validation/functional_regression_zh.md` | 646 |
| 结果未知 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 207, 342, 389 |
| 结果未知 | 测试 | `pkg/topom/ha_shutdown_test.go` | 114 |
| 认领 | 测试 | `doc/validation/script_coverage_zh.md` | 89 |
| 认领 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 870, 871 |
| 认领 | 测试 | `scripts/validation/env/setup_cluster.py` | 563 |
| 认领 | 测试 | `scripts/validation/operations/monitoring.py` | 85 |
| 认领 | 测试 | `scripts/validation/suite/run_suite.py` | 433, 897 |

### 告警与监控

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| 回执 | Console | `cmd/console/assets/backups.js` | 128, 130, 182 |
| 回执 | Console | `cmd/console/assets/change-record.js` | 10, 17, 46, 78 |
| 回执 | Console | `cmd/console/assets/function-libraries.js` | 102 |
| 回执 | Console | `cmd/console/assets/guides.js` | 21 |
| 回执 | Console | `cmd/console/assets/pitr.js` | 171 |
| 回执 | Console | `cmd/console/assets/policies.js` | 184, 191, 231 |
| 回执 | Console | `cmd/console/assets/resource-detail.js` | 823, 847 |
| 在途请求 | Console | `cmd/console/assets/backups.js` | 55, 243 |
| 在途请求 | Console | `cmd/console/assets/tasks.js` | 49 |
| 复核 | Console | `cmd/console/assets/change-record.js` | 8, 23, 29, 36, 81 |
| 复核 | Console | `cmd/console/assets/core-ha.js` | 98 |
| 复核 | Console | `cmd/console/assets/guides.js` | 29 |
| 复核 | Console | `cmd/console/assets/migration-check.js` | 4, 75, 150, 188 |
| 复核 | Console | `cmd/console/assets/mock-api.js` | 844 |
| 复核 | Console | `cmd/console/assets/resource-detail.js` | 122 |
| 复核 | Console | `cmd/console/assets/slot-inspection.js` | 103 |
| 新鲜 | Console | `cmd/console/assets/backups.js` | 94, 189 |
| 新鲜 | Console | `cmd/console/assets/mock-api.js` | 2384 |
| 水位 | Console | `cmd/console/assets/change-record.js` | 30, 31 |
| 缺测 | Console | `cmd/console/assets/alerts.js` | 45, 47, 80, 114 |
| 缺测 | Console | `cmd/console/assets/capacity.js` | 38 |
| 缺测 | Console | `cmd/console/assets/guides.js` | 13, 14 |
| 缺测 | Console | `cmd/console/assets/history.js` | 47 |
| 缺测 | Console | `cmd/console/assets/mock-api.js` | 2846 |
| 缺测 | Console | `cmd/console/assets/monitor-status.js` | 33, 54 |
| 缺测 | Console | `cmd/console/assets/ui.js` | 779, 790 |
| 缺测 | Console | `cmd/console/assets/valkey-parameters.js` | 105 |
| 证据 | Console | `cmd/console/assets/backups.js` | 28, 29, 30, 182 |
| 证据 | Console | `cmd/console/assets/core-ha.js` | 29, 83 |
| 证据 | Console | `cmd/console/assets/guides.js` | 33 |
| 证据 | Console | `cmd/console/assets/health-report.js` | 72 |
| 启动时长 | 指南 | `doc/shared/otel_metrics_zh.md` | 33 |
| 启动时长 | 指南 | `site/content/docs/monitoring/grafana.md` | 208, 210 |
| 回执 | 指南 | `doc/shared/otel_metrics_zh.md` | 83, 132, 133, 134, 150 |
| 回执 | 指南 | `site/content/docs/console/records.md` | 4, 13, 22 |
| 回执 | 指南 | `site/content/docs/deployment/plans.md` | 37 |
| 回执 | 指南 | `site/content/docs/deployment/upgrade.md` | 30, 33, 40 |
| 回执 | 指南 | `site/content/docs/monitoring/grafana.md` | 159, 166, 168, 182, 190 |
| 回执 | 指南 | `site/content/docs/monitoring/history.md` | 88, 92 |
| 回执 | 指南 | `site/content/docs/monitoring/metrics.md` | 31, 32 |
| 回执 | 指南 | `site/content/docs/operations/_index.md` | 62 |
| 回执 | 指南 | `site/content/docs/operations/auto-cache.md` | 25 |
| 回执 | 指南 | `site/content/docs/operations/backup.md` | 16, 29 |
| 回执 | 指南 | `site/content/docs/operations/groups.md` | 30 |
| 回执 | 指南 | `site/content/docs/operations/ha.md` | 16, 44, 48 |
| 回执 | 指南 | `site/content/docs/operations/ip-access.md` | 14 |
| 回执 | 指南 | `site/content/docs/operations/managed-core.md` | 148, 256, 302, 312, 320 |
| 回执 | 指南 | `site/content/docs/operations/parameters.md` | 26, 37, 47 |
| 回执 | 指南 | `site/content/docs/operations/policies.md` | 26, 30 |
| 回执 | 指南 | `site/content/docs/operations/proxies.md` | 31 |
| 回执 | 指南 | `site/content/docs/operations/rate-limit.md` | 16 |
| 回执 | 指南 | `site/content/docs/operations/read-routing.md` | 13 |
| 回执 | 指南 | `site/content/docs/operations/recovery.md` | 5, 37 |
| 回执 | 指南 | `site/content/docs/operations/s3.md` | 25 |
| 回执 | 指南 | `site/content/docs/operations/tasks.md` | 13, 43 |
| 回执 | 指南 | `site/content/docs/reference/agent.md` | 19 |
| 回执 | 指南 | `site/content/docs/reference/defaults.md` | 15 |
| 回执 | 指南 | `site/content/docs/reference/versions.md` | 18 |
| 回执 | 指南 | `site/content/docs/security/tls.md` | 52 |
| 回执 | 指南 | `site/content/docs/troubleshooting/_index.md` | 17 |
| 回执 | 指南 | `site/content/docs/troubleshooting/access.md` | 17 |
| 回执 | 指南 | `site/content/docs/troubleshooting/control.md` | 7, 19 |
| 回执 | 指南 | `site/content/docs/troubleshooting/failover.md` | 4, 7, 17, 24 |
| 回执 | 指南 | `site/content/docs/troubleshooting/routing.md` | 21 |
| 在途请求 | 指南 | `site/content/docs/operations/backup.md` | 27 |
| 在途请求 | 指南 | `site/content/docs/operations/migration-pace.md` | 22 |
| 复探 | 指南 | `doc/shared/otel_metrics_zh.md` | 148 |
| 复探 | 指南 | `site/content/docs/monitoring/grafana.md` | 180 |
| 复探 | 指南 | `site/content/docs/monitoring/history.md` | 86 |
| 复探 | 指南 | `site/content/docs/operations/ha.md` | 36, 38 |
| 复探 | 指南 | `site/content/docs/operations/managed-core.md` | 233 |
| 复核 | 指南 | `doc/shared/otel_metrics_zh.md` | 157, 160 |
| 复核 | 指南 | `site/content/docs/console/records.md` | 28 |
| 复核 | 指南 | `site/content/docs/deployment/plans.md` | 36 |
| 复核 | 指南 | `site/content/docs/migration/_index.md` | 27 |
| 复核 | 指南 | `site/content/docs/migration/api.md` | 17 |
| 复核 | 指南 | `site/content/docs/migration/kibikv.md` | 31 |
| 复核 | 指南 | `site/content/docs/migration/tuning.md` | 25 |
| 复核 | 指南 | `site/content/docs/monitoring/availability.md` | 22 |
| 复核 | 指南 | `site/content/docs/monitoring/grafana.md` | 190, 192, 202 |
| 复核 | 指南 | `site/content/docs/monitoring/health.md` | 13 |
| 复核 | 指南 | `site/content/docs/monitoring/history.md` | 90, 92 |
| 复核 | 指南 | `site/content/docs/monitoring/latency.md` | 25 |
| 复核 | 指南 | `site/content/docs/monitoring/metrics.md` | 32 |
| 复核 | 指南 | `site/content/docs/operations/acl.md` | 38 |
| 复核 | 指南 | `site/content/docs/operations/backup.md` | 100, 101 |
| 复核 | 指南 | `site/content/docs/operations/ha.md` | 60, 76, 78 |
| 复核 | 指南 | `site/content/docs/operations/ip-access.md` | 20 |
| 复核 | 指南 | `site/content/docs/operations/managed-core.md` | 136, 139 |
| 复核 | 指南 | `site/content/docs/operations/migration-pace.md` | 26 |
| 复核 | 指南 | `site/content/docs/operations/pitr.md` | 4 |
| 复核 | 指南 | `site/content/docs/operations/proxy-tuning.md` | 20 |
| 复核 | 指南 | `site/content/docs/operations/resilience.md` | 18, 53 |
| 复核 | 指南 | `site/content/docs/operations/scale.md` | 29 |
| 复核 | 指南 | `site/content/docs/reference/commands.md` | 4, 23 |
| 复核 | 指南 | `site/content/docs/security/audit.md` | 31 |
| 复核 | 指南 | `site/content/docs/security/tls.md` | 28, 52 |
| 复核 | 指南 | `site/content/docs/troubleshooting/control.md` | 23 |
| 复核 | 指南 | `site/content/docs/troubleshooting/failover.md` | 28 |
| 复核 | 指南 | `site/content/docs/troubleshooting/migration.md` | 13 |
| 执行端 | 指南 | `doc/shared/otel_metrics_zh.md` | 85 |
| 探活 | 指南 | `doc/shared/proxy_commands_zh.md` | 26 |
| 探活 | 指南 | `site/content/docs/operations/discovery.md` | 26 |
| 探活 | 指南 | `site/content/docs/operations/ip-access.md` | 11, 13 |
| 探活 | 指南 | `site/content/docs/security/_index.md` | 58 |
| 探活 | 指南 | `site/content/docs/security/tls.md` | 11, 12 |
| 新鲜 | 指南 | `doc/shared/otel_metrics_zh.md` | 143, 277, 280 |
| 新鲜 | 指南 | `site/content/docs/migration/cutover.md` | 15 |
| 新鲜 | 指南 | `site/content/docs/monitoring/availability.md` | 86 |
| 新鲜 | 指南 | `site/content/docs/monitoring/coverage.md` | 9, 22 |
| 新鲜 | 指南 | `site/content/docs/monitoring/grafana.md` | 172 |
| 新鲜 | 指南 | `site/content/docs/operations/balance.md` | 25 |
| 新鲜 | 指南 | `site/content/docs/operations/managed-core.md` | 308 |
| 新鲜 | 指南 | `site/content/docs/operations/read-routing.md` | 12, 43 |
| 未确认升主 | 指南 | `doc/shared/otel_metrics_zh.md` | 84 |
| 样本年龄 | 指南 | `doc/shared/otel_metrics_zh.md` | 81 |
| 核实实际角色 | 指南 | `site/content/docs/operations/resilience.md` | 20 |
| 水位 | 指南 | `doc/shared/otel_metrics_zh.md` | 262 |
| 水位 | 指南 | `site/content/docs/monitoring/sessions.md` | 21 |
| 水位 | 指南 | `site/content/docs/operations/proxy-tuning.md` | 37, 41 |
| 水位 | 指南 | `site/content/docs/operations/resilience.md` | 38, 52 |
| 缺样 | 指南 | `site/content/docs/operations/ha.md` | 36 |
| 缺测 | 指南 | `doc/shared/otel_metrics_zh.md` | 7, 13, 61, 64, 67, 70, 79, 94, 95, 96, 107, 133, 144, 186, 224, 282, 291, 303, 322, 368, 384, 387, 400, 411, 430, 441, 442, 449, 454, 455, 469, 477, 489, 497, 571, 579, 585 |
| 缺测 | 指南 | `site/content/docs/monitoring/_index.md` | 12, 17, 38 |
| 缺测 | 指南 | `site/content/docs/monitoring/alerts.md` | 21 |
| 缺测 | 指南 | `site/content/docs/monitoring/availability.md` | 60, 66, 67, 75, 84, 85 |
| 缺测 | 指南 | `site/content/docs/monitoring/coverage.md` | 2, 13, 27 |
| 缺测 | 指南 | `site/content/docs/monitoring/grafana.md` | 32, 48, 153, 232, 249 |
| 缺测 | 指南 | `site/content/docs/monitoring/health.md` | 11, 18 |
| 缺测 | 指南 | `site/content/docs/monitoring/history.md` | 52 |
| 缺测 | 指南 | `site/content/docs/monitoring/metrics.md` | 5, 8 |
| 缺测 | 指南 | `site/content/docs/operations/capacity.md` | 20 |
| 缺测 | 指南 | `site/content/docs/operations/managed-core.md` | 116 |
| 缺测 | 指南 | `site/content/docs/quick-start/console.md` | 41 |
| 缺测 | 指南 | `site/content/docs/reference/agent.md` | 11 |
| 缺测 | 指南 | `site/content/docs/reference/versions.md` | 19 |
| 缺测 | 指南 | `site/content/docs/troubleshooting/monitoring.md` | 17 |
| 缺测 | 指南 | `site/content/docs/troubleshooting/replication.md` | 11 |
| 证据 | 指南 | `doc/shared/otel_metrics_zh.md` | 89, 451, 452 |
| 证据 | 指南 | `site/content/docs/console/_index.md` | 53 |
| 证据 | 指南 | `site/content/docs/console/records.md` | 36 |
| 证据 | 指南 | `site/content/docs/deployment/plans.md` | 15, 31 |
| 证据 | 指南 | `site/content/docs/deployment/upgrade.md` | 40 |
| 证据 | 指南 | `site/content/docs/monitoring/availability.md` | 7 |
| 证据 | 指南 | `site/content/docs/monitoring/coverage.md` | 19 |
| 证据 | 指南 | `site/content/docs/monitoring/trace.md` | 24 |
| 证据 | 指南 | `site/content/docs/monitoring/traffic.md` | 25 |
| 证据 | 指南 | `site/content/docs/operations/backup.md` | 30, 65, 66, 74 |
| 证据 | 指南 | `site/content/docs/operations/ha.md` | 16, 48, 63 |
| 证据 | 指南 | `site/content/docs/operations/managed-core.md` | 310 |
| 证据 | 指南 | `site/content/docs/operations/migration-pace.md` | 15, 26 |
| 证据 | 指南 | `site/content/docs/operations/recovery.md` | 8 |
| 证据 | 指南 | `site/content/docs/operations/resilience.md` | 4, 20, 52 |
| 证据 | 指南 | `site/content/docs/quick-start/console.md` | 35 |
| 证据 | 指南 | `site/content/docs/reference/_index.md` | 9 |
| 证据 | 指南 | `site/content/docs/reference/agent.md` | 4, 11, 13 |
| 证据 | 指南 | `site/content/docs/reference/versions.md` | 18 |
| 证据 | 指南 | `site/content/docs/troubleshooting/failover.md` | 28 |
| 回执 | 告警 | `deploy/observability/rules.py` | 103 |
| 回执 | 告警 | `pkg/alert/guides.json` | 9, 13, 18 |
| 在途请求 | 告警 | `deploy/observability/rules.py` | 99 |
| 复探 | 告警 | `deploy/observability/rules.py` | 98 |
| 复核 | 告警 | `deploy/observability/dashboards.py` | 521 |
| 复核 | 告警 | `deploy/observability/rules.py` | 103 |
| 复核 | 告警 | `pkg/alert/guides.json` | 22 |
| 新鲜 | 告警 | `deploy/observability/dashboards.py` | 319 |
| 新鲜 | 告警 | `deploy/observability/rules.py` | 98, 113 |
| 缺测 | 告警 | `deploy/observability/dashboards.py` | 319, 325, 418 |
| 缺测 | 告警 | `deploy/observability/rules.py` | 64, 76 |
| 回执 | 代码 | `cmd/admin/cluster_plan.go` | 414 |
| 回执 | 代码 | `cmd/core/work_http.go` | 127 |
| 回执 | 代码 | `pkg/failover/fence.go` | 61 |
| 回执 | 代码 | `pkg/failover/migration.go` | 250 |
| 回执 | 代码 | `pkg/models/etcd/term_store.go` | 374 |
| 回执 | 代码 | `pkg/models/failover.go` | 166 |
| 回执 | 代码 | `pkg/ops/queue.go` | 396 |
| 回执 | 代码 | `pkg/ops/windows.go` | 199 |
| 回执 | 代码 | `pkg/proxy/control.go` | 65, 90, 192 |
| 回执 | 代码 | `pkg/proxy/control_route.go` | 83 |
| 回执 | 代码 | `pkg/proxy/pipeline_budget.go` | 154 |
| 回执 | 代码 | `pkg/proxy/proxy.go` | 519 |
| 回执 | 代码 | `pkg/proxy/proxy_api.go` | 541 |
| 回执 | 代码 | `pkg/proxy/reactor_backend.go` | 242 |
| 回执 | 代码 | `pkg/proxy/stop_receipt.go` | 24 |
| 回执 | 代码 | `pkg/route/contract.go` | 1, 128 |
| 回执 | 代码 | `pkg/route/journal.go` | 52, 77, 107, 114, 219 |
| 回执 | 代码 | `pkg/topom/health_report.go` | 124, 156 |
| 回执 | 代码 | `pkg/topom/lease_view.go` | 164 |
| 回执 | 代码 | `pkg/topom/operation_ledger.go` | 15 |
| 回执 | 代码 | `pkg/topom/route_dispatch.go` | 146 |
| 回执 | 代码 | `pkg/topom/tasks.go` | 136 |
| 回执 | 代码 | `pkg/topom/topom_action.go` | 463 |
| 在途请求 | 代码 | `pkg/proxy/backend.go` | 805 |
| 在途请求 | 代码 | `pkg/proxy/proxy.go` | 519 |
| 在途请求 | 代码 | `pkg/proxy/reactor.go` | 939 |
| 在途请求 | 代码 | `pkg/topom/rollout.go` | 142 |
| 复探 | 代码 | `cmd/core/election.go` | 479 |
| 复探 | 代码 | `cmd/ha/main.go` | 372, 475 |
| 复探 | 代码 | `cmd/ha/telemetry.go` | 11 |
| 复探 | 代码 | `pkg/proxy/request.go` | 56 |
| 复探 | 代码 | `pkg/topom/failover_controller.go` | 70 |
| 复探 | 代码 | `pkg/topom/lease_view.go` | 163 |
| 复探 | 代码 | `pkg/topom/topom_stats.go` | 245, 246, 378, 633, 761, 818, 833 |
| 复核 | 代码 | `cmd/admin/cluster_plan.go` | 324 |
| 复核 | 代码 | `cmd/core/election.go` | 369 |
| 复核 | 代码 | `pkg/backup/files.go` | 357 |
| 复核 | 代码 | `pkg/backup/manager.go` | 382 |
| 复核 | 代码 | `pkg/backup/operations.go` | 87, 154 |
| 复核 | 代码 | `pkg/backup/s3.go` | 5 |
| 复核 | 代码 | `pkg/models/etcd/managed.go` | 217 |
| 复核 | 代码 | `pkg/proxy/backend_output.go` | 39 |
| 复核 | 代码 | `pkg/proxy/cache_budget.go` | 140 |
| 复核 | 代码 | `pkg/proxy/cache_rules.go` | 199 |
| 复核 | 代码 | `pkg/proxy/master_alias.go` | 12 |
| 复核 | 代码 | `pkg/proxy/master_route.go` | 156 |
| 复核 | 代码 | `pkg/proxy/proxy.go` | 747 |
| 复核 | 代码 | `pkg/proxy/router.go` | 591 |
| 复核 | 代码 | `pkg/route/contract.go` | 2 |
| 复核 | 代码 | `pkg/topom/failover_check.go` | 62 |
| 复核 | 代码 | `pkg/topom/failover_finish.go` | 14 |
| 复核 | 代码 | `pkg/topom/ha_candidate.go` | 89 |
| 复核 | 代码 | `pkg/topom/health_report.go` | 233 |
| 复核 | 代码 | `pkg/topom/topom.go` | 55 |
| 复核 | 代码 | `pkg/topom/topom_action.go` | 356 |
| 复核 | 代码 | `pkg/topom/topom_group.go` | 902 |
| 执行端 | 代码 | `pkg/failover/fence.go` | 1, 225 |
| 执行端 | 代码 | `pkg/failover/migration.go` | 47 |
| 探活 | 代码 | `pkg/proxy/rollout.go` | 150 |
| 新鲜 | 代码 | `cmd/admin/cluster_plan.go` | 414 |
| 新鲜 | 代码 | `pkg/topom/health_report.go` | 86 |
| 新鲜 | 代码 | `pkg/topom/report_metrics.go` | 88 |
| 水位 | 代码 | `pkg/ops/shared.go` | 290 |
| 水位 | 代码 | `pkg/proxy/config.go` | 330, 331 |
| 水位 | 代码 | `pkg/proxy/master_route.go` | 34, 249, 292 |
| 水位 | 代码 | `pkg/proxy/pipeline_budget.go` | 115 |
| 水位 | 代码 | `pkg/proxy/proxy.go` | 712 |
| 水位 | 代码 | `pkg/proxy/replica_health.go` | 11 |
| 水位 | 代码 | `pkg/proxy/rollout.go` | 80 |
| 水位 | 代码 | `pkg/proxy/session.go` | 548 |
| 监控快照超出 | 代码 | `pkg/topom/report_metrics.go` | 88 |
| 缺样 | 代码 | `cmd/ha/main.go` | 372 |
| 缺测 | 代码 | `pkg/alert/engine.go` | 303 |
| 缺测 | 代码 | `pkg/telemetry/snapshot.go` | 14 |
| 缺测 | 代码 | `pkg/topom/failover_controller.go` | 262 |
| 缺测 | 代码 | `pkg/topom/history_proxy.go` | 102 |
| 缺测 | 代码 | `pkg/topom/topom_history.go` | 129 |
| 证据 | 代码 | `cmd/admin/cluster_plan.go` | 361 |
| 证据 | 代码 | `cmd/core/work_http.go` | 21 |
| 证据 | 代码 | `pkg/backup/manager.go` | 387 |
| 证据 | 代码 | `pkg/backup/operations.go` | 87 |
| 证据 | 代码 | `pkg/backup/readiness.go` | 9 |
| 证据 | 代码 | `pkg/models/group.go` | 33 |
| 证据 | 代码 | `pkg/models/master.go` | 15 |
| 证据 | 代码 | `pkg/ops/evidence.go` | 16 |
| 证据 | 代码 | `pkg/ops/queue.go` | 232 |
| 证据 | 代码 | `pkg/ops/report.go` | 41 |
| 证据 | 代码 | `pkg/proxy/command_plan.go` | 10 |
| 证据 | 代码 | `pkg/proxy/master_alias.go` | 11, 44, 54, 84, 115 |
| 证据 | 代码 | `pkg/proxy/master_route.go` | 264 |
| 证据 | 代码 | `pkg/proxy/proxy.go` | 712 |
| 证据 | 代码 | `pkg/proxy/replica_health.go` | 63 |
| 证据 | 代码 | `pkg/route/compare.go` | 10 |
| 证据 | 代码 | `pkg/route/contract.go` | 15 |
| 证据 | 代码 | `pkg/route/journal.go` | 52 |
| 证据 | 代码 | `pkg/topom/capacity_trend.go` | 42 |
| 证据 | 代码 | `pkg/topom/operation_ledger.go` | 135 |
| 证据 | 代码 | `pkg/topom/operation_workers.go` | 10 |
| 证据 | 代码 | `pkg/topom/topom_pitr.go` | 76 |
| 回执 | 文档 | `deploy/observability/grafana.md` | 30, 44 |
| 回执 | 文档 | `doc/README.md` | 40 |
| 回执 | 文档 | `doc/architecture_zh.md` | 128, 169, 309 |
| 回执 | 文档 | `doc/backup_zh.md` | 9, 22, 32, 79, 120 |
| 回执 | 文档 | `doc/capability_boundaries_zh.md` | 57, 136 |
| 回执 | 文档 | `doc/cluster_plans_zh.md` | 11 |
| 回执 | 文档 | `doc/console_operations_zh.md` | 18 |
| 回执 | 文档 | `doc/console_roles_zh.md` | 27 |
| 回执 | 文档 | `doc/managed_core_zh.md` | 54, 64, 69, 75, 83, 84, 116, 119, 137, 144, 162, 173, 174, 176, 185, 187, 191 |
| 回执 | 文档 | `doc/opentelemetry_zh.md` | 47, 51 |
| 回执 | 文档 | `doc/operations_coverage_zh.md` | 22, 96 |
| 回执 | 文档 | `doc/parameters_zh.md` | 8, 56 |
| 回执 | 文档 | `doc/planned_failover_zh.md` | 14 |
| 回执 | 文档 | `doc/proxy_qps_rate_limit_zh.md` | 119 |
| 回执 | 文档 | `doc/read_routing_zh.md` | 19 |
| 回执 | 文档 | `doc/runtime_and_recovery_zh.md` | 7, 60, 62, 63, 70 |
| 回执 | 文档 | `doc/smart_balance_zh.md` | 34 |
| 回执 | 文档 | `doc/tasks_zh.md` | 15 |
| 在途请求 | 文档 | `doc/backup_zh.md` | 30 |
| 在途请求 | 文档 | `doc/online_diagnostics_zh.md` | 159 |
| 在途请求 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 93, 231, 365, 519 |
| 在途请求 | 文档 | `doc/proxy_stateful_zh.md` | 25 |
| 在途请求 | 文档 | `doc/runtime_and_recovery_zh.md` | 46 |
| 复探 | 文档 | `doc/architecture_zh.md` | 63, 84, 102, 148 |
| 复探 | 文档 | `doc/capability_boundaries_zh.md` | 57, 136 |
| 复探 | 文档 | `doc/managed_core_zh.md` | 60, 65, 104 |
| 复探 | 文档 | `doc/opentelemetry_zh.md` | 48 |
| 复探 | 文档 | `doc/planned_failover_zh.md` | 3 |
| 复探 | 文档 | `doc/proxy_mirror_design_zh.md` | 11, 14, 111, 318 |
| 复探 | 文档 | `doc/proxy_mirror_zh.md` | 92, 93 |
| 复探 | 文档 | `doc/read_routing_zh.md` | 30 |
| 复探 | 文档 | `doc/runtime_and_recovery_zh.md` | 64, 66 |
| 复探 | 文档 | `doc/tutorial_zh.md` | 347, 351 |
| 复探 | 文档 | `doc/valkey9_implementation_record_zh.md` | 309 |
| 复核 | 文档 | `deploy/observability/grafana.md` | 44 |
| 复核 | 文档 | `doc/FAQ_zh.md` | 43 |
| 复核 | 文档 | `doc/README.md` | 70 |
| 复核 | 文档 | `doc/alerts_zh.md` | 18 |
| 复核 | 文档 | `doc/architecture_zh.md` | 102, 103, 106, 192 |
| 复核 | 文档 | `doc/backup_zh.md` | 3, 30, 32, 79, 86, 87, 108, 118 |
| 复核 | 文档 | `doc/build_and_release_zh.md` | 208 |
| 复核 | 文档 | `doc/capability_boundaries_zh.md` | 42, 135, 136, 158 |
| 复核 | 文档 | `doc/cluster_plans_zh.md` | 8, 9 |
| 复核 | 文档 | `doc/console_roles_zh.md` | 3 |
| 复核 | 文档 | `doc/data_migration_zh.md` | 409, 411, 412, 427, 446 |
| 复核 | 文档 | `doc/documentation_review_zh.md` | 3, 108, 143, 181, 212 |
| 复核 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 30 |
| 复核 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 141, 249, 251, 410, 448, 451, 580, 595, 599 |
| 复核 | 文档 | `doc/kibikv_rename_migration_zh.md` | 94 |
| 复核 | 文档 | `doc/managed_core_zh.md` | 120, 122, 145, 164, 166, 184, 232 |
| 复核 | 文档 | `doc/online_diagnostics_zh.md` | 23, 116 |
| 复核 | 文档 | `doc/opentelemetry_zh.md` | 50 |
| 复核 | 文档 | `doc/operations_coverage_zh.md` | 58, 96 |
| 复核 | 文档 | `doc/parameters_zh.md` | 65 |
| 复核 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 649, 682 |
| 复核 | 文档 | `doc/pitr_flashback_zh.md` | 73, 149 |
| 复核 | 文档 | `doc/planned_failover_zh.md` | 1, 3, 23, 27, 29, 31, 39 |
| 复核 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 17, 28 |
| 复核 | 文档 | `doc/proxy_mirror_design_zh.md` | 46 |
| 复核 | 文档 | `doc/proxy_stateful_zh.md` | 114, 125 |
| 复核 | 文档 | `doc/redis8_validation_zh.md` | 23 |
| 复核 | 文档 | `doc/runtime_and_recovery_zh.md` | 34, 44, 48, 50, 52, 62, 64, 74, 80 |
| 复核 | 文档 | `doc/smart_balance_zh.md` | 33, 44 |
| 复核 | 文档 | `doc/tasks_zh.md` | 42, 54, 58, 59 |
| 执行端 | 文档 | `doc/architecture_zh.md` | 7 |
| 执行端 | 文档 | `doc/managed_core_zh.md` | 116, 118, 122, 124, 148 |
| 探活 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 100 |
| 探活 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 32, 68, 465, 531, 703 |
| 探活 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 152 |
| 探活 | 文档 | `doc/proxy_qps_rate_limit_zh.md` | 182 |
| 探活 | 文档 | `doc/runtime_and_recovery_zh.md` | 101 |
| 探活 | 文档 | `doc/tls_zh.md` | 21 |
| 新鲜 | 文档 | `doc/online_diagnostics_zh.md` | 11 |
| 新鲜 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 18 |
| 新鲜 | 文档 | `doc/read_routing_zh.md` | 30 |
| 水位 | 文档 | `doc/backup_zh.md` | 32 |
| 水位 | 文档 | `doc/cluster_plans_zh.md` | 17 |
| 水位 | 文档 | `doc/opentelemetry_zh.md` | 43 |
| 水位 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 290, 350, 361, 363, 616, 620 |
| 水位 | 文档 | `doc/planned_failover_zh.md` | 29 |
| 水位 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 67 |
| 水位 | 文档 | `doc/runtime_and_recovery_zh.md` | 26, 44, 87 |
| 缺样 | 文档 | `doc/tutorial_zh.md` | 347 |
| 缺测 | 文档 | `cmd/console/assets/README.md` | 79, 107 |
| 缺测 | 文档 | `deploy/observability/README.md` | 95, 97 |
| 缺测 | 文档 | `deploy/observability/grafana.md` | 37, 46 |
| 缺测 | 文档 | `doc/alerts_zh.md` | 15, 70 |
| 缺测 | 文档 | `doc/capability_boundaries_zh.md` | 162 |
| 缺测 | 文档 | `doc/cluster_plans_zh.md` | 16 |
| 缺测 | 文档 | `doc/history_monitoring_zh.md` | 26 |
| 缺测 | 文档 | `doc/managed_core_zh.md` | 96, 105 |
| 缺测 | 文档 | `doc/opentelemetry_zh.md` | 12, 65, 67, 87, 103 |
| 缺测 | 文档 | `doc/operations_coverage_zh.md` | 89 |
| 证据 | 文档 | `cmd/console/assets/README.md` | 86 |
| 证据 | 文档 | `deploy/observability/README.md` | 95 |
| 证据 | 文档 | `doc/README.md` | 11, 132 |
| 证据 | 文档 | `doc/architecture_zh.md` | 64, 106, 155, 313, 330 |
| 证据 | 文档 | `doc/audit_zh.md` | 30 |
| 证据 | 文档 | `doc/backup_zh.md` | 32, 122 |
| 证据 | 文档 | `doc/benchmark.md` | 139, 165 |
| 证据 | 文档 | `doc/build_and_release_zh.md` | 206, 212 |
| 证据 | 文档 | `doc/capability_boundaries_zh.md` | 123 |
| 证据 | 文档 | `doc/cluster_plans_zh.md` | 9, 16 |
| 证据 | 文档 | `doc/console_operations_zh.md` | 11, 15 |
| 证据 | 文档 | `doc/data_migration_zh.md` | 3, 422 |
| 证据 | 文档 | `doc/documentation_review_zh.md` | 9, 83, 160, 215, 246 |
| 证据 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 5, 31, 33, 181, 196 |
| 证据 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 5, 19, 138, 232, 281, 291, 410, 419, 426, 427, 441, 449, 450, 453, 465, 511, 514, 519, 529, 561, 592 |
| 证据 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 63, 74, 80, 89 |
| 证据 | 文档 | `doc/go_modernization_zh.md` | 210 |
| 证据 | 文档 | `doc/kibikv_rename_migration_zh.md` | 100 |
| 证据 | 文档 | `doc/managed_core_zh.md` | 69, 80, 105, 111, 117, 118, 130, 134, 138, 145, 156, 171, 184 |
| 证据 | 文档 | `doc/online_diagnostics_zh.md` | 11, 12 |
| 证据 | 文档 | `doc/opentelemetry_zh.md` | 101 |
| 证据 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 473, 678 |
| 证据 | 文档 | `doc/pitr_flashback_zh.md` | 144 |
| 证据 | 文档 | `doc/redis8_validation_zh.md` | 35, 38, 153 |
| 证据 | 文档 | `doc/runtime_and_recovery_zh.md` | 16, 48, 50, 62, 97, 101 |
| 证据 | 文档 | `doc/valkey9_codis_server_contract_zh.md` | 135 |
| 证据 | 文档 | `doc/valkey9_implementation_record_zh.md` | 40, 92, 126 |
| 证据 | 文档 | `doc/valkey_kibikv_server_zh.md` | 302 |
| 证据 | 文档 | `site/README.md` | 84 |
| 证据 | 文档 | `tools/kibikv-bench/README.md` | 41, 50, 76, 178, 203, 227 |
| 样本年龄 | 其他 | `deploy/observability/external.py` | 95 |
| 水位 | 其他 | `config/proxy.toml` | 290, 291 |
| 缺测 | 其他 | `deploy/observability/external.py` | 58, 63, 101 |
| 证据 | 其他 | `deploy/observability/timeline.py` | 88, 158 |
| 证据 | 其他 | `site/check.py` | 79 |
| 回执 | 测试 | `cmd/admin/admin_batch_test.go` | 627 |
| 回执 | 测试 | `cmd/core/failover_integration_test.go` | 152 |
| 回执 | 测试 | `cmd/core/work_integration_test.go` | 470 |
| 回执 | 测试 | `doc/validation/README.md` | 18 |
| 回执 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 56, 58, 63, 79, 122, 230 |
| 回执 | 测试 | `doc/validation/functional_regression_zh.md` | 504, 582, 590, 593, 635, 637, 654, 832 |
| 回执 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 138, 297, 330 |
| 回执 | 测试 | `doc/validation/script_coverage_zh.md` | 16, 21, 39, 81, 89 |
| 回执 | 测试 | `pkg/models/etcd/election_integration_test.go` | 183 |
| 回执 | 测试 | `pkg/proxy/backend_recovery_test.go` | 49 |
| 回执 | 测试 | `pkg/proxy/backend_replies_test.go` | 85 |
| 回执 | 测试 | `pkg/proxy/control_route_test.go` | 96 |
| 回执 | 测试 | `pkg/proxy/forward_recovery_test.go` | 60 |
| 回执 | 测试 | `pkg/proxy/master_probe_test.go` | 449 |
| 回执 | 测试 | `pkg/proxy/reactor_recovery_test.go` | 144 |
| 回执 | 测试 | `pkg/route/journal_fuzz_test.go` | 12 |
| 回执 | 测试 | `pkg/topom/ha_shutdown_test.go` | 86, 171, 175, 190 |
| 回执 | 测试 | `pkg/topom/route_journal_test.go` | 50 |
| 回执 | 测试 | `pkg/topom/sync_recovery_test.go` | 17 |
| 回执 | 测试 | `pkg/utils/redis/replication_test.go` | 87 |
| 回执 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 645, 991, 1130, 1763, 1769, 1872, 1873, 1925, 1934 |
| 回执 | 测试 | `scripts/validation/operations/lab.py` | 32 |
| 回执 | 测试 | `scripts/validation/operations/parameters.py` | 58 |
| 在途请求 | 测试 | `doc/validation/performance_10x_zh.md` | 126 |
| 在途请求 | 测试 | `pkg/proxy/backend_recovery_test.go` | 99, 158 |
| 在途请求 | 测试 | `pkg/proxy/multikey_aggregate_test.go` | 499 |
| 在途请求 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1931 |
| 复探 | 测试 | `cmd/core/election_integration_test.go` | 489 |
| 复探 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 176 |
| 复探 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 176 |
| 复探 | 测试 | `pkg/topom/topology_isolation_test.go` | 27, 88, 170, 178 |
| 复探 | 测试 | `pkg/topom/topom_stats_probe_test.go` | 128 |
| 复核 | 测试 | `doc/validation/README.md` | 3, 30, 38 |
| 复核 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 5, 51, 136, 146, 158, 177, 222 |
| 复核 | 测试 | `doc/validation/functional_regression_zh.md` | 254, 306, 404, 430, 472, 517, 521, 523, 524, 528, 533, 581, 596, 602, 659, 660, 712, 728, 752, 816, 830 |
| 复核 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 130, 136, 179, 271, 362, 450, 468 |
| 复核 | 测试 | `doc/validation/performance_10x_zh.md` | 380, 607, 610, 613, 624, 699, 714, 745, 747, 757 |
| 复核 | 测试 | `doc/validation/script_coverage_zh.md` | 1, 47, 57, 64 |
| 复核 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 11, 63 |
| 复核 | 测试 | `pkg/backup/manager_test.go` | 397, 503 |
| 复核 | 测试 | `pkg/backup/retention_test.go` | 30 |
| 复核 | 测试 | `pkg/proxy/master_probe_test.go` | 200, 291, 298, 303, 309, 318, 371, 376, 380, 402 |
| 复核 | 测试 | `pkg/topom/console_routes_test.go` | 105 |
| 复核 | 测试 | `scripts/validation/README.md` | 11, 125, 178 |
| 复核 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1445, 1654 |
| 复核 | 测试 | `scripts/validation/operations/topology.py` | 131 |
| 执行端 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 22 |
| 探活 | 测试 | `doc/validation/performance_10x_zh.md` | 200 |
| 探活 | 测试 | `scripts/validation/qps/run_qps_limit.py` | 666 |
| 水位 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 149 |
| 水位 | 测试 | `doc/validation/script_coverage_zh.md` | 73 |
| 水位 | 测试 | `pkg/proxy/buffered_commands_test.go` | 287 |
| 水位 | 测试 | `pkg/proxy/master_probe_test.go` | 431 |
| 水位 | 测试 | `pkg/proxy/master_route_test.go` | 27 |
| 水位 | 测试 | `pkg/proxy/pipeline_budget_test.go` | 68, 301, 310 |
| 水位 | 测试 | `scripts/validation/operations/backups.py` | 183 |
| 水位 | 测试 | `scripts/validation/operations/topology.py` | 135 |
| 缺样 | 测试 | `doc/validation/script_coverage_zh.md` | 58 |
| 缺样 | 测试 | `scripts/validation/operations/topology.py` | 81 |
| 缺测 | 测试 | `pkg/alert/engine_test.go` | 353, 361 |
| 缺测 | 测试 | `pkg/topom/telemetry_test.go` | 41 |
| 缺测 | 测试 | `pkg/topom/topom_history_test.go` | 221, 225 |
| 缺测 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 780, 1137 |
| 证据 | 测试 | `doc/validation/README.md` | 7, 44 |
| 证据 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 7, 13, 39, 86, 93, 115, 126, 136, 171, 173, 207, 230 |
| 证据 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 5, 41, 43, 47, 59, 68, 78, 91, 133, 135, 137 |
| 证据 | 测试 | `doc/validation/functional_regression_zh.md` | 17, 63, 65, 93, 103, 114, 135, 166, 192, 194, 199, 210, 211, 215, 246, 259, 307, 336, 394, 396, 408, 417, 419, 422, 424, 442, 469, 476, 478, 492, 506, 526, 531, 533, 550, 562, 592, 599, 609, 612, 618, 626, 628, 653, 655, 657, 660, 669, 674, 710, 726, 728, 741, 750, 764, 766, 772, 778, 780, 782, 792, 820, 827, 830 |
| 证据 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 20, 22, 132, 273, 297, 330, 392, 448, 458, 466, 469, 473, 486, 494, 497, 506, 510, 511, 513, 519 |
| 证据 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 147, 169 |
| 证据 | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 23, 28, 54, 64, 75, 76, 101, 103, 147, 150 |
| 证据 | 测试 | `doc/validation/performance_10x_zh.md` | 36, 162, 164, 204, 217, 228, 249, 331, 337, 361, 438, 453, 480, 487, 506, 515, 518, 522, 523, 524, 533, 538, 570, 573, 586, 596, 626, 634, 642, 649, 656, 664, 672, 679, 686, 693, 700, 720, 727, 731, 732, 734, 737, 743 |
| 证据 | 测试 | `doc/validation/proxy_mirror_zh.md` | 21, 36 |
| 证据 | 测试 | `doc/validation/realmachine_checklist_zh.md` | 149, 151, 153, 154 |
| 证据 | 测试 | `doc/validation/script_coverage_zh.md` | 7, 10, 14, 36, 57, 69, 87 |
| 证据 | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 51, 68 |
| 证据 | 测试 | `pkg/proxy/master_probe_test.go` | 74, 439 |
| 证据 | 测试 | `pkg/topom/ha_shutdown_test.go` | 125 |
| 证据 | 测试 | `pkg/topom/master_election_test.go` | 43 |
| 证据 | 测试 | `pkg/topom/recovery_test.go` | 67 |
| 证据 | 测试 | `scripts/validation/README.md` | 5, 18, 28, 82, 86, 134, 137, 138, 141, 163, 189, 191, 194, 195, 221, 224, 228 |
| 证据 | 测试 | `scripts/validation/browser/README.md` | 13 |
| 证据 | 测试 | `scripts/validation/browser/playwright.config.js` | 10 |
| 证据 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1143, 1460, 1476 |
| 证据 | 测试 | `scripts/validation/operations/topology.py` | 1 |
| 证据 | 测试 | `scripts/validation/suite/run_suite.py` | 387, 1203 |
| 证据 | 测试 | `scripts/validation/valkey/test_functional_gate.py` | 42 |
| 证据 | 测试 | `scripts/validation/vlib.py` | 673 |

### 操作说明

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| 占位 | Console | `cmd/console/assets/slots.js` | 872 |
| 可归属 | Console | `cmd/console/assets/balance.js` | 15, 22, 71, 84 |
| 可归属 | Console | `cmd/console/assets/capacity.js` | 56 |
| 回读 | Console | `cmd/console/assets/acl-inspection.js` | 60 |
| 回读 | Console | `cmd/console/assets/acl.js` | 876 |
| 回读 | Console | `cmd/console/assets/backups.js` | 30, 39, 69 |
| 回读 | Console | `cmd/console/assets/cache-rules.js` | 183 |
| 回读 | Console | `cmd/console/assets/change-record.js` | 44 |
| 回读 | Console | `cmd/console/assets/diagnostics.js` | 191 |
| 回读 | Console | `cmd/console/assets/mock-api.js` | 2844 |
| 回读 | Console | `cmd/console/assets/monitor-status.js` | 38 |
| 回读 | Console | `cmd/console/assets/qps-limit.js` | 219, 379 |
| 回读 | Console | `cmd/console/assets/rdb-analysis.js` | 25 |
| 回读 | Console | `cmd/console/assets/valkey-parameters.js` | 41, 65 |
| 归属异常 | Console | `cmd/console/assets/backups.js` | 146 |
| 归属异常 | Console | `cmd/console/assets/migration-check.js` | 95 |
| 归属流量 | Console | `cmd/console/assets/traffic.js` | 53 |
| 有效归属 | Console | `cmd/console/assets/health-report.js` | 32 |
| 未归属 | Console | `cmd/console/assets/balance.js` | 47 |
| 资格 | Console | `cmd/console/assets/policies.js` | 190 |
| 非归属键 | Console | `cmd/console/assets/slot-inspection.js` | 26, 31, 40 |
| 占位 | 指南 | `site/content/docs/operations/proxy-tuning.md` | 47 |
| 可归属 | 指南 | `site/content/docs/operations/balance.md` | 23 |
| 回读 | 指南 | `doc/shared/otel_metrics_zh.md` | 121, 122, 448, 453 |
| 回读 | 指南 | `site/content/docs/deployment/plans.md` | 16 |
| 回读 | 指南 | `site/content/docs/monitoring/coverage.md` | 24 |
| 回读 | 指南 | `site/content/docs/monitoring/grafana.md` | 165, 230, 232 |
| 回读 | 指南 | `site/content/docs/monitoring/latency.md` | 11 |
| 回读 | 指南 | `site/content/docs/monitoring/metrics.md` | 36 |
| 回读 | 指南 | `site/content/docs/operations/acl.md` | 38 |
| 回读 | 指南 | `site/content/docs/operations/admin.md` | 50 |
| 回读 | 指南 | `site/content/docs/operations/backup.md` | 66, 67, 74, 101 |
| 回读 | 指南 | `site/content/docs/operations/discovery.md` | 25 |
| 回读 | 指南 | `site/content/docs/operations/hot-key-cache.md` | 27 |
| 回读 | 指南 | `site/content/docs/operations/metadata.md` | 24 |
| 回读 | 指南 | `site/content/docs/operations/policies.md` | 34 |
| 回读 | 指南 | `site/content/docs/operations/proxy-qps.md` | 27, 34 |
| 回读 | 指南 | `site/content/docs/operations/resilience.md` | 22 |
| 回读 | 指南 | `site/content/docs/operations/rollout.md` | 47 |
| 回读 | 指南 | `site/content/docs/reference/agent.md` | 22 |
| 回读 | 指南 | `site/content/docs/troubleshooting/backup.md` | 21 |
| 封存 | 指南 | `site/content/docs/operations/managed-core.md` | 283, 324 |
| 操作号 | 指南 | `doc/shared/otel_metrics_zh.md` | 100 |
| 操作号 | 指南 | `site/content/docs/operations/admin.md` | 14 |
| 操作号 | 指南 | `site/content/docs/operations/managed-core.md` | 264, 320 |
| 操作号 | 指南 | `site/content/docs/troubleshooting/failover.md` | 11 |
| 旧管理者 | 指南 | `site/content/docs/operations/managed-core.md` | 354 |
| 未归属 | 指南 | `site/content/docs/operations/balance.md` | 23 |
| 资格 | 指南 | `site/content/docs/operations/ha.md` | 52 |
| 资格 | 指南 | `site/content/docs/operations/managed-core.md` | 256 |
| 重放业务 | 指南 | `doc/shared/otel_metrics_zh.md` | 83 |
| 锁定地址 | 指南 | `doc/shared/otel_metrics_zh.md` | 398 |
| 隔离证明 | 指南 | `doc/shared/otel_metrics_zh.md` | 84 |
| 非归属键 | 指南 | `site/content/docs/operations/slots.md` | 38 |
| 回读 | 告警 | `deploy/observability/dashboards.py` | 312 |
| 资格 | 告警 | `pkg/alert/guides.json` | 3 |
| 占位 | 代码 | `pkg/models/etcd/managed.go` | 90 |
| 占位 | 代码 | `pkg/proxy/config.go` | 277 |
| 回读 | 代码 | `cmd/admin/cluster_plan.go` | 400 |
| 回读 | 代码 | `pkg/backup/readiness.go` | 54 |
| 回读 | 代码 | `pkg/consoleauth/leadership.go` | 43 |
| 回读 | 代码 | `pkg/migration/check_digest.go` | 172 |
| 回读 | 代码 | `pkg/models/etcd/core.go` | 94 |
| 回读 | 代码 | `pkg/models/rejected.go` | 38 |
| 回读 | 代码 | `pkg/proxy/cross_zset.go` | 254 |
| 回读 | 代码 | `pkg/proxy/etcdonline/registry.go` | 294 |
| 回读 | 代码 | `pkg/proxy/rollout.go` | 180 |
| 回读 | 代码 | `pkg/topom/engine_restore.go` | 173 |
| 回读 | 代码 | `pkg/topom/failover.go` | 61 |
| 回读 | 代码 | `pkg/topom/topom_action.go` | 451 |
| 回读 | 代码 | `pkg/topom/topom_slot_recovery.go` | 58 |
| 回读 | 代码 | `pkg/topom/valkey_catalog.go` | 168 |
| 回读 | 代码 | `tools/kibikv-bench/internal/cases/scenario.go` | 34 |
| 封存 | 代码 | `pkg/models/etcd/work.go` | 191 |
| 抢占 | 代码 | `cmd/core/admission.go` | 168 |
| 操作号 | 代码 | `pkg/coreclient/transport.go` | 260, 282 |
| 有效归属 | 代码 | `pkg/topom/health_report.go` | 184 |
| 裁决 | 代码 | `pkg/balance/pair_search.go` | 62 |
| 裁决 | 代码 | `pkg/proxy/pipeline_budget.go` | 181 |
| 裁决 | 代码 | `pkg/proxy/shared_split.go` | 200 |
| 裁决 | 代码 | `pkg/topom/topom.go` | 907 |
| 资格 | 代码 | `cmd/core/election.go` | 334 |
| 资格 | 代码 | `pkg/models/etcd/managed.go` | 217 |
| 资格 | 代码 | `pkg/models/etcd/term_store.go` | 158 |
| 资格 | 代码 | `pkg/ops/queue.go` | 396 |
| 资格 | 代码 | `pkg/proxy/cache_budget.go` | 140 |
| 资格 | 代码 | `pkg/proxy/mapper.go` | 161 |
| 资格 | 代码 | `pkg/proxy/master_route.go` | 282 |
| 资格 | 代码 | `pkg/proxy/session.go` | 976 |
| 资格 | 代码 | `pkg/topom/topom_stats.go` | 314 |
| 隔离证明 | 代码 | `pkg/topom/failover_controller.go` | 461, 560 |
| 占位 | 文档 | `doc/backup_zh.md` | 58 |
| 占位 | 文档 | `doc/build_and_release_zh.md` | 37, 108 |
| 占位 | 文档 | `doc/managed_core_zh.md` | 11, 20, 21, 25, 201 |
| 占位 | 文档 | `doc/opentelemetry_zh.md` | 10 |
| 占位 | 文档 | `doc/parameters_zh.md` | 48 |
| 占位 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 166, 286 |
| 占位 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 34 |
| 占位 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 53 |
| 占位 | 文档 | `doc/runtime_and_recovery_zh.md` | 9, 89 |
| 占位 | 文档 | `doc/valkey9_implementation_record_zh.md` | 166 |
| 占位 | 文档 | `tools/kibikv-bench/README.md` | 47, 189 |
| 发包 | 文档 | `doc/build_and_release_zh.md` | 88, 112 |
| 发包 | 文档 | `doc/managed_core_zh.md` | 122, 144, 171 |
| 可归属 | 文档 | `doc/capacity_zh.md` | 19 |
| 可归属 | 文档 | `doc/history_monitoring_zh.md` | 66 |
| 可归属 | 文档 | `doc/smart_balance_zh.md` | 11 |
| 回灌 | 文档 | `deploy/observability/README.md` | 87 |
| 回灌 | 文档 | `doc/valkey9_implementation_record_zh.md` | 183 |
| 回读 | 文档 | `cmd/console/assets/README.md` | 21 |
| 回读 | 文档 | `doc/FAQ_zh.md` | 66 |
| 回读 | 文档 | `doc/architecture_zh.md` | 82, 105, 106, 135, 178, 285 |
| 回读 | 文档 | `doc/backup_zh.md` | 112, 120 |
| 回读 | 文档 | `doc/build_and_release_zh.md` | 7 |
| 回读 | 文档 | `doc/capability_boundaries_zh.md` | 51, 122, 123 |
| 回读 | 文档 | `doc/data_migration_zh.md` | 459 |
| 回读 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 81, 87, 96, 102, 162, 191 |
| 回读 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 326, 328, 383, 401, 412, 425, 512 |
| 回读 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 22 |
| 回读 | 文档 | `doc/kibikv_acl_zh.md` | 116 |
| 回读 | 文档 | `doc/managed_core_zh.md` | 32, 54, 74, 84, 128, 166 |
| 回读 | 文档 | `doc/online_diagnostics_zh.md` | 45, 160 |
| 回读 | 文档 | `doc/opentelemetry_zh.md` | 100, 101, 113, 117 |
| 回读 | 文档 | `doc/operations_coverage_zh.md` | 75 |
| 回读 | 文档 | `doc/parameters_zh.md` | 54, 64, 69 |
| 回读 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 28, 131, 138, 331, 486, 524 |
| 回读 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 20, 46 |
| 回读 | 文档 | `doc/proxy_qps_rate_limit_zh.md` | 108 |
| 回读 | 文档 | `doc/runtime_and_recovery_zh.md` | 105 |
| 回读 | 文档 | `doc/tutorial_zh.md` | 232, 253, 293 |
| 回读 | 文档 | `doc/valkey9_implementation_record_zh.md` | 137, 340 |
| 回读 | 文档 | `doc/valkey_kibikv_server_zh.md` | 309 |
| 回读 | 文档 | `tools/kibikv-bench/README.md` | 224 |
| 封存 | 文档 | `doc/managed_core_zh.md` | 156, 172 |
| 归属异常 | 文档 | `doc/backup_zh.md` | 85 |
| 手顺 | 文档 | `doc/README.md` | 83 |
| 手顺 | 文档 | `doc/operations_coverage_zh.md` | 78 |
| 手顺 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 361, 365, 487, 553 |
| 手顺 | 文档 | `doc/redis8_validation_zh.md` | 5, 18, 94 |
| 打散 | 文档 | `doc/go_modernization_zh.md` | 128, 205 |
| 抢占 | 文档 | `doc/architecture_zh.md` | 81, 122, 178, 285 |
| 抢占 | 文档 | `doc/managed_core_zh.md` | 48 |
| 抢占 | 文档 | `doc/tutorial_zh.md` | 253 |
| 操作号 | 文档 | `doc/managed_core_zh.md` | 22, 32, 55, 75, 76, 107, 170 |
| 操作号 | 文档 | `doc/runtime_and_recovery_zh.md` | 9 |
| 收口 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 534 |
| 收口 | 文档 | `doc/proxy_mirror_design_zh.md` | 46 |
| 收口 | 文档 | `doc/valkey9_implementation_record_zh.md` | 44, 45, 294 |
| 收口 | 文档 | `doc/valkey_kibikv_server_zh.md` | 54 |
| 收口 | 文档 | `tools/kibikv-bench/README.md` | 3 |
| 未归属 | 文档 | `doc/smart_balance_zh.md` | 17 |
| 裁决 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 5 |
| 裁决 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 393, 401, 415, 427, 512, 573, 576, 586, 593 |
| 裁决 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 74 |
| 裁决 | 文档 | `doc/planned_failover_zh.md` | 3 |
| 裁决 | 文档 | `doc/runtime_and_recovery_zh.md` | 44 |
| 裁决 | 文档 | `doc/smart_balance_zh.md` | 24 |
| 裁决 | 文档 | `doc/valkey_kibikv_server_zh.md` | 292 |
| 资格 | 文档 | `doc/architecture_zh.md` | 7 |
| 资格 | 文档 | `doc/data_migration_zh.md` | 427 |
| 资格 | 文档 | `doc/managed_core_zh.md` | 55 |
| 资格 | 文档 | `doc/proxy_hot_key_cache_zh.md` | 17, 48, 52 |
| 资格 | 文档 | `doc/runtime_and_recovery_zh.md` | 114 |
| 资格 | 文档 | `doc/smart_balance_zh.md` | 24 |
| 运维手顺 | 文档 | `doc/FAQ_zh.md` | 47 |
| 运维手顺 | 文档 | `doc/data_migration_zh.md` | 492 |
| 运维手顺 | 文档 | `doc/pitr_flashback_zh.md` | 132 |
| 运维手顺 | 文档 | `doc/valkey9_codis_server_contract_zh.md` | 61 |
| 锁定地址 | 文档 | `doc/managed_core_zh.md` | 106 |
| 门禁 | 文档 | `doc/architecture_zh.md` | 273 |
| 门禁 | 文档 | `doc/build_and_release_zh.md` | 200 |
| 门禁 | 文档 | `doc/documentation_review_zh.md` | 20, 62, 141 |
| 门禁 | 文档 | `doc/kibikv_acl_zh.md` | 226 |
| 门禁 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 475, 581, 598, 606, 684 |
| 闭环 | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 408, 411, 412, 413, 507, 508, 510, 511, 512, 516, 520, 522, 530, 576, 580 |
| 闭环 | 文档 | `doc/etcd_3_7_release_notes_zh.md` | 74 |
| 闭环 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 684 |
| 闭环 | 文档 | `doc/pitr_flashback_zh.md` | 132 |
| 闭环 | 文档 | `doc/valkey9_implementation_record_zh.md` | 17 |
| 隔离证明 | 文档 | `doc/managed_core_zh.md` | 34 |
| 非归属键 | 文档 | `doc/online_diagnostics_zh.md` | 19, 22 |
| 占位 | 其他 | `config/proxy.toml` | 237 |
| 占位 | 测试 | `doc/validation/functional_regression_zh.md` | 396, 419, 592 |
| 占位 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 149 |
| 占位 | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 25, 40, 146 |
| 占位 | 测试 | `doc/validation/performance_10x_zh.md` | 479 |
| 发包 | 测试 | `scripts/validation/valkey/run_valkey_engine.py` | 912 |
| 回读 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 44, 178 |
| 回读 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 110 |
| 回读 | 测试 | `doc/validation/functional_regression_zh.md` | 593 |
| 回读 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 234 |
| 回读 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 49, 50, 125, 136, 137, 147 |
| 回读 | 测试 | `doc/validation/script_coverage_zh.md` | 60, 64, 74 |
| 回读 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 23 |
| 回读 | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 55, 63 |
| 回读 | 测试 | `pkg/models/store_batch_test.go` | 358 |
| 回读 | 测试 | `pkg/proxy/telemetry_io_test.go` | 31, 35 |
| 回读 | 测试 | `pkg/topom/migration_recovery_test.go` | 247 |
| 回读 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 248, 448, 480, 1460, 1476, 1735, 1791 |
| 回读 | 测试 | `scripts/validation/operations/parameters.py` | 58 |
| 抢占 | 测试 | `doc/validation/functional_regression_zh.md` | 535, 661 |
| 收口 | 测试 | `doc/validation/performance_10x_zh.md` | 15 |
| 未归属 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1297 |
| 裁决 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 110, 125, 131 |
| 触达 | 测试 | `doc/validation/functional_regression_zh.md` | 254 |
| 门禁 | 测试 | `doc/validation/README.md` | 26, 30, 54, 59 |
| 门禁 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 3, 17, 18, 73, 104, 123, 134, 212, 214, 216 |
| 门禁 | 测试 | `doc/validation/functional_regression_zh.md` | 440, 556, 558, 565, 566, 568, 597, 601, 721, 730, 734, 762, 766, 808, 814, 829 |
| 门禁 | 测试 | `doc/validation/performance_10x_zh.md` | 82, 88, 111, 202, 205, 206, 299, 301, 344, 401, 761 |
| 闭环 | 测试 | `doc/validation/README.md` | 52, 68, 69 |
| 闭环 | 测试 | `doc/validation/etcd_3_7_coordinator_a6_zh.md` | 131 |
| 闭环 | 测试 | `doc/validation/functional_regression_zh.md` | 89, 535 |
| 闭环 | 测试 | `doc/validation/performance_10x_zh.md` | 412 |
| 闭环 | 测试 | `doc/validation/proxy_mirror_zh.md` | 7 |
| 闭环 | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 86 |
| 非归属键 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1668 |

### 角色与操作

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| Group Master | Console | `cmd/console/assets/data-migration.js` | 311, 312, 385, 386 |
| Group Master | Console | `cmd/console/assets/pitr.js` | 10, 102, 177, 184, 190, 198, 962 |
| HA MASTER | Console | `cmd/console/assets/resource-detail.js` | 687 |
| HA Master | Console | `cmd/console/assets/resources.js` | 181 |
| HA real master | Console | `cmd/console/assets/resource-detail.js` | 466, 800, 873 |
| Logical Master | Console | `cmd/console/assets/resource-detail.js` | 165, 177, 459, 503 |
| Logical Master | Console | `cmd/console/assets/resources.js` | 181, 545 |
| Logical master | Console | `cmd/console/assets/resource-detail.js` | 149 |
| Master | Console | `cmd/console/assets/console.js` | 700 |
| Master | Console | `cmd/console/assets/core-ha.js` | 7, 15, 23, 24, 25, 39, 46, 48, 56, 78, 91, 92, 97, 98, 132, 133, 136 |
| Master | Console | `cmd/console/assets/guides.js` | 35 |
| Master | Console | `cmd/console/assets/overview.js` | 762, 817, 833, 842, 854, 855 |
| Master | Console | `cmd/console/assets/pitr.js` | 188, 220, 992 |
| Master | Console | `cmd/console/assets/rdb-analysis.js` | 815 |
| Master | Console | `cmd/console/assets/resource-detail.js` | 159, 185, 336, 337, 460, 462, 463, 501, 502, 511, 512 |
| Master | Console | `cmd/console/assets/resources.js` | 663, 664, 666 |
| REAL MASTER | Console | `cmd/console/assets/resource-detail.js` | 687 |
| Real Master | Console | `cmd/console/assets/resource-detail.js` | 802 |
| logical master | Console | `cmd/console/assets/resource-detail.js` | 800, 873 |
| logical master | Console | `cmd/console/assets/resources.js` | 763 |
| master | Console | `cmd/console/assets/console.js` | 545, 617, 670, 671, 672, 674, 676, 679 |
| master | Console | `cmd/console/assets/mock-api.js` | 623, 1419, 2102 |
| master | Console | `cmd/console/assets/pitr.js` | 184, 185, 568, 569 |
| master | Console | `cmd/console/assets/resource-detail.js` | 47, 459 |
| master | Console | `cmd/console/assets/resources.js` | 673 |
| 主从 | Console | `cmd/console/assets/console.js` | 575 |
| 主从 | Console | `cmd/console/assets/overview.js` | 815 |
| 主从 | Console | `cmd/console/assets/resource-detail.js` | 721, 914 |
| 主从 | Console | `cmd/console/assets/resources.js` | 445, 914, 929, 1026 |
| 主从 | Console | `cmd/console/assets/valkey-parameters.js` | 25 |
| 主副本 | Console | `cmd/console/assets/function-libraries.js` | 102 |
| 主副本 | Console | `cmd/console/assets/policies.js` | 10, 212 |
| 主节点 | Console | `cmd/console/assets/backups.js` | 51, 61, 80, 169, 187, 243 |
| 主节点 | Console | `cmd/console/assets/balance.js` | 57, 105, 107 |
| 主节点 | Console | `cmd/console/assets/capacity.js` | 9, 31, 69 |
| 主节点 | Console | `cmd/console/assets/console.js` | 751, 752 |
| 主节点 | Console | `cmd/console/assets/data-migration.js` | 499 |
| 主节点 | Console | `cmd/console/assets/engine-diagnostics.js` | 29 |
| 主节点 | Console | `cmd/console/assets/health-report.js` | 31 |
| 主节点 | Console | `cmd/console/assets/history.js` | 98, 105 |
| 主节点 | Console | `cmd/console/assets/migration-check.js` | 6, 9, 188 |
| 主节点 | Console | `cmd/console/assets/mock-api.js` | 840, 2383 |
| 主节点 | Console | `cmd/console/assets/rdb-report.js` | 8, 18, 57, 87, 146 |
| 主节点 | Console | `cmd/console/assets/resource-detail.js` | 708, 721, 722, 734, 800 |
| 主节点 | Console | `cmd/console/assets/resources.js` | 450, 452, 898, 914, 929, 943, 1026 |
| 主节点 | Console | `cmd/console/assets/server-logs.js` | 16, 44 |
| 主节点 | Console | `cmd/console/assets/traffic.js` | 241 |
| 主节点 | Console | `cmd/console/assets/valkey-parameters.js` | 25 |
| 切主 | Console | `cmd/console/assets/guides.js` | 17, 33 |
| 备节点 | Console | `cmd/console/assets/core-ha.js` | 39 |
| 新主 | Console | `cmd/console/assets/balance.js` | 125 |
| 旧主 | Console | `cmd/console/assets/change-record.js` | 15 |
| 旧主 | Console | `cmd/console/assets/guides.js` | 17 |
| 旧主 | Console | `cmd/console/assets/mock-api.js` | 840 |
| 物理主库 | Console | `cmd/console/assets/change-record.js` | 16 |
| 物理主库 | Console | `cmd/console/assets/guides.js` | 19 |
| 选举代际 | Console | `cmd/console/assets/guides.js` | 19 |
| 逻辑主库 | Console | `cmd/console/assets/engine-capabilities.js` | 22 |
| 逻辑主库 | Console | `cmd/console/assets/mock-api.js` | 2841 |
| Group Master | 指南 | `doc/shared/migration_api_zh.md` | 14 |
| MASTER | 指南 | `site/content/docs/operations/command-control.md` | 19 |
| MASTER | 指南 | `site/content/docs/operations/ha.md` | 26, 72 |
| Master | 指南 | `doc/shared/otel_metrics_zh.md` | 70, 79, 80, 81, 82, 87, 95, 97, 98, 99, 101, 143 |
| Master | 指南 | `site/content/docs/console/_index.md` | 29 |
| Master | 指南 | `site/content/docs/monitoring/availability.md` | 73, 75 |
| Master | 指南 | `site/content/docs/monitoring/grafana.md` | 153, 172 |
| Master | 指南 | `site/content/docs/monitoring/metrics.md` | 8 |
| Master | 指南 | `site/content/docs/operations/admin.md` | 14 |
| Master | 指南 | `site/content/docs/operations/ha.md` | 8 |
| Master | 指南 | `site/content/docs/operations/managed-core.md` | 143, 149, 216, 247, 255, 257, 264, 268, 270, 289, 306, 310, 312, 320, 334, 355, 357 |
| Master | 指南 | `site/content/docs/operations/metadata.md` | 18 |
| Master | 指南 | `site/content/docs/operations/proxies.md` | 8 |
| Master | 指南 | `site/content/docs/security/_index.md` | 28 |
| Master | 指南 | `site/content/docs/troubleshooting/control.md` | 13 |
| Master | 指南 | `site/content/docs/troubleshooting/failover.md` | 11 |
| master | 指南 | `site/content/docs/operations/admin.md` | 14 |
| master | 指南 | `site/content/docs/operations/benchmark.md` | 85 |
| master | 指南 | `site/content/docs/operations/discovery.md` | 30 |
| master | 指南 | `site/content/docs/operations/ha.md` | 26 |
| master | 指南 | `site/content/docs/operations/metadata.md` | 45 |
| master | 指南 | `site/content/docs/reference/commands.md` | 48 |
| 主从 | 指南 | `doc/shared/proxy_commands_zh.md` | 27 |
| 主从 | 指南 | `site/content/docs/deployment/plans.md` | 13, 22, 41 |
| 主从 | 指南 | `site/content/docs/migration/_index.md` | 10 |
| 主从 | 指南 | `site/content/docs/monitoring/history.md` | 106 |
| 主从 | 指南 | `site/content/docs/operations/ha.md` | 83 |
| 主从 | 指南 | `site/content/docs/security/tls.md` | 45 |
| 主从 | 指南 | `site/content/docs/troubleshooting/failover.md` | 17 |
| 主副本 | 指南 | `doc/shared/otel_metrics_zh.md` | 207, 335, 491 |
| 主副本 | 指南 | `site/content/docs/_index.md` | 11 |
| 主副本 | 指南 | `site/content/docs/deployment/upgrade.md` | 18 |
| 主副本 | 指南 | `site/content/docs/migration/redis-cluster.md` | 15 |
| 主副本 | 指南 | `site/content/docs/monitoring/_index.md` | 25 |
| 主副本 | 指南 | `site/content/docs/monitoring/grafana.md` | 70 |
| 主副本 | 指南 | `site/content/docs/monitoring/health.md` | 13 |
| 主副本 | 指南 | `site/content/docs/monitoring/history.md` | 84 |
| 主副本 | 指南 | `site/content/docs/monitoring/metrics.md` | 25 |
| 主副本 | 指南 | `site/content/docs/monitoring/server-logs.md` | 4 |
| 主副本 | 指南 | `site/content/docs/operations/_index.md` | 39 |
| 主副本 | 指南 | `site/content/docs/operations/acl.md` | 12 |
| 主副本 | 指南 | `site/content/docs/operations/groups.md` | 2, 40 |
| 主副本 | 指南 | `site/content/docs/operations/ha.md` | 2, 3 |
| 主副本 | 指南 | `site/content/docs/operations/parameters.md` | 47 |
| 主副本 | 指南 | `site/content/docs/operations/pitr.md` | 30 |
| 主副本 | 指南 | `site/content/docs/operations/policies.md` | 18 |
| 主副本 | 指南 | `site/content/docs/operations/proxy-tuning.md` | 27 |
| 主副本 | 指南 | `site/content/docs/operations/read-routing.md` | 24 |
| 主副本 | 指南 | `site/content/docs/troubleshooting/access.md` | 13 |
| 主副本 | 指南 | `site/content/docs/troubleshooting/failover.md` | 28 |
| 主节点 | 指南 | `site/content/docs/console/_index.md` | 47 |
| 主节点 | 指南 | `site/content/docs/migration/kibikv.md` | 4, 9, 31 |
| 主节点 | 指南 | `site/content/docs/migration/redis-cluster.md` | 9, 13 |
| 主节点 | 指南 | `site/content/docs/migration/standalone.md` | 4, 9, 10 |
| 主节点 | 指南 | `site/content/docs/monitoring/history.md` | 106 |
| 主节点 | 指南 | `site/content/docs/monitoring/latency.md` | 31 |
| 主节点 | 指南 | `site/content/docs/monitoring/server-logs.md` | 10 |
| 主节点 | 指南 | `site/content/docs/monitoring/traffic.md` | 17 |
| 主节点 | 指南 | `site/content/docs/operations/backup.md` | 18, 27, 87 |
| 主节点 | 指南 | `site/content/docs/operations/balance.md` | 25 |
| 主节点 | 指南 | `site/content/docs/operations/capacity.md` | 5, 8, 15, 20 |
| 主节点 | 指南 | `site/content/docs/operations/groups.md` | 10 |
| 主节点 | 指南 | `site/content/docs/operations/scale.md` | 10, 16 |
| 主角色 | 指南 | `site/content/docs/operations/managed-core.md` | 247 |
| 代际 | 指南 | `doc/shared/otel_metrics_zh.md` | 125, 161 |
| 代际 | 指南 | `site/content/docs/monitoring/history.md` | 90, 92 |
| 代际 | 指南 | `site/content/docs/operations/ha.md` | 26, 56, 60, 68 |
| 代际 | 指南 | `site/content/docs/operations/metadata.md` | 45 |
| 代际 | 指南 | `site/content/docs/operations/recovery.md` | 35 |
| 切主 | 指南 | `doc/shared/otel_metrics_zh.md` | 139, 150, 151 |
| 切主 | 指南 | `doc/shared/proxy_commands_zh.md` | 14, 20 |
| 切主 | 指南 | `site/content/docs/console/_index.md` | 25 |
| 切主 | 指南 | `site/content/docs/console/records.md` | 22 |
| 切主 | 指南 | `site/content/docs/deployment/plans.md` | 24 |
| 切主 | 指南 | `site/content/docs/deployment/upgrade.md` | 20, 33, 42 |
| 切主 | 指南 | `site/content/docs/migration/kibikv.md` | 31 |
| 切主 | 指南 | `site/content/docs/monitoring/availability.md` | 87 |
| 切主 | 指南 | `site/content/docs/monitoring/grafana.md` | 5, 30, 176, 186, 188 |
| 切主 | 指南 | `site/content/docs/monitoring/history.md` | 76, 82, 88, 94, 96 |
| 切主 | 指南 | `site/content/docs/monitoring/metrics.md` | 32 |
| 切主 | 指南 | `site/content/docs/operations/_index.md` | 4, 39 |
| 切主 | 指南 | `site/content/docs/operations/admin.md` | 48 |
| 切主 | 指南 | `site/content/docs/operations/backup.md` | 13, 47 |
| 切主 | 指南 | `site/content/docs/operations/balance.md` | 11 |
| 切主 | 指南 | `site/content/docs/operations/benchmark.md` | 47 |
| 切主 | 指南 | `site/content/docs/operations/capacity.md` | 20 |
| 切主 | 指南 | `site/content/docs/operations/groups.md` | 32 |
| 切主 | 指南 | `site/content/docs/operations/ha.md` | 40, 66 |
| 切主 | 指南 | `site/content/docs/operations/inspection.md` | 18 |
| 切主 | 指南 | `site/content/docs/operations/managed-core.md` | 10 |
| 切主 | 指南 | `site/content/docs/operations/parameters.md` | 49 |
| 切主 | 指南 | `site/content/docs/operations/pitr.md` | 26 |
| 切主 | 指南 | `site/content/docs/operations/proxies.md` | 35 |
| 切主 | 指南 | `site/content/docs/operations/read-routing.md` | 41 |
| 切主 | 指南 | `site/content/docs/operations/recovery.md` | 21, 32 |
| 切主 | 指南 | `site/content/docs/operations/resilience.md` | 51 |
| 切主 | 指南 | `site/content/docs/operations/rollout.md` | 39 |
| 切主 | 指南 | `site/content/docs/operations/slots.md` | 37, 44 |
| 切主 | 指南 | `site/content/docs/reference/agent.md` | 11 |
| 切主 | 指南 | `site/content/docs/reference/versions.md` | 19 |
| 切主 | 指南 | `site/content/docs/security/tls.md` | 33 |
| 切主 | 指南 | `site/content/docs/troubleshooting/_index.md` | 17 |
| 切主 | 指南 | `site/content/docs/troubleshooting/failover.md` | 2, 7 |
| 切主 | 指南 | `site/content/docs/troubleshooting/routing.md` | 13 |
| 升主 | 指南 | `doc/shared/otel_metrics_zh.md` | 23, 84 |
| 升主 | 指南 | `site/content/docs/monitoring/history.md` | 88 |
| 升主 | 指南 | `site/content/docs/operations/benchmark.md` | 21 |
| 升主 | 指南 | `site/content/docs/operations/groups.md` | 30 |
| 升主 | 指南 | `site/content/docs/operations/ha.md` | 8, 50 |
| 升主 | 指南 | `site/content/docs/operations/managed-core.md` | 276 |
| 升主 | 指南 | `site/content/docs/operations/metadata.md` | 31 |
| 升主 | 指南 | `site/content/docs/troubleshooting/failover.md` | 11 |
| 升主 | 指南 | `site/content/docs/troubleshooting/replication.md` | 7 |
| 备节点 | 指南 | `doc/shared/otel_metrics_zh.md` | 70, 79, 82, 87, 94, 95, 96 |
| 备节点 | 指南 | `site/content/docs/monitoring/grafana.md` | 153 |
| 备节点 | 指南 | `site/content/docs/monitoring/metrics.md` | 10, 12 |
| 备节点 | 指南 | `site/content/docs/operations/managed-core.md` | 143, 247, 255 |
| 备节点 | 指南 | `site/content/docs/troubleshooting/control.md` | 13 |
| 新主 | 指南 | `site/content/docs/monitoring/grafana.md` | 186 |
| 新主 | 指南 | `site/content/docs/operations/ha.md` | 28, 46, 56, 76, 78 |
| 新主 | 指南 | `site/content/docs/operations/recovery.md` | 35 |
| 新主 | 指南 | `site/content/docs/operations/resilience.md` | 15 |
| 新主 | 指南 | `site/content/docs/operations/slots.md` | 46 |
| 新主 | 指南 | `site/content/docs/troubleshooting/failover.md` | 32 |
| 旧主 | 指南 | `doc/shared/otel_metrics_zh.md` | 84 |
| 旧主 | 指南 | `site/content/docs/monitoring/availability.md` | 73 |
| 旧主 | 指南 | `site/content/docs/operations/ha.md` | 13, 18, 26, 36, 38, 48, 50, 56, 76, 82, 85 |
| 旧主 | 指南 | `site/content/docs/operations/managed-core.md` | 237 |
| 旧主 | 指南 | `site/content/docs/operations/resilience.md` | 15, 21 |
| 旧主 | 指南 | `site/content/docs/reference/agent.md` | 19 |
| 旧主 | 指南 | `site/content/docs/troubleshooting/failover.md` | 7, 16, 17, 18, 28 |
| 物理主库 | 指南 | `site/content/docs/monitoring/availability.md` | 39 |
| 物理主库 | 指南 | `site/content/docs/operations/ha.md` | 62 |
| 物理主库 | 指南 | `site/content/docs/troubleshooting/_index.md` | 17 |
| 物理主库 | 指南 | `site/content/docs/troubleshooting/failover.md` | 4 |
| 选举版本 | 指南 | `site/content/docs/operations/resilience.md` | 20 |
| 逻辑主库 | 指南 | `doc/shared/otel_metrics_zh.md` | 291 |
| 逻辑主库 | 指南 | `site/content/docs/operations/ha.md` | 24 |
| 逻辑主库 | 指南 | `site/content/docs/operations/server.md` | 19 |
| Master | 告警 | `deploy/observability/dashboards.py` | 316 |
| Master | 告警 | `deploy/observability/rules.py` | 96 |
| 主副本 | 告警 | `pkg/alert/guides.json` | 3 |
| 升主 | 告警 | `deploy/observability/rules.py` | 100 |
| 升主 | 告警 | `pkg/alert/guides.json` | 5 |
| 备节点 | 告警 | `deploy/observability/dashboards.py` | 306 |
| 旧主 | 告警 | `deploy/observability/rules.py` | 100 |
| 旧主 | 告警 | `pkg/alert/guides.json` | 9 |
| 选举代际 | 告警 | `pkg/alert/guides.json` | 9 |
| Master | 代码 | `cmd/core/election.go` | 59, 159, 294 |
| Master | 代码 | `cmd/core/work.go` | 62 |
| Master | 代码 | `pkg/coreclient/transport.go` | 228 |
| Master | 代码 | `pkg/failover/fence.go` | 110, 226 |
| Master | 代码 | `pkg/models/etcd/election.go` | 27, 222 |
| Master | 代码 | `pkg/models/etcd/work.go` | 232 |
| Master | 代码 | `pkg/ops/shared.go` | 358 |
| Master | 代码 | `pkg/topom/failover_controller.go` | 34, 215 |
| Master | 代码 | `pkg/topom/lease_view.go` | 20, 286, 296 |
| master | 代码 | `cmd/admin/cluster_plan.go` | 384, 388 |
| master | 代码 | `pkg/proxy/config.go` | 224 |
| master | 代码 | `pkg/utils/redis/sentinel_metrics.go` | 9 |
| master | 代码 | `tools/kibikv-bench/internal/engine/interference.go` | 243 |
| 主从 | 代码 | `pkg/migration/preflight.go` | 68 |
| 主从 | 代码 | `pkg/proxy/replica_health.go` | 11 |
| 主从 | 代码 | `pkg/topom/engine_persistence.go` | 24 |
| 主从 | 代码 | `pkg/topom/health_report.go` | 281 |
| 主从 | 代码 | `pkg/topom/topom_traffic.go` | 121 |
| 主副本 | 代码 | `pkg/proxy/replica_health.go` | 123 |
| 主节点 | 代码 | `pkg/migration/cutover.go` | 26 |
| 主节点 | 代码 | `pkg/migration/preflight.go` | 78 |
| 主节点 | 代码 | `pkg/proxy/read_routing.go` | 246 |
| 主节点 | 代码 | `pkg/topom/config.go` | 100 |
| 主节点 | 代码 | `pkg/topom/engine_persistence.go` | 24 |
| 主节点 | 代码 | `pkg/topom/function_libraries.go` | 341 |
| 主节点 | 代码 | `pkg/topom/health_report.go` | 59, 239, 241, 264, 272 |
| 主节点 | 代码 | `pkg/topom/parameters.go` | 104, 105 |
| 主节点 | 代码 | `pkg/topom/report_metrics.go` | 123 |
| 主节点 | 代码 | `pkg/topom/topom_group.go` | 555 |
| 主角色 | 代码 | `pkg/topom/context.go` | 36 |
| 主角色 | 代码 | `pkg/topom/health_report.go` | 241 |
| 代际 | 代码 | `pkg/models/master.go` | 34 |
| 代际 | 代码 | `pkg/proxy/master_route.go` | 291 |
| 代际 | 代码 | `pkg/proxy/session.go` | 976 |
| 代际 | 代码 | `pkg/proxy/session_reset.go` | 60 |
| 代际 | 代码 | `pkg/topom/route_journal.go` | 160 |
| 代际 | 代码 | `pkg/utils/redis/sentinel.go` | 34, 402, 445, 469 |
| 切主 | 代码 | `pkg/models/master.go` | 49 |
| 切主 | 代码 | `pkg/topom/function_libraries.go` | 218 |
| 切主 | 代码 | `pkg/topom/health_report.go` | 196, 207, 226, 241, 272 |
| 切主 | 代码 | `pkg/topom/recovery.go` | 42 |
| 切主 | 代码 | `pkg/topom/telemetry_ha.go` | 16 |
| 切主 | 代码 | `tools/kibikv-bench/internal/cluster/topology.go` | 149 |
| 升主 | 代码 | `cmd/ha/main.go` | 475 |
| 升主 | 代码 | `pkg/failover/fence.go` | 225 |
| 升主 | 代码 | `pkg/models/master.go` | 14 |
| 升主 | 代码 | `pkg/topom/context.go` | 36 |
| 升主 | 代码 | `pkg/topom/route_dispatch.go` | 17 |
| 升主 | 代码 | `pkg/topom/route_journal.go` | 87 |
| 升主 | 代码 | `pkg/topom/topom_group.go` | 287, 355, 570, 1062 |
| 升主 | 代码 | `pkg/topom/topom_pitr_guard.go` | 18 |
| 备节点 | 代码 | `pkg/topom/failover_metrics.go` | 12 |
| 新主 | 代码 | `pkg/proxy/forward.go` | 111 |
| 新主 | 代码 | `pkg/proxy/master_route.go` | 282 |
| 新主 | 代码 | `pkg/topom/failover_check.go` | 151 |
| 新主 | 代码 | `pkg/topom/topom_action.go` | 125, 500 |
| 新主 | 代码 | `pkg/utils/redis/sentinel.go` | 469 |
| 旧主 | 代码 | `pkg/topom/failover_check.go` | 151 |
| 旧主 | 代码 | `pkg/topom/ha_candidate.go` | 47, 89 |
| 旧主 | 代码 | `pkg/topom/lease_view.go` | 176 |
| 旧主 | 代码 | `pkg/topom/topom_action.go` | 125, 500 |
| 旧主 | 代码 | `pkg/topom/topom_group.go` | 1063 |
| 选举代际 | 代码 | `pkg/internal/masterprobe/probe.go` | 1 |
| 选举代际 | 代码 | `pkg/topom/telemetry_ha.go` | 16 |
| Group Master | 文档 | `doc/data_migration_zh.md` | 5, 369, 380 |
| Group Master | 文档 | `pkg/shake/README.md` | 58 |
| MASTER | 文档 | `doc/planned_failover_zh.md` | 21 |
| Master | 文档 | `cmd/console/assets/README.md` | 7, 23 |
| Master | 文档 | `doc/architecture_zh.md` | 7, 273 |
| Master | 文档 | `doc/console_operations_zh.md` | 5 |
| Master | 文档 | `doc/console_roles_zh.md` | 7, 11 |
| Master | 文档 | `doc/data_migration_zh.md` | 94, 96, 368 |
| Master | 文档 | `doc/managed_core_zh.md` | 3, 46, 48, 50, 53, 55, 56, 60, 64, 67, 69, 73, 74, 82, 83, 84, 93, 94, 96, 100, 105, 107, 115, 117, 122, 144, 148, 156, 161, 166, 170, 184, 187, 201, 209, 211, 215 |
| Master | 文档 | `doc/opentelemetry_zh.md` | 61, 65, 67 |
| group master | 文档 | `doc/benchmark.md` | 156 |
| group master | 文档 | `doc/redis8_validation_zh.md` | 40 |
| master | 文档 | `doc/architecture_zh.md` | 17, 127, 205 |
| master | 文档 | `doc/benchmark.md` | 147, 148 |
| master | 文档 | `doc/data_migration_zh.md` | 212, 213, 371 |
| master | 文档 | `doc/documentation_review_zh.md` | 46, 116, 187, 212 |
| master | 文档 | `doc/etcd_3_7_implementation_record_zh.md` | 540 |
| master | 文档 | `doc/kibikv_acl_zh.md` | 83, 232, 235 |
| master | 文档 | `doc/managed_core_zh.md` | 46 |
| master | 文档 | `doc/performance_10x_optimization_design_zh.md` | 14, 15, 18, 460, 530 |
| master | 文档 | `doc/pitr_flashback_zh.md` | 41, 70, 82, 126, 148, 152 |
| master | 文档 | `doc/proxy_protocol_extensions_zh.md` | 17, 141, 142, 166, 170, 233 |
| master | 文档 | `doc/redis8_validation_zh.md` | 83, 150 |
| master | 文档 | `doc/runtime_and_recovery_zh.md` | 16 |
| master | 文档 | `doc/valkey9_codis_server_contract_zh.md` | 93 |
| master | 文档 | `doc/valkey9_implementation_record_zh.md` | 13, 28, 103 |
| master | 文档 | `tools/kibikv-bench/README.md` | 47, 49, 76, 96, 134, 159, 197 |
| 主从 | 文档 | `deploy/observability/grafana.md` | 46 |
| 主从 | 文档 | `doc/FAQ_zh.md` | 33 |
| 主从 | 文档 | `doc/architecture_zh.md` | 144, 205, 305 |
| 主从 | 文档 | `doc/capability_boundaries_zh.md` | 51 |
| 主从 | 文档 | `doc/console_roles_zh.md` | 26 |
| 主从 | 文档 | `doc/data_migration_zh.md` | 5, 14, 78, 457 |
| 主从 | 文档 | `doc/history_monitoring_zh.md` | 64 |
| 主从 | 文档 | `doc/kibikv_acl_zh.md` | 228 |
| 主从 | 文档 | `doc/managed_core_zh.md` | 136 |
| 主从 | 文档 | `doc/online_diagnostics_zh.md` | 13, 28, 144 |
| 主从 | 文档 | `doc/pitr_flashback_zh.md` | 78 |
| 主从 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 45, 142 |
| 主从 | 文档 | `doc/read_routing_zh.md` | 30, 31 |
| 主从 | 文档 | `doc/valkey9_codis_server_contract_zh.md` | 10, 45, 193 |
| 主从 | 文档 | `doc/valkey9_implementation_record_zh.md` | 155 |
| 主从 | 文档 | `doc/valkey_kibikv_server_zh.md` | 24, 187 |
| 主副本 | 文档 | `doc/README.md` | 54 |
| 主副本 | 文档 | `doc/backup_zh.md` | 5 |
| 主副本 | 文档 | `doc/capability_boundaries_zh.md` | 14 |
| 主副本 | 文档 | `doc/kibikv_rename_migration_zh.md` | 79 |
| 主副本 | 文档 | `doc/operations_coverage_zh.md` | 49 |
| 主副本 | 文档 | `doc/tls_zh.md` | 68 |
| 主节点 | 文档 | `doc/backup_zh.md` | 23, 51, 52, 86, 106 |
| 主节点 | 文档 | `doc/capability_boundaries_zh.md` | 35, 69, 162 |
| 主节点 | 文档 | `doc/capacity_zh.md` | 3, 14, 18 |
| 主节点 | 文档 | `doc/data_migration_zh.md` | 22, 48, 235, 376, 409, 417, 420 |
| 主节点 | 文档 | `doc/history_monitoring_zh.md` | 64 |
| 主节点 | 文档 | `doc/online_diagnostics_zh.md` | 13, 14, 120, 140, 142 |
| 主节点 | 文档 | `doc/parameters_zh.md` | 46 |
| 主节点 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 292 |
| 主节点 | 文档 | `doc/rdb_analysis_zh.md` | 98, 100, 102 |
| 主节点 | 文档 | `doc/read_routing_zh.md` | 31 |
| 主节点 | 文档 | `doc/smart_balance_zh.md` | 28, 30, 32 |
| 主节点 | 文档 | `doc/tutorial_zh.md` | 170 |
| 主角色 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 101 |
| 代际 | 文档 | `doc/architecture_zh.md` | 103 |
| 代际 | 文档 | `doc/backup_zh.md` | 105 |
| 代际 | 文档 | `doc/opentelemetry_zh.md` | 50, 51 |
| 代际 | 文档 | `doc/planned_failover_zh.md` | 3, 16, 21, 29 |
| 代际 | 文档 | `doc/proxy_stateful_zh.md` | 114 |
| 代际 | 文档 | `doc/read_routing_zh.md` | 27 |
| 代际 | 文档 | `doc/runtime_and_recovery_zh.md` | 16, 54, 112 |
| 代际 | 文档 | `doc/tls_zh.md` | 77, 84 |
| 切主 | 文档 | `doc/README.md` | 70 |
| 切主 | 文档 | `doc/architecture_zh.md` | 104 |
| 切主 | 文档 | `doc/backup_zh.md` | 30 |
| 切主 | 文档 | `doc/capability_boundaries_zh.md` | 7 |
| 切主 | 文档 | `doc/capacity_zh.md` | 16 |
| 切主 | 文档 | `doc/console_operations_zh.md` | 18 |
| 切主 | 文档 | `doc/history_monitoring_zh.md` | 67 |
| 切主 | 文档 | `doc/kibikv_rename_migration_zh.md` | 81, 94 |
| 切主 | 文档 | `doc/managed_core_zh.md` | 100, 187 |
| 切主 | 文档 | `doc/online_diagnostics_zh.md` | 11, 22 |
| 切主 | 文档 | `doc/opentelemetry_zh.md` | 49, 51, 63, 113 |
| 切主 | 文档 | `doc/operations_coverage_zh.md` | 48 |
| 切主 | 文档 | `doc/pitr_flashback_zh.md` | 54 |
| 切主 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 223 |
| 切主 | 文档 | `doc/proxy_stateful_zh.md` | 49 |
| 切主 | 文档 | `doc/runtime_and_recovery_zh.md` | 44, 74 |
| 切主 | 文档 | `doc/tasks_zh.md` | 56 |
| 切主 | 文档 | `doc/tls_zh.md` | 64 |
| 切主 | 文档 | `doc/tutorial_zh.md` | 349 |
| 切主 | 文档 | `doc/valkey_kibikv_server_zh.md` | 157 |
| 切主 | 文档 | `tools/kibikv-bench/README.md` | 74 |
| 升主 | 文档 | `doc/architecture_zh.md` | 102, 105, 155 |
| 升主 | 文档 | `doc/capability_boundaries_zh.md` | 7 |
| 升主 | 文档 | `doc/etcd_3_7_coordinator_contract_zh.md` | 101 |
| 升主 | 文档 | `doc/managed_core_zh.md` | 100, 107, 143 |
| 升主 | 文档 | `doc/opentelemetry_zh.md` | 51 |
| 升主 | 文档 | `doc/runtime_and_recovery_zh.md` | 7, 74 |
| 升主 | 文档 | `doc/tutorial_zh.md` | 347, 351 |
| 升主 | 文档 | `doc/valkey_kibikv_server_zh.md` | 5 |
| 备节点 | 文档 | `doc/managed_core_zh.md` | 46, 56, 64, 106, 205 |
| 备节点 | 文档 | `doc/opentelemetry_zh.md` | 65, 67 |
| 换主 | 文档 | `doc/managed_core_zh.md` | 166 |
| 换主 | 文档 | `doc/proxy_stateful_zh.md` | 87 |
| 新主 | 文档 | `doc/architecture_zh.md` | 103 |
| 新主 | 文档 | `doc/managed_core_zh.md` | 69, 118, 124, 144 |
| 新主 | 文档 | `doc/planned_failover_zh.md` | 29, 31 |
| 新主 | 文档 | `doc/read_routing_zh.md` | 27, 29 |
| 新主 | 文档 | `doc/runtime_and_recovery_zh.md` | 44 |
| 新主 | 文档 | `doc/tutorial_zh.md` | 349 |
| 新主 | 文档 | `doc/valkey_kibikv_server_zh.md` | 157 |
| 新主 | 文档 | `site/README.md` | 84 |
| 旧主 | 文档 | `doc/architecture_zh.md` | 102, 309 |
| 旧主 | 文档 | `doc/capability_boundaries_zh.md` | 136 |
| 旧主 | 文档 | `doc/kibikv_rename_migration_zh.md` | 49 |
| 旧主 | 文档 | `doc/managed_core_zh.md` | 111, 120, 122, 124 |
| 旧主 | 文档 | `doc/operations_coverage_zh.md` | 49 |
| 旧主 | 文档 | `doc/planned_failover_zh.md` | 16, 29, 31, 33 |
| 旧主 | 文档 | `doc/runtime_and_recovery_zh.md` | 44, 76, 78 |
| 旧主 | 文档 | `doc/tutorial_zh.md` | 347, 349 |
| 旧主 | 文档 | `doc/valkey_kibikv_server_zh.md` | 5 |
| 逻辑主库 | 文档 | `doc/valkey_kibikv_server_zh.md` | 34 |
| Master | 其他 | `site/check.py` | 192 |
| master | 其他 | `config/proxy.toml` | 184 |
| master | 其他 | `site/check.py` | 192 |
| 主节点 | 其他 | `config/core.toml` | 64 |
| Group Master | 测试 | `scripts/validation/browser/README.md` | 124, 125, 132, 290 |
| Master | 测试 | `cmd/console/testdata/managed-console.cjs` | 69, 70, 72, 74 |
| Master | 测试 | `cmd/core/election_integration_test.go` | 108, 290 |
| Master | 测试 | `cmd/core/work_integration_test.go` | 470 |
| Master | 测试 | `doc/validation/linux_validation_sop_zh.md` | 176, 179 |
| group master | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 85, 86 |
| group master | 测试 | `doc/validation/performance_10x_zh.md` | 329 |
| group master | 测试 | `scripts/validation/README.md` | 187 |
| master | 测试 | `doc/validation/README.md` | 3, 50, 51 |
| master | 测试 | `doc/validation/deployment_contract_zh.md` | 10 |
| master | 测试 | `doc/validation/env05_linux_regression_zh.md` | 11, 142, 152 |
| master | 测试 | `doc/validation/functional_regression_zh.md` | 77, 182, 204, 207, 209, 215, 382, 430, 484, 542, 611, 669, 736, 772 |
| master | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 25, 27, 85 |
| master | 测试 | `doc/validation/performance_10x_zh.md` | 48, 482, 486, 513, 533, 537, 569, 570 |
| master | 测试 | `doc/validation/proxy_mirror_zh.md` | 18 |
| master | 测试 | `doc/validation/realmachine_checklist_zh.md` | 7, 40, 92, 103 |
| master | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 20, 77 |
| master | 测试 | `scripts/validation/README.md` | 208 |
| master | 测试 | `scripts/validation/browser/README.md` | 160, 207, 212, 221, 237, 316, 317 |
| 主从 | 测试 | `doc/validation/deployment_contract_zh.md` | 11 |
| 主从 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 47, 51, 146, 153, 166 |
| 主从 | 测试 | `doc/validation/functional_regression_zh.md` | 32, 296, 298, 500, 508, 509, 558, 631, 632, 772 |
| 主从 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 137, 139, 278, 335, 486 |
| 主从 | 测试 | `doc/validation/script_coverage_zh.md` | 47, 93 |
| 主从 | 测试 | `pkg/topom/failover_test.go` | 302 |
| 主从 | 测试 | `pkg/topom/ha_shutdown_test.go` | 17 |
| 主从 | 测试 | `pkg/topom/telemetry_ha_test.go` | 54 |
| 主从 | 测试 | `scripts/validation/README.md` | 178, 183 |
| 主从 | 测试 | `scripts/validation/env/setup_cluster.py` | 265 |
| 主从 | 测试 | `scripts/validation/operations/parameters.py` | 87 |
| 主副本 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1799 |
| 主副本 | 测试 | `scripts/validation/operations/parameters.py` | 58 |
| 主节点 | 测试 | `pkg/topom/engine_coordinated_test.go` | 65 |
| 主节点 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1141, 1144, 1351, 2092 |
| 主角色 | 测试 | `pkg/topom/context_test.go` | 45 |
| 代际 | 测试 | `cmd/admin/admin_batch_test.go` | 627 |
| 代际 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 101 |
| 代际 | 测试 | `doc/validation/functional_regression_zh.md` | 321 |
| 代际 | 测试 | `doc/validation/script_coverage_zh.md` | 29 |
| 代际 | 测试 | `pkg/proxy/master_probe_test.go` | 78, 156, 200, 298, 318 |
| 代际 | 测试 | `pkg/topom/master_election_test.go` | 10 |
| 代际 | 测试 | `pkg/topom/telemetry_ha_test.go` | 120 |
| 代际 | 测试 | `pkg/utils/redis/sentinel_observation_test.go` | 37, 43, 74 |
| 代际 | 测试 | `scripts/validation/operations/outbound.py` | 159 |
| 切主 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 154 |
| 切主 | 测试 | `doc/validation/mac_functional_10x_zh.md` | 122 |
| 切主 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 71 |
| 切主 | 测试 | `pkg/topom/migration_recovery_test.go` | 175 |
| 切主 | 测试 | `pkg/topom/route_flow_test.go` | 12 |
| 切主 | 测试 | `pkg/topom/topology_isolation_test.go` | 216 |
| 升主 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 122 |
| 升主 | 测试 | `doc/validation/functional_regression_zh.md` | 60, 299, 365, 460, 465, 484, 511, 541 |
| 升主 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 140, 179 |
| 升主 | 测试 | `doc/validation/script_coverage_zh.md` | 16 |
| 升主 | 测试 | `pkg/proxy/master_route_test.go` | 120 |
| 升主 | 测试 | `pkg/topom/communication_test.go` | 376 |
| 升主 | 测试 | `pkg/topom/coordinator_recovery_test.go` | 250, 254, 270, 275 |
| 升主 | 测试 | `pkg/topom/topom_stats_d5_test.go` | 620 |
| 升主 | 测试 | `pkg/utils/redis/replication_test.go` | 41 |
| 升主 | 测试 | `scripts/validation/README.md` | 186 |
| 升主 | 测试 | `scripts/validation/ha/run_ha.py` | 409, 626, 745, 802 |
| 换主 | 测试 | `pkg/proxy/master_route_test.go` | 94 |
| 新主 | 测试 | `doc/validation/functional_regression_zh.md` | 521 |
| 新主 | 测试 | `pkg/proxy/sentinel_recovery_test.go` | 29 |
| 新主 | 测试 | `pkg/topom/coordinator_recovery_test.go` | 275 |
| 新主 | 测试 | `pkg/topom/failover_test.go` | 351, 363 |
| 新主 | 测试 | `pkg/topom/ha_shutdown_test.go` | 131, 223 |
| 新主 | 测试 | `pkg/topom/migration_recovery_test.go` | 175, 207 |
| 新主 | 测试 | `pkg/topom/telemetry_ha_test.go` | 62 |
| 新主 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 1842 |
| 新主 | 测试 | `scripts/validation/ha/run_ha.py` | 449, 708 |
| 旧主 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 61, 63, 150 |
| 旧主 | 测试 | `doc/validation/functional_regression_zh.md` | 60, 61, 299, 510, 521, 522, 523, 541, 580, 581, 647 |
| 旧主 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 140, 179, 336, 342 |
| 旧主 | 测试 | `doc/validation/script_coverage_zh.md` | 48, 93 |
| 旧主 | 测试 | `pkg/proxy/master_route_test.go` | 94 |
| 旧主 | 测试 | `pkg/topom/failover_test.go` | 347 |
| 旧主 | 测试 | `pkg/topom/ha_shutdown_test.go` | 17, 202 |
| 旧主 | 测试 | `pkg/topom/migration_recovery_test.go` | 175 |
| 旧主 | 测试 | `pkg/topom/topology_isolation_test.go` | 220 |
| 旧主 | 测试 | `scripts/validation/README.md` | 186 |
| 旧主 | 测试 | `scripts/validation/ha/run_ha.py` | 409, 437, 470, 626, 708 |
| 物理主库 | 测试 | `doc/validation/functional_regression_zh.md` | 582 |
| 选举代际 | 测试 | `pkg/proxy/master_route_test.go` | 94 |

### 集群命名

| 匹配词 | 来源 | 文件 | 行号 |
| --- | --- | --- | --- |
| unknown product | Console | `cmd/console/assets/mock-api.js` | 295 |
| 当前 product | Console | `cmd/console/assets/pitr.js` | 198, 434 |
| 产品 | 指南 | `doc/shared/otel_metrics_zh.md` | 19, 438 |
| 产品 | 指南 | `doc/shared/proxy_commands_zh.md` | 27 |
| 产品 | 指南 | `site/content/docs/console/_index.md` | 4, 7, 15, 49, 57 |
| 产品 | 指南 | `site/content/docs/console/records.md` | 7, 11, 12, 17, 37 |
| 产品 | 指南 | `site/content/docs/deployment/_index.md` | 26, 34, 35, 38, 44, 58, 71 |
| 产品 | 指南 | `site/content/docs/deployment/discovery.md` | 2, 4, 7, 11, 20, 30, 32, 34 |
| 产品 | 指南 | `site/content/docs/deployment/plans.md` | 16, 75 |
| 产品 | 指南 | `site/content/docs/deployment/preflight.md` | 16, 28, 60, 62, 67, 68, 86, 92 |
| 产品 | 指南 | `site/content/docs/deployment/upgrade.md` | 14, 18, 26 |
| 产品 | 指南 | `site/content/docs/faq/_index.md` | 9, 36 |
| 产品 | 指南 | `site/content/docs/introduction/_index.md` | 3, 8, 16 |
| 产品 | 指南 | `site/content/docs/migration/_index.md` | 4, 9, 10, 17, 35, 38 |
| 产品 | 指南 | `site/content/docs/migration/api.md` | 17 |
| 产品 | 指南 | `site/content/docs/migration/kibikv.md` | 4, 7, 9, 18, 27, 35 |
| 产品 | 指南 | `site/content/docs/migration/standalone.md` | 9 |
| 产品 | 指南 | `site/content/docs/migration/troubleshooting.md` | 9 |
| 产品 | 指南 | `site/content/docs/migration/verify.md` | 10 |
| 产品 | 指南 | `site/content/docs/monitoring/_index.md` | 25 |
| 产品 | 指南 | `site/content/docs/monitoring/alerts.md` | 27, 37 |
| 产品 | 指南 | `site/content/docs/monitoring/availability.md` | 13, 60, 69 |
| 产品 | 指南 | `site/content/docs/monitoring/coverage.md` | 9, 11 |
| 产品 | 指南 | `site/content/docs/monitoring/grafana.md` | 5, 12, 36, 37, 61, 155, 172, 206, 228, 232, 236, 247, 265, 278 |
| 产品 | 指南 | `site/content/docs/monitoring/health.md` | 11, 18, 20 |
| 产品 | 指南 | `site/content/docs/monitoring/history.md` | 20 |
| 产品 | 指南 | `site/content/docs/monitoring/metrics.md` | 36 |
| 产品 | 指南 | `site/content/docs/monitoring/traffic.md` | 9 |
| 产品 | 指南 | `site/content/docs/operations/_index.md` | 8, 63 |
| 产品 | 指南 | `site/content/docs/operations/acl.md` | 8, 29 |
| 产品 | 指南 | `site/content/docs/operations/admin.md` | 28, 39, 62 |
| 产品 | 指南 | `site/content/docs/operations/auto-cache.md` | 11 |
| 产品 | 指南 | `site/content/docs/operations/backup.md` | 30, 51, 59, 67, 83, 85, 87, 101 |
| 产品 | 指南 | `site/content/docs/operations/benchmark.md` | 21 |
| 产品 | 指南 | `site/content/docs/operations/discovery.md` | 24, 30 |
| 产品 | 指南 | `site/content/docs/operations/groups.md` | 10 |
| 产品 | 指南 | `site/content/docs/operations/ha.md` | 72 |
| 产品 | 指南 | `site/content/docs/operations/metadata.md` | 4, 8, 26, 33, 49 |
| 产品 | 指南 | `site/content/docs/operations/pitr.md` | 19, 23, 30 |
| 产品 | 指南 | `site/content/docs/operations/policies.md` | 8, 36 |
| 产品 | 指南 | `site/content/docs/operations/proxies.md` | 14, 19, 43 |
| 产品 | 指南 | `site/content/docs/operations/proxy-qps.md` | 25, 26, 32 |
| 产品 | 指南 | `site/content/docs/operations/rdb.md` | 12 |
| 产品 | 指南 | `site/content/docs/operations/server.md` | 18 |
| 产品 | 指南 | `site/content/docs/operations/tasks.md` | 41 |
| 产品 | 指南 | `site/content/docs/quick-start/cluster.md` | 28, 37, 120 |
| 产品 | 指南 | `site/content/docs/quick-start/console.md` | 15, 19, 35 |
| 产品 | 指南 | `site/content/docs/reference/agent.md` | 7, 17 |
| 产品 | 指南 | `site/content/docs/reference/versions.md` | 16 |
| 产品 | 指南 | `site/content/docs/security/_index.md` | 20, 40, 42, 44, 48, 52, 54 |
| 产品 | 指南 | `site/content/docs/security/tls.md` | 36, 45 |
| 产品 | 指南 | `site/content/docs/troubleshooting/_index.md` | 8 |
| 产品 | 指南 | `site/content/docs/troubleshooting/backup.md` | 21 |
| 产品 | 指南 | `site/content/docs/troubleshooting/control.md` | 17 |
| 产品 | 指南 | `site/content/docs/troubleshooting/latency.md` | 7 |
| 产品 | 指南 | `site/content/docs/troubleshooting/monitoring.md` | 12 |
| 产品 | 告警 | `deploy/observability/dashboards.py` | 19, 28, 55, 58, 66, 184, 428, 432 |
| invalid product or role | 代码 | `cmd/console/console_users.go` | 99 |
| product name | 代码 | `cmd/admin/admin.go` | 72 |
| product name | 代码 | `cmd/admin/args.go` | 198 |
| product name | 代码 | `cmd/console/main.go` | 642 |
| product name | 代码 | `cmd/core/args.go` | 52 |
| product name | 代码 | `cmd/proxy/args.go` | 65 |
| product name | 代码 | `cmd/proxy/main.go` | 427 |
| product names | 代码 | `cmd/admin/main.go` | 102 |
| product names | 代码 | `cmd/console/main.go` | 639, 790 |
| unknown product | 代码 | `cmd/console/console.go` | 303 |
| 产品 | 代码 | `cmd/admin/deployment.go` | 132 |
| 产品 | 代码 | `cmd/admin/probe.go` | 171 |
| 产品 | 代码 | `cmd/console/main.go` | 502, 560 |
| 产品 | 代码 | `internal/compat/compat.go` | 9 |
| 产品 | 代码 | `pkg/backup/readiness.go` | 84 |
| 产品 | 代码 | `pkg/models/store.go` | 26 |
| 产品 | 代码 | `pkg/monitor/store.go` | 1 |
| 产品 | 代码 | `pkg/ops/queue.go` | 351 |
| 产品 | 代码 | `pkg/proxy/config.go` | 250, 606 |
| 产品 | 代码 | `pkg/topom/config.go` | 85, 114, 189, 318 |
| 产品 | 代码 | `pkg/topom/topom_acl_recovery.go` | 134 |
| 产品 | 代码 | `pkg/topom/topom_api.go` | 56, 958 |
| 产品 | 代码 | `pkg/topom/topom_data_migration.go` | 224, 529, 1521 |
| 产品 | 代码 | `pkg/utils/httpx/strict.go` | 13 |
| 产品 | 文档 | `README_zh.md` | 28, 44, 93 |
| 产品 | 文档 | `cmd/console/assets/README.md` | 71, 73, 77, 82, 86 |
| 产品 | 文档 | `deploy/observability/README.md` | 48 |
| 产品 | 文档 | `deploy/observability/grafana.md` | 9, 21, 41, 43 |
| 产品 | 文档 | `doc/README.md` | 69, 76 |
| 产品 | 文档 | `doc/alerts_zh.md` | 14, 26, 80 |
| 产品 | 文档 | `doc/architecture_zh.md` | 107, 164, 267, 269 |
| 产品 | 文档 | `doc/audit_zh.md` | 28, 35, 47 |
| 产品 | 文档 | `doc/backup_zh.md` | 5, 54, 101, 103, 105, 108, 112 |
| 产品 | 文档 | `doc/build_and_release_zh.md` | 54, 145, 149, 173, 175 |
| 产品 | 文档 | `doc/capability_boundaries_zh.md` | 35, 42, 123 |
| 产品 | 文档 | `doc/cluster_plans_zh.md` | 7, 15, 17 |
| 产品 | 文档 | `doc/console_operations_zh.md` | 7 |
| 产品 | 文档 | `doc/console_roles_zh.md` | 1, 3, 7, 23, 24, 29, 34, 36, 38, 46, 48, 52, 58, 59, 60, 64 |
| 产品 | 文档 | `doc/data_migration_zh.md` | 17, 54, 56, 407, 422, 446, 449, 564 |
| 产品 | 文档 | `doc/history_monitoring_zh.md` | 5, 9, 19 |
| 产品 | 文档 | `doc/kibikv_acl_zh.md` | 83, 139, 145, 155, 157, 214 |
| 产品 | 文档 | `doc/kibikv_rename_migration_zh.md` | 26, 36, 38, 49, 50, 56, 62, 64, 79, 89, 94 |
| 产品 | 文档 | `doc/online_diagnostics_zh.md` | 172 |
| 产品 | 文档 | `doc/opentelemetry_zh.md` | 77, 102, 117 |
| 产品 | 文档 | `doc/operations_coverage_zh.md` | 9, 18, 43, 75 |
| 产品 | 文档 | `doc/parameters_zh.md` | 14 |
| 产品 | 文档 | `doc/performance_10x_optimization_design_zh.md` | 127, 452 |
| 产品 | 文档 | `doc/pitr_flashback_zh.md` | 30, 144 |
| 产品 | 文档 | `doc/planned_failover_zh.md` | 9 |
| 产品 | 文档 | `doc/proxy_mirror_zh.md` | 126 |
| 产品 | 文档 | `doc/proxy_protocol_extensions_zh.md` | 170 |
| 产品 | 文档 | `doc/tasks_zh.md` | 27, 30, 43, 49, 57 |
| 产品 | 文档 | `doc/tls_zh.md` | 68, 70 |
| 产品 | 文档 | `doc/tutorial_zh.md` | 47, 48, 55, 79 |
| 产品 | 文档 | `doc/valkey_kibikv_server_zh.md` | 36 |
| 产品 | 文档 | `pkg/shake/README.md` | 58 |
| 产品 | 文档 | `site/README.md` | 9, 11 |
| 产品 | 文档 | `tools/kibikv-bench/README.md` | 13, 77, 179 |
| 当前 product | 文档 | `doc/architecture_zh.md` | 25 |
| 当前 product | 文档 | `doc/capability_boundaries_zh.md` | 124, 132 |
| 当前 product | 文档 | `doc/data_migration_zh.md` | 22, 371, 445, 511 |
| 当前 product | 文档 | `doc/kibikv_acl_zh.md` | 67 |
| 当前 product | 文档 | `doc/pitr_flashback_zh.md` | 41, 70 |
| 当前 product | 文档 | `doc/rdb_analysis_zh.md` | 14, 35, 52 |
| 当前 product | 文档 | `doc/redis8_codis_server_zh.md` | 204 |
| 产品 | 其他 | `admin/kibikv-core-admin.sh` | 95 |
| 产品 | 其他 | `config/core.toml` | 49, 78, 153 |
| 产品 | 其他 | `config/proxy.toml` | 210 |
| 产品 | 其他 | `deploy/observability/timeline.py` | 158 |
| 产品 | 其他 | `deploy/products/alpha/render.py` | 3 |
| 产品 | 其他 | `deploy/products/beta/render.py` | 3 |
| 产品 | 其他 | `deploy/render.py` | 25 |
| product name | 测试 | `cmd/admin/admin_batch_test.go` | 27 |
| product name | 测试 | `cmd/console/router_test.go` | 182 |
| unknown product | 测试 | `cmd/console/router_test.go` | 219 |
| 产品 | 测试 | `doc/validation/README.md` | 19, 51, 53, 57, 58 |
| 产品 | 测试 | `doc/validation/env05_linux_regression_zh.md` | 33, 79, 80, 113, 136, 165, 167, 171, 177, 199, 211 |
| 产品 | 测试 | `doc/validation/functional_regression_zh.md` | 170, 175, 178, 216, 219, 220, 245, 250, 313, 368, 376, 382, 388, 402, 404, 411, 413, 430, 436, 450, 464, 484, 499, 542, 548, 558, 616, 630, 633, 670, 676, 713, 728, 748, 772, 778, 788, 794, 798, 804 |
| 产品 | 测试 | `doc/validation/linux_validation_sop_zh.md` | 9, 16, 79, 107, 135, 206, 207, 234, 275, 278, 348, 350, 382, 385, 390, 391, 398, 448, 450, 467, 493 |
| 产品 | 测试 | `doc/validation/perf_harness_requirements_zh.md` | 90, 130 |
| 产品 | 测试 | `doc/validation/performance_10x_zh.md` | 225, 716 |
| 产品 | 测试 | `doc/validation/proxy_mirror_zh.md` | 19, 51 |
| 产品 | 测试 | `doc/validation/script_coverage_zh.md` | 17, 42, 74 |
| 产品 | 测试 | `doc/validation/valkey9_adaptation_local_zh.md` | 27, 72 |
| 产品 | 测试 | `doc/validation/valkey9_codis_server_zh.md` | 7, 18, 21, 79, 84 |
| 产品 | 测试 | `pkg/backup/readiness_test.go` | 69 |
| 产品 | 测试 | `pkg/topom/topom_data_migration_test.go` | 545 |
| 产品 | 测试 | `scripts/validation/browser/README.md` | 7, 67, 78, 290, 294 |
| 产品 | 测试 | `scripts/validation/browser/tests/console.spec.js` | 406, 513, 1018, 1038, 1041, 1479, 1643, 1773, 1781, 1783, 1939 |
| 产品 | 测试 | `scripts/validation/operations/backups.py` | 205 |
| 产品 | 测试 | `scripts/validation/operations/console.py` | 80 |
| 产品 | 测试 | `scripts/validation/operations/lab.py` | 1 |
| 产品 | 测试 | `scripts/validation/operations/transfer.py` | 1 |
| 产品 | 测试 | `scripts/validation/pitr/run_pitr.py` | 1194 |

## 检查范围

按本地 acaa027e 加未提交内容核查。由 Git 列出 4,817 个已跟踪和未忽略的新路径，跳过 21 个符号链接及 83 个二进制或非 UTF-8 文件。旧称检查覆盖 4,713 个 UTF-8 文本文件。另查项目文案、英文残留、状态码和高频中文表达，按操作流程对照客户端与服务端。没有执行真实集群操作。

下列 11 个旧称在仓库文本中均为零命中。外部设计稿单独统计。

`管理主　让位　任期　换届　权属　主管就绪　退位　失权　本届　跨届　旧届`

候选复核范围为 1,588 个文本文件。包括 Console 47、用户指南与共享资料 106、告警与看板源文件 3、Go 代码 559、工程文档等 90、测试与验证资料 583 和其他文件 200。另有 3,108 个依赖及上游目录文本和 17 个生成文件，只计入旧称检查。检索不覆盖忽略目录、运行时输入、截图文字或外部系统翻译。

分类按路径划分。候选词分组不对应缺陷数量。建议清单基于代码核查，未进行浏览器逐页走查。文件与行号按本次扫描时的工作区记录。

## “产品”的分布

仅统计出现中文“产品”的行。同一行出现多次只算一行。部分文字可能涉及兼容字段或普通词义。PITR 页的英文 product 另列在核查建议中。

| 来源 | 文件数 | 命中行数 |
| --- | --- | --- |
| Console 页面源码 | 0 | 0 |
| Console 配套说明 | 1 | 5 |
| 用户站内容 | 52 | 150 |
| 共享资料 | 2 | 3 |
| Grafana 源模板 | 1 | 8 |

## 仓库外的设计稿

下表按 Markdown 原文中的出现次数计算，不重复统计配套 HTML。v4 为冻结的评审基线，v4.1 是覆盖部分条款的补充稿。建议在下一版统一名称，保留历史版本供追溯。

| 文档 | 管理主 | 让位 | 任期 | 换届 |
| --- | --- | --- | --- | --- |
| KibiKV-Core-HA.md | 0 | 10 | 94 | 3 |
| KibiKV-Core-Multi-Cluster-HA-v2.md | 12 | 13 | 101 | 5 |
| KibiKV-Core-Multi-Cluster-HA-v3.md | 24 | 13 | 117 | 8 |
| KibiKV-Core-Multi-Cluster-HA-v4.md | 29 | 14 | 138 | 17 |
| KibiKV-Core-Multi-Cluster-HA-v4.1.md | 0 | 0 | 2 | 2 |
| KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md | 4 | 7 | 17 | 11 |

## 保持兼容的范围

保留 `--product`、`product_name`、`kibikv.product`、`--step-down`、`leader.epoch`、`generation`、`config-epoch` 和既有 API 路径。后端枚举、错误码、审计原文和协议字段原样可查，在显示层解释。

etcd Leader、租约、选主、主库切换、CAS、slot 都有特定技术含义。区分任务执行记录和维护窗口，区分是否已确认和是否已成功。更改看板时从源模板生成，避免只改生成文件。

---

KibiKV　·　仅供本地核查　·　文件路径相对仓库根目录　·　源文件快照 6b3c53863df0af
