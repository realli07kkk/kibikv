# 历史监控

「集群总览 → 历史监控」读取 Dashboard 周期快照。默认关闭。实时概览和已有 Proxy InfluxDB、StatsD 上报独立工作。不自动打开代理诊断或 Valkey 特性。

[原生 OpenTelemetry](opentelemetry_zh.md) 可单独启用。Dashboard 同时启用历史或告警时，OTLP 读取同一帧的数值。OTLP 给原始累计计数标记单调 Sum，保留窗口和速率为 Gauge，另报采集耗时与失败。原有历史文件和 Prometheus 口径不变。只开 OTLP 指标时，不写历史目录，不开放最近快照和 Prometheus 接口。开发时可用 [Mac 原生观测环境](../deploy/observability/README.md) 区分合成探针和产品上报。

## 配置

在 Dashboard 配置中启用，重启 Dashboard 后生效。目录由该进程独占，应限制读写权限并单独监控可用空间。各产品使用不同子目录。

```toml
history_enabled = true
history_directory = "data/history"
history_period = "15s"
history_retention_days = 30
history_max_bytes = "256mb"
```

- 周期 5 秒至 5 分钟，保留 1–30 天，磁盘预算至少 1 MiB。关闭不创建目录，启动后首轮采集恢复索引。每份快照独立 gzip 压缩，临时文件写完再原子替换。只清理产品目录下符合快照命名的历史文件。单份原文最多 4 MiB，压缩后最多 1 MiB，落盘期间需额外留出临时文件空间。
- 最近 6 小时保留每次采集，更早保留每 5 分钟第一份样本和包含事件的快照。超过 20000 份或空间预算按最旧优先淘汰。实际保留以 oldest 和 latest 为准。磁盘故障提示 storage_error，继续采集最新值并重试保存。损坏的快照在查询时跳过并计入 missing。
- 本地历史只保存在当前 Dashboard 的目录，不在 etcd 写时序点。切换到使用不同目录的主机后历史不连续。外部统一存储可选 Prometheus 定时抓取或 OTLP 主动上报。
- 诊断快照每轮最多保存 16 台代理，每台最多 16 条脱敏慢请求、16 个带盐键指纹及主要调用方。关闭流量与延迟采集不清除已落盘快照。管理 API 和目录都应按敏感运维数据保护。

## Proxy 路由与资源

[Proxy 指标采集](../pkg/topom/history_proxy.go)按入口记录 `pipeline_pending_bytes`、`pipeline_peak_bytes`、`acl_backend_connections`、`master_pending_groups` 和 `master_oldest_pending_seconds`。待核对时长从首次偏离开始，以采样时间和入口时钟计算，跨机需校时。历史版本未上报时保留缺测。

`pipeline_rejected_per_second` 表示总额度拒绝速率，`pipeline_slow_clients_per_second` 表示回复超额导致的断开速率，`acl_backend_rejected_per_second` 统计共享名额申请未获准。`acl_backend_reconnects_per_second` 统计首次连接之后的重连尝试，`acl_backend_evicted_per_second` 统计因空闲超时摘除的共享连接。多次连接尝试可能对应同一个前端请求。`exec_*_per_second` 和 `wait_*_per_second` 对应[会话异常计数](runtime_and_recovery_zh.md)。速率要求同一启动标识的连续样本，采用原 Prometheus 命名规则，不以用户名、键名或客户端标识分组。

## 内核指标

`server/<addr>` 按 [INFO 字段表](../pkg/topom/engine_metrics.go) 采集 fork、写时复制、脚本与函数内存、I/O 线程、连接优先级、内存碎片及 RDB/AOF 状态。累计值和速率分开，计数器回退或进程变化时不补速率。不可用的负时长忽略，确认后台任务未运行时当前耗时为 0。Prometheus 沿用 `codis_` 前缀。

`repl_compression_ratio` 是主库各压缩链路压缩后字节合计除以原始字节合计。`repl_compression_saved_percent` 等于 100 × (1 − 比值)。仅反映当前连接累计传输，可能为负。缺失压缩计数或分母为零时不输出比值。重新协商后计数可能重置。不要把节点之间的百分比直接平均。

## 查询和导出

以下接口使用 GET，需管理鉴权。

