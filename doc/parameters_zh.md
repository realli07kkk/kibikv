# KibiKV 参数管理

从「运维工具 → 参数管理」按组件、分类、名称或说明检索。控制台分权开启时，管理员可发布、补发和回滚，运维和 DBA 角色可读。目录只展示列举过的字段，密钥路径、口令和静态缓存键均不返回。

## 核对运行值

- 默认值来自当前版本的默认配置。启动值为实际进程加载的配置。运行值对会话参数表示当前新连接会采用的值，存量会话保留接入时的参数。目标值为发布的覆盖项，没有覆盖时沿用节点自己的启动值。
- 展开名称查看各节点值。「仅显示差异」同时检查可达节点之间的取值差异和实际值偏离目标的情况。灰度、启动配置不同或 TLS 模式下的引擎切换可能带来预期内差异。需结合逐节点回执判断。未响应、版本不支持、版本落后与内容冲突单独展示。
- QPS 目标保持由[限流接口](proxy_qps_rate_limit_zh.md)独立管理。其他标记为「修改后重启」的参数须通过部署配置调整。启动文件、ACL 和独立治理规则不参与参数版本回滚。
- 「运行参数」中的 Valkey 显示已有 INFO 样本中的 `maxmemory`、`maxclients`、`maxmemory_policy`、`aof_enabled`。样本过期或未采集的值留空。「Valkey 在线参数」按需直连已登记节点，单独管理引擎变更。

## 覆盖参数与模板

先创建参数组并勾选希望覆盖的项。选择「仅保存为模板」可以存储一套配置。使用模板时会复制参数，仍需选择节点并确认。此后修改模板不影响已发布的组。一个产品最多保存 64 个组和模板，禁止在同一节点对同一参数重复覆盖。

| 组件 | 可在线发布项 | 生效时间 |
| --- | --- | --- |
| Proxy | `proxy_max_clients`、`session_max_pipeline`、`session_recv_timeout`、`session_send_timeout`、`proxy_raw_passthrough` | 新连接。超时按毫秒输入，0 表示禁用。直通开关使用 0 或 1。调低连接上限不会踢出已有连接 |
| Dashboard | `migration_parallel_slots` | 下一轮迁槽任务选择，源组和目标组互斥仍有效 |
| Dashboard | `migration_async_maxbulks`、`migration_async_maxbytes`、`migration_async_numkeys` | 下一次构造半异步迁槽操作。同步模式不使用这三项 |

在「配置历史」选择任意两个保留版本比较参数和节点范围。回滚时再次对比当前版本与目标版本的整套配置，包含模板。回滚不会中止已开始的迁移。对移除的覆盖项，节点重新使用自身启动值。

## API 和持久化

`GET /api/topom/parameters/{xauth}` 返回目录、目标参数组、版本历史、逐节点对比和版本状态。同一路径 PUT 需要 `expected_revision`，以读到的修订号为准。以下是初始发布的完整请求示例。

```json
{
  "expected_revision": 0,
  "rules": [
    {"id":"edge","component":"proxy","targets":["proxy-token"],"values":{"session_max_pipeline":8000}},
    {"id":"next","component":"dashboard","values":{"migration_parallel_slots":4}},
    {"id":"baseline","component":"proxy","template":true,"values":{"session_recv_timeout":1800000}}
  ]
}
```

- 提交完整的 `rules`。Proxy 参数组不填 `targets` 或填空数组表示所有当前及后续新增节点。只有 Proxy 的生效组可以指定目标，最多 256 个。单位和允许的整数范围见 `definitions`。
- `{"expected_revision":1,"retry":true}` 补发当前版本，`{"expected_revision":1,"rollback":0}` 按初始版本发布新的修订。提交、回滚和重试三选一。
- 目标与最近 8 个历史版本保存在协调器的 `policies/parameters`。Dashboard 在发布拓扑时同时更新迁槽参数。Proxy 在同一版本内原子切换新连接配置。部分下发失败时保留目标，查看节点版本后补发。正常周期采集也会修复版本落后的节点。
- 服务端入口见 [parameters.go](../pkg/topom/parameters.go)，校验和新连接参数见 [Proxy 参数实现](../pkg/proxy/parameters.go)。每台 Proxy 通过内部策略接口接收版本。Dashboard 通用策略路由拒绝用该名称读写，管理权限由独立的参数入口校验。

## Valkey 在线参数

`GET /api/topom/parameters/valkey/{xauth}?offset=0` 每页最多 64 台，`next` 是下一页偏移。节点按 Group 和组内序号排序，`index=0` 是主节点。只向拓扑内的服务发起 INFO、CONFIG INFO 和 CONFIG GET，分权时管理员、DBA、运维可查看。元数据、范围和枚举取自各节点，默认值取自内置 9.2.2 的 [config.c](../extern/valkey-9.2.1/src/config.c) 和 [server.c](../extern/valkey-9.2.1/src/server.c)。不读取凭据或猜测启动值。见 [38 项目录和校验](../pkg/topom/valkey_catalog.go) 与 [批次实现](../pkg/topom/valkey_parameters.go)。

同路径 PUT 需管理员。下面的占位符取自 GET。数字也用字符串，容量按字节，`maxmemory-scripts` 和 `maxmemory-clients` 另支持 1% 至 100%。`save` 为成对的秒数与变更数，空字符串关闭定时快照。优先网段可用空格或逗号分隔 IP 和 CIDR。预留连接为正时须配置网段，普通连接额度须大于已连接客户端数。`hz` 取 1 至 500，`repl-backlog-size` 至少 16384 B。

```json
{"expected_revision":0,"topology":"<topology>","confirm":"APPLY","nodes":[{"group":1,"index":0,"run_id":"<run_id>","before":{"hotkeys-top-k":"0"}}],"values":{"hotkeys-top-k":"32"}}
```

每次最多 32 台、16 项，4 路并发。先整批预检，再写协调器 `policies/valkey-settings`，单版本含累计目标与本批次前后值，最多 64 KiB，保留当前及 8 个历史版本。下发前重新检查运行值与节点身份。每节点一次多参数 CONFIG SET，独立回读。`rewrite:true` 要求 `confirm:"REWRITE"`，回读通过才执行 CONFIG REWRITE，影响整个节点文件。无配置文件或权限不足时运行值可已改变。常规 Proxy 策略广播不参与此流程。

`complete=false` 时对比修订号与逐节点回执。预检失败未发命令，已发布后失败则保留目标。超时或进程退出后重新查询，单独处理未达目标的节点，禁止把未确认视为已回滚。撤销指定批次用 `rollback` 替换 `values`，`before` 必须等于该节点在原批次的发布值，地址、组及序号必须一致。回滚创建新版本。没有跨节点事务或对外部 CONFIG SET 的原子比较交换，需避免其他配置系统并发修改。
