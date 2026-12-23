# KibiKV Proxy 协议扩展

KibiKV Proxy 通过 `Session.handleRequest` 分流连接查询、slot 路由查询、可选的 Cluster 客户端发现以及 Stream 命令。启用 KibiKV ACL 后，本地查询仍需通过[权限检查](kibikv_acl_zh.md#架构与数据流)。

## CLIENT LIST

`CLIENT LIST` 返回当前 proxy 进程的活动客户端连接快照，语义是“这个 proxy 实例接入的 Redis 连接”。它在 `pkg/proxy/client_list.go` 的 `clientSessionRegistry.handleRequestClient` 中本地处理：`Session.handleRequest` 的 `CLIENT` 分支位于默认后端转发之前，同族子命令均在这个分支处理，不会被路由到后端 slot。

参数形态：

| 请求 | 行为 |
| --- | --- |
| `CLIENT INFO` | 返回当前 session 的一行信息，包括实际的 `db`。镜像握手用它验证目标 DB |
| `CLIENT LIST` | 返回全部活动 session，按 `id` 升序 |
| `CLIENT LIST TYPE normal` | 仅列出没有活动订阅的会话 |
| `CLIENT LIST TYPE pubsub` | 仅列出[活动订阅会话](proxy_stateful_zh.md#发布订阅) |
| `CLIENT LIST TYPE primary` / `master` / `replica` / `slave` | 没有匹配的 session，沿用 RESP2 null bulk（`$-1`） |
| `CLIENT LIST TYPE <unknown>` | `ERR Unknown client type '<type>'` |
| `CLIENT LIST ID <id> [id ...]` | 只返回 id 命中的 session，不存在的 id 被忽略；非数字返回 `ERR Invalid client ID` |
| 组合筛选 | 使用 `TYPE`、`ID`、`ADDR`、`LADDR`、`USER`、`NAME`、`LIB-NAME`、`LIB-VER`、`DB`、`IP`、`FLAGS`、`CAPA` 及对应 `NOT-` 条件，多个条件取交集 |
| 时间与自身 | `MAXAGE`、`IDLE` 为正秒数，筛选大于等于阈值的会话。`SKIPME yes` 跳过自身 |
| 重复或不支持的条件 | `ERR syntax error` |

在 Proxy 中显式打开 `client_extensions_enabled` 后可用 `CLIENT ID`、`GETNAME`、`SETNAME <name>`、`SETINFO LIB-NAME|LIB-VER <value>`。名称及库信息限 256 字节可打印 ASCII，不能包含空格，空值清除。未设置名称时返回 null bulk。

再打开 `client_kill_enabled` 才允许 `CLIENT KILL ID <id>`、`CLIENT KILL ADDR <ip:port>` 或旧式 `CLIENT KILL <ip:port>`，仅匹配本 Proxy 的其他连接。前两种返回请求终止数，旧式返回 OK 或 No such client。调用者需要有相应 ACL 权限，未部署 ACL 时需特别注意普通账号也可调用。与管理面开关独立，详见 [在线诊断](online_diagnostics_zh.md)。

批量断连还需显式打开 `client_kill_filter_enabled`，升级后默认仍只允许单 ID 或单地址。LIST 和 KILL 共享[过滤器](../pkg/proxy/client_filter.go)，只读同一个 Proxy 实例。IP 精确匹配，ID 支持多个，LIST 保留正向 ID 的顺序和重复项。代理无原生集群 CAPA r，不能从连接上推断内核优先级 H。FLAGS 反映本地普通、订阅、事务、阻塞及跟踪状态。KILL 即便传 SKIPME no 也跳过当前连接，禁止只指定 SKIPME。先 LIST 验证范围，负向筛选可能匹配几乎全部会话。

另行启用 `client_unblock_enabled`，同时打开阻塞命令或至少一种写确认后支持 `CLIENT UNBLOCK <本机 ID> [TIMEOUT|ERROR]`。`RESET` 单独使用 `session_reset_enabled`。语义与权限见[会话重置和解除阻塞](proxy_stateful_zh.md#会话重置和解除阻塞)。

启用 `client_tracking_enabled` 和 RESP3 后可使用 [CLIENT TRACKING、CACHING、TRACKINGINFO 与 GETREDIR](proxy_stateful_zh.md#客户端缓存失效)。

其他 `CLIENT` 子命令返回 `ERR unsupported CLIENT subcommand '<subcommand>'`，不进入后端路由。

字段子集（`formatClientList` 固定输出，空格分隔、行尾 `\n`）：

| 字段 | 取值来源 | 说明 |
| --- | --- | --- |
| `id` | session registry 递增 ID | 稳定的进程内标识，可用于 `CLIENT LIST ID` |
| `addr` / `laddr` | 客户端连接的远端/本地地址 | 与 proxy 到后端的连接无关 |
| `name` | 当前客户端设置的名称 | 初始为空 |
| `lib-name` / `lib-ver` | 客户端上报信息 | 仅设置后输出，不可作为可信身份 |
| `age` / `idle` | session 创建时间、最近一次命令时间 | 单位为秒 |
| `flags` | 普通会话 `N`，订阅 `P`，事务 `x`，阻塞 `b`，跟踪 `t`，广播另加 `B` | 不标记后端主从角色 |
| `db` | session 当前 db | 受 ACL DB 绑定影响 |
| `cmd` | 最近一次命令名 | 尚未执行过命令时为 `NULL` |
| `user` | ACL 用户名；无 ACL 身份且已授权时为 `default` | 尚未通过认证的 session 输出空字符串 |
| `events` | 恒为 `r` | 不根据客户端瞬时写缓冲修改 |
| `resp` | 当前会话的 2 或 3 | 默认 RESP2，按需启用 [HELLO 协商](proxy_stateful_zh.md#resp3-协商) |
| `sub` `psub` `ssub` | 普通、模式和分片频道订阅数 | 同一模式在多个主库注册仅计一次 |
| `multi` | [事务](proxy_stateful_zh.md#同一迁移单元内的事务)已排队命令数 | 未进入 MULTI 时为 -1 |
| `qbuf` `qbuf-free` `obl` `oll` `omem` | 固定占位值 `0` | 没有真实状态来源 |
| `redir` | 跟踪中为 `0`，其他为 `-1` | 仅同连接推送 |

不输出 `tot-net-in` / `tot-net-out`、`io-thread` 等 Redis 8.x 字段：proxy 没有对应真实数据，宁缺不伪造。

与后端 server 的关系与数据来源：

- 不向后端 Redis 发送 `CLIENT LIST`，也不暴露 proxy 到后端的连接池连接；要看后端连接应在对应 Redis 上执行命令。
- 不聚合 dashboard/topom 中所有 proxy 的连接；查看其他 proxy 的连接必须连到那个 proxy。
- 数据来自 `clientSessionRegistry`：`Session.Start` 调 `register` 并同时执行 `proxy_max_clients` 上限判断，writer 退出时 `unregister`；`snapshot` 在短锁内复制 session 指针，释放锁后再格式化。
- 该 registry 同时是 `SessionsAlive()` 的权威来源，只在单 proxy 进程内存在，不写入 coordinator、不跨 proxy 同步。

全量查询在锁外按 ID 排序连接指针，只缓存每个连接的地址字符串。时间、DB、用户和最近命令在每次查询时读取。只需要当前连接时可用 `CLIENT INFO`，已知连接 ID 时可用 `CLIENT LIST ID ...`。

默认 `legacy` 引擎对 `CLIENT`、`CLUSTER`、`ACL WHOAMI` 的本地 bulk 回复和无参 `SLOTSMAPPING` 的预编码回复累计待写字节。单连接达到 `max(256 KiB, 2 × session_send_bufsize)` 后暂停读取下一条命令，降至一半或以下时恢复。触发暂停的回复仍会完整入队，因此单条大回复可能超过该阈值。`session_max_pipeline` 仍限制排队条数。实验性 `reactor` 使用同样的水位控制待写字节，暂停期间也停止处理输入缓冲区里的后续命令。

## slot 和后端查询

- `SLOTSMAPPING` 返回全部 1,024 个 slot，`SLOTSMAPPING <slot>` 只返回指定 slot。并发全量查询共享同一拓扑版本的重建结果。已受理的查询保留自己的快照，后续拓扑更新不会改变该次回复。启用 ACL 时两种形式都需要 `CLUSTER SLOTS` 权限。
- `PING [message]`、`INFO [section ...]` 可按 Valkey 的常规格式发送，选一个 slot 处理。首个参数是 host:port 时优先解释为探测地址，未知地址仍报错。需要原样传递形如地址的消息可用 ECHO。`INFO AGGREGATE` 仍需单独开启。
- `PING <backend-addr> [message]`、`INFO <backend-addr> [section ...]` 和 `SLOTSINFO <backend-addr>` 只接受路由表中已知的地址。Proxy 移除地址参数后，将命令排入指定后端及当前 DB 的连接队列。首次请求会等待建连。队列满时不占用全局路由锁，期间若后端连接关闭，请求可收到连接重置错误。

## 对象、时间和内存查询

下列开关相互独立，均默认关闭。修改后重启 Proxy 生效。可提前用命令策略限制这些请求，如 `OBJECT|REFCOUNT`、`MEMORY|DOCTOR`、`INFO|AGGREGATE`、`SCAN` 或 `DBSIZE`。允许规则无法打开已关闭的命令。启用统一 ACL 时本地回复也检查权限。

- `object_enabled` 允许 `OBJECT ENCODING|REFCOUNT|IDLETIME|FREQ <key>` 和 `OBJECT HELP`。按第三个参数选择主库，保留正常 slot 迁移转发。键不存在时由后端返回空值。IDLETIME 和 FREQ 的可用性取决于后端淘汰策略。
- `proxy_time_enabled` 允许无参 `TIME`，返回当前 Proxy 主机的 Unix 秒和该秒内的微秒数，均为十进制字符串。多台 Proxy 的时钟可能存在偏差。
- `memory_extensions_enabled` 允许 `MEMORY HELP`、`MEMORY STATS [primary-addr]` 和 `MEMORY DOCTOR <primary-addr>`。地址须与当前路由表中某一主库完全一致。指定地址时直接在该主库按业务身份查询，未指定地址的 STATS 汇总去重主库的物理内存、开销和全部 DB 的键计数，增加 `primary.count`，根据数据集总字节数和总键数重算 `keys.bytes-per-key`。不汇总峰值或比率。要求完整稳定的 slot 表，单主库回复经解码后限制在 512 KiB 以内。PURGE 和 MALLOC-STATS 仍被拒绝。原有 `MEMORY USAGE key [SAMPLES n]` 不受开关影响。
- `global_randomkey_enabled` 允许 `RANDOMKEY`。按当前 DB 的归属键数加权选择一个主库，抽取至多四次并检查归属，空库返回空值。按 DBSIZE 的方式查询 SLOTSINFO，复用全局查询并发限制。统一 ACL 需要各主库的 RANDOMKEY、SLOTSINFO 权限，返回前额外核对抽中键的 TYPE 权限。键名解码后最多 4 MiB。拓扑不稳、权限不足、采样总是命中残留键时返回错误。并发写入和过期可能改变分布。

## 主库 INFO 汇总

`global_info_enabled = true` 增加 `INFO AGGREGATE [ALL | CLIENTS MEMORY STATS KEYSPACE]`。可指定一个或多个不重复的区段，不传区段与 ALL 相同。默认关闭。无参 `INFO` 仍选一个 slot 路由，`INFO <backend-addr> [section ...]` 保留原有按地址转发。

- 返回以 `# Aggregate` 开头的文本，给出实际参与的主库数和 slot 数。使用业务身份在每个去重的主库执行 INFO。拓扑不稳定、无权限、字段缺失、无效值或求和溢出均返回错误。单台原始回复最多 512 KiB，按最多 8 台并发读取，和全局扫描、DBSIZE 共用并发限制。
- Clients 统计主库端的连接、连接上限和阻塞连接，不代表 Proxy 客户端数。Memory 汇总已用、RSS、数据集内存和内存上限，任一主库没有上限时 `maxmemory` 返回 0，另列 `unlimited_primaries`。Stats 汇总命令、连接、网络字节、过期、淘汰、命中和未命中等整数字段。各主库运行时间不同，累计量可能因重启而下降。
- Keyspace 仅输出当前 DB 的物理键数与过期键数，按过期键数加权计算主库所报平均 TTL。没有过期键时返回 0。错分片残留也包括在物理统计里。要按 slot 归属计数请用 `DBSIZE`。所有区段都没有跨库原子采集保证。
- 不回传节点地址、原始 INFO 文本和未列入汇总的字段。原有直查 INFO 的权限和返回内容不变。关闭选项并重启可恢复旧行为。

## 逻辑库 DBSIZE

`global_dbsize_enabled = true` 时，`DBSIZE` 返回当前 DB 在所有已分配 slot 上的键数量之和，默认关闭。

- 以一次稳定的路由为准，按主库地址去重，最多并发查询 8 台。每台只发一次 `SLOTSINFO`，只计算由该主库负责的 slot，排除其他分片的残留数据。不会统计副本。
- 统一 ACL 下逐主库核对 `DBSIZE` 权限，`SLOTSINFO` 在当前用户连接和 DB 上执行。没有键前缀过滤，授权时考虑数量信息的可见性。需要支持该扩展的全部后端。
- 拒绝参数、多主归属冲突、未分配 slot 和迁移中的拓扑。路由变化、某个主库报错、回复格式不符、重复 slot 或总数超过有符号 64 位范围时不返回部分结果。没有跨主库的原子快照，并发写入和过期清理会影响数量。

## 全局 SCAN

在需要遍历整个逻辑 DB 的入口上开启 `global_scan_enabled = true`，默认关闭。要求全部 1024 个 slot 已分配且非迁移状态，后端支持透明分片模式的 `SLOTSSCAN`。保持使用同一 Proxy。回退时关掉配置、重启该 Proxy 并丢弃旧游标。

```text
SCAN 0 MATCH order:* COUNT 200 TYPE string
```

- 返回 `[下一游标, [键...]]`，下一游标为十进制字符串。逐个 slot 访问当前 DB 主库。COUNT 是提示，默认 10，最多按 1000 执行，每次最多访问 16 个 slot。**空页也要继续**，只有返回游标 `0` 才表示结束。支持二进制键，MATCH 以字节匹配 `*`、`?`、字符组、范围、取反和转义，模式最多 1024 字节。TYPE 按后端的类型名过滤。
- 可在原 Proxy 进程重新连接并重试相同游标。保持 DB、账号、ACL 版本、MATCH 和 TYPE 一致，可调整 COUNT。每个游标有效 5 分钟，每进程保留最近 16384 个位置，淘汰、过期、重启或换 Proxy 后从 0 重扫。游标不含键名。slot 迁移、加锁、主库切换、重新下发路由时可能收到 TRYAGAIN，应等待稳定后重新开始。
- [扫描范围](../pkg/proxy/global_scan.go)仍要求全表稳定。共享身份下，完整字面量键或模式中第一个通配、字符组和转义之前已闭合的首个哈希标签可以确定唯一物理 slot。只在该 slot 执行 SLOTSSCAN，后端游标归零时结束。保持逐键 MATCH、TYPE 和 slot 归属校验。带 ACL 身份、不确定的模式和无 MATCH 请求按全表逐个 slot 扫描。
- 使用统一 ACL 时，在读取的主库校验原始 SCAN 权限，并以业务身份执行 SLOTSSCAN 和逐键 TYPE。权限不足或任一后端失败时整页报错，禁止依据部分结果推断完成。授权前需评估是否应允许账号枚举键名。
- 每页最多检查 2048 个后端返回键和 4 MiB 键名，另有通配符工作量上限。过大时降低 COUNT 或简化 MATCH。每个 Proxy 最多 16 个并发全局查询。键长度上限在后端回复解码后检查，超大单键可能需要专门处理。
- 结果不具有快照隔离。重试、并发写入、过期和后端字典扩容可能出现重复键或变动。调用方需按原始键去重，破坏性操作前另行核对内容和归属。

## CLUSTER NODES

`CLUSTER NODES` 是可选的伪集群视图，供只依赖该命令做启动发现的 cluster-mode SDK 使用。清单里的每个节点都是等价的 KibiKV Proxy，返回的 slot 归属只是让 SDK 选择连接，不代表真实数据所有权；实现集中在 `pkg/proxy/cluster_nodes.go` 的 `clusterNodesProvider`。

三种模式由 `config/proxy.toml` 的 `cluster_nodes_compat` 控制，取值校验在 `pkg/proxy/config.go` 的 `Config.Validate`：

| 模式 | 节点来源 | 输出 |
| --- | --- | --- |
| `disabled`（默认） | 无 | `CLUSTER` 与既有不允许命令同路径，返回错误；开启 `session_break_on_failure` 时关闭连接 |
| `self` | 当前 proxy 的 `models.Proxy`，不访问 coordinator | 一行当前 proxy，slot range 为 `0-16383` |
| `all` | 后台按 `cluster_nodes_refresh_period`（默认 `30s`）读取 etcd 中 `/codis3/{product}/online-proxies` 的在线记录 | 每个 online proxy 一行，`0-16383` 均分 |

`all` 模式要求同时开启 `etcd_register_online = true`（两者缺一由 `Config.Validate` 拒绝），否则校验失败并提示启用注册。在线记录由各 proxy 以固定 30 秒 TTL 的 lease 维护，etcd 连接在 proxy 上线、token 已知后才在后台惰性建立。命令路径只读原子快照，不等待 coordinator IO：首次读失败只提供自身，此后失败保留上一份成功快照并写日志，成功读到空列表时只返回自身。同一份 proxy 列表在各实例上输出一致，当前 proxy 只影响 `myself` 标记。

输出行格式与取值：

```text
<node-id> <host:port>@<bus-port> <flags> - 0 0 0 connected <slot-range>
```

| 字段 | 取值 |
| --- | --- |
| `node-id` | `fakeClusterNodeID` 对 `product_name`、proxy token、addr 做 SHA1，取 40 位十六进制 |
| `host:port` | proxy 对客户端的监听地址 |
| `bus-port` | TCP 端口 + 10000；端口解析失败填 `0`。proxy 不监听 cluster bus，该字段只为格式完整 |
| `flags` | 当前 proxy 为 `myself,master`，其他为 `master` |
| `master` | 固定 `-`，proxy 之间没有主从关系 |
| `ping` / `pong` / `epoch` | 固定 `0 0 0` |
| `link` | 固定 `connected` |
| `slot-range` | `all` 模式按 `16384 / N` 均分，前 `16384 % N` 个节点多 1 个 slot；N=3 时为 `0-5461`、`5462-10922`、`10923-16383` |

与真实 Redis Cluster 的差异，也是本能力的边界：

- `0-16383` 是面向 SDK 的逻辑 slot 标签。KibiKV 真实路由由 `pkg/models/slots.go` 的 `MaxSlotNum = 1024` 和 dashboard 下发的 slot mapping 决定。用 `SLOTSMAPPING` 查询 proxy 路由，用 `SLOTSINFO <backend-addr>` 查询指定后端的 slot key 计数。
- 不存在 16384 slot 的数据所有权、slot 迁移或 rebalance；迁移仍由 KibiKV slot action 完成。
- 不实现 `MOVED` / `ASK`、cluster bus、gossip、failover 和 Redis Cluster 配置文件。
- 不做 proxy 之间的 RPC、探活或广播；`all` 模式只读取 etcd 在线前缀里已注册的 proxy，并按 token、addr 去重（当前 proxy 优先保留）。
- 该在线记录是 KibiKV 内部的发现数据，不是 Jodis 协议，也不读取 etcd 的 service registry 或健康检查；只使用 etcd 的 KV、事务、lease 与前缀读。
- 仅配置 `cluster_nodes_compat` 时仍只支持 NODES。要求真实重定向、分片独占连接或自动发现副本关系的 SDK 可能无法工作。

## Cluster 与 Sentinel 客户端发现

需要额外的客户端发现能力时，可在提供 TCP 服务的 Proxy 使用以下配置。改动后重启对应进程。多台代理请统一协议、TLS 设置和功能开关，并确保对客户端公布的地址可达。

```toml
cluster_nodes_compat = "self"
cluster_discovery_enabled = true
sentinel_discovery_enabled = false
```

- `cluster_discovery_enabled` 依赖 `self` 或 `all`。拓扑更新时一次发布 NODES、SLOTS、SHARDS 和 INFO，共用同一节点 ID 及逻辑 slot 区间。SLOTS 为每段返回一个入口的主机、端口和 ID。SHARDS 以一段一节点的形式公布端点，TLS 入口使用 tls-port。master 表示可写入口，偏移为 0。不会列出后端地址和副本。
- INFO 的 `cluster_state:ok` 只说明发现视图覆盖完整，`online` 来自在线列表或自身回退，无法证明存储健康。epoch 和 bus 消息数均为 0。后端健康请用 Dashboard 诊断。在线记录没有区分 TLS 模式，禁止在同一 all 列表混用明文和 TLS 入口。
- `CLUSTER KEYSLOT key` 使用 CRC16 低 14 位。仅在第一对花括号内有内容时使用标签，空标签使用完整键。真实路由仍使用 CRC32 及 1024 个 slot，真实迁移单元按原有 tag 规则判断，SDK 逻辑上的同一 slot 不能代替该判断。
- `READONLY`、`READWRITE` 完成连接握手并返回 OK。逻辑拓扑没有副本，握手不切换后端会话状态，业务读路径仍由 Proxy 的路由策略决定。其余 CLUSTER 管理操作继续拒绝。
- `sentinel_discovery_enabled` 可单独开启。响应 `SENTINEL get-master-addr-by-name <product_name>` 及 `get-primary-addr-by-name` 别名，二者共用子命令管控规则，精确匹配返回当前 Proxy 主机和端口，未知产品返回空数组（null）。没有 Sentinel 订阅、选主或故障转移。统一 ACL 下该命令与 SLOTSMAPPING 一样校验 CLUSTER SLOTS 权限，其他发现命令逐条检查原命令。
- 两个开关默认关闭。回退时请先让客户端停止依赖新增的发现方式，清空客户端缓存的代理清单，再关闭对应开关。

## 跨 slot 只读运算与 TOUCH

默认全部关闭。原有同一迁移单元的请求仍由后端按原规则执行，只有不同迁移单元才进入下列分支，包括不同 tag 恰好落入同一物理 slot 的情况。跨 slot STORE 和 SMOVE 继续拒绝。关闭相应开关并重启 Proxy 即回到原行为。

- `cross_slot_sets_enabled` 允许 SUNION、SDIFF、SINTER 和 `SINTERCARD numkeys key ... [LIMIT n]`。按输入顺序逐键 SSCAN，按原始字节去重。集合结果无序。LIMIT 只限制返回的基数，0 表示不限。即使结果已空也检查其他输入的类型和权限。没有跨主库快照隔离，成员变动时结果可能包含不同时刻的观察。
- `cross_slot_zsets_enabled` 允许 ZUNION、ZINTER、ZDIFF 和 ZINTERCARD。交、并支持 WEIGHTS 与 AGGREGATE SUM、MIN、MAX，差集以第一个键为基准，三者都支持 WITHSCORES。交集基数支持 LIMIT。业务用户需具有 TYPE 和相应键的 ZSCAN 或 SSCAN 权限。普通集合成员分数按 1，重复输入键分别计权。同分时按成员字节升序，极端浮点聚合受输入顺序和舍入影响。
- `cross_slot_lcs_enabled` 开启 LCS，支持 LEN、IDX、MINMATCHLEN 和 WITHMATCHLEN。LEN 和 IDX 不能同用。未绑定 ACL 身份且涉及两个主库时，先预约两个独享名额，并行建立短连接，全部就绪后连续发送两次有界 GETRANGE，按键序解码并共用预算。绑定 ACL 身份时保留逐库预检和业务身份读取。按字节计算和返回下标，缺失键按空串处理。每个输入最长 64 KiB，逻辑矩阵最多 2,097,152 个单元，仍按每个单元 4 字节扣减预算。[实现](../pkg/proxy/cross_lcs.go)用位图存储每列长度是否增长，LEN 只滚动一行，回溯时等长分支沿用内核的选择。IDX 的区间数量受返回成员上限控制。超限时拒绝整次操作，不截断输入。
- `cross_slot_touch_enabled` 允许 TOUCH 按主库分组执行，保留重复键并汇总存在的键次数。失败时不返回部分计数，已触及的键可能已改变访问时间。不会回滚或自动重发。
- 仅访问涉及的稳定主库，按 slot 持有在途计数，网络调用期间不持路由锁。使用本次操作独立的 TCP 连接，保留业务身份和 DB。统一 ACL 先在相关主库预检原命令及全部声明键，执行集合计算还需要业务用户具有相关键的 SSCAN 权限。有序集合和 LCS 所需额外授权见上文。命令策略针对原命令和所有键执行。严格副本策略会被拒绝。跨 slot 聚合不镜像。
- 请求体最多 1 MiB，累计最多 512 次业务往返。拓扑或 ACL 变化、后端错误、超时和超限均中止并关闭临时连接。重试前确认资源限制和集群状态。

| 参数 | 默认值 | 可配置范围及含义 |
| --- | ---: | --- |
| `cross_slot_max_keys` | 32 | 2–64，含相同键的重复参数 |
| `cross_slot_max_primaries` | 8 | 1–16，按主库地址去重 |
| `cross_slot_max_results` | 10000 | 1–32768，最多返回的成员数 |
| `cross_slot_max_bytes` | 8mb | 64 KiB–16 MiB。按解码节点、字节、成员索引和结果累计扣减。连接缓冲、运行时和原始请求另计 |
| `cross_slot_timeout` | 2s | 1ms–10s，覆盖同一会话前序请求排空、建连、认证、读取和结果汇总。前序请求未及时完成时返回 TRYAGAIN，不向主库发送跨 slot 查询 |
| `cross_slot_concurrency` | 8 | 1–16，每进程并发上限，满额返回 BUSY |

## 同标签写入和单键恢复

下列开关独立于原有的拆分写入和迁移工具。默认关闭。启用前请确认入口的实际用户、命令策略、后端权限及覆盖风险。未部署统一 ACL 时，能连接并通过会话认证的用户共享后端身份。

- `same_tag_writes_enabled = true` 允许 `RENAME src dst`、`RENAMENX src dst`、`MSETNX k1 v1 [k2 v2 ...]`、`MSETEX numkeys key value ... [NX|XX] [EX|PX|EXAT|PXAT n | KEEPTTL]`、`BITOP AND|OR|XOR dest src [src ...]` 和 `BITOP NOT dest src`。所有输入和目标键必须有相同原始 tag，未带标签时仅允许同一原始键。按键校验全部命令策略，操作名和键值不算键。一次请求完整交给一个主库，保留条件写入的原子性。RENAME 和 BITOP 可以覆盖已有目标。
- `restore_enabled = true` 允许 `RESTORE key ttl-ms payload [ABSTTL] [IDLETIME seconds | FREQ frequency]`。仅接受可信 DUMP 来源。解码后限制序列化载荷为 10 字节到 16 MiB，主库检查版本、校验和、反序列化和 TTL。若要替换已存在的键需另开 `restore_replace_enabled`，并在命令中显式指定 REPLACE。RESTORE-ASKING 继续禁止。`SLOTSRESTORE` 仍是独立迁移协议。Proxy 逐个检查三元组中的键，要求同一物理 slot 且主库稳定。允许同一 slot 不同标签，跨 slot 返回 `CROSSSLOT`，迁移中返回 `TRYAGAIN`。
- 仅访问当前 DB 的稳定主库。加锁、slot 迁移、无后端或路由变化时可收到 TRYAGAIN。启用统一 ACL 时通过用户连接执行。请求入队后不自动重发，超时或断线需先核对结果。缓存失效覆盖改名两端、全部条件写入键或位运算和恢复的目的键。RESTORE 不向镜像目标复制。
- 回退时先停用客户端调用，关闭相应开关并重启。关闭 RESTORE 时需同时关闭 REPLACE。改动不会撤销已写入的数据。

## 脚本缓存

客户端需要预加载脚本时，在 Proxy 上设置 `script_load_enabled = true`。仅需检查覆盖情况时使用 `script_exists_enabled = true`。两个开关默认关闭，重启 Proxy 生效。Dashboard 不下发脚本，Proxy 不保存脚本正文、不自动加载、不转发到镜像端。

- `SCRIPT EXISTS <sha1> [sha1 ...]` 保留输入顺序和重复项。仅当当前所有持有 slot 的主库都返回 1 才返回 1。任意主库返回 0 则该项为 0。网络、权限、拓扑和格式错误会让整次查询失败。每次最多 256 个摘要，每个最多 64 字节。
- 开启 `script_load_enabled` 后同时允许 `SCRIPT LOAD <script>` 和 EXISTS。LOAD 只向当前持有 slot 的去重主库各发一次，脚本最多 1 MiB，正文大小乘主库数最多 32 MiB。启用统一 ACL 时，先在每台主库预检当前用户对原命令的权限，再使用业务身份执行。所有主库回复与本地计算的 SHA1 一致且拓扑未变才返回摘要。命令管控可用 `SCRIPT|LOAD`、`SCRIPT|EXISTS` 或 `@script`，写审计将 LOAD 视为写操作。
- 需要稳定的完整 slot 表。与 SCAN 共用全局请求上限，每个请求最多并发访问 8 个主库。脚本缓存属于进程，跨 DB 共享，不提供分布式回滚。失败后可能部分加载，等路由稳定后重新执行 EXISTS 并按需显式加载。FLUSH、DEBUG、SHOW 和 KILL 不开放。
- 更换主库、重启、扩容或从副本执行 EVALSHA_RO 时，原来存在的脚本可能收到 NOSCRIPT。应用应具备重新检查与加载的能力。回退时关闭开关，已加载的脚本仍留在后端。EVAL 系列命令的既有规则不变。

## 已安装函数

默认关闭。设置 `function_read_enabled = true` 允许 FCALL_RO 与 FUNCTION LIST / STATS。设置 `function_call_enabled = true` 还允许可写 FCALL，并包含只读能力。重启 Proxy 生效。仅调用运维方已在后端部署的函数。Proxy 不安装、清理或同步函数库。可在 Dashboard 单独开启[函数库版本管理](parameters_zh.md#valkey-函数库)，按源码摘要比较并在新组接入时按配置补齐。

```text
FUNCTION LIST LIBRARYNAME inventory*
FUNCTION STATS ON 127.0.0.1:6379
FCALL_RO lookup 1 item:{25}
FCALL reserve 2 item:{25} stock:{25} 3
```

- 调用格式为 `FCALL[_RO] function numkeys [key ...] [arg ...]`。函数名最多 1024 字节。所有声明键必须在同一迁移单元，数量为 0 时固定到 slot 0。只走稳定主库，不向副本或镜像投递。迁移中、slot 锁定或要求只读副本时返回 TRYAGAIN。函数内部的动态访问由函数提供者保证，不允许依赖未声明的跨单元键。
- 按后端真实业务身份及 DB 执行。FCALL 会保守清除当前 DB 的本地热键缓存，FCALL_RO 由后端检查只读约束。可以使用 `@script`、`FCALL`、`FCALL_RO`、`FUNCTION|LIST`、`FUNCTION|STATS` 做动态管控。调用报错或断线不自动重试。扩容、恢复、切主后须重新核对函数部署，否则可能返回 Function not found。
- `FUNCTION LIST [LIBRARYNAME pattern] [ON primary-addr]` 和 `FUNCTION STATS [ON primary-addr]` 仅接受当前持有 slot 的主库地址，超过 512 字节的地址或模式被拒绝。省略 ON 时，按稳定的完整拓扑去重主库，只有所查元数据一致才返回一份结果。列表比较库名、引擎和函数描述等公开字段，不能证明实现代码相同。STATS 比较各引擎的库数与函数数，展示采样时运行最久的一项，清空其中含其他请求参数的 command 数组。统计不是跨节点原子快照。
- 查询共用 5 秒网络预算与 8 MiB 解码预算。元数据不一致时返回 TRYAGAIN，可使用 ON 逐台定位。拒绝 WITHCODE、LOAD、DUMP、RESTORE、DELETE、FLUSH、KILL 等操作。回滚时关闭两个开关并重启，已部署的库保持原状。

## Stream 命令

Stream 支持是 proxy 的**受控路由子集**：命令属性写进 `pkg/proxy/mapper.go` 的 `opTable`（由 `registerStreamCommandOps` 注入 `streamCommandSpecs`），key 位置由 `pkg/proxy/stream_commands.go` 的 `resolveStreamRoute` 解析，`Router.handleRequestStream` 完成转发。它保证请求落到正确 slot，不承诺完整 Stream 语义，也不做 Stream emulation。

| 命令 | 参数路由 | 行为 |
| --- | --- | --- |
| `XADD`、`XACK`、`XACKDEL`、`XAUTOCLAIM`、`XCLAIM`、`XDEL`、`XDELEX`、`XSETID`、`XTRIM` | 第 1 参数是 stream key | 写命令，走 master，并按解析到的 stream key 触发写后热 key 缓存失效 |
| `XLEN`、`XPENDING`、`XRANGE`、`XREVRANGE` | 第 1 参数是 stream key | 只读命令，`IsMasterOnly` 为 false，可按现有规则走 replica |
| `XGROUP CREATE` / `SETID` / `DESTROY` / `CREATECONSUMER` / `DELCONSUMER` | 第 2 参数是 stream key，子命令不是 key | 写命令 |
| `XINFO STREAM` / `GROUPS` / `CONSUMERS` | 第 2 参数是 stream key | 只读命令 |
| `XREAD` | 从 `STREAMS` 之后解析 key/id 对 | 只读命令 |
| `XREADGROUP GROUP ...` | 从 `STREAMS` 之后解析 key/id 对，非阻塞读要求第 2 参数为 `GROUP` | 写命令：会改动 consumer group 与 PEL，即使 key spec 标为只读 |

关键差异是容器命令按子命令定位 key：`XGROUP CREATE mystream ...` 按 `mystream` 路由，而不是把 `CREATE` 当 key 发到错误 slot。解析只扫描当前命令参数，不加载全局命令表，也不做每请求 JSON 解析。

`XREAD` / `XREADGROUP` 的放行条件：

| 形态 | 行为 |
| --- | --- |
| 单 stream key，不带 `BLOCK` | 支持，按该 key 路由 |
| 多 stream key，共享同一 hash tag（如 `{u1}:a`、`{u1}:b`） | 支持，整条命令转发到第一个 key 所在 slot |
| 多 stream key，hash tag 不一致，或裸 key 与带 tag key 混用 | `CROSSSLOT Stream keys in request don't share the same hash tag` |
| 带 `BLOCK` | 默认拒绝。启用 [`blocking_commands_enabled`](proxy_stateful_zh.md#阻塞命令) 后走稳定主库独享连接，支持 `BLOCK` 在 `GROUP` 前 |
| 缺少 `STREAMS` | `ERR missing STREAMS for '<cmd>' command` |
| key 与 id 数量不一致或不成对 | `ERR Stream keys and IDs must be paired for '<cmd>' command` |
| 非阻塞 `XREADGROUP` 不以 `GROUP` 开头或参数不足 | `ERR wrong number of arguments for 'XREADGROUP' command` |

放行条件比较的是 hash tag / key 原文是否一致，而不只是 `Hash(key) % 1024` 相同：迁移期同 slot 但不同 tag 的 key 不会进入同一个 `SLOTSMGRTTAGONE` 批次。proxy 不拆分 multi-stream 请求、不并发转发、不合并响应。

拒绝与错误语义：

- 被拒绝的请求由 proxy 直接返回 Redis error，不转发到任何后端 slot，也不关闭连接。
- `XGROUP HELP`、`XINFO HELP` 和未知 Stream 子命令返回 `ERR unsupported Stream subcommand for '<cmd>'`，不为静态 help 文本随机挑一个后端。
- Stream 支持不改变 `MULTI` / `EXEC`、`EVAL` / `EVALSHA`、`SCRIPT`、pub/sub、Redis Cluster 和 KibiKV 迁移命令的既有 allow/deny 策略，不扩大危险命令面。
- 后端需使用基于 Valkey 9.2.2 的 KibiKV Server。

## 命令预检与键定位

`pkg/proxy/single_key_gen.go`（由 `pkg/proxy/internal/commandgen` 从内嵌内核生成）登记了 Hash 字段 TTL、`GETEX`、`GETDEL`、`DELEX`、`LPOS`、`SMISMEMBER`、`ZMSCORE`、`BITFIELD_RO` 等单键命令；需要特殊键位解析的命令（如 `SORT`、`MEMORY USAGE`、`OBJECT`、`PFDEBUG`）在 `pkg/proxy/key_routes.go` 的 `checkedCommands` 中显式登记。读写分类同时决定读副本、写镜像与缓存失效。`HGETEX` 即使本次不带过期参数，仍按写命令走主库。`UNLINK` 沿用 `DEL` 的拆分聚合路径，跨分片不提供原子性。

当 `backend_primary_parallel > 1` 时，一条 `MSET` 内的相同 slot 快照复用首次选定的主库连接，避免重复键的前值晚于后值执行。逐键拆分、按连接聚合及 slot 迁移回退均保留参数顺序。切换 slot 前先等待旧路由的在途计数归零，新快照独立选址。同一会话、身份、DB 和协议对稳定主库的多个共享请求也按队列顺序处理，副本读仍可能滞后。不提供跨 slot 原子性。回归见 [TestParallelPrimaryPipelineValkey](../pkg/topom/proxy_order_test.go) 和 [TestParallelMSetDuplicateOrder](../pkg/proxy/multikey_aggregate_test.go)。

`SINTERCARD`、`ZINTER[STORE]`、`ZINTERCARD`、`ZDIFF[STORE]`、`ZUNION[STORE]`、`LMPOP`、`ZMPOP` 等先验证键数量和实际参数，再按首个输入键转发。除显式开启的[跨 slot 运算](#跨-slot-只读运算与-touch)外，集合运算、列表移动、带目标的 STORE 和脚本的所有声明键（含目标）都要属于同一迁移单元。不同键必须使用同一 hash tag，未打标签时只能重复同一原始键。不同 tag 即使恰巧落在同一 slot 也返回 `CROSSSLOT`。原始帧和 Reactor 路径都要经过检查。无键脚本保留原路由，脚本内访问未声明的键仍由调用方负责。`MEMORY` 默认只提供 `USAGE`，`COPY` 只允许当前 DB。

**升级影响**　历史上某些多键调用将数量当作键，或依赖不同键暂时在同一个后端。请给同一业务单元的键增加一致的标签并迁移原数据，或将独立操作在客户端显式拆开。以前可能透传的阻塞、管理和未完整支持的函数命令默认拒绝，见 [命令清单](unsupported_cmds.md)。自定义扩展命令仍使用 `FlagMayWrite` 和第一个参数，不保证模块语义。升级前核对已开启同标签写的账号是否应获得 MSETEX 权限。

[排序与地理命令](../pkg/proxy/destination.go) 按选项位置消费参数，禁止重复指定写入目标。SORT STORE、GEORADIUS 和 GEORADIUSBYMEMBER 的 STORE 或 STOREDIST 目标必须与源键属于同一迁移单元。SORT_RO 按只读路由，禁止 STORE。BY、GET 的动态模式只能在首个星号前已闭合相同标签时使用。GET #、BY nosort 保留。代理将显式源和目标交给策略检查，不枚举运行时替换出的键。缓存失效覆盖 STORE 目标、MSETEX 与 SLOTSRESTORE 的全部写入键。PFDEBUG 只开放有键的 ENCODING、TODENSE、DECODE 和 GETREG。LOLWUT 使用 0 号 slot 主库。ACL WHOAMI 可通过 ACL|WHOAMI 管控。

[命令发现](../pkg/proxy/command_catalog.go) 在代理侧过滤 COMMAND、INFO、LIST、COUNT、DOCS。内核身份执行原始命令，保留 ACL 错误。按配置与支持的子命令过滤，并补入 SLOTSMAPPING 和选配的 Sentinel 发现。COUNT 统计注册的可用顶层命令。显式 INFO 按原序返回，未开放项留空。GETKEYS 和 GETKEYSANDFLAGS 拒绝未适配的目标，其余交给内核解析。发现描述代理能力，不保证某个用户有权限、命令符合动态策略或任意参数都可路由。保留内核命令文档中的原始参数描述，多键和扩展限制以本页为准。自定义模块和后端私自重命名不属于契约。

上线前可拿脱敏后的 `INFO commandstats` 文本或每行一个命令名做离线检查。不要输入真实请求参数。

```sh
python3 scripts/validation/proxy/check_commands.py commandstats.txt
python3 scripts/validation/proxy/check_commands.py --strict commandstats.txt
```

默认遇到 `unknown` 或 `denied` 退出 1。受限子命令、拆分、同标签、脚本及会话命令需要人工核对，严格模式也退出 1。格式无效或空输入退出 2。统计只能证明出现过哪些命令，不能证明参数、权限或数据兼容。

`make gotest` 包含 `TestValkeyCommandContract`，用内核顶层命令和子命令的 arity、flags、key_specs、arguments、get_keys_function、ACL 分类和提示检查 [路由清单](../pkg/proxy/testdata/valkey_commands.tsv)。升级时先检查变更，再显式运行 `KIBIKV_UPDATE_COMMAND_MATRIX=1 go test ./pkg/proxy -run '^TestValkeyCommandContract$' -count=1` 并评审 diff。[Dashboard 严格准入](valkey_kibikv_server_zh.md#版本差异与严格准入)也读取该清单核对数据节点的命令名和 arity。Proxy 运行时不会自动放开新命令。

## 真机验证脚本

[Proxy 功能脚本](../scripts/validation/proxy/run_proxy_functions.py)在单机双 Proxy 集群上执行 10 项检查。基础路径包括 `CLUSTER NODES` 三种兼容模式、默认禁用的发现子命令、`CLIENT LIST` 与 `CLIENT INFO`、Stream 单键和多键路由、热键缓存及 AUTH 防暴破。

- `proxy-discovery` 打开 Cluster 和 Sentinel 发现，按节点 ID、地址和逻辑 slot 交叉核对 NODES、SLOTS 和 SHARDS，检查 INFO、KEYSLOT、读写模式与 Sentinel 主节点查询。在线记录由[集群脚本](../scripts/validation/cluster/run_cluster_functions.py)核对。
- `proxy-global-queries` 按实际 slot 表挑选两个不同主库，检查同标签 MSETEX、跨 slot 拒绝且无部分写入、DBSIZE、SCAN 和 INFO AGGREGATE，并直连主库核对分布。
- `proxy-stateful` 覆盖[有状态会话](proxy_stateful_zh.md#真机验证脚本)。以上开关只在对应场景中临时启用，不能据此推断默认开放或所有 SDK 兼容。

实测约束：compat 模式通过改 proxy TOML（`cluster_nodes_compat`）+ `vlib.restart_proxy` 切换，case 内改完即还原原文件；2 个节点时逻辑 slot 均分 `0-8191` / `8192-16383`，不要断言字面 `0-16383`；CLUSTER NODES 视图按 `cluster_nodes_refresh_period` 刷新（验证集群 1s），断言前需轮询。

[脚本约定](../scripts/validation/README.md#运行约定) · [执行 SOP](validation/linux_validation_sop_zh.md#单机验证) · [历史记录](validation/README.md#真机环境记录)

## 相关文档

- [unsupported_cmds.md](unsupported_cmds.md)：proxy 拒绝与半支持命令清单；本页是它在 `CLIENT LIST`、`CLUSTER NODES` 和 Stream 三处边界的展开说明。
- [architecture_zh.md](architecture_zh.md)：proxy 命令分流、session registry、cluster nodes provider 与 Stream 路由在整体架构中的位置。
- [kibikv_acl_zh.md](kibikv_acl_zh.md)：ACL 模式下本地命令的 `ACL DRYRUN` 校验、`CLIENT LIST` 的 `user` 字段与 DB 绑定对 `db` 字段的影响。
