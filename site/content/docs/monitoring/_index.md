---
title: 监控与诊断
no_list: true
weight: 80
description: 从业务延迟异常出发，检查节点覆盖、采样窗口、慢请求与历史趋势。
---

## 按症状选择工具

| 现象 | 操作 |
| --- | --- |
| 部分数据消失或通知未到 | [监控链路与缺测](coverage/) · [故障排查](/docs/troubleshooting/) |
| 发现实例异常，影响范围未知 | [健康诊断报告](health/) · [告警规则与通知](alerts/) |
| P99 升高、某条命令变慢 | [请求延迟](latency/) · [条件追踪](trace/) · [Server 慢日志与大请求](server-logs/) |
| 单组带宽高、大键或热键集中 | [热点与流量](traffic/) · [限时热键缓存](/docs/operations/hot-key-cache/) · [RDB 分析](/docs/operations/rdb/) |
| 短连接、积压或频繁断开 | [客户端会话](sessions/) · [连接保护](/docs/operations/connection-limit/) |
| Dashboard 停机、入口缺测或宿主机异常 | [独立业务探测与外部告警](availability/) · [恢复时间核对](/docs/operations/resilience/) |
| 从 Grafana 总览定位异常，核对标签与统计范围 | [Grafana 看板图解](grafana/) · [OpenTelemetry 指标字典](metrics/) |
| 复盘异常窗口，接入 OpenTelemetry 或 Prometheus | [历史趋势、快照与指标导出](history/) · [变更和访问审计](/docs/security/audit/) |

## 先确定影响范围

「集群总览 → 实时概览」显示当前会话看到的 QPS 和资源状态。核对最后刷新时间。刷新失败时页面会保留上一次成功的数据，先恢复采集再判断当前负载。

在「运维工具 → 在线诊断 → 健康诊断报告」生成报告。先核对 Proxy 覆盖率、样本时间、未分配 slot 和主副本状态。缺失或过期样本应记为未知。对照同一时段的业务错误率，区分单个 Group、单台代理与全产品的异常。

对比多个节点时先检查采样窗口和口径。延迟统计从 Proxy 收到完整命令开始，按[慢请求采样](latency/)分阶段排查。

## 留下历史趋势

「集群总览 → 历史监控」使用 Dashboard 本地快照。即时图表来自当前浏览器会话。需要历史时在独立的 Dashboard 配置中设置，例如使用专用持久卷。

```toml
history_enabled = true
history_directory = "/var/lib/kibikv/history"
```

确认进程对目录有读写权限，安排在无迁移任务时重启。等待采集后检查最新时间、缺测与磁盘状态。保留期和空间上限都会影响最早可见时间。切换 Dashboard 主机时需要另行迁移该目录或使用外部监控。
