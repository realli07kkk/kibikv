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

## Valkey 函数库

[引擎交互](../pkg/topom/function_libraries.go)与[版本规则](../pkg/topom/function_plan.go)独立于 Proxy 策略广播。Dashboard 默认 `function_management_enabled=false`、`function_backfill_enabled=false`。后一项需先启用管理功能。仅在隔离的管理网开放，建议强制控制台分权、TLS 和协调器访问限制。参数入口沿用管理员写、运维与 DBA 可读的权限。受信 CLI 身份也可写，旧式 xauth 模式由网络保证隔离。

- GET `/api/topom/parameters/functions/{xauth}`，按 `next` 传 `offset`，每页 64 个节点。验证 INFO 角色和 run_id，读取 FUNCTION LIST WITHCODE 后仅返回每库 SHA-256、引擎、字节数和函数数。超过 256 库或 INFO 统计的函数内存大于 8 MiB 不执行列表查询。目标中 `default` 为后续组默认摘要，`groups` 可按组覆盖，`-` 表示移除，未设置的库不管理。
- PUT 相同入口，一次选择同一库的 1–256 个组、最多 512 个节点。携带 `expected_revision`、`topology`、`name`、`action`、大写动作 `confirm` 和 `nodes`。每项含 `group`、主库 `run_id` 及 `before` 原始代码摘要，缺失时用空串。`all=true` 必须包含所有现有主库，发布、回滚或删除时更新新组默认目标。`publish` 加 `source`，首行严格使用 `#!lua name=库名`。仅接受 1–128 个英文字母、数字或下划线，源码 UTF-8 且不超过 48 KiB。`rollback` 加 `rollback` 选同名库的历史版本号，将其代码发布为新修订。`repair` 按当前目标补发，不增加修订。`remove` 仅移除已托管且匹配的库，不使用 FLUSH。
- 校验组、进程、旧摘要、拓扑和操作边界后先写 `policies/valkey-functions`，每个版本保留完整目标及去重后的源码，合计不超过 64 KiB，最多 128 个托管名称。保留当前加最近 8 个历史版本。不得在脚本中放密钥。新库使用 LOAD，已确认的替换使用 LOAD REPLACE。4 路主库写，8 路节点回读，副本等待约 2 秒，整次请求上限 12 秒。语法与函数名冲突由内核在加载时判断。`complete=false` 或中断时检查当前修订和实际摘要，禁止把已提交目标当成已完成。冲突库可先以一致的源码登记，已托管的漂移需明确补发。目标没有定期强制重放。
- 首主补齐在[组准入](../pkg/topom/topom_group.go)通过内核检查之后、写入成员关系之前执行。仅补齐缺失的托管库，存在冲突则拒绝准入，副本由复制同步。失败可能在候选节点留下已加载的库，复核后重试。关闭开关不会删除已部署的函数或历史。恢复前关闭补齐，隔离恢复要求所有目标库为空。业务端开关另见[函数调用](proxy_protocol_extensions_zh.md#已安装函数)。

## 真机验证脚本

检查仅保存模板、单节点覆盖和回滚。内核参数按组分批修改 hz 并回读四个节点。函数库人为移除后检查漂移、补发与回滚，再核对新增组首主的函数返回值。

```bash
python3 scripts/validation/operations/run_operations.py --only ops-parameters --only ops-valkey-batch --only ops-functions
```

按[独立运维验证](../scripts/validation/README.md#独立运维验证)准备本地 etcd 和构建产物，脚本自建并回收隔离环境。Linux 复验状态见[验证索引](validation/README.md)。
