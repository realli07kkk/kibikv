# 路由顺序、资源预算与接管后待核对事项

租约模式的只读核对、接管前的操作记录归档和任务执行记录见[共享 Core 运维接管](managed_core_zh.md#第四阶段运维接管)。

入口见[架构](architecture_zh.md)。现场步骤见[接管后待核对事项](../site/content/docs/operations/recovery.md)和[连接与 Pipeline](../site/content/docs/operations/proxy-tuning.md)。本页记录实现约束与故障注入方法。涉及 Linux 的发布结论以[真机索引](validation/README.md)为准。

[受管升主](managed_core_zh.md#切换隔离与原主库重新加入)先核对隔离版本号、原操作阶段、真实角色和全部 Proxy 的确认结果。可能提交之后禁止补发。即使路由已恢复，也要确认原主库已按隔离恢复流程重新加入后再停止管理。重新选主后，缺少完整三方证明的迁移继续保持冻结。

[共享 Core](managed_core_zh.md) 还需核对目录与名称占位。停集群或解除孤锁不会交回单机管理权。受控停止管理需独立处置状态待确认的资源和任务。租约模式请按[控制面接管边界](managed_core_zh.md#接管边界)核对阶段、目标和操作 ID。通用解锁只允许处理持久锁，禁止强删租约锁。

共享 Core 的当前快照、诊断视图和历史回执使用不同的版本依据，见[版本边界](managed_core_zh.md#试排核对与版本边界)。各入口还须核对本轮启动标识、目标摘要和回执。版本已前进时，旧进程的确认不能替换新进程的核对。

## 主库与 slot

| 状态的所有者 | 版本与作用域 | 何时失效 |
| --- | --- | --- |
| Core | 锁创建 revision、本次持锁期间的下发序号。Proxy 按 slot 接收 | 旧发送者、旧序号或相同版本但内容不同的请求不能覆盖新路由 |
| Group | [MasterEvidence](../pkg/models/master.go) 记录来源、Sentinel 配置版本和主库提升版本 | 覆盖已有记录时，若主库提升版本相同，Sentinel 配置版本必须更高。主库提升版本增大时，Sentinel 配置版本也不能回退 |
| Router | 全表快照版本与每个 slot 的路由版本独立变化 | 全表扫描仍依赖完整视图。事务与写确认只看实际依赖的 slot、原连接和会话身份 |
| Core slot 迁移执行器 | slot 动作、两端组及迁移参数 | 选举、暂停、维护或相关拓扑改变时让旧执行器退出。独立发布 QPS 不要求重扫 DB |

主库的多个共享连接按前端会话选定队列。[用户连接池](../pkg/proxy/router.go)用用户名、凭据摘要和凭据版本（认证时的 ACL 修订号）区分用户身份，再按 DB、协议和目标地址选择连接。原始帧、解析请求和拆分子请求沿用同一会话标识。后端暂时断线时不另选空闲 writer 越过积压请求。已提交写入丢失回包时不自动重发。副本挑选仍使用请求种子。跨客户端、跨主库、缓存命中和副本读取均不推导出全局顺序。默认主库并行度保留 1。

[会话排空](../pkg/proxy/session_flow.go)以有序写回的完成计数为准。读循环先登记待完成序号再复查计数，写循环和 Reactor 到达该序号时通知。断开、引擎关闭和超时都能终止等待。通知可合并，旧通知不能越过新的请求。

### 共享连接与背压

[Legacy 读循环](../pkg/proxy/buffered_commands.go)只收集已在缓冲区内的完整小命令，不等待凑批。启用原始帧路径且未开启遇错断开时，普通 RESP2 单键请求可以带末尾一次多键 MGET 或 EXISTS。每批上限取 32、会话和后端流水线限制的最小值，输入合计不超过 8 KiB。每条仍独立准入，半包、状态切换、ACL、读策略、命中时延采样、缓存或镜像等不满足条件时结束收集。达到字节高水位先交出已计费请求再等待，避免读循环等待自身。

[完整短帧](../pkg/proxy/redis/buffered.go)可在解码前借用读缓冲，预览结果绑定流中的实际位置。异步投递之前必须转移到自有字节或复制参数，切换读取入口后重新解析。非规范帧、超出短帧范围的头部或半包沿用流式路径。[限额解码](../pkg/proxy/redis/bounded.go)把短标量或单元素指针与节点一起分配，原长度和结构预算仍在分配前校验。

[共享投递](../pkg/proxy/shared_pipeline.go)先非阻塞地选出每条命令的连接并持有相应 slot。失败先释放全部试探引用，整批走普通分发。按连接预留连续位置，容量不足就沿用逐条入队。写端一次刷出的请求可以[成组交给读端](../pkg/proxy/backend_replies.go)，等待配对的窗口仍按实际帧数占用。读端断流时先唤醒写端，收齐已写出且正在交接的请求。写端收回空闲写权、清理旧队列并关闭交接通道后，读端才返回当次失败和后续未确认请求的错误，避免下一条新命令被旧连接清掉。前端按输入顺序交还响应。见[流水线与回退](../pkg/proxy/buffered_commands_test.go)、[响应窗口和断流](../pkg/proxy/backend_replies_test.go)。

[前端队列](../pkg/proxy/request.go)先登记共享请求及队列占用。若队列原来为空、写协程已休眠，且第一条前端请求本身已交给共享后端，可将唤醒推迟到回复或错误到达。登记后检查完成标记，发布后复查通知是否已经发生，覆盖后端先于前端入队完成的情况。后续入队和关闭仍可唤醒写协程。缓存命中、本地回复、独享路径和需要合并子请求的父请求沿用原通知。后端只负责发通知，不接触前端的环形队列内容或客户端套接字。

[空闲写端](../pkg/proxy/backend_output.go)只在原 writer 休眠时发布。Legacy 的小型原始帧和逐键拆分可在同一条明文 TCP 连接上尝试一次非阻塞写。借用前复核连接、队首、编码空间和回复窗口。原 writer 唤醒后先撤销写权并等持有方退出。写出部分字节时仅由原 writer 续写缓冲中的后缀，不能重新入队。遇到明确错误即按未确认处理。TLS、绑定 ACL 身份、RESP3、写确认、跟踪、读策略、时延采样以及不支持该 I/O 的平台走原路径。见[短写、关闭与回退](../pkg/proxy/backend_output_test.go)。

关闭多键合并时，[逐键拆分](../pkg/proxy/shared_split.go)在不超过 128 键、拆分后不超过 8 KiB 且符合后端流水线限制时，尝试按稳定主库连接传递请求。每条共享连接至多同时持有一组这种拆分。每个实际 slot 持有引用到所属组完成。单连接直接使用父请求，多连接按原始键序还原重复值、计数及首个错误。遇到迁移、锁定 slot、需要选副本、连接名额不足或过于分散等情况，发送前退回逐键分发。两条路径都逐键发送、解码和计费。对于已在缓冲中的连续 `+OK` 或仅含 `:0`、`:1` 的回复，[解码器](../pkg/proxy/redis/buffered.go)逐条核对后才统一推进读取位置。半包及其他值回退到常规解码。中间返回业务错误仍收齐后续回复。见[默认配置的命令数](../pkg/proxy/shared_flow_test.go)及[错误次序与引用归还](../pkg/proxy/split_pipeline_test.go)。

会话负责绑定身份、DB 和读策略。[多键路由](../pkg/proxy/multikey.go)只在打开合并后才把同一后端的多个键编为一条命令，按实际后端组数分配子请求，保留原始位置来处理重复键、副本轮转和缓存回填。单个后端能直接转发整个请求时不创建子请求。试探失败时先释放全部引用再逐键回退，独享连接在首条发送前检查整批路由。见[多键与缓存检查](../pkg/proxy/multikey_flow_test.go)。

### 拓扑变化与确认

[slot 依赖](../pkg/proxy/slot_dependencies.go)为每条写确认连接记录已经写过的 slot，合并命令登记所有参与 slot，事务临时绑定在撤销时释放。每次替换某个 slot 的路由状态都会递增该 slot 的路由版本，因此能识别 A → B → A 的变化。相同版本事实的重复通知及有版本的同路由刷新不排空会话。兼容旧手工刷新时，无版本的显式填充 slot 仍可作为排空屏障。

[主库裁决](../pkg/proxy/master_route.go)在 Proxy 同时检查迁入、迁出两端。监控每轮须有多数 Sentinel 响应，每组取最高有效 `config-epoch`，同一配置版本报告不同地址时不发布。重建订阅前后复核监控实例。Core 将已接受的事实写入组记录，在迁移中遇到主库切换则记录待应用候选，等旧执行器退出。Proxy 先发现新主库时可独立改投新地址并暂停该 slot 副本读。普通旧地址重发可推进下发水位，不能改回原主库。涉及锁定 slot、解锁或归属调整的冲突直接拒绝。

[订阅与查询](../pkg/utils/redis/sentinel_watch.go)由各进程的后台任务持有，退出时取消网络调用和退避并等待订阅退出。收到不同地址时，Proxy 和 Core 通过[独立探测器](../pkg/internal/masterprobe/probe.go)核对进程别名。每个实例最多并发 8 个地址，单地址 100 毫秒、整轮 500 毫秒，含排队、TLS、认证与 INFO。等待锁、协调器提交、排空在途请求和下发路由另计。只有两个非空 run_id 相同才算同一进程。无法核实时，Proxy 沿用选举地址，[Core](../pkg/topom/master_election.go)只接受已登记地址。

[Proxy 别名复核](../pkg/proxy/master_alias.go)区分同一进程、不同进程和身份未明。超时、请求失败或整轮预算耗尽未执行都属于未明。Proxy 先采用 Sentinel 选举地址，按组保留旧地址和重试次数。只有 Sentinel 在同一配置版本下再次报告当前地址才额外探测，最多两次，不启动定时任务。每轮都重新读取两端标识。确认是不同主库进程后停止重试，确认同一进程后校正地址，保留首次偏离时间和逐个 slot 的副本读保护。新证据、对当前地址的确认或组退出会清理旧复核状态。

Core 的新下发携带完全相同的 Sentinel 证据但地址不同时，即使自动重试已用尽，也能在整个批次应用前独立核对一次。拒绝使用过期锁版本的请求，不为同版本重放放宽幂等规则。同组同证据有多个目标时不采纳别名。复核只对本次下发的指定组、证据和地址有效，迁入迁出两端都通过才改址或解锁。其他 slot 跟随改址但仍须逐个 slot 确认。确认主库不同或无法核实的冲突仍按原规则处理，不能靠提高下发序号解除保护。

探测不持有 Proxy、Router、Topom 的状态锁或拓扑写锁。重新持锁后核对订阅实例，Proxy 逐组复核主库事实、待复核状态及两端 slot 的不可变状态与下发记录，下发路径还会重新检查锁版本和下发序号，Core 复核组版本和成员快照。无关组可继续提交，过期结果不算一次成功轮询。测试见 [Proxy 迟到探测](../pkg/proxy/master_probe_test.go)、[Core 别名复核](../pkg/topom/master_probe_test.go)和[共享预算与取消](../pkg/internal/masterprobe/probe_test.go)。

确认时需要匹配地址，并遵守已提供的配置版本。旧版不带配置版本的同一地址确认仍受支持。无 Sentinel 时，显式提升在核实节点实际角色后递增该分组的主库提升版本，保留已接受的 Sentinel 配置版本。整套重建 Sentinel 使其配置版本低于已保存下界时，要先查明监控历史和物理角色，不能靠重启 Proxy 或增大下发序号覆盖下界。Proxy 的本地观察在本进程内有效，冷启动仍依赖 Core 的持久事实和新一轮观测。

## 路由下发和接管

[slot 表恢复](../pkg/models/store.go)对支持精确快照的协调器直接读取单个脏 slot。2–32 个脏 slot 且能放在同一事务内时用 `ReadBatch`，超出事务上限或冷启动仍使用一次 `ReadPrefix`。空记录进入解码校验，缺失键才生成空映射。读取错误原样返回。生成路由时，无动作和 pending slot 按组复用本次入口的副本顺序，每个 slot 仍有独立可写的数据。准备、锁定、迁移和完成阶段逐个 slot 生成。

1. [下发计划](../pkg/topom/route_dispatch.go)在拓扑写入串行区内复制 slot、组及 Proxy 清单，登记受影响的组。执行 DNS、持有者核对、回执写入和 Proxy HTTP 时释放普通状态锁。最多 8 个 Proxy 同时接收请求，地址解析与整轮 HTTP 共享 5 秒预算。IP 字面量直接使用，域名解析不持有缓存锁，单次上限 50 毫秒。取消时丢弃未完成的 slot 表，接管后待核对事项、重新初始化和滚动升级探测也受各自调用时限约束。所有必要入口均须完成。锁与协调器本身有独立开销。旧拓扑写入不能跨过本轮提交。
2. 下发前将批次 ID、意图摘要、锁版本、目标入口和 slot 范围写到 `/codis3/{product}/route-journal`。进程在发出与收回之间退出时默认为 `unknown`。完成后再次核对持有者及相关拓扑，再写各目标结果。写响应不明时先重读。真实 etcd 端同时校验持有者、业务 revision 和 key 的 MVCC 版本。
3. `PUT /api/proxy/fillslots/{xauth}?receipt=1` 请求[实际执行结果](../pkg/route/contract.go)。无参数继续返回 `"OK"`。旧 Proxy 的应答记 `legacy`，允许兼容流程完成，仍需按实际 slot 表复核。检查摘要时保留各入口自己的主库模式及副本层次，排除发送序号和单独比较的主库证据。
4. [日志](../pkg/route/journal.go)只保留未收敛范围和最近完成的批次。`not_sent`、`unknown`、`confirmed`、`legacy`、`master_conflict` 分开保存。只有入口都应答且未冲突 slot 均可核对时才缩小待处理范围。同一入口在交叠 slot 上的原主库冲突随新意图落盘。`conflicting_groups` 可同时出现在 `not_sent`、`unknown` 或 `legacy` 上，只有具备可核对摘要的新回执才能确认相应组。后台只按当前已提交的稳定拓扑重新计算，锁定 slot、维护、提升及未完成 slot 迁移交回相应状态机。
5. [针对异常节点再次探测](../pkg/topom/topom_stats.go)依据不可变成员视图验证目标和采样顺序。前台结果不等待慢入口。共享统计合并使用有界等待，`coordinator.deferred_probes`、`skipped_probes` 区分延后和跳过。发布统计不能替代提升前对角色和复制历史的复核。

`stats.coordinator` 中的 `probe_batches`、`probe_network_ns` 和 `probe_publish_ns` 分别累计针对异常节点再次探测批数、采集耗时和调用者等待发布的耗时。后续异步合并不再次计时。

### HA 提升与入口停服

[Proxy](../pkg/proxy/stop_receipt.go) 每次启动生成随机凭证，只把摘要 `stop_digest` 放入纳管模型。收到 Core 的启动地址后，在关闭监听、路由、后端和后台任务后才通过 `PUT /api/topom/proxy/stopped/{xauth}` 回报。请求体最多 1 KiB。开启控制台分权时只接受 Proxy 服务身份。[Core](../pkg/topom/topom_proxy.go) 核对 token、启动时间与摘要，回执只在本次运行中有效。重复上报幂等，同 token 的新进程不能沿用回执。旧版组件、Core 重启、直接断电或回调失败均按未确认处置。

只有[无 Sentinel 的自动提升](../pkg/topom/topom_group.go)和同一候选的恢复允许延后已停服入口的路由。已登记入口不能全数延后。准备、回退和最终发布均保留目标，退出进程在日志中记为 `not_sent`，其他入口仍须应答。候选的身份、复制历史、断链上限及主库冲突检查保持不变。人工提升、计划切换和 slot 迁移仍走全体确认。

分区恢复后，若入口锁定 slot 已完成而 HA 复核不再支持主库切换，Core 只在能证明**从未提交升主命令**时考虑保留原主库。新记录在 `prepared` 持久化 `ha_unsubmitted`，发出角色命令前必须先持久化清除该标记。旧记录、写入不确定、已下发或已主库切换、计划切换、Sentinel 及仍有停服入口时均不可用这条路径。

[重新探测](../pkg/topom/ha_candidate.go)要求原主库与所有副本同一复制历史，候选进程身份不变，副本都已连回原主库、同步结束且偏移一致。发布原路由前先回写 `preparing`，任何中断后都要重新锁定 slot。仅在全部入口发布成功后清除提升记录。此路径不发角色命令，不放宽 50 秒保护，不自动执行原主库回挂。回归见 [ha_shutdown_test.go](../pkg/topom/ha_shutdown_test.go) 和 [ENV-05 分区复验](validation/env05_linux_regression_zh.md#分区恢复与高可用)。

[后台核对](../pkg/topom/route_journal.go)只剩已确认停服的入口时暂停重复下发。入口重启先全量初始化，随后按稳定拓扑补发并清除待核对记录。见[同机停服与重入测试](../pkg/topom/ha_shutdown_test.go)。恢复原主库仍需外部隔离和核对。

自动提升用 [maxdownSeconds](../cmd/ha/main.go) 从检查间隔计算上限。[PromotionCandidate](../pkg/topom/ha_candidate.go) 要求副本已报告断链，并核对副本的断链计数。云端停机、复制链报断和入口恢复可能发生在不同时刻。超过上限后，即使入口已恢复下发，仍须通过候选复核。参见[三机故障记录](validation/functional_regression_zh.md#615-env-05--三机保护与恢复)。

## 计划退出与停服确认

计划维护先逐个集群走[维护与交回](managed_core_zh.md#选主与-master-切换)，或对单个入口使用[滚动升级](tasks_zh.md#proxy-滚动升级)。不要把发送信号当作已完成这些操作。

- [共享 Core 关闭](../cmd/core/shutdown.go)与[目录发布](../cmd/core/catalog.go)共享短锁。首次停止后不允许再置就绪、发布新候选或接受新管理请求。租约控制器立刻取消，提交与外部动作仍须检查当前选主版本。持久模式同时撤销已发布与正在启动的实例。若停止发生在建锁期间，恢复写入前复查，只按本次建锁版本清理。HTTP 在首次停止后最多等待 10 秒。选主清理按同一起点、该集群原有排空时间再加 2 秒计算。串行工作退出时若集群预算已经耗尽，不再发起释放，记录未确认并等待原租约自然到期。仍有余量时释放和撤租共用剩余时间，最长 1 秒。释放结果未知时按原选主版本查证，不能据此推断新任就绪。
- [Proxy 关闭](../pkg/proxy/shutdown.go)与[会话注册](../pkg/proxy/client_list.go)共用注册锁，和临时排空分开。先撤销注册资格，在取得主锁前中断后端与独享 I/O。Legacy 中断客户端套接字，读写两端退出后才注销。Reactor 沿用事件循环撤销。关闭监听、路由及后台工作后，再确认会话、slot、管线和独享连接均已归还。
- 停服通知沿用[当前启动实例的凭据](../pkg/proxy/stop_receipt.go)。从首次关闭起，等会话及主动通知共用 10 秒，通知至多 1 秒。普通 Core 须返回 JSON 字符串 `"OK"`，空包、错值、超时和断流均按未确认记录，不能重新上报。没有剩余时间或仍有未决占用时不发送成功证明。保护引用的屏障、底层清理和外部服务管理器各有生命周期，这些时限不保证强制终止整个进程。第二次终止信号仍可中断收尾。
- 退出日志按 `phase` 记录经过时间及剩余工作。`shutdown_unconfirmed`、`http_unconfirmed` 与 `receipt_unconfirmed` 分别表示清理、管理请求与凭据结果未确认。后续 `resources_closed` 仅描述本地资源。`kibikv_core_handoff_pending` 仍按集群交回或容量预留计，`kibikv_proxy_pipeline_pending_bytes` 仍表示管线占用。进程终止可能没有最后一轮采集，因此按原号和受控日志核对，未新增把指标缺测解释成退出成功的规则。

[共享任务与关停](../cmd/core/shutdown_test.go)、[Proxy 进程信号](../cmd/proxy/shutdown_test.go)、[Core 进程信号](../cmd/core/shutdown_signal_test.go)与[停服回执换任](../cmd/core/election_proxy_integration_test.go)分别覆盖操作准入、旧连接和原号回读。

## 资源的持有者

[每个 Router 的会话注册表](../pkg/proxy/client_list.go)管理连接上限、准入、排空、ACL 失效和在线统计。会话 ID 仍在进程内唯一。进程级的 `SessionsAlive()` 和 `SessionsTotal()` 保留总计语义。Go 的 CPU 和内存限制、堆外分配器及旧的命令总计仍有进程作用域。

- [Pipeline](../pkg/proxy/pipeline_budget.go) 按收到的输入计费，含未收完的帧。完整输入的额度转给请求。客户端提前断开时，在途后端仍持有输入，直至最后一个分片结束。legacy 按原始帧长度或解码后回复大小计费，进入编码缓冲后归还。Reactor 对就绪环和待写缓冲按实际编码长度计费，按写出进度归还。独享命令的解码、异步推送、镜像和本地回复还各有原限制。
- 连接高水位暂停后续下发，低至一半恢复。在途**回复**允许两倍突发，一条大回复可以独占该连接，总额仍适用。达到总额时拒绝继续接收超额内容，超过回复余量时断开相关会话，后端继续配对已提交请求。此限制不能撤销已下发写入。计费不含 Go 对象头、解码暂存、空闲容量、套接字和内核缓冲，不能直接推算 RSS。
- [共享 ACL 连接](../pkg/proxy/acl_pool.go)仅创建实际访问的 DB 和并行序号。每个协议的真实连接占一个名额。选路到入队、入队到回复分别持有引用，最后一次释放刷新空闲时间。重连沿用原名额，协程退出后才释放。默认 5 分钟空闲回收，设为 0 禁用。三个数量上限分别以 0 表示不限。服务身份和独享池另计。
- `--ncpu=auto` 不调用设置形式的 `runtime.GOMAXPROCS`，按 Go 运行时和显式环境变量执行。默认选择与数字参数保持旧行为。`proxy_memory_mode = "runtime"` 把实际堆占位与堆外额度设为 0。`proxy_memory_limit` 为正时设置 Go 软限制，否则不改当前限制。容器仍需为运行时管理之外的内存留余量。

## 会话异常计数

`stats.session_failures` 只在失败路径累加，按入口统计。`exec_prior_error` 表示排队时已失败，`exec_invalidated` 表示执行前绑定或策略失效，`exec_unknown` 表示发送 EXEC 后无法确认。`wait_pending` 表示前序未完成，`wait_no_writes` 表示没有保留的写，`wait_lost` 表示依赖失效或连接中断，`wait_reply_error` 表示后端错误或无效回包。多组等待只按首个失败计算一次。WATCH 不满足、事务子命令报错和 WAIT 正常返回较少确认数不计入这些中断。历史与导出见[监控](history_monitoring_zh.md)。

## 运维记录

[操作记录](../pkg/ops/evidence.go)写在 `/codis3/{product}/operations`。保留任务标识、目标顺序或摘要、尝试次数、锁版本、记录版本、阶段、已确认数量、当前对象和结果。[任务中心](tasks_zh.md)发起的策略补发和滚动升级在外部步骤前后记录。接管后继续对未核对的目标执行互斥检查，已归档记录不能被旧目录中的操作重开。迁移与 PITR 使用[执行证据](../pkg/topom/operation_workers.go)，只记录有限的进程、进度或恢复阶段。大文件、策略正文、日志和原任务定义继续由各自的存储管理。

最多 256 项。只淘汰已终结且结果明确或已人工核对的历史。无可回收条目时拒绝登记新的操作。记录与目标机器上的动作不能放在同一事务内，执行中断仍可能需要人工处理。保留既有的持久锁、受限执行器、计划切换和维护状态机。

[接管后待核对事项](../pkg/topom/recovery.go)每次仅运行一轮，8 个工作协程共享 4 秒探测时限。比较 Proxy 进程、路由、主库证据、后端角色、上游和复制历史。结果是多点采样，不提供原子快照。旧版 `Ready` 继续支持排空探活，`serving` 还要求未排空、稳定且无冲突。`accepting` 只反映入口状态，不能保证每条连接都通过配置的准入检查。控制面以外仍需隔离旧持有者。

| 管理端请求 | 用途 |
| --- | --- |
| `GET /api/proxy/rollout/{xauth}?slots=1` | 在同一进程读回路由状态和每个 slot 的内容。老版本退回读取 slot 表并再次核对进程 |
| `GET /api/topom/recovery/{xauth}` | 读取下发、任务、组与 Proxy 核对结果 |
| `PUT /api/topom/recovery/ack/{xauth}` | 传 `operation_id`、`epoch`、`version`，只归档接管前留下的待核对记录。保留原结果，不重放、不解锁、不修改业务数据 |

## 协议和回归

- [Legacy 与 Reactor 行为对照](../pkg/proxy/engine_contract_test.go)在两种引擎上重放同一组 RESP 输入，独立断言客户端回复、逐后端请求顺序与数量、最终值、在途 slot 引用、独享连接和流水线额度。按合并开关核对每个后端的固定命令序列，用原始帧决策计数核实 SET 和 GET 是否直通，在 WAIT 到达后端时核对独享连接占用，断开后检查归还。另覆盖重复键、ACL 绑定 DB、RESP2/3 协商、先完成的后序错误、写入丢确认及断连后的缓存失效。半异步 slot 迁移用例从围栏、源端执行、目标接管一直核对到合并恢复。分别校验动态连接 ID 和超时类别。不同后端之间不要求全序。macOS 使用便携轮询器。
- [路由日志性质测试](../pkg/route/journal_fuzz_test.go)在意图与结果更新后分别重新解码，模拟重启并用逐个 slot 模型核对未确认范围、版本和历史快照。[主库选举性质测试](../pkg/topom/master_election_test.go)混合无配置版本观察、迟到配置版本与人工提升，检查已确认的下界。常规 Go 测试执行种子，探索新序列时单独指定对应包及 `-fuzz` 目标。
- [物理分片](../pkg/sharding/)保留 CRC32、1024 个 slot 和原有花括号取法。逻辑发现继续使用 CRC16。主模块、引擎和独立压测模块共用[二进制测试向量](../tools/kibikv-bench/internal/keyspace/testdata/slots.json)。覆盖多 DB、空键、空标签、多个括号和二进制键。修改前后都要核对真实 `SLOTSHASHKEY`。
- [命令生成器](../pkg/proxy/internal/commandgen/)只从内嵌内核提取已经审核的静态单键命令，新增项仍需审核。动态键位、slot 迁移、事务和拆分例外保留显式逻辑。两套引擎在全部命令和镜像标记登记后共用静态原始帧资格表，运行时还要核对会话、协议、缓存及镜像。[键计划](../pkg/proxy/command_plan.go)借用当前请求数据，在归还请求时清空。未知命令的兼容与严格策略按实例选择。
- [全局查询主库视图](../pkg/proxy/global_primaries.go)仅缓存同一拓扑版本的地址、代表 slot 和归属。路由写锁期间拒绝获取。锁定 slot、改投或部分生效的下发随版本撤销旧视图。每次执行仍获取 slot 引用，检查身份、ACL 和版本。
- 顺序与故障注入见 [primary_order_test.go](../pkg/proxy/primary_order_test.go)、[proxy_order_test.go](../pkg/topom/proxy_order_test.go)、[failover_test.go](../pkg/topom/failover_test.go)、[topology_isolation_test.go](../pkg/topom/topology_isolation_test.go) 和 [route_journal_test.go](../pkg/topom/route_journal_test.go)。
- 在途交接见[内核 slot 迁移约定](valkey_kibikv_server_zh.md)与 [A3 重试](../scripts/validation/valkey/run_valkey_engine.py)。检查 AOF、RDB 与副本恢复时，必须区分记录已经落盘或到达候选与尚未持久化、尚未复制两种情况。
