---
title: 快速体验控制台
weight: 10
description: 使用内置 Mock 数据浏览拓扑和趋势，不连接真实 Core。
---

## 启动演示

在 [KibiKV 源码](https://github.com/realli07kkk/kibikv)根目录执行。只需 Python 3 和本地空闲端口 `8765`。

```sh
python3 -m http.server 8765 --bind 127.0.0.1 --directory cmd/console/assets
```

打开[本地演示](http://127.0.0.1:8765/?mock=1#/kibikv-demo/overview)。保留地址中的 `?mock=1`，确认当前集群为 `kibikv-demo`。这个静态服务只用于本地预览。

## 选择可重复的演练场景

点击顶栏「Mock 演练」。切换时页面会重新载入当前集群，清空模拟操作。下列链接对应上面的本地预览端口，换端口后也能从顶栏选择。同一场景刷新后重新初始化，图表时间和部分读数会随页面前进。操作只用于认识界面，不能当作真实故障验证。

![顶栏 Mock 演练入口，选中采样缺口场景]({{% image-url "console-walkthrough.png" %}})

| 场景 | 建议核对 | 练习结束的判断条件 |
| --- | --- | --- |
| [健康基线](http://127.0.0.1:8765/?mock=1&scenario=healthy#/kibikv-demo/overview/monitor) | 登记数、有效采集数和分片 | 能找到 4 个入口、6 个 Server 和全部 1024 个 slot |
| [单个 slot 热点](http://127.0.0.1:8765/?mock=1&scenario=hotspot#/kibikv-demo/diagnostics/traffic) | [热点与流量](/docs/monitoring/traffic/)的 slot 热力图和热键 | 找到 slot 34，对照输入与读取次数 |
| [副本积压](http://127.0.0.1:8765/?mock=1&scenario=lag#/kibikv-demo/diagnostics/report) | 报告中的复制风险 | 解释为何 Group 2 链路在线却有 64 MiB 积压 |
| [主库视图冲突](http://127.0.0.1:8765/?mock=1&scenario=failover#/kibikv-demo/groups) | Group 1 的 HA 状态与实际地址 | 识别冲突，能说明为什么先暂停重新同步 |
| [入口失联](http://127.0.0.1:8765/?mock=1&scenario=proxy-down#/kibikv-demo/proxies) | 第一台 Proxy 和剩余入口 | 能区分管理链路失联与业务连接失败 |
| [slot 迁移积压](http://127.0.0.1:8765/?mock=1&scenario=rebalance#/kibikv-demo/slots) | 执行控制与 slot 状态 | 找到 8 个迁移中、12 个等待中的动作 |
| [备份过期](http://127.0.0.1:8765/?mock=1&scenario=backup-stale#/kibikv-demo/analysis/backup) | 备份归档中的候选与时效 | 识别文件齐全但已过期，知道校验旧文件不会生成新快照 |
| [迁移差异](http://127.0.0.1:8765/?mock=1&scenario=migration-diff#/kibikv-demo/migration) | 打开「用户集群 SCAN 迁出 → 查看校验结果」 | 找出缺键和 TTL 差异，说明切流仍需哪些确认 |
| [采样缺口](http://127.0.0.1:8765/?mock=1&scenario=partial#/kibikv-demo/overview/monitor) | 监控链路和健康报告 | 识别未覆盖节点，尝试[导出脱敏诊断包](/docs/monitoring/health/) |

点「恢复综合示例」回到默认数据。正式操作前重新核对地址、登录身份和集群名。不要把演练期间的检查单当作正式环境的操作证据。

## 看懂一次流量变化

1. 在集群总览查看代理和服务器数量，进入「历史监控」选择两台 Proxy，对比同一时间段的请求量。
2. 打开「Proxy 实例」，区分客户端地址与管理地址。到「slot 分片」查看每个组负责的 slot。
3. 打开[部分指标缺失的演示](http://127.0.0.1:8765/?mock=1&scenario=partial#/kibikv-demo/overview)，对照完整数据。缺测时不能把空白图表当作零流量。

![演示环境中的历史监控与两台代理的趋势对比]({{% image-url "console-overview.png" %}})

图中数值只用于演示。刷新页面会重置模拟数据，在终端按 `Ctrl+C` 关闭服务。要让客户端实际写入数据，请继续[搭建本地集群](/docs/quick-start/cluster/)。
