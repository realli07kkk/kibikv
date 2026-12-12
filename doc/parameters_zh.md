# KibiKV 参数管理

从「运维工具 → 参数管理」按组件、分类、名称或说明检索。控制台分权开启时，管理员可发布、补发和回滚，运维和 DBA 角色可读。目录只展示列举过的字段，密钥路径、口令和静态缓存键均不返回。

## 核对运行值

- 默认值来自当前版本的默认配置。启动值为实际进程加载的配置。运行值对会话参数表示当前新连接会采用的值，存量会话保留接入时的参数。目标值为发布的覆盖项，没有覆盖时沿用节点自己的启动值。
- 展开名称查看各节点值。「仅显示差异」同时检查可达节点之间的取值差异和实际值偏离目标的情况。灰度、启动配置不同或 TLS 模式下的引擎切换可能带来预期内差异。需结合逐节点回执判断。未响应、版本不支持、版本落后与内容冲突单独展示。
- QPS 目标保持由[限流接口](proxy_qps_rate_limit_zh.md)独立管理。其他标记为「修改后重启」的参数须通过部署配置调整。启动文件、ACL 和独立治理规则不参与参数版本回滚。
- Valkey 仅显示已有 INFO 样本中的 `maxmemory`、`maxclients`、`maxmemory_policy`、`aof_enabled`。样本过期或未采集的值留空。参数页不会向 Valkey 发送任何配置命令。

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
