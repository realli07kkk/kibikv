# 在线诊断

进入 KibiKV Console 的「运维工具 → 在线诊断」。建议先将 Proxy、Dashboard 与 FE 升到同一版。旧 Proxy 会显示未响应。管理面只应开放给可信运维人员，沿用 KibiKV 的 xauth 和网络访问限制。

Dashboard 用各 Proxy 中最早和最晚的时间判断采样窗口是否对齐。延迟窗口允许起点相差 10 秒、终点相差 3 秒。流量窗口的起点和终点各允许相差 3 秒。条件追踪的启动时间允许相差 3 秒。超过对应上限时仍展示样本，标记 `comparable=false`。

## 健康诊断报告

从「在线诊断 → 健康诊断报告」生成，或请求 `GET /api/topom/diagnostics/report/{xauth}`。报告只读 Dashboard 已发布的拓扑、最近的节点样本、告警和采集状态。不会主动探测后端、启用采样、修改路由或执行建议。页面按等级、地址、Group 或脱敏指纹筛选，导出 JSON 始终包含该次报告的全部可见记录及省略数量。

- `coverage` 显示注册节点数、样本覆盖、有效 slot、延迟样本与监控快照状态。采样新鲜度上限为 10 秒与三倍采集周期中的较大值。未采集和过期记为证据不足。本轮探测失败会单列，不能凭此直接决定切主。
- `totals` 统计高风险、需关注、证据不足和提示。`findings` 按以上顺序最多列出 128 条，每条包含资源、依据、固定分类码和建议。`omitted` 为省略条数。仅有提示时总体显示已检查范围内未见异常。
- 优先检查未分配 slot、节点在线状态、主从角色、复制源、待同步 ACL 或策略、slot 迁移队列、证书过期和审计缺口。主节点内存占比达到 85% 提示关注，95% 为高风险。无有效容量上限时不计算百分比。仅同一复制 ID 的偏移差达到 16 MiB 才提示积压。请求至少采到 100 条且 P99 达到 20 ms 时提示检查耗时阶段。
- 开启[历史监控](history_monitoring_zh.md)或告警后，还可使用最近一次扩展快照。快照超过三倍周期与 15 秒的较大值或拓扑摘要不一致时跳过。包括增量错误率和限流拒绝率达到 1%、主节点发生淘汰、广播和业务审计异常等线索。仅在 slot 数据稳定时引用各采样节点自己的热点记录，注明窗口、采样率、DB 和 slot。最大响应超过 64 KiB 只提示核查回复大小。
- 以上阈值用于初筛，业务告警需要单独配置。可选采样关闭时仍能检查拓扑与实时指标。实现见 [实时检查](../pkg/topom/health_report.go) 和 [扩展指标](../pkg/topom/report_metrics.go)。

## slot 归属巡检与异步批次

[巡检实现](../pkg/topom/slot_inspection.go) 在 DBA 或管理员的显式请求中运行。健康报告读取相同拓扑下五分钟内的最多 1024 条异常摘要，按 DB 和组分别更新。只报告发现的非归属键和确认失败的本地索引，没有结果不代表全库核对通过。

