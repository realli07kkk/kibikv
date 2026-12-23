---
title: 压测与容量基线
weight: 205
description: 先核对 slot 表、主库、Proxy 和账号，再用 kibikv-bench 区分单入口、多入口、读路由和后端瓶颈。
---

> [!WARNING]
> 只使用可丢弃的隔离测试集群。预填充默认允许对目标主库执行 `FLUSHALL`，会清除**所有 DB**，即使指定了 `--db`。下列测量示例都显式关闭清库，仍会写入测试键。不要使用线上地址或生产凭据。

## 先核对集群

在仓库根目录构建，查看默认 5 项和全部 11 项。把 `cluster.json` 放在当前目录，使用 `--preflight` 进行只读预检，不清库、不改配置、不发压测负载。

```sh
make kibikv-bench
./bin/kibikv-bench --list
./bin/kibikv-bench --list --all
./bin/kibikv-bench --cluster cluster.json --preflight --output preflight.json
```

可以使用验证集群的清单。手工部署时，下面的示例从一台压测机访问控制面和两台数据机。把产品名和内网地址替换为本轮实际值。每组列出主库和可升主的副本，两个 Proxy 分别列出业务与管理地址。只应填写压测机能直连的地址。

```json
{
  "status": "ready",
  "product": "bench-demo",
  "dashboard": {"addr": "10.0.0.1:18080"},
  "groups": [
    {"gid": 1, "servers": [
      {"addr": "10.0.0.2:6379", "role": "master"},
      {"addr": "10.0.0.3:6380", "role": "replica"}
    ]},
    {"gid": 2, "servers": [
      {"addr": "10.0.0.3:6379", "role": "master"},
      {"addr": "10.0.0.2:6380", "role": "replica"}
    ]}
  ],
  "proxies": [
    {"addr": "10.0.0.2:19000", "admin_addr": "10.0.0.2:11080"},
    {"addr": "10.0.0.3:19000", "admin_addr": "10.0.0.3:11080"}
  ]
}
```

查看 `preflight.json` 的 `cases[0].data.topology` 和 `snapshot`。核对各组主库、slot 数、候选读副本和各入口的进程与策略版本。所有组的 slot 数应合计 1024。已迁空的组不参与清库、预填充或直连测量。预检不尝试写命令，也不能证明有写权限。

- 配置了 Dashboard 时，按实时 slot 表选择清单同组内的主库。查询失败、地址不符、切主、维护、slot 迁移、待补发或指定入口路由不一致都会中止。等集群稳定并更新清单后再预检。不要用 Cluster 客户端看到的 16384 个 slot 代替真实 slot 表。
- 提供 `admin_addr` 才能核对该入口实际生效的路由和计数。若只能访问业务端口，使用下方的单入口方式。压测工具不生成控制台分权签名，受保护的 Dashboard 拒绝请求时不要关闭鉴权。

## 认证与 TLS

通过运行环境注入 `KIBIKV_BENCH_PASSWORD` 和 `KIBIKV_BENCH_BACKEND_PASSWORD`。业务账号用 `--user`，后端身份用 `--backend-user`。单密码认证省略对应用户名。两项后端凭据都没指定时沿用业务凭据，后端无需认证时可显式给出 `--backend-password=`。命令行密码会被进程列表看到。

- 业务账号需允许 `PING` 和被测命令，预填充还要允许 `SET`。后端账号需允许 `INFO`，预填充校验使用 `DBSIZE`、`SLOTSINFO`、`EXISTS`，可用 `SCAN` 时抽样。非零 DB 要考虑 `SELECT` 权限。[固定 DB 账号](../acl/)的 `--db` 必须与绑定值一致。
- 业务端用 `--tls-ca-file`，后端用 `--backend-tls-ca-file`，彼此独立。值为 CA 文件路径或 `system`。双向认证另配同前缀的 `tls-cert-file` 和 `tls-key-file`。管理端沿用[管理客户端的 TLS 环境变量](/docs/security/tls/)。请在预检和正式压测中使用同一组连接选项。

