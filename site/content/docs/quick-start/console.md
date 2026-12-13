---
title: 快速体验控制台
weight: 10
description: 使用内置 Mock 数据浏览拓扑和趋势，不连接真实 Dashboard。
---

## 启动演示

在 [KibiKV 源码](https://github.com/realli07kkk/kibikv)根目录执行。只需 Python 3 和本地空闲端口 `8765`。

```sh
python3 -m http.server 8765 --bind 127.0.0.1 --directory cmd/fe/assets
```

打开[本地演示](http://127.0.0.1:8765/?mock=1#/kibikv-demo/overview)。保留地址中的 `?mock=1`，确认当前产品为 `kibikv-demo`。这个静态服务只用于本地预览。

## 看懂一次流量变化

1. 在集群总览查看代理和服务器数量，进入「历史监控」选择两台 Proxy，对比同一时间段的请求量。
2. 打开「Proxy 实例」，区分客户端地址与管理地址。到「Slots 分片」查看每个组负责的槽。
3. 打开[部分指标缺失的演示](http://127.0.0.1:8765/?mock=1&scenario=partial#/kibikv-demo/overview)，对照完整数据。缺测时不能把空白图表当作零流量。

![演示环境中的历史监控与两台代理的趋势对比]({{% image-url "console-overview.png" %}})

图中数值只用于演示。刷新页面会重置模拟数据，在终端按 `Ctrl+C` 关闭服务。要让客户端实际写入数据，请继续[搭建本地集群](/docs/quick-start/cluster/)。
