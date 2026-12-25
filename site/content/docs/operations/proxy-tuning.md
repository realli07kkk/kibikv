---
title: Proxy 连接配额与 Pipeline 调优
weight: 135
description: 遇到 BUSY、积压或内存上涨时，核对独享连接、客户端队列、后端并行度与内存预算。
linkTitle: 连接配额与 Pipeline
---

先在[客户端会话](/docs/monitoring/sessions/)找出问题节点、账号与后端，记录连接数、在途命令、P99、进程内存和拒绝计数。对比同一流量下正常代理与异常代理，区分请求过多和连接被占满。

## BUSY 与独享连接

阻塞命令、订阅、事务及部分权限检查会占用独享后端连接。每台 Proxy 分别检查 `dedicated_max_connections`、`dedicated_max_per_user`、`dedicated_max_per_node`，任何一项耗尽都可立即拒绝。建连中的预约也占名额。共享认证按 `(shared)` 合计，切换 DB 不会获得另一份账号额度。

例如进程还能分配 100 条，账号仅剩 3 条，目标节点仅剩 1 条，该账号对该节点最多再占 1 条。先排查长时间等待、重复订阅和未释放的事务。核对 `dedicated_idle_timeout`、系统文件描述符及后端可接受的总连接数，再决定是否扩容或调额。

## 共享 ACL 连接

`acl_backend_max_connections`、`acl_backend_max_per_user` 和 `acl_backend_max_per_node` 分别限制一台 Proxy、一个用户名和一个后端地址占用的 ACL 业务共享连接。0 表示该项不限。额度跨 DB、主库和副本连接池和协议，重连占原名额。混用 RESP2 和 RESP3 可能占两个名额。服务账号的普通连接与上面的独享连接池另算。

先在管理网执行 `./bin/kibikv-admin --proxy=127.0.0.1:11080 stats`，按实际管理地址和认证参数调整。查看 `acl_pool.active`、`rejected`、`evicted` 和 `reconnects` 的变化。`last_used_unix` 是这台 Proxy 最近一次释放 ACL 共享连接引用的 Unix 时间戳，单位为秒。重连尝试和空闲回收速率同时升高时，复核超时时长与业务访问间隔。出现 `BUSY ACL backend connection limit reached` 时，核对并行度、活跃用户和 DB，检查单个节点是否先耗尽。`acl_backend_idle_timeout` 从最后一次使用结束后计算，0 关闭空闲回收，正值至少 1 秒。不要让短超时造成反复握手。

## 队列和内存怎么调

| 现象 | 先核对 | 小范围验证 |
| --- | --- | --- |
| 大批 Pipeline 后停顿 | 客户端批大小、`session_max_pipeline`、读回复速度 | 先减小批次并及时消费回复，观察积压与耗时 |
| 许多请求集中到一个后端 | `backend_max_pipeline`、主库和副本并行连接数、慢命令 | 对照[条件追踪](/docs/monitoring/trace/)，排除单键热点再调整 `backend_primary_parallel` 或 `backend_replica_parallel` |
| 回复写出慢或连接超时 | `session_send_timeout`、客户端网络、回复大小 | 区分大回复、慢消费者和 `backend_recv_timeout`，核对写请求实际结果 |
| 内存随连接增长 | 连接数、两端收发缓冲、缓存预算、堆外内存 | 同看进程驻留内存与 GC。`proxy_memory_limit` 是 Go 软限制，不能代替整进程预算 |

先看[参数管理](../parameters/)中哪些项允许在线调整。需改启动配置时只选一台，将 Proxy 从流量入口移除后重启并核实实际值，再恢复少量流量。比较延迟、吞吐、错误和内存，恶化时恢复原配置。入口新建连接过多另用[IP 连接保护](../connection-limit/)。

共享后端连接迟迟未恢复时，核对 `AUTH`、`SELECT` 的回复是否为 `+OK`。出现 `MASTERDOWN` 或 `LOADING` 后，检查服务身份能否读取完整的 `INFO`。需要 `loading=0`，主库应明确报告角色，副本需报告 `master_link_status=up`。缺失或异常的探测结果不会让连接恢复为可用。

### 用字节控制积压

`session_max_pipeline` 仍按请求数限制。`session_pipeline_bytes` 控制单连接已下发命令与待写回复的字节高水位。达到后暂停读取后续命令，降到一半恢复。已发出的回复仍会到达，回复超过两倍水位可能断开该连接。一条大回复可独占会话，仍受单帧解码和 Proxy 总额度限制。

`proxy_pipeline_bytes` 覆盖同一入口的全部客户端、DB 和用户，也包括尚未收完的输入。超额的输入或回复可能让连接断开。两项分别设成 0 可关闭对应限制。关闭前先验证并发大值和慢读场景能否承受，客户端务必在发送批次时持续消费回复。

用 `stats` 的 `pipeline` 核对 `pending_bytes`、`peak_bytes`、`read_pauses`、`rejected` 和 `slow_clients`。先减小每批请求数和大值大小，再调整水位。总额度不包括所有解码暂存、套接字缓冲、镜像和缓存内存。连接中断后已发送的写可能执行成功，先核对实际数据再决定是否重试。

### 在容器内设置预算

Proxy、Core 和 Console 可显式使用 `--ncpu=auto`，让 Go 按运行时策略处理 CPU。核对环境中的 `GOMAXPROCS` 是否已显式设置。Proxy 的自动模式不能和 `--max-ncpu` 同用，省略或使用数字保留原行为。

