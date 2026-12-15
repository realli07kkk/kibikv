# 路由顺序、资源预算与接管核对

入口见[架构](architecture_zh.md)。现场步骤见[接管核对](../site/content/docs/operations/recovery.md)和[连接与 Pipeline](../site/content/docs/operations/proxy-tuning.md)。本页记录实现约束与故障注入方法。涉及 Linux 的发布结论以[真机索引](validation/README.md)为准。

## 主库与槽

| 状态的所有者 | 版本与作用域 | 何时失效 |
| --- | --- | --- |
| Dashboard | 锁创建 revision、任期内下发序号。Proxy 分槽接收 | 旧发送者、旧序号、同版本异载荷不能覆盖新路由 |
| Group | [MasterEvidence](../pkg/models/master.go) 记录来源、Sentinel 配置代际和已确认的人工提升代次 | 同代异址、降低代际、无证据的异址不能覆盖已确认的较新事实 |
| Router | 全表快照版本与每槽有效路由代次分开 | 全表扫描仍依赖完整视图。事务与写确认只看实际依赖的槽、原连接和会话身份 |
| Dashboard 迁槽执行器 | 槽动作、两端组及迁移参数 | 选举、暂停、维护或相关拓扑改变时让旧执行器退出。独立发布 QPS 不要求重扫 DB |

主库的多个共享连接按前端会话选定队列。用户名和凭据代次、DB、协议、主库地址由连接池区分。原始帧、解析请求和拆分子请求沿用同一会话标识。后端暂时断线时不另选空闲 writer 越过积压请求。已提交写入丢失回包时不自动重发。副本挑选仍使用请求种子。跨客户端、跨主库、缓存命中和副本读取均不推导出全局顺序。默认主库并行度保留 1。

[槽依赖](../pkg/proxy/slot_dependencies.go)为每条写确认连接记录已经写过的槽，合并命令登记所有参与槽，事务临时绑定在撤销时释放。通过槽代次检测 A → B → A。相同版本事实的重复通知及有版本的同路由刷新不排空会话。兼容旧手工刷新时，无版本的显式填槽仍可作为排空屏障。

[主库裁决](../pkg/proxy/master_route.go)在 Proxy 同时检查迁入、迁出两端。监控每轮须有多数 Sentinel 响应，每组取最高有效 `config-epoch`，同代冲突不发布。重建订阅前后复核监控实例。Dashboard 将已接受的事实写入组记录，在迁移中遇到切主则记录待应用候选，等旧执行器退出。Proxy 先发现新主时可独立改投新地址并暂停该槽副本读。普通旧地址重发可推进下发水位，不能改回旧主。涉及锁槽、解锁或归属调整的冲突直接拒绝。

确认时需要匹配地址，并遵守已提供的代际。旧版不带代际的同址确认仍受支持。无 Sentinel 的显式提升只在已核对物理角色后推进代次。整套重建 Sentinel 使其代际低于已保存下界时，要先查明监控历史和物理角色，不能靠重启 Proxy 或增大下发序号覆盖下界。Proxy 的本地观察在本进程内有效，冷启动仍依赖 Dashboard 的持久事实和新一轮观测。

## 路由下发和接管

