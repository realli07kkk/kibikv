# 在线诊断

进入 Codis Console 的「运维工具 → 在线诊断」。建议先将 Proxy、Dashboard 与 FE 升到同一版。旧 Proxy 会显示未响应。管理面只应开放给可信运维人员，沿用 Codis 的 xauth 和网络访问限制。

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

仅计一次客户端请求。拆分或重试时用最后结束的后端分支，较早分支的工作可能被路由或并行等待覆盖。每一阶段分别计算分位数，不可相加。Group 由读取时的后端地址映射，拓扑变动时可能为 `unmapped`。单次慢请求中槽为 -1 表示本地、合并多槽或未取得槽信息。记录不保存参数、值、客户端 IP 或任意未知命令名。每个 Proxy 与 Dashboard 各保留至多 128 条最近慢请求。单客户端最多 1024 个待写回样本，过载、断开或跨到期边界可能丢样。

普通 `stats.ops.latency` 和 InfluxDB、StatsD 的 `latency_samples`、`latency_p50_us`、`latency_p95_us`、`latency_p99_us`、`latency_p999_us`、`latency_max_us` 对应启用中的总延迟窗口。

节点探测通过管理身份发出单次 PING 和 `INFO latencystats`。前者包含 Dashboard 至节点的往返与排队，后者为 Valkey 自身命令统计，窗口和采样率可以与 Proxy 不同。不要用两个分位数相减推算网络耗时。接口未开放、未采集或无权限时显示状态，不用零代替执行耗时。

代码入口见 [Proxy 采样](../pkg/proxy/latency.go)、[Dashboard 汇总](../pkg/topom/topom_diagnostics.go)、[控制台](../cmd/fe/assets/diagnostics.js) 和 [浏览器回归](../scripts/validation/browser/tests/diagnostics.spec.js)。
