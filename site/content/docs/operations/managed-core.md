---
title: 用一套 Core 管理多个集群
linkTitle: 共享 Core
description: 登记集群与资源，配置多节点选主、原生多地址接入和接管演练，核对权限与回退步骤。
weight: 271
---

一套 Core 可以同时管理订单和支付等独立数据集群。每个集群可以有自己的 Group 1、slot 0 和同名 ACL 用户。管理入口使用相同的地址，调用时必须指定集群路径。

**前五节介绍持久模式**，进程退出后需要人工接管。需要多节点自动接管管理入口时，先完成登记，再看[多节点演练](#6-多节点-core-演练)。需要 Sentinel、HA 自动切主、备份、PITR、RDB 分析、外部迁移任务或 Proxy 滚动发布的集群，先保留单机模式。现有部署不加 `--clusters` 时沿用原配置。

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

## 6. 多节点 Core 演练

使用同一份集群清单启动多个候选节点。每台都能接收请求，每个集群只允许一台主管。Core 故障时只接管失去管理主的集群。停用独立的 `kibikv-ha`、自动拉起和 Sentinel，回收旧 HA 服务密钥。可按集群开启[内置观察](#内置观察)。后端主库故障时保持受限，需人工核对。

### 先从持久模式准备

1. 完成前五节的登记、身份核验和备份。先在隔离环境建立稳定拓扑，完成复制和路由同步。已纳管 Proxy 的集群需要完整的 1024 个 slot 记录及有效分配。清理未决迁移、提升、维护与 ACL 下发，停止所有旧执行者、旧 Core 和自动拉起。核对 status 中 `mode=ManagedPersistent`、`state=Active`、`lock_revision=0`，所有绑定均为 Bound。
2. 按第 3 节签发当前版本的密钥。每个 Proxy 只分发所在集群的 `codis-proxy.key` 和 `proxy-control.key`。前者用于回调，后者用于核验管理消息。etcd 核对使用独立只读凭据，需能读取本集群的目录、管理记录、控制配置、恢复标记及运行锁。启用在线注册时还需原有在线登记权限。Core 需要本集群和控制目录的事务、Watch、租约及回执权限。
3. 对已有入口，先隔离旧进程与流量，用原 token、管理和业务地址以 `--core-ha` 启动新 Proxy。此时等待管理主准入。通过管理接口核对新的 `start_time` 和 `control_protocol`，执行第 5 节的 `refresh-boot` 更新原绑定。禁止通过 `--fillslots` 或旧管理接口旁路上线。停用 `hot_key_cache_broadcast_enabled`。空拓扑演练跳过这一步。

以下示例是订单集群的 `/etc/kibikv/orders-proxy-ha.json`。替换为管理网的地址和真实 ID。示例命令分进程执行，密钥环境变量不要混用。

```json
{
  "name": "orders",
  "cluster_id": "4d6303e4-6ab5-48bc-9dea-487d3da62571",
  "generation": 1,
  "core_endpoints": ["core-a:18080", "core-b:18080", "core-c:18080"],
  "control_key_file": "/etc/kibikv/orders-keys/proxy-control.key"
}
```

```sh
KIBIKV_CORE_KEY_FILE=/etc/kibikv/orders-keys/codis-proxy.key ./bin/kibikv-proxy --config=/etc/kibikv/orders-proxy.toml --core-ha=/etc/kibikv/orders-proxy-ha.json --etcd-config=/etc/kibikv/proxy-etcd.toml
```

### 每台 Core 配置相同集群

保留原持久模式清单。复制为 `/etc/kibikv/ha-node.json`，在根对象补上以下字段。每台分别设置 `core_node_id`、本机监听、可达的通告地址和私有状态目录。其他节点使用同一候选地址表、容量、集群身份、资源清单与控制策略。下面是 A 节点的根字段示例，须保留原有 `clusters` 和 `state_dir`。

```json
{
  "core_node_id": "a",
  "admin_addr": "0.0.0.0:18080",
  "host_admin": "core-a:18080",
  "core_nodes": {"a":"core-a:18080","b":"core-b:18080","c":"core-c:18080"},
  "capacity": {
    "max_active_clusters": 4,
    "max_servers": 24,
    "max_proxies": 12,
    "max_concurrent_recoveries": 2
  }
}
```

按剩余节点能承担全部集群的条件填写容量。节点名和通告地址须唯一。为每个目标集群保留原身份、`config` 和 `resources`，设置下面的字段。最初保持管理只读。以下时间参数为演练示例。续租截止必须小于租期，且至少为重试周期的三倍。

```json
{
  "mode": "ManagedLease",
  "core_ha": {
    "metadata_writes": false,
    "lease_ttl_seconds": 15,
    "renew_deadline_seconds": 10,
    "retry_period_seconds": 2,
    "drain_timeout_seconds": 10
  }
}
```

跨主机部署请配置[管理 TLS](/docs/security/tls/)，确保证书覆盖候选地址。启用 HTTPS 时每台 Core 同时作为节点间客户端，需要设置 `KIBIKV_CORE_TLS_CA_FILE`，双向认证还要提供客户端证书和密钥。Console、Admin 和 Proxy 也需配置信任链。没有前置代理。

对每个集群重新执行 status。将下列 `expected_revision` 换成最新**目录版本**，仅在核实旧执行者已隔离后使用 `isolation_confirmed`。保存为 `op.json`，用目标清单执行一次。每个集群都切换完成后再分别启动各节点。

```json
{"action":"enable-lease","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1,"expected_revision":123,"isolation_confirmed":true}
```

```sh
./bin/kibikv-core --clusters=/etc/kibikv/ha-node.json --etcd-config=/etc/kibikv/etcd.toml --cluster-op=op.json
./bin/kibikv-core --clusters=/etc/kibikv/ha-node.json --etcd-config=/etc/kibikv/etcd.toml
```

### 内置观察

管理主选举和数据主库切换是两个独立设置。省略 `failover_mode` 时关闭内置观察。要观察订单集群，在启用租约前将以下字段合入各候选清单中订单的 `core_ha` 对象。保留原租约参数。支付集群可继续关闭。已启用租约的集群按[开写和回退](#开写和回退)先切回持久模式，修改清单再重新启用。单改一台节点会导致控制计划不匹配。

```json
{
  "failover_mode": "observe",
  "failover_interval": "5s",
  "failover_probe_timeout": "200ms",
  "failover_max_replica_down": "50s"
}
```

巡检周期、单次探测时限和可接受的副本断链时长各自独立。调整频率后核对断链上限，探测时限不能超过巡检周期。存量独立 HA 可用以下文件代替上文的 `op.json`，执行同一条 `--cluster-op` 命令预览转换结果。实际配置请替换集群身份、原周期和原 `--no-maintains` 状态。

```json
{"action":"import-ha","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1,"legacy_interval":"5","no_maintains":true}
```

预览只输出建议字段，不改清单或 etcd。原周期为 5 秒时，断链上限换算为 50 秒。即使原服务允许自动操作，预览也只启用观察。首次观察会额外发起只读复探。

共享节点可在仓库根目录执行 `python3 deploy/render.py --managed-core /etc/kibikv/ha-node.json --output-dir ./units`。每份清单只生成一份 Core 服务单元。模板使用 `kibikv` 用户和 `/opt/kibikv/bin/kibikv-core`。部署方须在 `/opt/kibikv/etc/节点名/` 准备 `clusters.json`、`etcd.toml` 和 `core.env`，限制文件权限并核对服务用户有权读取及写入私有状态目录。模板不复制凭据，不安装服务。

**当前发行入口不接受生产 `auto`。** 出现 `auto requires an independently admitted external fencing platform` 时，先核对清单和选主状态。按上述步骤回到 `off` 或 `observe`。不要以断链、旧主不可达或停止 Proxy 代替独立的禁写和重启闭锁。

### 连接和核对

```sh
CORES=core-a:18080,core-b:18080,core-c:18080
./bin/kibikv-admin --core="$CORES" --cluster=orders --leadership
./bin/kibikv-admin --core="$CORES" --cluster=orders --list-group
```

查看 `--leadership` 返回的 `leader.node_id`。如果接入的是备机，请用该管理主的地址再查本机 `failover`。核对 `mode=observe`、`epoch` 和持续更新的 `sampled_at`。`groups` 显示逐组原因。`healthy` 表示本轮主库正常，`candidate` 只表示找到候选，`primary_still_linked` 表示副本仍看得到原主，`replica_too_old` 表示超过准许窗口。主库异常时先核对[切换故障](../../troubleshooting/failover/)。确认没有提升动作、原主角色未被修改，其他集群仍可用。

Admin 仍使用订单集群的 `codis-admin.key`。在 Console 主机上以同一地址表启动登录模式，保持原登录目录单实例读写，并给账号显式授权。`--core-endpoints` 与 `--core-list`、etcd 发现互斥。

```sh
./bin/kibikv-console --listen=127.0.0.1:8080 --console-auth-dir=/etc/kibikv/console --core-endpoints="$CORES"
```

- 检查各节点 `GET /health/live` 和 `GET /health/ready`。备机也可返回 200。对同一个集群逐台访问 `GET /clusters/orders/health/leader`，稳定时应只有一台返回 200。始终无主管时检查容量、etcd、多节点配置和 `blocked`。查看[控制面指标](../../monitoring/grafana/#09-控制面与-etcd)。
- 用单个地址分别执行 `--leadership`。核对 `confirmed`、`leader.node_id`、`leader.epoch` 和 `leader.phase`。`leader_ready` 和 `write_ready` 描述当前查询节点的本地资格。`recovery_only` 时先解决配置、复制、未决动作或入口不可达问题。旧停服回执不能代替当前核验。
- 演练让位前记录目标 `epoch`，用实际值替换下面的 `EPOCH`。核对新任期递增、其他集群任期不变、Proxy 原连接仍可读。新进程上线还应检查 Proxy 管理模型的启动身份及实际业务探针。不要用 `--shutdown` 或人工解锁来让位。

```sh
./bin/kibikv-admin --core="$CORES" --cluster=orders --step-down --record-epoch="$EPOCH" --confirm
./bin/kibikv-admin --core="$CORES" --cluster=orders --operation="$OPERATION_ID"
```

第二条命令使用原调用身份和响应中的操作号。写结果未知时只查询原号，禁止直接换号重发。返回 404、409 或 503 时核对身份、冲突及存储可用性，查不到记录不能证明从未执行。

### 开写和回退

只读演练通过后，如需空组维护，可按下述流程先回到持久模式，再将所有候选清单中该集群的 `metadata_writes` 改为 `true` 并重新执行 `enable-lease`。当前只支持 `--create-group` 和 `--remove-group`，要求组为空且无 slot 引用。普通控制器、后端角色变更、slot 迁移和旧任务都不会自动恢复。需要这些操作时请退回对应的持久管理流程。

1. 停止变更并核对所有未决操作和旧执行者。保留原租约清单，使用 `--cluster-op` 和最新目录版本执行 `drain-lease`。沿用迁入示例的身份与确认字段，另加本次生成的唯一 `drain_id`，取规范 UUID。确认 status 进入 Draining，等待 `lock_revision=0`。
2. 按同一 `drain_id` 和新的目录版本，选择 `abort-drain` 恢复租约模式，或 `disable-lease` 回到持久模式。两者只能成功一个。执行中断先查 status，不创建第二个排空号。现有候选在目录变化后会停止竞争，按目标配置重新启动。调整整套候选或清单需求时，须对受影响的集群统一安排窗口。
3. 回到持久管理时先确认所有旧候选均已隔离。Proxy 如需恢复普通管理，使用原固定身份与原模式重新启动，核对启动时间，按第 5 节刷新绑定后再启动持久 Core 并重新初始化入口。核对路由、权限和实际读写后才恢复流量。禁止删除目录、抢删租约锁或混用两套管理进程。