- `PUT /api/topom/slots/inspect/{xauth}` 接受 `{"db":0,"group":1,"check_index":true}`。省略 group 查询全部组，每页 64 组，最多并行 8 台，6 秒预算。下一页传原 db、topology 和上一页 next 作为 after。拓扑变化时重新检查。只连接登记主库，校验角色和加载状态，执行 SELECT、SLOTSINFO、SLOTSMGRT-ASYNC-STATUS。只有指定单组并启用 check_index 才追加全量 SLOTSCHECK。错误只返回分类，未完成或跳过的检查不能按零键处理。
- 按稳定 slot 表统计非归属键，不传输键值。每个主库最多展示 128 个错位 slot，其余计入 omitted。迁移、未分配、切主和维护中的 slot 不作归属结论。不同组采样时间有偏差，不能作为自动修复依据。
- `PUT /api/topom/slots/async/{xauth}` 传入 db、group、action（fence 或 cancel）、topology、run_id、target、last_use_ms 和 confirm=true。操作按源 DB 进行，last_use_ms 取自异步连接。再次检查主库和迁移状态。取消和手工恢复 Action 互斥，且要求手工停用 Action。状态复核和引擎命令之间不具备跨进程原子性，需先排除直连工具并发控制。同一 DB 只有一个异步连接。超时不重试。
- 两个接口只向管理面开放，沿用 slots 的鉴权、分权和管理审计。控制台入口见[slot 归属与异步批次](../site/content/docs/operations/slots.md#检查-slot-归属与异步批次)。

## Valkey 内核诊断

`GET /api/topom/diagnostics/valkey/{xauth}?group=1&index=0&command=get&event=command` 默认选择首台登记节点，`group` 与 `index` 必须成对指定。使用 Dashboard 服务身份在同一条连接读取 INFO 和四项 LATENCY 结果，共用 4 秒预算。只有主从角色符合拓扑时才读取。逐项返回状态。实现见 [延迟查询](../pkg/topom/engine_latency.go) 和 [指标提取](../pkg/topom/engine_metrics.go)。

- HISTOGRAM 按一个命令查询，容器命令可能包含子命令。每次至多 64 条直方图，每条最多 128 个桶，上界单位微秒，次数为累积值。结果不是 Proxy 采样窗口内的分布。
- LATEST 只显示内置事件。9.2.2 的后两项分别是累计耗时和计数，缺失时不推算。HISTORY 最多 160 个样本，同一秒取峰值。两者耗时均为毫秒。
- DOCTOR 只提取固定状态和建议类别。空样本、无权限、格式不符和关闭监控分别展示。查询不启用采集，也不执行 RESET。`latency-monitor-threshold`、热点和 COMMANDLOG 的采集设置见[参数中心](parameters_zh.md)。
- 健康报告对 RDB 保存、AOF 写入或重写失败提示严重问题。后台持久化至少 600 秒、内存碎片率达到 1.5 且额外占用至少 64 MiB 时提示警告。最近一次 fork 至少 100 ms 时提示复查发生时刻。连续监测另见[历史指标](history_monitoring_zh.md)与[告警](alerts_zh.md)。

## 延迟与慢请求

先用 1/100、5000 µs、300 秒采样。请求很少时再增加采样比例。全采样会增加时钟读取、分配与汇总开销。表中列出每个 Proxy 的状态、窗口、分母、样本数和丢弃数。重新开始或停止都会清空本轮记录。到期后 API 仍可读最后结果，常规监控会撤下已过期指标。

| 入口 | 行为 |
| --- | --- |
| `GET /api/topom/diagnostics/latency/{xauth}` | 读取快照和各后端独立探测结果 |
| 同路径 `PUT` | 向当前注册的 Proxy 下发临时策略，返回节点确认情况。再次 GET 可获取引擎数据 |
| `GET /api/proxy/latency/{xauth}` 与 `PUT` | 单 Proxy 读取带直方图的明细，或仅配置该进程 |

PUT 需给出三个整数。`{"sample_every":100,"slow_us":5000,"seconds":300}` 表示每个请求独立以 1% 的概率被选中，满 5 ms 的样本进入慢请求环。范围分别为 1 至 1000000、1 至 60000000、10 至 3600。同时置零可关闭并清空。运行期策略仅在目标 Proxy 内存保存，重启或新加入节点会读取自己的 `diagnostics_sample_every` 与 `diagnostics_slow_us`。静态开关默认关闭，分母大于零时持续采样，临时策略覆盖它直到下次重启。操作失败或多端并发时须逐节点回读，不能假定所有节点同时生效。

### 读数

统计最近 6 个 10 秒桶，包含尚未结束的当前桶。按命令和后端各保留至多 128 个独立维度和一个溢出项。各桶从 16 µs 起每翻倍划分为 8 档，取覆盖目标排名的上界并以观测最大值封顶。Dashboard 先合并计数再算 P50、P95、P99、P99.9。节点失联、分母不同、活跃状态或窗口时间不齐会标记 `comparable=false`。此时仅用作问题线索。分位数样本不足时请结合样本量判断。

| 阶段 | 含义 |
| --- | --- |
| `total` | Proxy 已收完整帧，到包含回复的缓冲区完成写出。客户端上传、传输到客户端与业务处理时间在范围外 |
| `route` | 到关键分支入队前，含本地处理、授权、路由、迁移前置操作。全本地命令包含等待有序写回前的时间 |
| `queue` | 后端入队等待到开始编码，包含队列等待和连接阻塞 |
| `roundtrip` | 后端编码、批次、网络、服务端处理、接收和解码 |
| `ordered_wait` | 最后分支结束到有序交付，含合并和前序慢请求等待 |
| `write` | 客户端方向编码、批次与写出等待。经典路径按 Flush 结算，Reactor 按写出字节位置结算 |

仅计一次客户端请求。拆分或重试时用最后结束的后端分支，较早分支的工作可能被路由或并行等待覆盖。每一阶段分别计算分位数，不可相加。Group 由读取时的后端地址映射，拓扑变动时可能为 `unmapped`。单次慢请求中 slot 为 -1 表示本地、合并多个 slot 或未取得 slot 信息。记录不保存参数、值、客户端 IP 或任意未知命令名。每个 Proxy 与 Dashboard 各保留至多 128 条最近慢请求。单客户端最多 1024 个待写回样本，过载、断开或跨到期边界可能丢样。

普通 `stats.ops.latency` 和 InfluxDB、StatsD 的 `latency_samples`、`latency_p50_us`、`latency_p95_us`、`latency_p99_us`、`latency_p999_us`、`latency_max_us` 对应启用中的总延迟窗口。

节点探测通过管理身份发出单次 PING 和 `INFO latencystats`。前者包含 Dashboard 至节点的往返与排队，后者为 Valkey 自身命令统计，窗口和采样率可以与 Proxy 不同。不要用两个分位数相减推算网络耗时。接口未开放、未采集或无权限时显示状态，不用零代替执行耗时。

代码入口见 [Proxy 采样](../pkg/proxy/latency.go)、[Dashboard 汇总](../pkg/topom/topom_diagnostics.go)、[控制台](../cmd/fe/assets/diagnostics.js) 和 [浏览器回归](../scripts/validation/browser/tests/diagnostics.spec.js)。

## 热点与流量

「在线诊断 → 热点与流量」先只读展示后端窗口。选择键采样分母和采集秒数，开始后再从业务入口发请求。建议先用 1/100，低流量可调整为 1/1，观察节点 CPU 和业务延迟。热力图每行 64 个 slot，点击或按方向键选中 slot，Esc 清除 slot 筛选。高亮颜色按当前指标相对最大值的平方根缩放。表格可按调用方、命令、DB、Group 和指纹筛选，流量、空值和写热点可以分开排序。

### API 和敏感数据

- `GET /api/topom/diagnostics/traffic/{xauth}?window=60` 返回当前 Proxy、Group、slot、业务、键、时间分桶和 Valkey 采样。只允许 10、30、60 秒，含未结束的 10 秒桶。短窗口可能只有当前桶。以 `start_ms` 和 `end_ms` 为实际时间。`series[].start` 为桶起点秒数。手动刷新或选择每 5 秒刷新。
- 同路径 `PUT` 接收 `{"sample_every":100,"seconds":300}`。两字段同时置零为立即停采和清空。参数范围分别为 1 至 1000000、10 至 3600。只下发当前注册 Proxy，不写 etcd，不修改后端配置。节点超时、Dashboard 重启、Proxy 重启、成员变动或不同采集批次要重新核对覆盖率。到期冻结最后结果，停止、重新开始或重启 Proxy 后清除。
- Proxy 内部管理端点为 `/api/proxy/traffic/{xauth}`。Dashboard 每轮用 32 个随机字节作为盐，Proxy 和 Dashboard 计算相同的 128 位截断指纹，按 DB 与指纹归并。统计状态不保存明文键、密码或值。显示的 12 位前缀只供定位，悬停可查看完整指纹。ACL 用户名用于归因，未启用 ACL 时列为 `(shared)`。重启 Dashboard 后旧采集无法关联，标记 `different_capture`，需要重新采集。
- `comparable` 为覆盖初筛。若 Proxy 未全部响应、窗口时间偏差、丢弃、到期、拓扑变化、不同分母或批次，不能把结果作为完整集群负载。拓扑摘要包含 slot、组、迁移状态和代理。每台 Proxy 标记独立路由版本，不能跨代理比较版本号大小。读取不同分片不是原子快照，忙时分项和总计会有短暂偏差。

### 统计口径

| 数据 | 含义与限制 |
| --- | --- |
| `totals.requests` | 通过入口认证和准入，且能识别声明键的客户端命令，按有序回复就绪计一次。后端错误计入 errors，不推断脚本运行时动态访问的键。管理命令、未知语法、无键请求不计入 |
| `slots`、`groups` | 1024 个 slot 的全量键访问计数。批量按每个键或键值对计，同一键重复出现重复算。写命令中的源键也按写类统计。slot P99 使用抽样的请求就绪时间，拆分请求的所有键共享该耗时。与请求延迟页的完成写回时间不同 |
| `input`、`output` | 字节按 RESP 协议帧口径计算，AST 路径按规范编码长度。多键输入归属各个键帧及 MSET 值，MGET 回复归属各个元素。其余无法拆分的输入和输出分别记入 `unassigned_input`、`unassigned_output`。该指标只统计协议字节 |
| `cache_hits`、`nil_reads` | GET/MGET 已授权本地命中与空值分开计。RESP2 nil bulk 与 RESP3 Null 均计为空读，长度为零的字符串仍计为字符串。空值包含 MGET 读取非字符串的结果，不能完全等同于数据库中不存在 |
| `keys` | 按请求独立抽样。每 10 秒分 16 个分区，每区按访问量和字节量各维护 32 个 Space-Saving 候选，合并时不把淘汰前的权重加到新键。每 Proxy 和集群最多输出 256 条候选，次数、写、空值和流量均保留名额。存在抽样、替换与截断，候选计数不能用作 slot 分母。用户与命令采用多数投票候选，不代表独占 |
| `clients` | 按用户、命令、DB 汇总已识别请求，字节包含共享部分。每分区每桶至多保留 32 种组合，溢出归入 `(other)`，最多展示 256 项 |
| `nodes` | 单独读取主库及已启用读流量的副本。按真实 DB 和 CRC32 slot 标注归属是否匹配。CPU 核数是同一进程两次 INFO 间 CPU 秒增量除以经过时间，未有足够信息时不显示。内存、网速和 CPU 取自 Dashboard 周期统计，有独立的指标时间 |

Valkey 默认 `hotkeys-top-k=0`。Dashboard 通过 `CONFIG GET` 读取 top-k、采样率和窗口，仅启用时读取 `HOTKEYS GET`，不下发 `CONFIG SET` 或 `HOTKEYS RESET`。配置 K 大于 2048 时跳过采集，节点列表最多显示 256 条。空窗口、未开启、权限或版本不支持、超时和已过期分别显示。后端只提供上一完整窗口的估算 QPS，可能包含空查询。`collected_ms` 为实际读取时间，`stale_ms` 是前端建议刷新界限，取 5 秒与配置窗口两倍的较大值，不能反推内核窗口结束时间。

高频小字符串读提示评估短缓存，重复空值先检查回源，超过 64 KiB 的回复优先检查带宽与并发，集中写入建议拆分业务键。建议基于当前样本，均不自动改变数据或路由。窗口有效时可从候选进入[限时缓存规则](proxy_hot_key_cache_zh.md)，核对键名、DB 和目标节点后手动启用。

实现见 [键识别](../pkg/proxy/traffic_keys.go)、[流量采集](../pkg/proxy/traffic.go)、[Dashboard](../pkg/topom/topom_traffic.go)、[Valkey 解析](../pkg/utils/redis/hotkeys.go) 和 [热力图](../cmd/fe/assets/traffic.js)。

## 客户端会话

在「在线诊断 → 客户端会话」查询当前注册代理。支持精确 IP、账号、DB、最后命令、最短空闲秒数筛选。每个节点各自按 Session ID 升序分页，页面排名为该节点所有匹配连接的前 20 个分组。节点失联或旧版不支持时显示不可用，汇总只包含响应节点。两次查询间连接可能增减。

`GET /api/topom/diagnostics/sessions/{xauth}` 可用 `target` 指定 Proxy token。省略时查询全部。查询参数为 `ip`、`user`、`db`、`command`、`idle`、`group=ip|user|db|command`、`page`（从 1 开始）和 `size`（每节点 1–200，默认 40）。`boot` 标识 Proxy 进程的一次启动。流量汇总中的“调用方”只表示账号，会话中的 IP 是 TCP 对端。只对可信管理网开放。

实现见 [会话快照](../pkg/proxy/session_view.go)、[多节点查询](../pkg/topom/topom_sessions.go) 和 [会话控制台](../cmd/fe/assets/sessions.js)。
会话页可用 `sort=qps|bytes|pending` 按上一完整秒的命令数、连接存续期的累计收发字节或等待按序交付的请求数降序排列。分组按当前仍在线的匹配连接求和，连接关闭后其累计值移出。字节数为客户端连接读写计数，可包含尚未解码的数据。积压不包含已经交给输出缓冲区的回复。并发快照只反映采集时的近似状态。

`rows` 与 `groups` 增加可省略的 `receiving_bytes`、`request_bytes`、`backend_bytes`、`reply_bytes`。依次对应尚未切分的输入、已受理请求的输入、其中仍在共享后端排队或等待回复的部分、待交付的回复。后端占用以父请求为单位，按第一个分片入队和最后一个回复配对更新，同一请求不按分片数重复累计。详见[资源的持有者](runtime_and_recovery_zh.md#资源的持有者)。

每节点新建连接统计覆盖最近 10 个完整秒，独立于筛选条件，包含已经离开的短连接。每秒前 1024 个不同 IP 独立计数，其余进入 `(other)`。可设置页面建连提醒阈值。IP 备注保存在本机浏览器。

展开节点下的「独享后端连接」可按会话 ID 核对用途、后端地址、账号和剩余配额。汇总口径及回收条件见[独享连接](proxy_stateful_zh.md)。

### 批量终止连接

在允许操作的 Proxy 开启 `session_admin_kill_enabled`（默认关闭）。勾选当前页面的连接，核对节点、连接 ID、地址、账号与 DB 后确认。选择后自动暂停刷新。已转发的写入仍可能执行，客户端也可能立刻重连。

`PUT /api/topom/diagnostics/sessions/close/{xauth}` 接收 `{"confirm":true,"targets":[{"token":"节点 token","boot":"进程标识","id":123,"address":"127.0.0.1:12345","user":"default","db":0}]}`。每次最多 128 个不同目标，禁止按模糊条件直接断开。Proxy 按查询时的字段复核，逐条返回 `requested`（已请求中断）、`stale`（快照失效）、`disabled`（未启用）或 `unconfirmed`（节点未确认）。结果未知时重新查询，避免盲目重试。此接口不依赖 RESP 侧的 CLIENT KILL。

## Server 命令日志

在「在线诊断 → Server 日志」按需读取各组主节点和副本。慢命令以微秒表示后端执行时间，不包含 Proxy 排队和网络等待。大请求与大回复以字节计，一次命令可能涉及多个键，不能用它推断单键内存占用。

`GET /api/topom/diagnostics/server-logs/{xauth}` 使用以下查询参数。

| 参数 | 含义 |
| --- | --- |
| `kind` | 默认 `slow`，使用 `SLOWLOG GET N`。仅当该命令不受支持才尝试 `COMMANDLOG GET N slow`。另可选 `large-request` 或 `large-reply`，使用对应 COMMANDLOG 类型 |
| `group`、`role`、`node` | 可按 Group ID、primary 或 replica 角色、已登记的节点地址限制范围 |
| `limit` | 单节点最近记录数及最终返回上限，1–100，默认 50 |
| `command`、`since`、`minimum` | 在取回的记录中按命令、起始 Unix 秒、最小微秒或字节数过滤 |
| `order` | `time` 默认最新优先，`value` 按耗时或大小降序 |

聚合按节点返回状态和读取、匹配、格式异常数量。每轮并发至多 8，超时或拒绝访问会保留其他节点的结果。节点时间有偏差时跨节点顺序仅供参考。空日志可能是未采集、日志已轮换或未达到记录阈值。只读取现有配置下的记录，不设置阈值、不执行 RESET。ID 只在单节点、单类型内有意义。

原始命令参数、客户端地址与名称、后端错误原文不会进入返回数据，未知命令统一显示 `(unknown)`。项数含命令名，后端可能已经截断参数。见 [Dashboard 聚合](../pkg/topom/topom_server_logs.go) 和 [控制台](../cmd/fe/assets/server-logs.js)。

## 大请求、大回复与候选内存

「热点与流量」下的整条命令排行在原采样窗口内，按请求、回复两种 RESP 字节数分别保留候选，每 10 秒每个分片各保留至多 16 条，聚合最多各 32 条。接口为 `large_requests` 和 `large_replies`。多键请求的 `slot=-1`，只显示键数。单键表另列 `max_request`、`max_reply`，仅含能归属该键的部分。两种排名均受采样与局部保留上限影响。

选中 Proxy 采样候选点击「确认内存」。页面向 `PUT /api/topom/diagnostics/traffic/memory/{xauth}` 提交 `confirm=true`、本轮 `capture_id`、候选 `id`、`db`、`slot` 和 `token`（取候选的 `source_token`）。没有明文键输入。Dashboard 选择有样本的一个节点、校验拓扑和主节点。Proxy 只接受本轮当前候选堆中存在的条目。每个代理仅保留最近一次检查，发布间隔至少 5 秒。同时最多等待一个候选。

代理在 30 秒内且采集未结束时，下一次命中相同 DB、slot 及指纹的请求会触发检查。只临时复制最多 4096 字节的键供一次后台查询，完成后清除，不将其加入统计和管理结果。业务请求失败时不会发起探测。ACL 模式沿用命中请求身份及其 DB 约束，其他情况用现有后端身份，在独立连接上选择对应 DB 后查询主节点 `MEMORY USAGE key SAMPLES 5`。不改变权限和后端配置。

在流量接口的 `proxies[].memory` 查看状态。仅 `ok` 时 `bytes` 有效，表示此次抽样的内存估计值，非整批大小或精确历史值。无访问或键过长可能过期，键已删除显示 missing。采集重启、slot 迁移或主从变化后需重新确认。遇到未支持、权限不足或网络问题时仍可查阅 Proxy 流量。见 [候选确认](../pkg/proxy/traffic_memory.go)、[排行](../pkg/proxy/traffic_large.go) 和 [管理入口](../pkg/topom/topom_traffic_memory.go)。

## 异常命令与错误码

「在线诊断 → 请求延迟」中的异常排行复用延迟采样，默认关闭，与慢请求阈值独立。Dashboard 延迟接口返回 `errors`（命令、错误码、发生次数和该命令样本数）、`error_counts`（各码合计）、`error_sources`（支持且报告的节点数）和各代理的 `error_counts`。慢请求新增可选的 `error_code`。节点未启用、版本不支持或失联时不参与错误样本占比。不同分母、窗口或覆盖率的结果不可直接比较。

统计以客户端收到的顶层回复为准，合并请求只计一次，不展开数组内的错误。命令最多 128 个独立系列，溢出归入 (other)。使用固定错误码，例如 WRONGTYPE、NOAUTH、NOPERM、OOM、NOSCRIPT、TRYAGAIN。自定义码归入 OTHER，不保留原文。RATE_LIMIT、BACKEND_IO、OUTPUT_IO 分别代表代理限流、后端通信异常和写回失败。输出失败时以最终交付状态为准。见 [错误码识别](../pkg/proxy/error_codes.go) 和 [延迟汇总](../pkg/topom/topom_diagnostics.go)。

## 条件追踪

在「在线诊断 → 条件追踪」选择全部当前节点或单个 Proxy，填写至少一项条件，建议从 1/100、120 秒开始。可每 3 秒刷新。独立于普通延迟和热点采样，默认关闭，不访问 Valkey 管理接口。

- Dashboard 使用 `GET /api/topom/diagnostics/trace/{xauth}` 查看节点和最近记录，向同路径 PUT 下发临时策略。示例为 `{"operation":"start","sample_every":100,"seconds":120,"match":{"command":"MGET","source":"192.0.2.0/24","db":0},"min_us":5000}`。可加 token 指定节点。Proxy 内部路径为 `/api/proxy/trace/{xauth}`，启动时还需要本轮 32 字节随机盐的十六进制值 salt。
- 按请求以 1/sample_every 概率抽取，分母 1 至 1000000，持续 10 至 3600 秒。match 复用限流的 source、user、db、command、access、key、key_type、key_base64、slot 和 group。精确键、前缀或单星号模式仅在匹配期间使用，有效期内存在目标 Proxy 内存中，管理链路须受保护。禁用 ACL 时按 default 匹配，共享账号显示 (shared)。还可按顶层 client_id、min_input 和 min_output（字节）、min_us（微秒）和 errors_only 过滤。客户端 ID 只在单台 Proxy 进程内唯一。仅追踪已通过身份验证的业务请求，跳过 AUTH、ACL 和 QUIT。可观察限流以及其后命令检查、后端和输出错误。
- 每个客户端请求只记一次。记录从进入准入检查至写回结束的时间和各阶段耗时。响应长度按原始帧或 RESP 编码估算，未取得回复时可能为 0。多键条件必须由同一个声明键满足，key_id、key_slot 和 group 取首个匹配键。未指定键条件时取首个声明键。slot 和 backend 仍对应最后完成的后端分支。来源与键按采集批次做带盐指纹，不存储 IP 原文、参数、值和错误正文。
- 每个 Proxy 同时最多跟踪 2048 个在途请求，最近 256 条按写回顺序覆盖。selected 为采样后通过入口条件的请求数，accepted 还需通过耗时、响应大小和错误条件。丢弃计入 dropped，正常覆盖计入 overwritten。Dashboard 跨节点按完成时间倒序保留最近 256 条，截断计入 truncated。缺少节点、拓扑变化、采样批次或窗口不齐、过期、丢弃和截断都会标记不可比。不同批次独立显示，指纹不可跨批次关联。
- 到期释放过滤条件，保留最后结果。新一轮覆盖目标节点的上一轮。用 `{"operation":"stop","capture_id":"本轮标识"}` 停止并清空匹配批次，传 token 可限制节点。不传 capture_id 会清空目标的任意批次。节点未确认须回读核实。切换 Dashboard 后可按节点返回的批次逐个停止。重启 Proxy 不保留策略或记录。

## 真机验证脚本

检查 GET 延迟直方图、开启 LZ4 后重连的复制链路和持久化指标。按 DB 核对阻塞会话、独享连接和批量关闭。短连计数只纳入完整秒。Server 慢命令、大请求和大回复逐条对照内核日志 ID、读数和脱敏结果。

[联调用例](validation/script_coverage_zh.md)包括 `ops-engine`、`ops-sessions`、`ops-server-logs`。

## 监控链路与受限摘要

[MonitorStatus](../pkg/topom/monitor_status.go)在健康视图内汇总 Dashboard 采样、历史写入、告警评估和本进程的信号出口。[告警摘要](../pkg/alert/summary.go)仅含计数、状态和时间。快照统计和事件计数只从同拓扑、时效合格的当前帧提取。缺少监控帧不补历史均值。直接启用 OTLP 但没有历史与告警时，还需从接收端独立读回。

[监控链路](../cmd/fe/assets/monitor-status.js)以只读方式复用现有健康报告。总览的自动和手动刷新共用 `monitor:refresh`，请求在途时跳过重复触发，请求失败或覆盖数据不完整时保留同一产品的上次样本和时间，切换产品时清空旧结果。[诊断包](../cmd/fe/assets/health-report.js)在浏览器内按明确字段和标量类型选择，只提取版本号、修订片段、数量、开关、采样统计和固定枚举。采集帧、告警存储与通知状态只接受已知值，缺少或类型不符的字段不展开。不扩展任意响应、事件详情、发现对象和动态标签。预览和下载使用同一份文本，刷新或换产品后清空。完整报告仍有资源标识，不适合直接对外分享。参见[用户巡检页](../site/content/docs/monitoring/health.md)。