1. [下发计划](../pkg/topom/route_dispatch.go)在拓扑写入串行区内复制槽、组及 Proxy 清单，登记受影响的组。执行 DNS、持有者核对、回执写入和 Proxy HTTP 时释放普通状态锁。最多 8 个 Proxy 同时接收请求，地址解析与整轮 HTTP 共享 5 秒预算。IP 字面量直接使用，域名解析不持有缓存锁，单次上限 50 毫秒。取消时丢弃未完成的槽表，接管核对、重新初始化和滚动升级探测也受各自调用时限约束。所有必要入口均须完成。锁与协调器本身有独立开销。旧拓扑写入不能跨过本轮提交。
2. 下发前将批次 ID、意图摘要、任期、目标入口和槽范围写到 `/codis3/{product}/route-journal`。进程在发出与收回之间退出时默认为 `unknown`。完成后再次核对持有者及相关拓扑，再写各目标结果。写响应不明时先重读。真实 etcd 端同时校验持有者、业务 revision 和 key 的 MVCC 版本。
3. `PUT /api/proxy/fillslots/{xauth}?receipt=1` 请求[实际回执](../pkg/route/contract.go)。无参数继续返回 `"OK"`。旧 Proxy 的应答记 `legacy`，允许兼容流程完成，仍需按实际槽表复核。检查摘要时保留各入口自己的主库模式及副本层次，排除发送序号和单独比较的主库证据。
4. [日志](../pkg/route/journal.go)只保留未收敛范围和最近完成的批次。`not_sent`、`unknown`、`confirmed`、`legacy`、`master_conflict` 分开保存。只有入口都应答且未冲突槽均可核对时才缩小待处理范围。同一入口在交叠槽上的旧主库冲突随新意图落盘。`conflicting_groups` 可同时出现在 `not_sent`、`unknown` 或 `legacy` 上，只有具备可核对摘要的新回执才能确认相应组。后台只按当前已提交的稳定拓扑重新计算，锁槽、维护、提升及未完成迁槽交回相应状态机。
5. [定向复探](../pkg/topom/topom_stats.go)依据不可变成员视图验证目标和采样顺序。前台结果不等待慢入口。共享统计合并使用有界等待，`coordinator.deferred_probes`、`skipped_probes` 区分延后和跳过。发布统计不能替代提升前对角色和复制历史的复核。

`stats.coordinator` 中的 `probe_batches`、`probe_network_ns` 和 `probe_publish_ns` 分别累计定向复探批数、采集耗时和调用者等待发布的耗时。后续异步合并不再次计时。

## 资源的持有者

[每个 Router 的会话注册表](../pkg/proxy/client_list.go)管理连接上限、准入、排空、ACL 失效和在线统计。会话 ID 仍在进程内唯一。进程级的 `SessionsAlive()` 和 `SessionsTotal()` 保留总计语义。Go 的 CPU 和内存限制、堆外分配器及旧的命令总计仍有进程作用域。

- [Pipeline](../pkg/proxy/pipeline_budget.go) 按收到的输入计费，含未收完的帧。完整输入的额度转给请求。客户端提前断开时，在途后端仍持有输入，直至最后一个分片结束。legacy 按原始帧长度或解码后回复大小计费，进入编码缓冲后归还。Reactor 对就绪环和待写缓冲按实际编码长度计费，按写出进度归还。独享命令的解码、异步推送、镜像和本地回复还各有原限制。
- 连接高水位暂停后续下发，低至一半恢复。在途**回复**允许两倍突发，一条大回复可以独占该连接，总额仍适用。达到总额时拒绝继续接收超额内容，超过回复余量时断开相关会话，后端继续配对已提交请求。此限制不能撤销已下发写入。计费不含 Go 对象头、解码暂存、空闲容量、套接字和内核缓冲，不能直接推算 RSS。
- [共享 ACL 连接](../pkg/proxy/acl_pool.go)仅创建实际访问的 DB 和并行序号。每个协议的真实连接占一个名额。选路到入队、入队到回复分别持有引用，最后一次释放刷新空闲时间。重连沿用原名额，协程退出后才释放。默认 5 分钟空闲回收，设为 0 禁用。三个数量上限分别以 0 表示不限。服务身份和独享池另计。
- `--ncpu=auto` 不调用设置形式的 `runtime.GOMAXPROCS`，按 Go 运行时和显式环境变量执行。默认选择与数字参数保持旧行为。`proxy_memory_mode = "runtime"` 把实际堆占位与堆外额度设为 0。`proxy_memory_limit` 为正时设置 Go 软限制，否则不改当前限制。容器仍需为运行时管理之外的内存留余量。

## 会话异常计数

