# Proxy 独享连接和有状态命令

普通命令沿用共享后端连接池。需要独立响应流、固定身份或专用截止时间的操作通过 [dedicatedPool](../pkg/proxy/dedicated.go) 预约连接。每条连接只有一个业务会话使用，归还时关闭套接字，不放回共享池。仅设置配额不会自动开启任何命令。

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
- [跨槽计算](proxy_protocol_extensions_zh.md#跨槽只读运算与-touch)额外受自己的并发、总时间及内存预算限制。每次操作在各目标上独立建连并按槽持有在途计数，到达截止时间即停止。拓扑更新等待这些计数排空，变化期间不返回合并成功。临时连接不会跨请求复用。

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

所有声明的键（含移动目标）必须是同一原始键或有相同 hash tag，单纯哈希碰撞不足以保证一起迁移。只使用稳定主库。跨单元返回 CROSSSLOT，槽锁定、迁移中或只许读副本时返回 TRYAGAIN。仍检查准入、限流、ACL、实际 DB 及独享配额。独享操作不镜像。列表和有序集合写入以及消费组操作会使相应的本地缓存失效。

```text
BLPOP {queue}:fast {queue}:slow 1.5
BZMPOP 2 2 {queue}:high {queue}:low MIN COUNT 5
XREAD BLOCK 5000 STREAMS {stream}:A {stream}:B $ $
```

- 同一客户端先等前序命令完成，再向独享连接发送一次原始命令。等待期间暂停本会话后续命令。Reactor 额外限制并行等待数，不占普通慢路径 worker。触及上限返回 BUSY。
- 前序请求排空、建连与发送共享 5 秒预算。超时参数最大为 2147483647 秒。正值由主库执行超时，Proxy 另留 5 秒接收裕量。0 允许持续等待，等待期间暂停独享空闲回收。单次回复解码预算 64 MiB（含结构开销），嵌套最多 32 层。大结果应限制 COUNT 并控制单个元素大小。
- 客户端 TCP 关闭、会话终止、ACL 变化、目标槽更新、切主及关机将撤销等待。迁槽在等待旧请求退出前先断开该槽专用连接。若命令已投递但未取得完整回复，包括超过预算或断线，返回 `ERR blocking command interrupted, outcome unknown`（客户端已经断开时无法送达）。应用应核查队列或消费组状态，Proxy 不重放。正常等待超时保留后端空回复。
