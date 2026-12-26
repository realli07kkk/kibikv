---
title: 用一套 Core 管理多个集群
linkTitle: 共享 Core
description: 登记集群与资源，配置多节点选主、在线添加集群、在线 slot 迁移、原生多地址接入、共享任务与归档，核对权限与回退步骤。
weight: 271
---

一套 Core 可以同时管理订单和支付等独立数据集群。每个集群可以有自己的 Group 1、slot 0 和同名 ACL 用户。管理入口使用相同的地址，调用时必须指定集群路径。

**前五节介绍持久模式**，进程退出后需要人工接管。需要多节点自动接管管理入口时，先完成登记，再看[多节点演练](#6-多节点-core-演练)。需要 Sentinel、HA 自动主库切换、主动备份、PITR、RDB 分析、外部迁移任务或 Proxy 滚动发布的集群，先保留单机模式。现有部署不加 `--clusters` 时沿用原配置。

## 1. 准备两个集群

1. 在管理网部署同版本的 Core、Admin、Proxy 和 Console。准备[etcd 连接文件](/docs/deployment/)和[Console 登录目录](/docs/security/)。共享实例需要管理自己的 `/codis3/<名称>/` 及 `/kibikv/control/v1/` 下的集群、资源和别名记录。只授权受信任的管理进程。不要把 etcd 写权限发给 Console 用户。
2. 为每个逻辑集群分配唯一的小写 UUID 和正整数 `generation`。保存清单、根密钥和授权记录。名称要与原有 `product_name` 一致。改名字、替换根密钥或增大部署版本号都不能直接接手现有记录。
3. 每个集群独立准备一个 TOML。新环境可以只写下列字段。示例在同一台机器上演练，实际部署请使用私有路径和独立的强凭据。两个集群共用 Console 时使用同一 `gateway.key`，每个集群的服务密钥另外派生。

```toml
product_name = "orders"
product_auth = "replace-with-orders-credential"
console_gateway_key_file = "/etc/kibikv/console/gateway.key"
```

支付集群把名称改成 `payments`，使用另一份业务凭据。清单中的 `config` 指向对应 TOML。认证为默认用户时确保 Proxy、Server 与本集群凭据相符。若单独配置后端服务账号，按现有后端认证配置填写。旧任务、历史和审计文件不会自动导入。

## 2. 配置共享节点

把清单保存为 `/etc/kibikv/node.json`。以下是两套空拓扑。使用绝对路径，`state_dir` 应为专用私有目录，权限 0700。文件按 ID、部署版本号及类型分开存放。用自己的 UUID 替换示例值。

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

Proxy 的管理地址写进 `address`，业务地址必须列入 `aliases`。补全 DNS、IP 等所有等价入口，每个资源最多 16 个别名。清单只允许后续接入，还需执行加入操作。兼容单机与其他 etcd 环境不参与共享资源仲裁，务必隔离其网络和凭据。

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

用本集群的 Admin 执行 `--core="$CORE" --shutdown` 只停止该集群。其他集群应仍可查询和变更。向共享进程发送 `SIGHUP` 将尝试启动清单里**全部已停止和失败的实例**。正在运行的集群保持原配置。改动监听、根目录或静态集合需安排整个节点重启。租约集群可按[在线添加集群](#7-在线添加集群)独立增减。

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
| 单个集群返回 503 | 检查该集群的 TOML、凭据、资源的进程启动标识和目录。修复后再发 SIGHUP。全部集群启动失败时需重新启动节点 |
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
| `refresh-boot` | 绑定项 revision，另填 `kind` 和 `resource_id` | 新进程启动标识与现场一致，其他安装信息不变 |
| `handoff-legacy` | 目录 revision | 只有消除尚未处理的绑定后才能进入 LegacySingle / Transferred。若停在 Draining，复核并处置尚未处理的绑定，再按新版本重试 |
| `reenroll` | 目录 revision | 从 Transferred 或 Draining 返回 Pending。再次核验完整清单后才可恢复共享管理 |

交回单机前先停止共享实例，避免任何自动拉起。交接完成后使用支持管理标记的新版单机 Core，恢复对应的单机凭据、地址和经核对的权限。复核旧本地任务是否安全，必要时指定空工作目录。已绑定资源保留共享排他记录，交回单机后禁止将其直接分配给其他集群。不要直接回滚到忽略管理标记的旧程序。

## 6. 多节点 Core 演练

使用同一份集群清单启动多个候选节点。每台都能接收请求，每个集群在同一时刻最多有一个 Master，其他节点作为备节点参与选主。Core 故障时只接管失去 Master 的集群。停用独立的 `kibikv-ha`、自动拉起和 Sentinel，回收旧 HA 服务密钥。可按集群开启[内置观察](#内置观察)。后端主库故障时保持受限，需人工核对。

### 先从持久模式准备

1. 完成前五节的登记、身份核验和备份。先在隔离环境建立稳定拓扑，完成复制和路由同步。已接入 Proxy 的集群需要完整的 1024 个 slot 记录及有效分配。清理未完成的迁移、提升、维护与 ACL 下发，停止所有原执行节点或进程、旧 Core 和自动拉起。核对 status 中 `mode=ManagedPersistent`、`state=Active`、`lock_revision=0`，所有绑定均为 Bound。
2. 按第 3 节签发当前版本的密钥。每个 Proxy 只分发所在集群的 `codis-proxy.key` 和 `proxy-control.key`。前者用于回调，后者用于核验管理消息。etcd 核对使用独立只读凭据，需能读取本集群的目录、管理记录、控制配置、恢复标记及运行锁。启用在线注册时还需原有在线登记权限。Core 需要本集群和控制目录的事务、Watch、租约及确认记录权限。
3. 对已有入口，先隔离旧进程与流量，用原 token、管理和业务地址以 `--core-ha` 启动新 Proxy。此时等待 Master 确认 Proxy 可以接入。通过管理接口核对新的 `start_time` 和 `control_protocol`，执行第 5 节的 `refresh-boot` 更新原绑定。禁止通过 `--fillslots` 或旧管理接口旁路上线。停用 `hot_key_cache_broadcast_enabled`。空拓扑演练跳过这一步。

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

如需[共享任务和归档](#共享任务和归档)，先完成该节的队列核对和配置，再执行切换。对每个集群重新执行 status。将下列 `expected_revision` 换成最新**目录版本**，仅在核实原执行节点或进程已隔离后使用 `isolation_confirmed`。保存为 `op.json`，用目标清单执行一次。每个集群都切换完成后再分别启动各节点。

```json
{"action":"enable-lease","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1,"expected_revision":123,"isolation_confirmed":true}
```

```sh
./bin/kibikv-core --clusters=/etc/kibikv/ha-node.json --etcd-config=/etc/kibikv/etcd.toml --cluster-op=op.json
./bin/kibikv-core --clusters=/etc/kibikv/ha-node.json --etcd-config=/etc/kibikv/etcd.toml
```

### 内置观察

Master 选举和数据主库切换是两个独立设置。省略 `failover_mode` 时关闭内置观察。要观察订单集群，在启用租约前将以下字段合入各候选清单中订单的 `core_ha` 对象。保留原租约参数。支付集群可继续关闭。已启用租约的集群按[启用空分组增删与回退](#启用空分组增删与回退)先切回持久模式，修改清单再重新启用。单改一台节点会导致控制计划不匹配。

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

预览只输出建议字段，不改清单或 etcd。原周期为 5 秒时，断链上限换算为 50 秒。即使原服务允许自动操作，预览也只启用观察。首次观察会额外发起只读探测以复核状态。

共享节点可在仓库根目录执行 `python3 deploy/render.py --managed-core /etc/kibikv/ha-node.json --output-dir ./units`。每份清单只生成一份 Core 服务单元。模板使用 `kibikv` 用户和 `/opt/kibikv/bin/kibikv-core`。部署方须在 `/opt/kibikv/etc/节点名/` 准备 `clusters.json`、`etcd.toml` 和 `core.env`，限制文件权限并核对服务用户有权读取及写入私有状态目录。模板不复制凭据，不安装服务。

**当前发行入口不接受生产 `auto`。** 出现 `auto requires an independently admitted external fencing platform` 时，先核对清单和选主状态。按上述步骤回到 `off` 或 `observe`。不要以断链、原主库不可达或停止 Proxy 代替独立隔离。必须确保原主库无法写入，且重启后仍不能自行恢复写入。

### 连接和核对

```sh
CORES=core-a:18080,core-b:18080,core-c:18080
./bin/kibikv-admin --core="$CORES" --cluster=orders --leadership
./bin/kibikv-admin --core="$CORES" --cluster=orders --list-group
```

查看 `--leadership` 返回的 `leader.node_id`。如果接入的是备节点，请用当前 Master 的地址再查本机 `failover`。核对 `mode=observe`、`epoch` 和持续更新的 `sampled_at`。`groups` 显示逐组原因。`healthy` 表示本轮主库正常，`candidate` 只表示找到候选，`primary_still_linked` 表示副本仍看得到原主库，`replica_too_old` 表示超过准许窗口。主库异常时先核对[切换故障](../../troubleshooting/failover/)。确认没有提升动作、原主库角色未被修改，其他集群仍可用。

Admin 仍使用订单集群的 `codis-admin.key`。在 Console 主机上以同一地址表启动登录模式，保持原登录目录单实例读写，并给账号显式授权。`--core-endpoints` 与 `--core-list`、etcd 发现互斥。

```sh
./bin/kibikv-console --listen=127.0.0.1:8080 --console-auth-dir=/etc/kibikv/console --core-endpoints="$CORES"
```

- 检查各节点 `GET /health/live` 和 `GET /health/ready`。备节点也可返回 200。对同一个集群逐台访问 `GET /clusters/orders/health/leader`，稳定时应只有一台返回 200。始终没有 Master 时检查容量、etcd、多节点配置和 `blocked`。查看[控制面指标](../../monitoring/grafana/#09-控制面与-etcd)。
- 用单个地址分别执行 `--leadership`。核对 `confirmed`、`leader.node_id`、`leader.epoch` 和 `leader.phase`。`leader_ready` 和 `write_ready` 分别表示当前查询节点是否已作为 Master 就绪、是否允许增删空分组。`recovery_only` 时先解决配置、复制、结果待确认的操作或入口不可达问题。原停服确认不能代替当前核验。
- 切换 Master 前，用 `leader.epoch` 的当前值替换下方的 `EPOCH`。切换后，确认该集群的选主版本已变大，其他集群的选主版本保持不变，且 Proxy 原连接仍能读取数据。新进程上线还应检查 Proxy 管理模型的进程启动标识及实际业务探针。不要用 `--shutdown` 或人工解锁来切换 Master。

```sh
./bin/kibikv-admin --core="$CORES" --cluster=orders --switch-master --record-epoch="$EPOCH" --confirm
./bin/kibikv-admin --core="$CORES" --cluster=orders --operation="$OPERATION_ID"
```

第一条命令触发重新选主，重新选出的 Master 可能仍是原节点。旧参数 `--step-down` 仍可使用。第二条命令使用原调用身份和响应中的操作 ID。写入结果未知时只查询原操作 ID，禁止改用新 ID 重发。返回 404、409 或 503 时核对身份、冲突及存储可用性，查不到记录不能证明从未执行。

### 在 Console 核对高可用

选择明确授权的集群，打开「运维工具 → Core 高可用」。核对集群 ID、部署版本号、当前 Master、选主版本和采样时间。选主版本对应 `leader.epoch`。每次重新选出 Master 后它都会增大，即使节点没变。节点列表中的地址来自配置，“已就绪”表示该节点最近一次就绪探针成功。请结合当前集群的 Master 身份核对。“维护中”的节点不参与该集群选主。接管耗时从开始选主算到首次就绪。“空分组增删”可用时，仅允许新建空分组或删除没有 slot 引用的空分组。请单独确认业务写入和其他操作的状态。“本节点上次退出 Master 的原因”仅记录该节点本次启动后的情况，无法据此判断全局切换历史。

在「状态条件」逐项看结论、核对建议、来源和采样时间。节点探测约每秒更新，明确返回未就绪显示「未满足」。超时、无样本或过期显示「未知」。同一结论的最近变化时间可能早于采样时间。反复刷新不能延长样本有效期。旧版 Core 缺少条件时，请结合原探针与实际读写核实。

查看「Proxy 路由确认」中的已确认数和应在线数。确认全部入口后，仍需从各入口读写业务样本。没有入口、全部停服、启动标识变化或缺回执时，先查入口部署与停服记录。看到本机视图落后或 `revision_unavailable` 时，保留目标版本，等待重新核对。原号查到的历史回执可以早于当前视图。

「能力与准入条件」分开列出当前 Core 支持的功能、配置意向和运行条件。显示「待核对」时，执行前仍需核对全部参与方。「暂不满足」时按提示处理阻断项。主库切换选择「仅观察」不会提升副本。旧版不显示此表时，先核对版本和清单。

- **切换 Master** 仅供集群管理员演练。先核对其他候选可接管、etcd 正常、业务已安排变更窗口。核对确认框中的当前 Master 和选主版本。确认后等待页面显示「Master 就绪」且选主版本变大。切换期间管理写入可能短暂中断，数据面主库不会随之更换。结果不明先查原号和状态。
- Master 尚未确认、正在恢复或续租即将超时时先暂停变更。查看「接管后待核对事项」和[执行记录](../tasks/#多节点共享队列)。管理员先隔离原执行节点，核实目标状态和维护锁，再选择「核对并归档」。归档不会重新发送操作，也不会解除维护锁。审计员及集群管理员可看到最近的共享操作。出现历史截断提示时，按节点和选主版本补查外部留存。
- 没有授权或未启用共享任务时，页面不会提供相应操作。单机与持久模式按各自恢复流程处理。

### 核对接管受限和排空结果

- **部分资源受限**（`degraded`）。查看“受限范围”和 `blocked_scopes`，核对涉及的分组、slot 和 Proxy。开启 `metadata_writes` 且已确认范围时，可按原权限增删无关联、没有成员也没有 slot 引用的空分组。先处理相关迁移、复制或维护记录，等 `leader.phase` 恢复为 `ready` 再派发任务。
- **正在排空**。在途任务和通知可能已经送达。用原操作 ID 查询，`waiting` 表示尚在等待，`committed` 表示原 Master 已交回管理权。`aborted` 表示排空超时，先核对接管后的任务和实际目标。即使 Master 已更换，也不要重发原操作。
- **停服和重新接入**。停服回执绑定原 Proxy 进程和准入版本。停服响应丢失时，让原客户端在备用地址按同一操作号查询。查询不到时先核实进程状态，勿换号重发。全部入口停止、证明缺失或启动标识不匹配时，先核对实际连接与进程，再按第 5 节办理重新登记。禁止使用旧证明让替换进程直接上线。
- **历史缺口**。`unconfirmed` 表示未取得该次退出原因，`history_unavailable` 表示本轮无法读取记录，`history.truncated` 表示旧记录已裁剪。结合选主版本和节点日志核对，不能据此断定节点已断电。

### 分批维护一台 Core

维护单个集群时保留本机其他集群服务。要停止整台 Core，先逐个核实受影响集群的交回记录和新 Master，就绪后再按部署流程停止进程。首次终止会停止接单、取消选主和新任务，等待已进入的管理请求收尾。第二次终止会打断清理，只在必须紧急停止时使用。之后从其他节点按原操作号查结果，核对任务与通知是否待处理。旧节点退出不能证明业务已恢复。

先逐个确认剩余候选能承接目标集群。检查 `candidate_ready`、`placement_blocked`、当前 Master 和各节点容量。无可用候选、容量报警或正在提升主库时暂停。先用 `status` 取得该集群的 `revision`。下例中 `source_node` 填候选名，替换身份和版本，为每个集群生成新的排空操作 ID。

```json
{
  "action": "maintain-node",
  "name": "orders",
  "cluster_id": "4d6303e4-6ab5-48bc-9dea-487d3da62571",
  "generation": 1,
  "expected_revision": 123,
  "source_node": "a",
  "drain_id": "bf962938-8cf8-4c29-ad6c-0c5029a18305"
}
```

1. 保存为 `op.json`，用第 6 节相同的 `--clusters`、`--etcd-config` 与 `--cluster-op=op.json` 执行。逐集群核对 `status.maintenance` 中的候选和排空操作 ID。每个集群一次仅暂停一个候选。维护标记存在时，该集群拒绝手动切换 Master。
2. 如果该节点原为 Master，等另一个候选取得更高选主版本并就绪，再检查任务、入口与业务探针。逐批重复，确认待维护节点不再负责任何目标集群后才停止进程。
3. 恢复原配置并启动节点，检查节点就绪。重新读取 `revision`，将动作换成 `resume-node`，保留原 `source_node` 和 `drain_id`，再次执行。确认维护标记已消失。恢复候选资格不会主动抢回 Master。

每次新维护使用新的 `drain_id`。恢复时使用同一次暂停的原号，已恢复的旧号不能再发起维护。为维护账号授予 `/kibikv/control/v1/maintenance/<集群 ID>/` 的读写权限，并保留完成记录。

### 处理容量碎片

当某个集群始终没有 Master，而多个候选各有部分余量时，先核对在线节点、并发恢复名额和所有待接管集群的需求。在「状态条件」看容量试排。搜索预算用尽或候选信息不全时先恢复探测并复核布局。仅恢复名额占满时等待接管结束。已确认没有可行方案时再考虑扩容或迁出。需要自动迁出时，按下面的步骤操作。

1. 先升级所有候选，核实它们使用同一套 etcd，并且候选、容量和清单一致。确认控制账号有权读取参与放置的其他集群的目录、控制配置、锁、维护、迁移和任务状态。动态节点池还需能比较完整目录，核对新增登记。按集群隔离读取权限时保留默认设置。
2. 清单字段名使用规范小写，同一对象内不要重复声明。节点名保留大小写。在各节点清单根对象添加 `"rebalance_masters": true`，分批重启。默认关闭。使用布尔值，给 `true` 加引号或改用数字会导致渲染失败。核对每台候选的 `/health/ready` 响应含 `X-Kibikv-Placement-Protocol: 2` 和当次启动标识 `X-Kibikv-Placement-Boot`。目标重启后旧预留不能交回，先等待重新核对。旧版、未开启或探测失败都会暂停迁出，普通选主仍可进行。开启后只在一次迁出能容纳所有待接管集群时动作。目标必须先预留容量，正在执行或等待核对任务的集群不会被选中。
3. 在 Core 高可用页查看迁出原因、原集群和待接管集群的 Master、选主版本与就绪状态。各集群应各有一个就绪 Master。若预留到期仍未接管，核对权限、维护标记和容量，必要时分批维护或扩容。需要同时腾空多个节点的情况不能自动解决。
4. 回退前等当前切换完成，再将该字段改为 `false` 并分批重启。回退至不识别该字段的旧版前须从清单移除。

### 升级、授权和回退

1. 备份原清单和账号。核对每个账号实际需要访问的 UUID，在 Console 账号管理中显式保存 `cluster:<UUID>` 对应的角色。旧名称和通配授权不会自动继承。保存后用原会话核对已失效，重新登录后分别测试允许和拒绝的集群。
2. 保持节点池不变，先升级 Core 候选，逐批确认就绪和目录，再升级 Console 和管理客户端。整目录替换 Console 静态资源并重启服务，确认新首页加载成功后清除旧版缓存。混用旧版期间不要发起节点维护、计划切换或依赖持久停服回执。首次从旧版升级时，先确认待停节点没有承载 Master 或未决任务。用当前候选地址验证目录证据后再撤下旧客户端地址。
3. 收到目录不确定或权限错误时，先核对密钥、etcd 权限、节点清单和版本。多地址旧版目录不足以确认删除。已经验证过新版目录的 Console 会保留上一次可用列表，拒绝无证明或版本倒退的结果。确认切换到新的节点池或信任域后，按变更窗口重启 Console 并重新核对授权。
4. 回退前先终止新增变更，核对全部排空、维护、停服与未知操作记录。旧版无法识别这些状态时保持隔离，按下节切回持久模式。更换 Core 候选集合或静态配置也要先排空并停用租约。禁止直接删除管理记录或用旧账号文件覆盖现有授权。

### 共享任务和归档

每个集群单独决定是否启用。使用第 3 节签发的本集群 Admin 密钥，按上面的 `CORES` 地址列表连接。管理员和 Admin 命令行可写任务，运维与 DBA 可查看任务，审计员可读审计索引。此流程不需要打开 `metadata_writes` 或生产环境自动切换主库。

**启用前**，停止旧调度器、隔离可能拉起它的服务，备份工作目录并清点各节点任务。已在租约模式的集群须按[启用空分组增删与回退](#启用空分组增删与回退)先回到持久模式。给各候选的订单集群 TOML 设置 `tasks_enabled = true`，用 `tasks_parallel` 控制本集群并发数，范围为 1 到 8。将 `"shared_tasks": true` 合入所有候选上此集群的 `core_ha`。不启用时租约节点不调度本地队列。

1. 如有旧队列，选定唯一原节点，用目标清单、最新目录版本和下方 `op.json` 运行前面的 `--cluster-op=op.json` 命令。`preview-tasks` 仅读取摘要和数量。先在原节点核实实际定义、所有执行结果和目标身份。
2. 检查 `source_node`、`count`、`excluded` 和 `digest`。确认后把 `source_node` 与 `queue_digest` 两个字段加入前面 `enable-lease` 的 JSON，后者填写完整 `digest`。从同一节点启用。所有候选都无旧队列时可直接执行原启用命令。不得通过换节点、删除文件或跳过核对来处理异常。
3. 仅能导入同一集群、同一部署版本号且未执行过的排队只读任务。已到期的任务在启用后可立即运行。运行中、需核对、尝试过的排队项和未结束的观测会阻止导入。旧版本缺少归属证明时，保留原目录，先在原环境核实，再使用空的私有目录手工重建确认安全的定义。持久模式加载无归属队列、告警目录或共享归档目录校验失败时也要核实原件，不能复制其他部署的证明。
4. 启动后核对 `--leadership` 的 `shared_tasks`、选主版本及 `--tasks` 的 `imported`。成功启用后，回退仍封存原队列。重新启用沿用共享状态，无需再次提交来源信息。

```json
{"action":"preview-tasks","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1,"expected_revision":123}
```

**创建任务**，把以下内容保存为 `task.json`。此例在 Master 就绪后执行一次健康检查。任务 ID 使用 8 至 64 位字母、数字、下划线或短横线。

```json
{"action":"create","id":"health-01","spec":{"kind":"health"}}
```

```sh
./bin/kibikv-admin --core="$CORES" --cluster=orders --task-change=task.json
./bin/kibikv-admin --core="$CORES" --cluster=orders --tasks
./bin/kibikv-admin --core="$CORES" --cluster=orders --task-audit
./bin/kibikv-admin --core="$CORES" --cluster=orders recovery
```

- `definitions` 给出定义和下一次时间。`windows` 给出计划时间、执行记录版本、原执行节点、选主版本和执行结果。写入只返回操作确认记录，`committed` 表示定义已提交。用 `--tasks` 再核对执行记录的 `state` 与 `outcome`。健康检查执行成功时仍需查看 `result` 中的健康等级。
- `spec.kind` 还支持 `rebalance-preview`、`proxy-probe` 和 `backup-collect`。探测需要 `spec.targets`，填写本集群已注册的 Proxy token 数组。执行记录里的 `targets` 保留当时的顺序，`confirmed_targets` 只统计从头连续确认的目标，其余需检查。禁止配置自动重试、策略补发、滚动升级、清库或任意命令。
- 指定 `spec.at` 为未来 30 天内的 Unix 秒。周期任务另在最外层设置 `"interval_seconds": 3600, "missed": "skip"`，可选 `until` 为截止秒。普通任务间隔 60 秒至 30 天，归档至少 300 秒。错过完整周期后 `skip` 跳过，`once` 只补最近一次错过的任务。重新选主后，只有确认未发送的任务可以继续。
- 用 `replace` 和当前任务 `version` 修改尚未到期的排队定义，提供完整新定义和未来生效时间。停止后续调度用 `{"action":"cancel","id":"health-01","version":1}`，以最新版本替换示例值。可以按任务版本取消排队计划。重新选主前已领取的任务，只有仍为 `claimed / not_sent` 时才能取消。撤销后核对 `canceled / not_sent`，再尝试排空。已提交或结果未知的任务不得强制取消。
- 可选通知需要在各节点配置相同的已启用 Webhook，设置 `alerts_enabled = true` 并将 `core_ha.task_channel` 指向该渠道名。创建时另加 `"notify":true`。发送状态单独看 `notification.state`，投递结果看 `notification.outcome`。通知超时、接收端返回失败或发送节点失去 Master 身份时，结果可能为 `unknown`，请向接收端核对，不会自动重发。

**归档已有 RDB** 时，各节点 TOML 另设 `backup_enabled = true` 和绝对路径 `backup_source_directory`，准备 `<源目录>/<cluster_id>/<generation>/<组号>/dump.rdb`。只允许收集已有文件。需要主动快照、协调暂停、AOF 重写、S3 或恢复时沿用单机流程。`backup_interval` 非零会登记 `scheduled-backup`，首次启用后可立即归档。重新启用已取消或人工归档的计划时，从下一个周期开始，不重新执行旧任务。各节点独立预留配额和私有目录，收集前确认文件是否过期和对应组。此操作不保证跨组同一时间点。

归档成功后从 `windows[].artifact` 取归档号，执行 `./bin/kibikv-admin --core="$CORES" --cluster=orders --task-check="$ARCHIVE_ID"`。`verified` 表示本次清单和所有文件校验通过，`verified_at_completion` 只表示完成时已核对。`verification_required` 和 `unverified` 需要核对原机、文件及摘要。`origin_only` 表示只在原节点保有文件，新 Master 不会代读或自动恢复。请及时另存清单和核验结果，共享任务执行记录不是长期文件目录。

**Master 切换后**，先看 `recovery` 的 `restrictions`、`operations` 和 `groups`。`evidence_only` 表示只读取协调器记录，`maintenance_slots` 列出该维护组持有的 slot，入口和成员的 `unknown` 不能当作在线确认。核对原执行节点、进程启动标识和目标端执行结果。Shake 需核对真实进程与目标写入，发布需逐个核对版本，PITR 维护未解除时禁止归档。旧记录按[接管后待核对事项](../recovery/)操作。归档不杀进程、不解除维护、不重放命令。

归档共享任务执行记录或通知前，先确认原执行节点或进程已隔离，再核实实际结果和影响范围。完成这些检查后，才可使用下列 `--task-change` 文件。用实际 `scheduled_at` 和执行记录的 `version` 替换示例。归档后仍保留原未知结果。任务本身待核对时，归档会停止后续调度。若仅通知结果未知，只归档该通知。

```json
{"action":"ack","id":"health-01","scheduled_at":1800000000,"version":3,"isolation_confirmed":true}
```

`--task-audit` 只保留最近 256 条事件，`truncated` 表示早期事件已移出。按选主版本和原节点补查本地审计、监控与告警。请求确认记录接近容量上限时，系统优先给取消、人工核对和切换 Master 保留空间。遇到 `task_capacity_exhausted`，检查结果未知的任务、通知、排队定义和记录容量，禁止删协调器键。结果已确认的执行记录在一小时后可能被清理。请求确认记录至少保留七天，清理后旧操作 ID 仍拒绝执行。缺少确认记录、过期、请求冲突和存储不可用都要先核对原任务。

### 在线 slot 迁移

**仅用于隔离环境。** 租约模式默认关闭此项。一次将一个 slot 的全部 DB 数据移动到另一分组。复制时业务仍通过原有 Proxy 访问原分组，命令、ACL 和读策略沿用现有配置。切换时会排空该 slot 的请求。不要把它用于需要保证零停顿、强制切换主库或跨集群复制的流程。

**准备环境**

1. 升级所有候选 Core、Admin、Proxy 和 KibiKV Server。备份数据、拓扑和配置。核对每个已登记 Proxy 的 `slot_move_protocol` 为 `1`，所有入口都已按本节接入。只允许业务通过这些入口访问。停止直连写入、外部同步、自动提升和 Sentinel。核实源组与目标组的主库身份、复制健康、时钟同步，以及两端函数库和脚本依赖一致。脚本缓存随进程而变，客户端要能处理 `NOSCRIPT`。
2. 两端使用启用保护的同版 KibiKV Server。启动前在各自独占的私有目录下配置不同的 `unixsocket` 与 `kibikv-control-grant` 绝对路径，设置 `unixsocketperm 700` 和 `codis-enabled yes`。核对 `INFO` 返回 `kibikv_control_protocol:1`。开启保护会限制原有迁移、改主和配置命令，先在隔离副本验证。按本页登记流程重新核实启动标识。禁止手工创建授权文件。
3. 确保每个 Proxy 和服务端的数据库数量一致，最多 1024 个。目标分组在所有 DB 中的该 slot 都必须为空。禁用内存淘汰或采用 `noeviction`。当前每次最多 65536 个键，键与序列化值合计不超过 128 MiB，单个序列化值不超过 64 MiB，入口最多 96 个。预留多份镜像所需的内存和原 Core 私有目录的磁盘空间。服务端执行事务会占用主线程，可能增加同组其他请求的延迟。
4. 给 Proxy 的 etcd 身份补齐本集群迁移记录、操作回执、slot、组和 Proxy 登记项的只读核验权限。沿用既有 Core 写入和后端管理权限。若已启用租约，先按[回退步骤](#启用空分组增删与回退)切回持久模式。将下面两个字段合入所有候选上该集群的 `core_ha`，保留租约参数和 `off` 或 `observe` 策略，重新执行 `enable-lease`。启用元数据写入也会允许管理员增删空分组。

```json
{
  "metadata_writes": true,
  "online_slot_moves": true
}
```

**发起与核对**

使用第 3 节签发的本集群 Admin 密钥和本节的 `CORES`。先执行 `--leadership`，确认 `leader.phase` 为 `ready` 且 `online_slot_moves` 为 `true`，核对当前选主版本、全部入口和实际归属。确认没有迁移、维护、任务或主库变更在途。以下示例将订单集群的 slot 17 从分组 1 移到分组 2。用实际值替换示例编号和 `EPOCH`。

```sh
./bin/kibikv-admin --core="$CORES" --cluster=orders --leadership
./bin/kibikv-admin --core="$CORES" --cluster=orders --move-slot --sid=17 --gid-from=1 --gid-to=2 --record-epoch="$EPOCH" --confirm
```

保存返回的 `id`，用原身份将其填入 `OPERATION_ID` 查询。首次返回 `copying` 仅表示已受理。超时或断线后用同一个操作号查证，禁止换号重复提交。

```sh
./bin/kibikv-admin --core="$CORES" --cluster=orders --operation="$OPERATION_ID"
```

| 回执或现象 | 处理 |
| --- | --- |
| 受理前返回 HTTP 409 | Admin 显示状态码，可能附操作号。先核对选主版本、开关、入口和两端身份。HTTP 响应体中的 `slot_target_not_empty` 表示目标已有数据，此时尚未产生受理回执。核对目标所有 DB 的原数据和历史操作，禁止直接清空 |
| `copying` | 已受理，复制期间可继续正常业务 |
| `freezing`、`restoring`、`staging`、`cleaning`、`publishing` | 等待排空、恢复、路由确认、清源和发布。该 slot 的请求可能等待或返回 `TRYAGAIN`。两组上的脚本和函数也会暂停。切换前绑定的事务或阻塞请求可能失效。先核对未收到回复的写入 |
| `committed` | 核实每个入口都指向目标且已解锁，抽查各 DB 的值、类型和过期时间，核对复制进度。操作完成不保证异步副本已持久化 |
| `aborted` | 在冻结前撤销，重新核对入口、容量、源组归属和目标为空后再安排操作 |
| `review_*`、持续无进展或签收不全 | 保留原操作号、选主版本和两端启动标识。隔离受影响的写入，逐入口核对锁和归属，核对各 DB 的数据、期限、复制进度及原节点日志。发布期间可能已有部分入口在目标接受新写入。不要删除锁、绕开 Proxy 写入或直接覆盖目标 |

清理源数据前，原执行节点会在 `state_dir` 的 `{集群 UUID}/{部署版本号}/migration/slot-moves/` 下同步保存 `{操作号}.snapshot`。这是含业务数据的**明文核对副本**，目录权限 0700，文件权限 0600。限制访问并保护磁盘，禁止上传工单。成功提交后自动清理。结果未知时保留原机副本，由管理员与备份及两端现状一起核对。没有自动重放或强制解锁入口。仅在操作已核清、无迁移记录及未完成写入后，才能按下节排空并关闭开关或退回旧版。

### 启用空分组增删与回退

启用共享任务后，先取消所有排队计划，等待执行与通知结束，逐项处理结果未知的执行记录。仍有占用时 `drain-lease` 会被拒绝。回到持久模式应关闭共享归档配置，保留封存的旧队列。

只读演练通过后，如需空组维护，可按下述流程先回到持久模式，再将所有候选清单中该集群的 `metadata_writes` 改为 `true` 并重新执行 `enable-lease`。单独启用该开关只支持 `--create-group` 和 `--remove-group`，要求组为空且无 slot 引用。在线 slot 迁移需额外启用。普通控制器、后端角色变更和旧任务都不会自动恢复。

1. 停止变更并核对所有结果待确认的操作和原执行节点或进程。保留原租约清单，使用 `--cluster-op` 和最新目录版本执行 `drain-lease`。沿用迁入示例的身份与确认字段，另加本次生成的唯一 `drain_id`，取规范 UUID。确认 status 进入 Draining，等待 `lock_revision=0`。
2. 按同一 `drain_id` 和新的目录版本，选择 `abort-drain` 恢复租约模式，或 `disable-lease` 回到持久模式。两者只能成功一个。执行中断先查 status，不创建第二个排空操作 ID。静态候选在目录变化后会停止竞争，按目标配置重新启动。动态候选按第 7 节检查自动收敛。调整整套候选或清单需求时，须对受影响的集群统一安排维护窗口。
3. 回到持久管理时先确认所有旧候选均已隔离。Proxy 如需恢复普通管理，使用原固定身份与原模式重新启动，核对启动时间，按第 5 节刷新绑定后再启动持久 Core 并重新初始化入口。核对路由、权限和实际读写后才恢复流量。禁止删除目录、抢删租约锁或混用两套管理进程。

## 7. 在线添加集群

这条路径适用于已升级的租约节点。所有候选共同管理同一份目录，Master 按集群独立选出。首次启用功能要更新每台节点的根清单并重启。其后增减动态集群不需重启其他集群。保留第 6 节的候选地址、容量、TLS 和本机私有状态目录。

### 准备目录

1. 每台节点在根清单增加 `"cluster_directory":"/etc/kibikv/clusters.d"`。使用绝对路径，目录权限 0700。原有静态 `clusters` 保持不变，纯动态环境可写 `"clusters":[]`。给节点的 etcd 账号授予 `/kibikv/control/v1/clusters/` 前缀读和 Watch 权限。仅授权管理员可变更目录。
2. 建议同时指定 `directory_key_file`，指向本信任域的 Console 网关密钥文件。这样最后一个集群退出后仍能验签并返回空列表。没有可验签的密钥时会拒绝发现，Console 可能保留上次列表。
3. 给新集群生成独立 UUID。每台候选准备 `<UUID>.json`，文件权限 0600，不使用链接。内容是第 6 节配置完成的**单个** `ManagedLease` 集群对象，须包含 `cluster_id`、`name`、`generation`、`mode`、`core_ha`、`config` 和 `resources`。一个 ID 只能选择静态或动态一种入口。TOML 和密钥单独保管，各节点必须核对一致的身份、资源与控制策略。禁止将客户端密钥上传到 etcd。

### 预检和登记

以下示例中的 UUID、名称和部署版本号须与本地文件完全一致。将一次操作保存到受保护的 `op.json`，在相应节点上使用本机清单执行。操作文件不由服务进程定时执行。

```json
{"action":"preflight","name":"orders","cluster_id":"4d6303e4-6ab5-48bc-9dea-487d3da62571","generation":1}
```

```sh
./bin/kibikv-core --clusters=/etc/kibikv/ha-node.json --etcd-config=/etc/kibikv/etcd.toml --cluster-op=op.json
```

1. 逐节点运行 `preflight`，核对身份、资源需求与候选容量。各节点的 `plan_digest` 必须一致。预检不修改共享目录，不能代替资源现场核验。旧集群先停止并隔离旧管理者、关闭自动拉起，确认没有旧锁、恢复标记或结果待确认的操作。空拓扑也要核实原名称未被占用。
2. 由一名管理员将 `action` 改为 `register`。首次显式补充 `"expected_revision":0`，确认隔离后再加 `"isolation_confirmed":true`。失败先用 `status` 检查。若处于 Pending，排除资源身份问题后按当前 `revision` 重试。登记成功进入持久模式 Active，不启动 Master。
3. 用 `status` 取得该条记录的 `revision`，按第 6 节执行 `enable-lease`。不要将预检返回的整个目录读版本填作单条记录版本。启用时再次检查单机故障后的容量。遇到并发冲突，重新核对状态、资源和预算，禁止强制覆盖。
4. 观察各候选自动载入，给账号按 UUID 授权并重新登录。打开「Core 高可用」，核对 Master 和目录版本，再确认其他集群的选主版本未变化。某节点待载入时，检查本地文件、凭据和策略差异，修正后可发 SIGHUP 提前重读。目录短时不可用或删除本地文件均不会停止管理。按实例查看[指标字典](/docs/monitoring/metrics/)中的 `kibikv_core_catalog_pending_clusters` 和 `kibikv_core_catalog_sync_errors_total`。

### 更新、停止管理和恢复

- 更新单个集群的控制策略前，先用旧清单执行上节的 `drain-lease`，保持排空操作 ID，等待无锁。取消计划用 `abort-drain`。继续变更用 `disable-lease`。所有候选替换目标文件并重新预检，再按当前版本启用。原地改动已载入文件不会热换凭据。
- 停止管理时同样先排空、停用租约并确认所有原执行节点或进程退出，再用最新 `revision` 和隔离确认执行 `detach`。以 `status` 返回 Detached、原路由撤下且其余集群仍可用为准。保留原清单、审计、数据和资源归属。停止管理后不会开放旧单机写权限。
- 恢复时核对原角色授权与服务密钥，按原身份依次执行 `reenroll`、`register`、`enable-lease`。每步重查目录版本。禁止复用已停止管理的集群名称、直接改部署版本号或删除控制记录。