`stats.session_failures` 只在失败路径累加，按入口统计。`exec_prior_error` 表示排队时已失败，`exec_invalidated` 表示执行前绑定或策略失效，`exec_unknown` 表示发送 EXEC 后无法确认。`wait_pending` 表示前序未完成，`wait_no_writes` 表示没有保留的写，`wait_lost` 表示依赖失效或连接中断，`wait_reply_error` 表示后端错误或无效回包。多组等待只按首个失败计算一次。WATCH 不满足、事务子命令报错和 WAIT 正常返回较少确认数不计入这些中断。历史与导出见[监控](history_monitoring_zh.md)。

## 运维记录

[操作记录](../pkg/ops/evidence.go)写在 `/codis3/{product}/operations`。保留任务标识、目标顺序或摘要、尝试、任期、版本、阶段、已确认数量、当前对象和结果。[任务中心](tasks_zh.md)发起的策略补发和滚动升级在外部步骤前后记录。新任期按未核对的目标继续互斥，已归档记录不能被旧目录中的操作重开。迁移与 PITR 使用[执行证据](../pkg/topom/operation_workers.go)，只记录有限的进程、进度或恢复阶段。大文件、策略正文、日志和原任务定义继续由各自的存储管理。

最多 256 项。只淘汰已终结且结果明确或已人工核对的历史。无可回收条目时拒绝登记新的操作。记录与目标机器上的动作不能放在同一事务内，执行中断仍可能需要人工处理。保留既有的持久锁、受限执行器、计划切换和维护状态机。

[接管视图](../pkg/topom/recovery.go)每次仅运行一轮，8 个工作协程共享 4 秒探测时限。比较 Proxy 进程、路由、主库证据、后端角色、上游和复制历史。结果是多点采样，不提供原子快照。旧版 `Ready` 继续支持排空探活，`serving` 还要求未排空、稳定且无冲突。`accepting` 只反映入口状态，不能保证每条连接都通过配置的准入检查。控制面以外仍需隔离旧持有者。

| 管理端请求 | 用途 |
| --- | --- |
| `GET /api/proxy/rollout/{xauth}?slots=1` | 在同一进程读回路由状态和逐槽内容。老版本退回读取槽表并再次核对进程 |
| `GET /api/topom/recovery/{xauth}` | 读取下发、任务、组与 Proxy 核对结果 |
| `PUT /api/topom/recovery/ack/{xauth}` | 传 `operation_id`、`epoch`、`version`，只归档旧任期待核对记录。保留原结果，不重放、不解锁、不修改业务数据 |

## 协议和回归

- [物理分片](../pkg/sharding/)保留 CRC32、1024 槽和原有花括号取法。逻辑发现继续使用 CRC16。主模块、引擎和独立压测模块共用[二进制测试向量](../tools/kibikv-bench/internal/keyspace/testdata/slots.json)。覆盖多 DB、空键、空标签、多个括号和二进制键。修改前后都要核对真实 `SLOTSHASHKEY`。
- [命令生成器](../pkg/proxy/internal/commandgen/)只从内嵌内核提取已经审核的静态单键命令，新增项仍需审核。动态键位、迁槽、事务和拆分例外保留显式逻辑。两套引擎在全部命令和镜像标记登记后共用静态原始帧资格表，运行时还要核对会话、协议、缓存及镜像。[键计划](../pkg/proxy/command_plan.go)借用当前请求数据，在归还请求时清空。未知命令的兼容与严格策略按实例选择。
- 顺序与故障注入见 [primary_order_test.go](../pkg/proxy/primary_order_test.go)、[proxy_order_test.go](../pkg/topom/proxy_order_test.go)、[failover_test.go](../pkg/topom/failover_test.go)、[topology_isolation_test.go](../pkg/topom/topology_isolation_test.go) 和 [route_journal_test.go](../pkg/topom/route_journal_test.go)。
- 在途交接见[内核迁槽约定](valkey_kibikv_server_zh.md)与 [A3 重试](../scripts/validation/valkey/run_valkey_engine.py)。检查 AOF、RDB 与副本恢复时，必须区分记录已经落盘或到达候选与尚未持久化、尚未复制两种情况。
