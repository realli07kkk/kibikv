---
title: 压测与容量基线
weight: 205
description: 在隔离环境选择 kibikv-bench 测量项目，区分单入口、全入口和后端瓶颈。
---

> [!WARNING]
> 压测会产生写入，工具预填充阶段默认允许对主库执行 `FLUSHALL`。只使用可丢弃的专用测试集群，先核对实际目标、主库清单和网络隔离。不要把线上地址或生产凭据交给压测工具。

## 准备测量

在仓库根目录构建并列出项目。以下命令不发起数据压测。

```sh
make kibikv-bench
./bin/kibikv-bench --list
./bin/kibikv-bench --list --all
```

1. 按测试拓扑准备 `--cluster` 的集群清单或 `--target` 的隔离目标。先指定 `--only` 限定项目。显式设置 `--allow-flushall=false` 和 `--persistence=keep`。关闭清库仍会有写入。
2. 记录组件版本、数据分布、值大小、读写比例、连接数和 Pipeline。连接总数由 `--workers` 乘 `--conns` 得到。保持多轮测试的键空间、预热、测量时间和样本数可比。
3. 用 `--calibrate` 检查负载生成端的能力。指定独立的 `--output` 文件，保存每轮结果和对应的[监控窗口](/docs/monitoring/history/)。

## 怎么拆解瓶颈

| 比较项目 | 看什么 |
| --- | --- |
| `direct-master` 与 `direct-shards` | 一个主库和多个主库的吞吐，是否集中到单组 |
| `proxy-single` 与 `proxy-multi` | 一个 Proxy 与多个入口的容量差距，连接是否分散 |
| `multikey` | 跨槽请求的子请求数、尾延迟与实际命令构成 |

先核对错误和无效样本原因。`generator_limited` 表示压测端可能先达到上限，`noisy` 表示波动较大，`all_invalid` 无可用样本。退出码 0 不保证达到业务目标。比较版本时再做交替 A/B，保持同一负载和持久化条件。

用实测延迟、错误率和吞吐留出故障接管余量，再规划[扩缩容](../scale/)和[QPS 保护](../proxy-qps/)。