## 建立基线

先用较小键空间验证入口。下例在独立测试库写入 8192 个键，每个阶段采集 3 次，每次共发 8000 条命令。正式比较时增大键空间、延长预热和采样，并保持负载参数一致。

```sh
./bin/kibikv-bench --cluster cluster.json \
  --only direct-shards,proxy-single,proxy-multi --shards-mode parallel \
  --allow-flushall=false --persistence=keep --keyspace 8192 \
  --workers 2 --conns 2 --pipeline 16 --ops get,set,mixed --rw-ratio 9:1 \
  --warmup 1 --requests 8000 --samples 3 --output baseline.json
```

只测已有数据的单个 Proxy 时可跳过预填充。请把示例地址、键前缀和数量替换为已准备好的数据集。只有业务地址时无法核对真实分片，报告中的模拟分片不能证明后端流量分布。

```sh
./bin/kibikv-bench --target 127.0.0.1:19000 --only proxy-single \
  --skip-prepopulate --allow-flushall=false --ops get \
  --key-prefix cb: --keyspace 8192 --output entry.json
```

`--workers × --conns` 是总连接数，并行时至少覆盖每个目标一次。多组直连现在只使用各组所拥有 slot 的键，顺序模式也遵守此约束。旧版在各主库重复整套键或跨组误投的结果不能直接比较，升级后用同一工具重测两侧。

## 怎么拆解瓶颈

先看退出码和每个样本的 `valid`、`invalid_reasons`、`server_errors`、`read_misses`。退出码 1 表示执行或恢复失败，2 表示阻塞、跳过、有效样本不足或参数有误。跳过预填充允许空读，未命中多时先检查数据、DB 和副本同步。

| 比较项目 | 核对依据 |
| --- | --- |
| `direct-master` 与 `direct-shards` | 从单主库到多个主库的变化。顺序模式的各组中位数之和不能当作同时可承受的吞吐 |
| `proxy-single` 与 `proxy-multi` | 样本的 `per_target` 显示每个实际入口的连接数、成功数、错误数和吞吐 |
| [读写分离](../read-routing/) | 已发布读策略且可访问管理面时，`proxy_deltas` 下每个地址的 `read_routing` 给出主库、副本、回主、降权和拒绝增量。未采集字段不代表零 |
| `multikey` | `avg_unique_slots_per_batch` 和 `avg_unique_shards_per_batch` 分别显示每条命令覆盖的 slot 数和组数。分开比较命令吞吐和键吞吐 |
| `soak` | 在 `soak.intervals[].proxies` 按业务地址对比每个入口的内存、会话和 goroutine 趋势。每个窗口结束后已断开压测连接，`sessions.alive` 不能代表峰值。旧版资源汇总字段仍只描述第一个入口 |

入口计数涵盖同一时间内的其他客户端，多键命令也可能拆分。策略或进程在采样中变更时重测。已有 ACL 用户、角色或 QPS 限额时，相应开关场景会保留原配置并标记 `blocked`。要测已有策略，请选核心测量项。

热键和镜像场景需要在本机改配置、重启 Proxy。请保留建群脚本生成的完整清单，尤其是与连接文件分开指定的 etcd 地址。如果清单启用了在线注册，重启后还会核对注册结果。遇到注册超时，先检查 [Proxy 注册与客户端发现](../discovery/)，确认原配置和在线节点都已恢复再重测。

用 `--calibrate` 检查负载生成能力。`generator_limited` 表示压测端可能先达到上限，`noisy` 表示波动较大，`all_invalid` 表示全部作废，`insufficient_samples` 表示重试后仍未达到指定的有效样本数。遇到 `aborted` 时先检查事件、拓扑和策略变化，再重测。保存每轮结果和[监控窗口](/docs/monitoring/history/)。结合尾延迟、错误率和故障接管余量，再规划[扩缩容](../scale/)和 [QPS 保护](../proxy-qps/)。
