# Proxy 独享连接和有状态命令

默认普通命令沿用共享后端连接池。需要独立响应流、固定身份或专用截止时间的操作通过 [dedicatedPool](../pkg/proxy/dedicated.go) 预约连接。每条连接只有一个业务会话使用，归还时关闭套接字，不放回共享池。仅设置配额不会自动开启任何命令。

## 连接上限

以下为 Proxy 默认值。修改后重启相应 Proxy。

```toml
dedicated_max_connections = 256
dedicated_max_per_user = 64
dedicated_max_per_node = 128
dedicated_idle_timeout = "2m"
```

- 前三项分别限制同一 Proxy 进程内的总数、每个 ACL 账号和每个后端地址的占用。范围均为 1–16384，取最先到达的限制。共享认证的业务连接按 `(shared)` 合并计数，不按客户端 IP 拆分。同一账号跨 DB 共用限额。还应结合系统文件描述符与后端连接上限设置。
- 开始拨号前预留容量。超额立即返回 BUSY，不进入等待队列。建连、认证或选择 DB 失败立即归还。使用统一 ACL 时，临时权限预检也占用配额，服务身份只用于预检。业务连接使用实际用户及会话的有效 DB。不会把 AUTH 凭据或命令参数写入会话详情。
- 空闲时间可设为 1 秒至 24 小时。空闲回收、后端 I/O 异常、会话退出、重新 AUTH、有效 DB 改变、ACL 版本变化或 Proxy 停机会释放连接。显式终止会话会中断正在建连或等待回复的操作。已发送的数据操作可能已执行，不能依据断开推断未生效。
- [跨 slot 计算](proxy_protocol_extensions_zh.md#跨-slot-只读运算与-touch)额外受自己的并发、总时间及内存预算限制。每次操作在各目标上独立建连并按 slot 持有在途计数，到达截止时间即停止。拓扑更新等待这些计数排空，变化期间不返回合并成功。临时连接不会跨请求复用。

## 排查占用

打开「在线诊断 → 客户端会话」，展开某一 Proxy 的「独享后端连接」。节点汇总包含正在建连的预约。累计建立、超额拒绝、空闲回收、主动中断和异常关闭从 Proxy 最近启动起累计。主动中断包括管理端请求断开、路由撤销、ACL 更新及关机等情况。

每个节点最多展示当前页会话所持的前 128 条明细。账号和后端占用为节点总数，不随页面筛选而缩小。可用会话 ID 与下方连接明细核对，必要时通过[批量终止连接](online_diagnostics_zh.md#批量终止连接)释放。结束业务会话会同时中断该会话的其他在途请求。

沿用 `GET /api/topom/diagnostics/sessions/{xauth}` 和 `GET /api/proxy/sessions/{xauth}`，响应中的 `dedicated` 提供配额、计数和 `rows` 明细。旧节点可能缺少此字段。当观察到大量 BUSY 时，先确认请求涉及的分片数、各账号并发及命令耗时。不同 Proxy 的限额相互独立。

## 阻塞命令

`blocking_commands_enabled = false` 是默认值。只在需要承接阻塞客户端的 Proxy 开启。滚动期间将此类客户端指向已升级且已开启的节点。关闭开关并重启即可恢复原拒绝行为，先让已有等待结束或由应用主动断开。

| 类型 | 命令 | 超时单位 |
|---|---|---|
| List | BLPOP、BRPOP、BRPOPLPUSH、BLMOVE、BLMPOP | 秒，可用小数 |
| ZSet | BZPOPMIN、BZPOPMAX、BZMPOP | 秒，可用小数 |
| Stream | XREAD BLOCK、XREADGROUP BLOCK | 整数毫秒 |

所有声明的键（含移动目标）必须是同一原始键或有相同 hash tag，单纯哈希碰撞不足以保证一起迁移。只使用稳定主库。跨单元返回 CROSSSLOT，slot 锁定、迁移中或只许读副本时返回 TRYAGAIN。仍检查准入、限流、ACL、实际 DB 及独享配额。独享操作不镜像。列表和有序集合写入以及消费组操作会使相应的本地缓存失效。

```text
BLPOP {queue}:fast {queue}:slow 1.5
BZMPOP 2 2 {queue}:high {queue}:low MIN COUNT 5
XREAD BLOCK 5000 STREAMS {stream}:A {stream}:B $ $
```

- 同一客户端先等前序命令完成，再向独享连接发送一次原始命令。等待期间暂停本会话后续命令。Reactor 额外限制并行等待数，不占普通慢路径 worker。触及上限返回 BUSY。
- 前序请求排空、建连与发送共享 5 秒预算。超时参数最大为 2147483647 秒。正值由主库执行超时，Proxy 另留 5 秒接收裕量。0 允许持续等待，等待期间暂停独享空闲回收。单次回复解码预算 64 MiB（含结构开销），嵌套最多 32 层。大结果应限制 COUNT 并控制单个元素大小。
- 客户端 TCP 关闭、会话终止、ACL 变化、目标 slot 更新、主库切换及关机将撤销等待。slot 迁移在等待旧请求退出前先断开该 slot 专用连接。若命令已投递但未取得完整回复，包括超过预算或断线，返回 `ERR blocking command interrupted, outcome unknown`（客户端已经断开时无法送达）。应用应核查队列或消费组状态，Proxy 不重放。正常等待超时保留后端空回复。

## 发布订阅

`pubsub_enabled = false` 为默认值。打开后，频道沿用 1024 个 slot 的 CRC32 和 hash tag 路由。相同频道必须通过拓扑一致的 Proxy 使用。每次只向所属稳定主库发送一次原生 PUBLISH 或 SPUBLISH，不依赖 Cluster 总线。频道与键是不同的命名空间，**频道不按 DB 隔离**。频道权限以实际后端用户的 ACL 为准，Proxy 不授予新权限。不要将租户的 SELECT DB 当作频道访问控制。

| 命令 | 行为 |
|---|---|
| SUBSCRIBE / UNSUBSCRIBE | 按频道分组，每个会话在每个关联主库最多建立一条订阅连接。可一次订阅多个分片 |
| PSUBSCRIBE / PUNSUBSCRIBE | 将每个模式注册在所有主库，匹配由主库处理。给所有主库预留足够配额 |
| SSUBSCRIBE / SUNSUBSCRIBE | 单独的分片频道，接收 SPUBLISH 的 smessage。普通订阅和模式订阅不接收此类消息 |
| PUBSUB CHANNELS / SHARDCHANNELS | 可选原生 pattern，各主库结果按频道归属过滤，按字节序排列 |
| PUBSUB NUMSUB / SHARDNUMSUB | 从各频道的所属主库读取，按请求顺序保留重复项 |
| PUBSUB NUMPAT | 要求各主库的模式种数一致，返回其中一个计数。存在绕过 Proxy 的订阅时，无法据此推算实际去重模式数 |
| PUBSUB HELP | 读取一个主库的帮助。其他子命令拒绝 |

- 通过同一客户端订阅普通频道和模式，确认数为两者之和。分片频道单独计数。重复订阅仍有确认帧。省略频道时退订该类别的全部内容。普通频道和模式同时命中时可能收到 message 和 pmessage 各一条，原生发布回复统计两次投递。各主库之间不保证全局顺序。
- RESP2 订阅态仅接受订阅与退订、PING 和 QUIT。退订至零恢复普通模式。可在其他连接上使用 `CLIENT LIST TYPE pubsub` 查看订阅数，不展示频道内容。普通会话接收超时和独享空闲超时在订阅期间暂停。异步推送只计入连接实际输出字节，不计为客户端请求。
- 频道、模式最长 4096 字节，经 Proxy 发布的消息最大 1 MiB。每条命令最多 256 个频道或模式，每个会话合计最多 256 项。订阅变更和全局查询要求所有 slot 稳定，网络操作共用 5 秒预算。查询解码合计最多 16 MiB。订阅确认按输入顺序返回，确认前到达的新消息有界暂存。每会话待推送队列最多 256 条、4 MiB。单帧解码也受 4 MiB 限制，Reactor 另检查待写缓冲。超限断开慢消费者。
- 订阅是临时状态。任何 slot 路由更新、ACL 更新、后端断开或已投递的多主库订阅变更出现部分失败，可能断开整个订阅会话。客户端应带退避重连并重订，断开期间的消息不会补发。未开始投递时的配额不足会保留原有订阅。发布和订阅均不镜像。
- 滚动升级期间先让所有发布者和订阅者使用支持此功能且配置一致的 Proxy。未开启时保持原有单节点 PUBSUB 查询，拒绝发布和订阅。回滚前先迁出发布者和订阅者，再关闭并重启。

## 同一迁移单元内的事务

`transactions_enabled = false` 为默认值。启用后支持 WATCH、UNWATCH、MULTI、DISCARD、EXEC，以及 Valkey 9.2 的条件 EXEC。首次上线只将依赖事务的客户端指向已明确启用该功能的 Proxy。旧节点拒绝事务命令，客户端不能忽略 MULTI 错误并继续发送普通写入。回滚前停止新事务，等待在途事务结束或由客户端显式 DISCARD。

```text
WATCH stock:{sku} reserved:{sku}
GET stock:{sku}
MULTI
DECR stock:{sku}
INCR reserved:{sku}
EXEC IFEQ stock:{sku} 3
```

- WATCH 立即绑定当前主库。没有 WATCH 时，MULTI 通过权限预检先返回 OK，第一个带键命令才确定主库并在独享连接上发送 MULTI。之前允许的 PING、ECHO、UNWATCH 会先预检后按原顺序提交。无键事务在 EXEC 时使用一个稳定主库。WATCH 之后、MULTI 之前的普通写入即时生效，不随 DISCARD 撤销。
- 同一事务只使用同一身份、DB、主库和迁移单元。不同键必须带相同 hash tag，裸键只能重复同一个键。WATCH、读写源和目标、EXEC 的 IFEQ / IFNE / NX / XX 条件键都参与校验。跨单元返回 CROSSSLOT。禁止嵌套 MULTI 和在 MULTI 内 WATCH。
- 允许已识别的单键命令、显式列出键的受控多键命令、同单元 MGET / MSET / DEL / EXISTS / UNLINK、非阻塞 Stream、按原开关开放的原子写等。事务中不拆分、不读缓存或副本、不镜像。拒绝切换账号、DB、发布订阅、阻塞、任意脚本及函数、管理命令、未知命令、无法静态确定全部键的命令。只有原来满足权限和配置限制的命令才能入队。
- WATCH 冲突或条件不满足时 EXEC 返回空值。各个子命令在执行时出错仍占据对应结果位置，其他写入可能成功。排队错误、Proxy 本地拒绝、命令策略及绑定 slot 的有效路由变化会中止提交。无关 slot 变动或带版本的同路由重发不撤销绑定。slot 先变更再改回也要重新建立事务。如收到错误，业务应停止发新命令，按当前状态 DISCARD 或 UNWATCH。ACL 更新后可能还需重新认证。连接失效不会自动换主或重放。若 EXEC 已发送后发生断流、超时、响应超过预算或无法验证，执行结果未知，先核对业务状态。
- 每会话累计 WATCH 与排队命令最多 1024 条，含 EXEC 条件的键引用不超过 16384 个，请求合计最多 8 MiB。绑定前的无键前缀最多 64 KiB。单轮收发限 5 秒，解码预算 64 MiB。已绑定的空闲事务受独享空闲超时约束。只在实际收发期间占用该 slot 的在途计数，slot 迁移会等待已发送的短命令结束，再解除该 slot 上的事务绑定。
- `CLIENT LIST` 中的 `multi` 表示已确认入队的命令数，未进入 MULTI 时为 -1。控制台的独享连接列表可定位已经绑定主库的事务。

## RESP3 协商

默认值为 `resp3_enabled = false`，保留原来拒绝 HELLO 的行为。打开后新连接仍从 RESP2 开始。客户端请求继续使用命令参数数组。通过 `HELLO 3` 升级，通过 `HELLO 2` 降级，单独 `HELLO` 查询当前状态。响应包含 Proxy 名称与构建版本、协议、会话 ID、逻辑入口模式、角色及空模块列表。这里的 standalone 指透明代理入口。

```text
HELLO 3 AUTH default <password> SETNAME worker-1
CLIENT INFO
HELLO 2
```

- 可以使用 `AUTH <username> <password>` 和 `SETNAME <name>` 选项。共享密码模式使用 default，统一 ACL 模式沿用账号、绑定 DB 和暴破保护。SETNAME 同时要求 `client_extensions_enabled`、客户端名称校验及相应权限。协商失败保留原有会话。进入 WATCH、MULTI 或订阅后先结束该状态再切换协议。
- 普通业务请求按实际使用的地址、DB、账号及并行连接序号按需建立 RESP3 连接。ACL 共享池先按首条请求的协议建立，混用时再补另一条连接，AUTH 和 SELECT 后再协商。原 RESP2 连接不切换协议。应检查后端 HELLO 权限、最大连接数和内存，混合使用两种协议时相关连接数最多翻倍。阻塞和事务连接按实际协议单独协商。半异步迁移保留源端包装命令返回的类型。镜像、集群运维和内部查询继续使用 RESP2。
- RESP3 会话发起 `DBSIZE`、`SCAN`、`RANDOMKEY` 等全局查询时，先等待同会话的前序请求完成。Legacy 读循环在这一步最多等待 5 秒，超时返回 `TRYAGAIN`，不下发内部查询。Reactor 按会话顺序调度慢路径。
- 数组、Map、Set、Boolean、Double、Null、大整数、文本报告等按实际类型编码。跨 slot 集合返回 Set，带分数的有序集合返回成员与 Double 组成的数组对，LCS IDX、聚合 MEMORY STATS 和 CLUSTER SHARDS 返回相应的 Map。slot 映射按协议独立缓存。普通请求回复不允许混入意外 Push。
- 订阅确认和消息使用 Push。RESP3 订阅会话可以同时读写普通键，不能直接改变 DB、身份、协议或启动事务。订阅沿用独享连接和推送预算，普通命令各自限流。不要依赖跨连接消息顺序。
- 后端单帧解码预算 64 MiB、嵌套不超过 32 层，超限或协议错误会断开对应的后端连接，未取得写回复时结果未知。该功能不提供流式字符串、流式聚合。[客户端跟踪](#客户端缓存失效)需额外开关。Reactor 通过慢路径处理 RESP3。先使用目标 SDK 验证握手和响应类型，回滚时先让客户端改用 RESP2 并重连。

## 会话重置和解除阻塞

两个特性分别启用，默认关闭。[会话处理](../pkg/proxy/session_reset.go)配合[独享连接池](../pkg/proxy/dedicated.go)实现。命令发现按开关过滤，命令策略支持 RESET、CLIENT|UNBLOCK。

- `session_reset_enabled=true` 允许无参 RESET。遵循内核 NO_AUTH 语义，已有 ACL 身份时进行权限校验。先等同会话前序请求完成，关闭事务、订阅和跟踪，撤销专属连接、清除账号、DB、名称、最近写入时间与 RESP3 状态。保留连接 ID、客户端库名和版本、限流与连接保护记录。响应 `+RESET`。已发送的操作仍可能生效；同一连接处于阻塞中时先从其他会话解除等待。
- `client_unblock_enabled=true` 还需启用 `client_extensions_enabled` 以及 `blocking_commands_enabled`、`wait_enabled`、`waitaof_enabled` 中的至少一项。后端服务账号要有 INFO SERVER 和 CLIENT ID 权限，使用原独享连接记录 run_id 与后端 ID，再以实际业务账号执行命令。启用前核对权限，否则阻塞或保留写连接初始化失败。
- `CLIENT UNBLOCK id [TIMEOUT|ERROR]` 仅在当前 Proxy 的活动独享等待中查找会话 ID。命中后按目标 slot 和配置版本复核，另用一条独享控制连接以调用者身份发送，仍受配额限制。无效或已结束的等待返回 0。成功返回 1，原调用得到对应命令的超时回复或 `UNBLOCKED`。不接受用户直接指定内核 client id 或地址，不跨 Proxy，断线后不重放。

## 复制和落盘确认

`wait_enabled` 与 `waitaof_enabled` 独立配置，默认关闭。任一启用时，[写入与等待](../pkg/proxy/session_wait.go)按会话和主库复用同一条独享连接，作用于所有可能写入的业务会话。保留内核按连接维护的 `woff`，禁止使用共享连接、按地址新建的连接或 INFO 中其他连接产生的复制偏移代替。普通读仍按原策略转发。写入禁用原始帧和 Reactor 快路径，先排空前序请求，沿用主库路由与多键分组，写入在有序读循环中完成。每次独享写和前序排空各有 5 秒预算。同批独享子写共用一次收发时限。单帧解码上限 64 MiB。

[独享连接的连续收发](../pkg/proxy/split_pipeline.go)按原键序发命令。关闭多键合并时，写确认模式可在原连接上逐键发送同一稳定主库的 MSET、DEL 和 UNLINK。跟踪会话还可在不同主库的原连接上读取 MGET 和 EXISTS。拆分后限 128 条、合计 8 KiB，写入前登记全部依赖 slot。ACL 身份、读策略、单次 CLIENT CACHING 或同一请求同时携带跟踪与写确认时保留逐键路径。

[已到齐的普通单键写](../pkg/proxy/buffered_commands.go)也可在原连接上连续发送。跟踪仅适用于默认模式的 NOLOOP，跨主库写确认要求各主库已有本会话保留的写连接。每次切换前先刷出前一段，回到同一主库前复查写连接是否仍有效。逐项收回复、计费和归还在途引用。已知写连接丢失就拒绝后续未发出的写，收齐其他连接已发出的回复，禁止回退重发。收到错误时后序写可能已发出，应先核实其结果。断流和跨主库顺序见[回归用例](../pkg/proxy/buffered_commands_test.go)。

- `WAIT numreplicas timeout-ms` 返回各已写主库确认数的最小值。`WAITAOF numlocal numreplicas timeout-ms` 对本地和副本落盘数分别取最小值。`numlocal` 只能为 0 或 1，副本数 0 到 2147483647，超时为 0 到 2147483647000 的十进制整数毫秒，0 表示无限等待。等待阶段并行，非零超时另留 5 秒网络余量。任一组异常都不返回聚合成功。内核拒绝或结果不确定时，可能需重建会话。没有跨组原子性或固定副本集合保证。
- 作用域包括同会话上已下发的单键、多键、分组写、可写脚本及函数、独享阻塞写、已执行的事务。事务使用相同的写连接，排队前与 EXEC 后才可发等待命令。迁移中的写入不回退到共享池。ACL、DB、认证、协议、原专属连接及[写入涉及的全部 slot](runtime_and_recovery_zh.md)按当前会话复核。无关 slot 的变更不会让原有确认依据失效。没有保留的写入时返回 TRYAGAIN，连接失效不自动重建等待依据。先核对实际结果再 RESET 或重连，禁止据此自动重放。
- 若同时配置 CLIENT UNBLOCK，每次等待有独立登记，复用的写连接在一次解除操作结束前不能进入下次阻塞。多组等待按当前活动连接分别解除，不对外暴露真实后端客户端 ID。中断、超时或不足额 ACK 均不表示写入已回滚。

## 客户端缓存失效

`client_tracking_enabled` 依赖 `resp3_enabled`，两个开关均默认关闭。客户端协商 HELLO 3 后才能使用 `CLIENT TRACKING ON`。[会话控制](../pkg/proxy/client_tracking.go)在完整稳定的 slot 表上按主库去重，以业务身份和当前 DB 建立每主库一条 `tracking` 独享连接。初始化共用 5 秒截止时间，全部确认后才开始推送，部分失败全数回收。长连接持续占用配额，暂停独享空闲计时。会话本身的超时仍然生效。

- ON 可选 OPTIN、OPTOUT 或 BCAST，三者互斥。前两者分别配 `CLIENT CACHING YES` 或 `NO`，只影响下一个前端请求，本地作答和拒绝也消费该标志。按实际分片分别在原连接上发送 CACHING。NOLOOP 与独立写连接冲突，启用任何写确认开关后拒绝。切换模式前先 OFF。
- BCAST 需要共享身份及 `client_tracking_bcast_enabled`，不允许 KibiKV ACL 会话使用。PREFIX 最多 64 个，每个不超过 4096 字节，冲突由内核拒绝。未指定前缀时广播全部。内核失效可能跨 DB，禁止在需要隔离键名的场景中开启广播。REDIRECT 不可用。TRACKINGINFO 和 GETREDIR 报告代理会话的模式、前缀和重定向状态。
- [跟踪连接](../pkg/proxy/tracking_link.go)只在稳定主库执行带键读取，绕过 Proxy 热键缓存，拒绝 replica_only 和额外的跨 slot 只读计算。MGET 等原有按主库拆分仍可用。跟踪连接的读协程按本批的普通应答条数核对，穿插的失效 Push 不占用应答计数。内核决定哪些读取登记键，全局查询、脚本动态读取、函数副作用均不提供额外缓存保证。跟踪期间不允许未注册命令、订阅、事务、阻塞读、AUTH、SELECT 或再次 HELLO。
- 推送与普通回复由同一个前端 writer 发送。登记读取期间暂存推送到响应排入队列。失效载荷是二进制键数组或全量清除用的 null。单次后端交互最多 5 秒，单帧解码预算 64 MiB。推送队列上限 256 帧及 4 MiB。队列溢出、协议错误、拓扑撤销、ACL 切换或任一链路中断时断开客户端，不重放。OFF、RESET、断线和连接重建时应用均须丢弃原有缓存。

## 真机验证脚本

[Proxy 脚本](../scripts/validation/proxy/run_proxy_functions.py)的 `proxy-stateful` 用例使用一次性双主双从集群。脚本会临时修改并重启第一个 Proxy，检查流水线中的 HELLO 切换、RESP3 失效推送、事务顺序、阻塞与 CLIENT UNBLOCK、发布订阅及 RESET。存在副本时检查 WAIT，启用 AOF 时还检查 WAITAOF。结束后恢复原配置。

[ENV-05 单机](validation/env05_linux_regression_zh.md#单机功能覆盖)的 `proxy-stateful` 已在 Linux 分别完成 Legacy 和 Reactor 检查，启动日志核对通过。macOS 仅执行 Legacy。[后续专项](validation/env05_linux_regression_zh.md#数据面与迁移)在 Linux 验证了独享配额与断连相关用例。三机另验 Tracking 跨入口写入失效、配额拒绝、后端连接丢失与 ACL 切换时断连，恢复后重建跟踪会话。热键缓存广播单独验收。
