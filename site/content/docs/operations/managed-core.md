---
title: 用一个 Core 管理多个集群
linkTitle: 共享 Core
description: 配置共享监听、集群身份和资源清单，分发管理密钥，验证集群隔离并安全交回单机。
weight: 271
---

一套 Core 可以同时管理订单和支付等独立数据集群。每个集群可以有自己的 Group 1、slot 0 和同名 ACL 用户。管理入口使用相同的地址，调用时必须指定集群路径。

**当前阶段使用持久锁。** 整个进程退出时所有集群都失去这套管理入口。没有自动接管。需要 Sentinel、HA 自动切主、备份、PITR、RDB 分析、外部迁移任务或 Proxy 滚动发布的集群，先保留单机模式。现有部署不加 `--clusters` 时沿用原配置。

## 1. 准备两个集群

1. 在管理网部署同版本的 Core、Admin、Proxy 和 Console。准备[etcd 连接文件](/docs/deployment/)和[Console 登录目录](/docs/security/)。共享实例需要管理自己的 `/codis3/<名称>/` 及 `/kibikv/control/v1/` 下的集群、资源和别名记录。只授权受信任的管理进程。不要把 etcd 写权限发给 Console 用户。
2. 为每个逻辑集群分配唯一的小写 UUID 和正整数 `generation`。保存清单、根密钥和授权记录。名称要与原有 `product_name` 一致。改名字、替换根密钥或增大代次都不能直接接手现有记录。
3. 每个集群独立准备一个 TOML。新环境可以只写下列字段。示例在同一台机器上演练，实际部署请使用私有路径和独立的强凭据。两个集群共用 Console 时使用同一 `gateway.key`，每个集群的服务密钥另外派生。

```toml
product_name = "orders"
product_auth = "replace-with-orders-credential"
console_gateway_key_file = "/etc/kibikv/console/gateway.key"
```

支付集群把名称改成 `payments`，使用另一份业务凭据。清单中的 `config` 指向对应 TOML。认证为默认用户时确保 Proxy、Server 与本集群凭据相符。若单独配置后端服务账号，按现有后端认证配置填写。旧任务、历史和审计文件不会自动导入。

## 2. 配置共享节点

把清单保存为 `/etc/kibikv/node.json`。以下是两套空拓扑。使用绝对路径，`state_dir` 应为专用私有目录，权限 0700。文件按 ID、代次及类型分开存放。用自己的 UUID 替换示例值。

```json
{
  "admin_addr": "127.0.0.1:18080",
  "state_dir": "/var/lib/kibikv/managed",
  "clusters": [
    {
      "name": "orders",
      "cluster_id": "4d6303e4-6ab5-48bc-9dea-487d3da62571",
      "generation": 1,
      "mode": "ManagedPersistent",
      "config": "/etc/kibikv/orders.toml",
      "resources": []
    },
    {
      "name": "payments",
      "cluster_id": "41ea7171-21fd-433d-ba04-e36326535193",
      "generation": 1,
      "mode": "ManagedPersistent",
      "config": "/etc/kibikv/payments.toml",
      "resources": []
    }
  ]
}
```

- 跨主机时将监听改为管理网地址，必要时用 `host_admin` 指定可达的通告地址。入口的 `tls_cert_file`、`tls_key_file` 和可选 `tls_client_ca_file` 放在 JSON 根对象。各 TOML 的监听 TLS 字段留空。详见 [TLS](/docs/security/tls/)。
- 集群可选 `etcd_config` 指定各自的凭据与证书。所有连接必须指向同一 etcd 集群。每个集群到 Proxy 管理端的信任配置分别写入 `proxy_tls_ca_file`、`proxy_tls_cert_file`、`proxy_tls_key_file`。Server 外连 TLS 使用该集群 TOML 的 `backend_tls_*`。不要依赖单机的 Proxy TLS 环境变量。
- 要加入资源，先将可信安装清单中对应的条目写入各自的 `resources`。先启动 Server 和未对外放流的 Proxy，通过 `INFO server` 核对 Server 的 `run_id`，通过 Proxy 管理端的 `model` 核对 `token`、`start_time`、`admin_addr` 和 `proxy_addr`。同一台实例的稳定 ID 跨进程重启保持不变。以下字段必须换成现场值。

```json
[
  {"kind":"server","resource_id":"orders-db-01","address":"127.0.0.1:6379","boot_id":"actual-run-id","aliases":["db-a.example:6379"]},
  {"kind":"proxy","resource_id":"orders-entry-01","address":"127.0.0.1:11080","boot_id":"actual-start-time","token":"actual-token","aliases":["127.0.0.1:19000"]}
]
```

Proxy 的管理地址写进 `address`，业务地址必须列入 `aliases`。补全 DNS、IP 等所有等价入口，每个资源最多 16 个别名。清单只允许后续纳管，还需执行加入操作。兼容单机与其他 etcd 环境不参与共享资源仲裁，务必隔离其网络和凭据。

## 3. 签发服务密钥并连接

将以下内容保存为 `/etc/kibikv/issue-orders.json`。每个集群单独执行一次，输出目录必须尚不存在。

```json
{"action":"issue-keys","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1,"output_dir":"/etc/kibikv/orders-keys"}
```

```sh
./bin/kibikv-core --clusters=/etc/kibikv/node.json --cluster-op=/etc/kibikv/issue-orders.json
./bin/kibikv-core --clusters=/etc/kibikv/node.json --etcd-config=/etc/kibikv/etcd.toml
```