`proxy_memory_mode = "runtime"` 会将 Proxy 的实际堆占位和堆外额度置零。`proxy_memory_limit` 为正时设置 Go 内存软限制，为 0 时保留当前限制，包括 `GOMEMLIMIT`。先为其他进程、内核和运行时以外的内存留余量。将一台 Proxy 从流量入口移除并重启，对照相同并发下的 GC、RSS、P99 和断开数，确认后再推广。需要回退时恢复原启动参数和配置。

## 评估请求转发优化

先在隔离环境建立[压测基线](../benchmark/)，一次只调整一项，保留原配置和返回值样本。

- `proxy_raw_passthrough` 允许普通单键请求直接转发原始协议帧。启用静态热键缓存后，与缓存无关的只读请求仍可直通。可能命中、回填或参与观察的 GET 和需要失效检查的写入仍解析参数。
- `proxy_multikey_aggregate` 可将稳定 slot 上指向同一后端的 MGET、MSET、DEL 和 EXISTS 合并。单后端 MSET 的原子性和错误返回可能变化，先验证写入结果、slot 迁移和镜像。跨组仍没有全局原子性。
- `proxy_engine = "reactor"` 属于实验选项，需同时开启 `proxy_engine_experimental`。它依赖 Linux epoll，其他平台可能回退到 legacy。核对启动日志，不要用其他平台的结果推断线上性能。

关闭 `proxy_multikey_aggregate` 时，后端仍逐键执行。普通共享连接可以一起发送已到达的命令，客户端仍按提交顺序收到回复。排查执行次数时，按后端实际收到的命令核对，不能用网络写入次数代替。

启用写确认或客户端跟踪后，一批写命令也可能在收到前一条回复之前就已发出。遇到错误、超时或断流，先按键核对实际结果，再决定是否补写。特别注意 `INCR` 等重复执行会改变结果的命令。

## 确认复制和落盘

按需启用 `wait_enabled = true` 或 `waitaof_enabled = true`，默认关闭。先使用独立 Proxy 灰度。任一开关都会让所有写入会话按写过的主库保留独享连接，直到会话重置、断开或连接被回收。排查时查找 `write_barrier`。写请求会走同步处理，预留充足的连接名额，测量写吞吐与延迟后再放量。

1. 让业务账号具备实际写命令和所需等待命令权限。若还开启 CLIENT UNBLOCK，服务身份还需 INFO SERVER 和 CLIENT ID 权限。核对副本在线状态。要求本机落盘时要先启用 AOF。
2. 用**同一个连接**写入和确认。例如先发 `SET order:{17} paid`，成功后发 `WAIT 1 2000`，返回 1 或更大代表涉及的每个主库至少有一个副本确认。也可发 `WAITAOF 1 1 2000`，核对两项均至少为 1。多个主库的确认数分别取最小值。超时单位为毫秒，0 表示无限等待。建议显式设置业务超时。
3. 在 EXEC 之后等待，不能在事务内部排队等待。不要在中间切换 DB、协议或身份，不要归还连接池。没有已保留的写入、写过的 slot 发生实际变更或原连接失效时无法确认。无关 slot 变化不影响本次等待，先核对实际数据。BUSY 时检查配额，等待超时或返回错误都不代表原写入已撤销。不要直接重放。需要结束无限等待时可[解除阻塞](../../monitoring/sessions/#解除等待或重置会话)。
4. 回退时先停止应用使用这两个命令，然后关闭两个开关并滚动重启。普通共享写入恢复后再核对池占用。

## 启用客户端缓存失效

仅对能处理 RESP3 Push 并在掉线时主动清缓存的 SDK 开启。先用独立 Proxy 灰度，在配置中同时打开 `resp3_enabled = true` 和 `client_tracking_enabled = true`。每个跟踪会话会在**每个持有 slot 的主库**占用一条 `tracking` 独享连接。预留连接数、内存和限额，使用写确认还需另计写连接。只读副本策略与跟踪读取冲突。

1. 业务账号需要 HELLO、相应 CLIENT 子命令和实际读取权限。确保所有 slot 就绪。在同一连接依次发送 `HELLO 3`、`CLIENT TRACKING ON OPTIN`、`CLIENT CACHING YES`、`GET order:{17}`。最后两条要连续发送。可用 `CLIENT TRACKINGINFO` 查看模式。
2. 从第二条连接修改测试键。第一条连接应收到 `invalidate` 推送。遇到键数组时删除对应本地条目，收到 null 时清空全部。推送丢失、连接中断或 slot 变动时清空缓存并重新握手。BUSY 时先核对所有主库的独享额度。观察命中率、延迟和断线次数后再扩大范围。
3. 按需改用 `ON` 自动登记，或 `ON OPTOUT` 配合 `CLIENT CACHING NO` 跳过下一条。NOLOOP 会跳过自身写入的通知，应用要同步处理本地缓存，启用 WAIT 或 WAITAOF 后不能选它。使用事务、订阅、阻塞读取、切库或换账号前要先关闭跟踪。推送只发往当前连接，不能用 REDIRECT。
4. 仅共享身份、允许看到其他键名的受信场景，才考虑开启 `client_tracking_bcast_enabled` 并使用 `ON BCAST PREFIX order:`。省略 PREFIX 会收到全部键名，可能涉及其他 DB。KibiKV ACL 会话禁止 BCAST。
5. 停用时先发 `CLIENT TRACKING OFF`，清空应用缓存，确认 GETREDIR 为 -1，再关闭两个 tracking 开关并滚动重启。