| 路径 | 作用 |
| --- | --- |
| `/api/topom/monitor/history/{xauth}` | 查询趋势、可选指标、来源、峰值排名与故障变更事件。加 `format=csv` 可导出查询结果，时间为 UTC，比较序列保留原时间 |
| `/api/topom/monitor/snapshot/{xauth}?at=时间戳` | 指定 Unix 秒或此前最近一份采集，省略则取最新。包含 values、events 和可选 diagnostics |
| `/api/topom/monitor/metrics/{xauth}` | Prometheus 文本格式最近一次采集，指标名为 codis_ 前缀，标签 product、scope、resource。历史和告警均未启用或无采样时返回 503 |

趋势查询参数如下。

| 参数 | 范围 |
| --- | --- |
| range | 5m、1h（默认）、6h、1d、7d、30d。也可用 from 和 to 两个 Unix 秒限定不超过 30 天的时段 |
| compare | none、previous（前一时段）、day（前一天）、week（前一周）。图表按固定秒数平移，不调整夏令时 |
| scope | cluster、proxy、server、group、slot、command、rule、error、migration |
| metric | 指标名称，如 qps、used_bytes、lag_bytes。可用指标由响应 metrics 返回 |
| name | 精确资源名，可重复指定，最多 20 个。不填按当前时段展示点的峰值降序 |
| top、points | 前 1–20 项，默认 8。每条曲线 2–480 个时间桶，默认 180。每桶取最后的快照，缺值留空，不推断缺失峰值 |

每轮最多 4096 个资源，每资源 128 个指标。查询并发最多 2，单查询压缩文件读取预算为 96 MiB。过大时应缩短区间或调低 points。查询保留最近 128 条事件。dropped 汇总丢弃，故障和变更事件基于采集时刻的状态变化，可能漏掉采样间的短暂故障。

## 计算口径

| 来源 | 指标和边界 |
| --- | --- |
| 集群与代理 | QPS、连接数、Pipeline 积压、收发字节每秒、GC、故障率、缓存与限流。连接数包括当前会话。收发取客户端协议字节累计差值。连接池计数仅含共享池已初始化的连接，不含 Reactor 本地快路径。monitor_coverage 表示扩展接口响应数，老节点尽可能回退到已有 Stats |
| Group 和 Server | 复用现有 INFO 统计，包含内存、CPU 核数、命中率、过期、淘汰。集群容量不累加副本。缺少任一主节点容量或无限制时不算整体百分比。lag_bytes 仅计算同源、链路就绪的主从复制偏移差，复制身份不明、全量同步或偏移倒挂时留空。last_io_seconds 是副本距上次收包时间 |
| 命令与错误 | 通过连续计数差计算调用速率和均耗。失败包括代理失败与 Redis 错误。P99 最大值取各代理报告的最大分位数，不能当作集群整体分位数。窗口错误数受延迟采样率影响 |
| slot 与诊断 | 复用流量采样的最近 60 秒内实际窗口，按键计数。key_qps 为每秒键访问，key_bytes_per_second 为每秒可归属字节。只显示有数据的 slot。批次不一致、拓扑变化等情况以 slot_data_stable 标示 |
| 迁移和 HA | slot 迁移队列、执行器和间隔。迁移任务读写速率、待处理数、RDB 进度和积压。HA 切主数以本次 Dashboard 进程观察到的主地址变化计，包含手工变更。恢复时间为两次探测之间的近似值 |

进程身份不明、进程重启、计数回退和采集中断后的首轮不计算增量。两帧相隔超过两个采样周期视为采集中断。跨节点汇总可能只覆盖可用节点，结合 proxies_online、primaries_online 和 groups_with_capacity 解读。

实现见 [存储](../pkg/monitor/store.go)、[查询](../pkg/monitor/query.go)、[采集](../pkg/topom/topom_history.go)、[代理快照](../pkg/proxy/monitor.go) 和 [控制台](../cmd/fe/assets/history.js)。

## 真机验证脚本

等待两个完整的双 Proxy 采样，按原时间核对前期对比、快照、CSV 和 Prometheus 指标。本机 HTTP 接收器只记录两台在线 Proxy 主动发送的节点标识，不访问外部时序数据库。

[联调用例](validation/script_coverage_zh.md)包括 `ops-history`。
