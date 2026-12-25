---
title: 安装部署
weight: 30
description: 从源码构建组件，将本地试用配置换成可以独立维护的部署配置。
---

准备从单机走向多机时，先按[六种参考拓扑和集群核对](plans/)选环境、核对故障域和验证范围。

## 从干净的源码目录构建

准备 Git、Make、Go、C 与支持 C++17 的编译器、autoconf、automake、libtool 和 Python 3。根模块声明 Go 1.26.1，工具链选择 Go 1.27.5。外部 etcd 3.7.x 需另行部署。

```sh
git clone https://github.com/realli07kkk/kibikv.git
cd kibikv
go version
make
./bin/kibikv-server --version
./bin/kibikv-proxy --version
./bin/kibikv-core --help
```

已有源码时从 `go version` 开始。检查 Server 输出包含 `v=9.2.2`。`bin/` 下包含服务进程、`valkey-cli`、控制台资源和许可文件。只体验本地环境可直接[搭建双组集群](/docs/quick-start/cluster/)。

> [!WARNING]
> 构建会刷新 `config/` 下的示例。请在检出目录外保存实际部署配置、密钥和数据。升级时先备份，保留原集群名称和工作目录。

## 规划服务地址

| 访问方 | 应能到达 | 检查方法 |
| --- | --- | --- |
| 应用 | 一个或多个 Proxy 的业务端口 | 用业务账号读写隔离测试键 |
| Proxy | 所有持有 slot 的 Group 的 Server、上线使用的 Core | 检查「Proxy 实例」与实际 slot 表 |
| Core | 外部 etcd、所有 Server、各 Proxy 管理端 | 检查集群锁、节点采样和配置下发结果 |
| 浏览器与 Console | 浏览器访问 Console，Console 访问 Core，动态发现时还需访问 etcd | 登录并确认可见集群 |
| 迁移进程 | 源和目标的实际数据节点 | 在控制台运行只读预检 |

单节点模式下，每个数据集群只运行一个 Core 管理实例。多节点模式下，[一套 Core 可以管理多个集群](/docs/operations/managed-core/)，每个集群同一时刻最多有一个 Master。为每个 Server 设置独立的数据目录、监听地址与进程文件。跨主机时把演练中的回环地址替换成对应组件可达的私网地址，避免将管理端口暴露给业务客户端。

在替换配置或停止旧进程前，先用服务账号执行[部署前离线检查](preflight/)。预发和生产档会拒绝未限定的管理地址、缺失的认证和 TLS 配置。通过后再核对实际连通性。

## 连接外部 etcd

新建集群时，在部署主机保存独立的连接文件。下例域名和证书路径需要替换。相对证书路径以连接文件所在目录为基准。

```toml
endpoints = ["https://etcd-a:2379", "https://etcd-b:2379", "https://etcd-c:2379"]
ca_file = "tls/ca.pem"
cert_file = "tls/client.pem"
key_file = "tls/client-key.pem"
```

```sh
./bin/kibikv-admin --etcd-config=/etc/kibikv/etcd.toml \
  --etcd-preflight --product=orders-test
```

确认连接的是预期集群。新集群的 `namespace_keys` 应为 0。已有数据时停止初始化并查明归属。为各角色分别准备凭据，Core 使用 `--etcd-config`，Proxy 可以通过 `--core` 上线，Console 可选静态清单以缩小发现权限。

## CPU 与内存配额

受 CPU 配额限制的环境可在 Core、Proxy 和 Console 的启动参数中使用 `--ncpu=auto`。Proxy 另可选择 `proxy_memory_mode = "runtime"`。先核对运行时环境和[连接、积压与内存预算](/docs/operations/proxy-tuning/)，预留系统及其他进程的容量。

## 开放流量前

1. 按[安全管理](/docs/security/)配置管理登录、业务认证和 TLS，测试成功与拒绝两条路径。
2. 为每组准备副本，确认上游、复制状态和故障转移策略。演练中的单成员 etcd 和单节点组没有冗余。
3. 核对全部 slot 的归属和 Proxy 在线状态，按[监控与诊断](/docs/monitoring/)建立基线。
4. 分别备份 etcd 元数据、业务数据和 Core 本地文件，在隔离环境演练恢复。分组备份的采集时间可能不同。

部署多个集群时选择[Console 发现方式](discovery/)。存储节点上线前先核对[Server 准入条件](/docs/operations/server/)。已有集群变更版本时参阅[升级与回退](upgrade/)。
