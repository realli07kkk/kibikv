---
title: 选择参考拓扑与集群核对
weight: 3
description: 从六种场景选起点，检查端口、故障域、slot 和副本，再将实际入口与预期布局逐一比对。
---

先选最接近的一行。下方 JSON 就是源码 `deploy/plans/` 里的清单，复制一份，按现场调整，仍需分别配置、启动组件。示例 IP 仅用于说明位置。所有方案都需要独立的系统账号、目录和可用端口。

| 场景 | 适合验证的任务 | 仍要处理的故障、资源和回退条件 |
| --- | --- | --- |
| [单机演示](#单机演示) | 按[快速开始](/docs/quick-start/cluster/)建两个组，核对 1024 个 slot | 任一主机故障都会中断服务。仅用一次性数据，失败后保留日志、停演练进程 |
| [本机开发](#本机开发) | 双入口、同机副本，调试路由下发和读写分离 | 两份数据、两套连接池共享 CPU 和内存。同机副本不能抵御整机故障 |
| [三机高可用](#三机高可用) | 主库和副本交叉放置、双入口、三成员 etcd 和 Sentinel | 预留单机接管两组流量的容量。验证重连和仲裁，失去多数派时停止变更 |
| [管理面加固](#管理面加固) | 在三机上增加管理 TLS、签名、审计 | 另核对 Console 登录、Proxy、外连证书、审计盘及轮换。保留有效旧凭据以便回退 |
| [外部观测](#外部观测) | 在三机上接入 OTLP、告警和独立探测 | 观测端独立部署，核算序列、磁盘和保留期。断采时保留应用侧证据 |
| [隔离恢复](#隔离恢复) | 用新集群两组空主库回读备份 | 不接生产流量。为文件、还原数据和校验预留空间，部分写入后重新准备空目标 |

## 先审清单，再核对运行现场

示例保留 `schema=1` 和 `product`，供混合版本读取。所有 Admin 升级后，可将版本设为 2，名称字段同时换为 `cluster_name`，值保留原样。不要混用两版字段。这个版本号仅用于 `--cluster-plan`，与共享 Core 节点清单相互独立。

1. 用唯一具体 IP 表示各主机。`failure_domain` 写真正可能一起断电或隔离的域。每台主机上的业务、管理和 peer 端口不得重叠。`slots` 用闭区间，必须无重叠地覆盖 0–1023。主库和副本的实际地址和主库顺序要与清单相符。清单不要带账号、口令和证书。
2. 离线检查自己的清单。另按[组件检查](../preflight/)逐份核对 Core、Proxy 的实际配置与权限，按[元数据保护](/docs/operations/metadata/)核对 etcd。两者各有检查范围。
3. 等待建群、同步和 slot 迁移结束。仅在管理网显式追加同一个 Core 的公告 IP 和端口，按现有管理认证规则运行。命令不会纠偏、重发路由或切换主库。

```sh
./bin/kibikv-admin --cluster-plan=deploy/plans/demo.json
./bin/kibikv-admin --cluster-plan=deploy/plans/demo.json --core=127.0.0.1:18080
```

检查 JSON 中的 `phase`，离线为 `offline`，实际核对为 `online`。在线样本还应有 `sampled_unix`。`passed=true` 且退出码为 0 只表示已检查的项目通过。逐条检查 `findings` 的 warning 和 `manual`。检查失败时退出码为 1。最多展示 128 项，优先保留阻断错误。`omitted` 非零代表还有发现未展示。先处理 error 再重新采样。旧 Core 无完整布局时升级配套工具或人工核对，不能跳过缺失证据。

| 失败位置 | 下一步 |
| --- | --- |
| `plan`、`hosts`、`group`、`slots` | 核对清单格式、端口、组号、角色、真实故障域、slot 边界。清单须在 1 MiB 内，禁止未知字段、重复字段和 null |
| `live.owner`、`live.pending`、`live.journal` | 先查[接管后待核对事项](/docs/operations/recovery/)。采样期间发生变更时等当前操作收敛再复查 |
| `live.proxy`、`live.slots` | 查身份、接流、1024 个 slot 的实际归属及入口路由确认结果。相同的 slot 数量不能证明归属相同 |
| `live.group`、`live.sentinel` | 逐组查加载、复制上游、历史和位点，确认 Sentinel 成员同步。再从各 Sentinel 独立验证仲裁 |
| `live.protection`、`live.metrics`、`live.restore` | 查看所选方案要求的 Core 开关。另实测访问控制、上报到达或隔离目标条件 |

最后通过 Console 核对身份，从应用网络逐入口验证代表键读写与重连。滚动操作一次只动一个入口，保留旧入口和配置，按[同代升级和回退](../upgrade/)逐步验证。主库切换后先查清原因并人工确认新的期望布局。清单保存的是预期，覆盖旧清单会丢失对照。

## 单机演示

适合刚完成快速开始的空集群。两组各有 512 个 slot，若以其他方式分配，请逐段检查。

{{% plan "demo" %}}

## 本机开发

为两个副本配置复制上游，两台 Proxy 分别注册。可先在一台入口试用[读写分离](/docs/operations/read-routing/)，再核对另一台。

{{% plan "development" %}}

## 三机高可用

三个不同故障域各有一个 etcd 和 Sentinel。Core 与 Console 在第一台。按[高可用指南](/docs/operations/ha/)核对实际切换策略、客户端重试和副本状态。每组的两个数据进程都要能承担主库负载。单活动 Core 的恢复仍需单独安排。云上同一可用区的多台机器不代表跨区。

{{% plan "ha" %}}

## 管理面加固

先按[安全配置](/docs/security/)逐段验证。此例及观测例未声明 Sentinel。如叠加使用，应补齐实际成员并验证切换。加固检查只核对 Core 的三个开关。

{{% plan "secure" %}}

## 外部观测

先为 Core 开启指标，再接 Proxy，核对[监控链路](/docs/monitoring/coverage/)和外部接收时间。仅有指标开关无法证明收到了数据。

{{% plan "observed" %}}

## 隔离恢复

以下用于全新的隔离目标。目标组号和 slot 表须与源备份逐个 slot 一致。切换到独立 etcd、集群名、凭据和目录，确认网络隔离，再做[恢复前检查](/docs/operations/backup/)。有 Sentinel 或主库不与 Core 同机同 PID 空间时，不适用[原地闪回](/docs/operations/pitr/)。

{{% plan "restore" %}}