分别给 Admin 和 Proxy 分发本集群的 `codis-admin.key` 和 `codis-proxy.key`，权限 0600。各进程设置自己的 `KIBIKV_CORE_KEY_FILE`。在另一个终端核对订单集群。

```sh
export KIBIKV_CORE_KEY_FILE=/etc/kibikv/orders-keys/codis-admin.key
CORE=127.0.0.1:18080/clusters/orders
./bin/kibikv-admin --core="$CORE" model
./bin/kibikv-admin --core="$CORE" --list-group
```

核对 `cluster_id`、`generation`、`product_name`。使用同一把密钥访问 `/clusters/payments` 应失败。第一次给新集群建组，并且清单与现场已核对一致时，才执行下列写操作。

```sh
./bin/kibikv-admin --core="$CORE" --create-group --gid=1
./bin/kibikv-admin --core="$CORE" --group-add --gid=1 --addr=127.0.0.1:6379
./bin/kibikv-admin --core="$CORE" --create-proxy --addr=127.0.0.1:11080
```

Proxy 可以使用同样的 `--core=主机:端口/clusters/名称` 或从 etcd 发现带路径的地址。Console 启用登录，使用 etcd 发现，或用同版本 Admin 导出的 `--core-list`。静态列表必须包含带路径的 `core`、`name`、`cluster_id` 和 `generation`。集群停用或换代后同步刷新静态列表。

在「管理账号与授权」中选择共享集群名称，或手工填写 `cluster:4d6303e4-6ab5-48bc-9dea-487d3da62571` 并选择角色。即使初始管理员也需显式授权。旧名称和 `*` 不授予共享集群访问权。用新会话核对列表及允许和拒绝的操作。避免把集群管理员设成可编辑全体账号的全局管理员。

## 4. 停止、核对和恢复单个集群

用本集群的 Admin 执行 `--core="$CORE" --shutdown` 只停止该集群。其他集群应仍可查询和变更。向共享进程发送 `SIGHUP` 将尝试启动清单里**全部已停止和失败的实例**。正在运行的集群保持原配置。改动监听、根目录或集群集合需安排整个节点重启。

创建独立的 `op.json`，按目标集群填写身份。查询命令不会启动管理入口。

```json
{"action":"status","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1}
```

```sh
./bin/kibikv-core --clusters=/etc/kibikv/node.json --etcd-config=/etc/kibikv/etcd.toml --cluster-op=op.json
```

核对 `mode`、`state`、目录 `revision`、`lock_revision` 和 `bindings`。Active 只代表可以托管。是否在线还要看签名访问与[共享集群在线状态](/docs/monitoring/grafana/#09-控制面与-etcd)。监控缺测还需检查进程。

| 现象 | 操作 |
| --- | --- |
| 单个集群返回 503 | 检查该集群的 TOML、凭据、资源启动身份和目录。修复后再发 SIGHUP。全部集群启动失败时需重新启动节点 |
| 仍有持久锁 | 先隔离旧进程及自动拉起，逐集群按[元数据与锁恢复](../metadata/)核对持有者和创建版本。删除孤锁不会撤销共享管理身份 |
| 已移除成员仍不可加入别的集群 | 检查是否仍为 Releasing 或 Reserved。先确认旧入口、在途任务、复制和凭据已隔离，核对拓扑确实不再使用该成员，再停该集群并显式释放 |
| Server 或 Proxy 重启后身份不符 | 核对同一安装实例及原地址和 token，先隔离旧实例并停该集群，修改清单的 `boot_id`，执行 `refresh-boot` 后重新启动。核对 Proxy 已重新初始化，必要时执行 `--reinit-proxy` |
| 操作超时或版本冲突 | 重新执行 status 并核对现场。确认前不重放写操作，不删除归属、目录或别名 |

## 5. 升级、交回单机与资源交接

迁入前备份 etcd 和原工作目录，记录拓扑、身份、权限及凭据。停用旧 HA、Sentinel 监控、迁移、提升和恢复任务，清空在途操作。停止原 Core、隔离旧二进制并撤销旧写权限。用原名称和完整清单启动共享 Core。若卡在 Pending，核对被拒绝的成员、历史操作或冲突的资源，同身份修复后重试。旧队列和历史须留在原目录。

以下动作要求已经停机并核实隔离。在 status 示例上更改 `action`，增加 `isolation_confirmed` 为 `true`，并填入实际 `expected_revision`。该确认由运维负责，程序不会替你断开网络或关机。

| 动作 | 预期版本 | 执行后核对 |
| --- | --- | --- |
| `release` | 绑定项 revision，另填 `kind` 和 `resource_id` | 保留原资源清单直到执行成功。原绑定已消失后再从清单移除 |
| `refresh-boot` | 绑定项 revision，另填 `kind` 和 `resource_id` | 新启动身份与现场一致，其他安装信息不变 |
| `handoff-legacy` | 目录 revision | 只有消除未决绑定后才能进入 LegacySingle / Transferred。若停在 Draining，复核并处置未决绑定，再按新版本重试 |
| `reenroll` | 目录 revision | 从 Transferred 或 Draining 返回 Pending。再次核验完整清单后才可恢复共享管理 |

交回单机前先停止共享实例，避免任何自动拉起。交接完成后使用支持管理标记的新版单机 Core，恢复对应的单机凭据、地址和经核对的权限。复核旧本地任务是否安全，必要时指定空工作目录。已绑定资源保留共享排他记录，交回单机后禁止将其直接分配给其他集群。不要直接回滚到忽略管理标记的旧程序。
