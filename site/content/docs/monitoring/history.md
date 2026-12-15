---
title: 历史趋势、快照与指标导出
weight: 60
description: 比较变更前后的代理和存储组，导出 CSV，配置 Prometheus 抓取或 Proxy 指标上报。
---

## 对比变更前后

先按[监控与诊断](/docs/monitoring/)启用 Dashboard 历史采集。进入「集群总览 → 历史监控」，选择同一组资源、指标和时段。可比较上一时段、前一天或前一周。按峰值排名找出偏离最大的 Proxy 或 Group。

在异常时间点点击「查看快照」，检查实际采集时刻、事件、可用节点数和诊断快照。指定时间会取该时间或之前最近一帧。代理诊断未开启时不会补出过去的慢请求。进程重启、计数回退、采集不连续时首个速率点可能为空。

选择「导出 CSV」保留查询结果。导出时间使用 UTC，比较曲线保留各自原时间。跨时区排障时标出本地时间与 UTC 的对应关系。

## 选择指标接入方式

| 需求 | 配置或接口 | 验证 |
| --- | --- | --- |
| Prometheus 抓取产品指标 | Dashboard 管理接口 `GET /api/topom/monitor/metrics/{xauth}` | 查找 `codis_` 前缀以及 `product`、`scope`、`resource` 标签 |
| 读取一张快照 | `GET /api/topom/monitor/snapshot/{xauth}?at=时间戳` | 时间使用 Unix 秒，核对返回值、事件及诊断信息 |
| 查询趋势 | `GET /api/topom/monitor/history/{xauth}` | 核对时间范围，按需增加 `format=csv` |
| 让各 Proxy 主动上报 | 按接收端配置 `metrics_report_server`、`metrics_report_influxdb_server` 或 `metrics_report_statsd_server` | 分别检查 JSON、InfluxDB 或 StatsD 接收端的最新时间和节点标识 |

Prometheus 读取最近一帧。历史和告警均未启用，或尚未采到数据时，接口返回 503。只开[告警](../alerts/)也能提供最近指标，长期回看仍需历史存储。

管理接口需要鉴权。开启管理分权后核实调用身份和签名，保护采集配置及访问日志。Proxy 主动上报使用各自的启动配置和周期，变更后按节点重启、核对接收端，避免把完整运行概览发往未授权地址。

## 对照入口积压与切主

查看每台 Proxy 的 `pipeline_pending_bytes`、`pipeline_peak_bytes` 及 `acl_backend_connections`，结合[连接预算](../../operations/proxy-tuning/)定位总额拒绝与慢读断连。`master_pending_groups` 记录尚待核对的组数，`master_oldest_pending_seconds` 表示最久等待秒数。持续不为零时按[接管核对](../../operations/recovery/)查组号和冲突地址。

`exec_invalidated_per_second` 上升时查绑定槽、身份和命令策略的变化。`exec_unknown_per_second` 表示已发送 EXEC 后无法确认结果，先查业务数据。`wait_lost_per_second` 表示写入确认失去原连接或依赖，`wait_reply_error_per_second` 表示后端拒绝或回包无效。WAIT 正常返回较小的确认数仍要由应用处理。旧节点可能没有这些指标，不能按零处理。

## 观察 Valkey 节点

选择 Server 资源。先核对 `io_threads_active` 和线程处理速率，再判断是否值得增加线程。脚本频繁淘汰时一起看 `evicted_scripts`、`script_evictions_per_second` 和脚本缓存占用。优先连接拒绝持续增加时核对网段和连接预留。

主从都启用复制压缩且有流量时，可以从主节点查看 `repl_compression_saved_percent`，按所有压缩链路的原始字节数加权。负数表示本次累计压缩后更大，空值表示缺少足够数据。修改 `repl-compression` 会重新协商链路，变更前后分段比较。
