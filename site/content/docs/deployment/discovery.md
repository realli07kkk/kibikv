---
title: Console 集群发现与管理入口
weight: 20
description: 选择静态清单或 etcd 发现，核对控制台的集群列表与访问权限。
---

Console 连接 Core 管理端口。先核对活动 Core 的集群名、监听与通告地址。下面仅展示本机回环监听，真实部署时还需配置[管理登录](/docs/security/)和[TLS](/docs/security/tls/)。

## 方式一，使用静态清单

适合不希望 Console 直接访问 etcd 的环境。在有授权的管理机生成清单，检查每个集群和地址后把文件安全分发到 Console。以下示例在一个新的私有目录准备文件。

```sh
./bin/kibikv-admin --etcd-config=/etc/kibikv/etcd.toml --core-list > cores.json
./bin/kibikv-console --listen=127.0.0.1:9090 --core-list=cores.json
```

新清单每条记录包含 `name` 和 `core`。Console 也接受旧的 `dashboard` 地址字段。两个字段指向不同地址时加载失败。给尚未升级的 FE 生成清单时，使用 `kibikv-admin --dashboard-list` 和相同的 etcd 连接参数。

控制集群范围，避免使用过期地址。Core 迁移后重新生成、核对并更新清单，确认 Console 已加载新地址。

## 方式二，通过 etcd 发现

给 Console 提供独立的只读发现身份。清单与发现参数互斥，使用实际连接文件启动。

```sh
./bin/kibikv-console --listen=127.0.0.1:9090 --etcd-config=/etc/kibikv/etcd.toml
```

## 集群消失或状态过期

1. 排除 `mock=1`，确认登录用户拥有该集群的授权。核对 Console 进程实际加载的清单或连接文件。
2. 用 `--core-list` 比较当前持有者，按[持久锁检查](/docs/operations/metadata/)核实进程是否活动。列表中存在地址不能证明管理端可用。
3. 从 Console 所在网络检查 Core 地址可达性、证书、签名和时钟。恢复后刷新集群，核对[控制台](/docs/console/)中的组、slot 和代理。
