# KibiKV Proxy QPS 限流

KibiKV Proxy 支持按 QPS 对普通 Redis 请求做进程级限流。该能力默认关闭，用于在突发流量或误用场景下保护单个 proxy 进程和后端 Redis。

## 配置

proxy 本地配置项：

```toml
proxy_qps_limit = 0
```

配置含义：

- `proxy_qps_limit = 0`：不限流，默认值。
- `proxy_qps_limit > 0`：限制当前单个 proxy 进程每秒接受的普通请求数量。
- `proxy_qps_limit < 0`：proxy 配置校验失败。

该阈值是 per-proxy 语义。假设同一个集群下有 3 个 proxy，并设置 `proxy_qps_limit = 10000`，则每个 proxy 各自最多接受约 10000 QPS，整体上限约为 30000 QPS，不是 3 个 proxy 共享 10000 QPS。

## Core 管理

proxy 本地配置只决定启动时的初始运行态。proxy 加入 core 管理后，可以通过 kibikv-console 页面中的 `Proxy QPS Limit` 区域修改集群级目标配置。core/topom 会把目标配置写入 coordinator：

```text
/codis3/{product}/proxy_qps_limit
```

然后向当前 Proxy 并发下发，最多 8 个并发请求，单实例预算 1 秒，整轮预算 3 秒。新 Proxy 纳管或重新初始化时会重放目标配置，周期采样会向落后实例补发。查询优先使用近期采样，缺少有效采样时并发查询共用 1 秒内的补查结果。Proxy 接收正 revision 后拒绝旧版本或同版本不同限额，重复发送相同版本与限额不会重置令牌。

管理 API：

```text
GET /api/topom/proxy/qps-limit/:xauth
PUT /api/topom/proxy/qps-limit/:xauth
```

PUT body 示例：

```json
{
    "limit": 20000
}
```

返回字段包含 `revision`、`limit`、`enabled` 和 `sync_status`。`sync_status` 可能是：

- `not_configured`：coordinator 里还没有 core 管理的目标配置。
- `ready`：目标 revision 已成功下发给当前 online proxy，或当前没有 online proxy。
- `proxy_sync_failed:<token>`：目标配置已保存，但部分 proxy 下发失败。可以排查对应 proxy admin 地址连通性后重新提交或 reinit。

Core 更新必须在单个 JSON 对象中明确提交整数 `limit`，直接更新 Proxy 还需提交 `revision`。空请求、缺失字段、null、重复字段和无效 JSON 都会返回错误。关闭限流请显式传 `{"limit":0}`。

## 请求行为

所有非零限额使用一个共享令牌桶，容量与每秒补充速率均为 `limit`。首次启用时桶为满，空闲后最多积累一桶，降额时截断超出新容量的余额。并发申请和调额串行更新余额，关闭限流时请求直接放行。

QPS 限流只作用于普通 Redis 请求。`AUTH`、`QUIT` 和 proxy admin HTTP API 不被 QPS limit 阻断，避免错误配置后无法认证、退出或恢复。

超过当前 proxy 进程预算的请求会立即返回：

```text
ERR proxy qps limit exceeded
```

被拒绝的请求不会访问后端 Redis，也不会等待 token。pipeline 中每条命令独立消耗一次 budget，accepted 和 rejected response 按原始请求顺序写回。

## 运行期调整

core/topom 下发配置时会调用单个 proxy 的 admin API：

```text
PUT /api/proxy/qps-limit/:xauth
```

该接口只负责修改当前 proxy 进程运行态，不写 coordinator。运维应优先通过 kibikv-console 或 core/topom API 修改集群级配置，避免单 proxy 临时值在下一次 core sync 或 reinit 后被覆盖。

业务客户端的 Redis 协议 `CONFIG` 命令仍不开放。当前版本不支持通过业务 Redis 连接执行 `CONFIG SET proxy_qps_limit ...` 修改限流阈值。

## 观测

开启 QPS limit 或 core 下发过 revision 后，proxy stats JSON 中包含 `qps_limit` 字段：

```json
{
    "qps_limit": {
        "revision": 1,
        "limit": 20000,
        "enabled": true,
        "accepted": 123456,
        "rejected": 89
    }
}
```

其中 `accepted` 和 `rejected` 是当前 proxy 进程内累计计数。`rejected` 只表示 QPS limiter 拒绝的请求数量，不等同于后端 Redis error 数。

## 真机验证脚本

[ENV-05 单机](validation/env05_linux_regression_zh.md#单机功能覆盖)的 QPS 12 项通过，含拒绝请求未增加后端计数、重启重放。`ops-rate`、`ops-policy-rollout` 和 `ops-ip-access` 也已验证。上述结果只用于核对策略功能，未测吞吐上限。

用七组不匹配反例验证多维交集，对照上行拒绝和下行延迟。两台 Proxy 分别验证观察、单节点执行、保留计数的补发、回滚、名单试算、并发名额释放和建连速率恢复。

[联调用例](validation/script_coverage_zh.md)包括 `ops-rate`、`ops-policy-rollout`、`ops-ip-access`。

[API 验证脚本](../scripts/validation/qps/run_qps_limit.py)有 12 项检查，覆盖突发与回填、非法限额、关闭、重启重放、AUTH / QUIT 豁免和清理。`qps-backend-writes` 在限额为 1 时对每个 Proxy 连发 10 条 INCR，要求 1 条成功、9 条拒绝，核对 Proxy 计数、全部主库的 `cmdstat_incr` 增量和最终键值。为避免混入其他写入，请使用没有其他客户端的一次性环境。

- 浏览器：[`../scripts/validation/browser/tests/qps-limit.spec.js`](../scripts/validation/browser/tests/qps-limit.spec.js)，覆盖 0 -> 3 -> 0 的 Console 编辑与回读。
- 实测差异：`PUT /api/topom/proxy/qps-limit/{xauth}` 成功时一律返回 `sync_status="ready"`，`proxy_sync_failed:<token>` 只能通过随后的 GET 观测；proxy stats 无 xauth 路径是 `GET /proxy/stats`（带 xauth 为 `/api/proxy/stats/{xauth}`）。
- 实测差异：`AUTH` / `QUIT` 不限流，但 `PING`、`ACL WHOAMI`、`INFO`、`SELECT`、`CLIENT LIST` 等本地命令会被限流（上文只提了前者）。
- [脚本约定](../scripts/validation/README.md#运行约定)与[历史验证记录](validation/README.md#真机环境记录)。

## 多维限流

在「安全与限流 → 治理策略 → 多维限流」增加规则。原有进程总 QPS 上限先判断，接着执行新规则，再进入缓存和路由。两者默认均不限制。额度按单 Proxy 独立计算。认证失败的请求不进入新规则，AUTH 和 QUIT 始终豁免。命令的后端权限仍由原 ACL 路径校验。

### 接口与版本

`GET /api/topom/policies/{xauth}/rate-limit` 返回目标 `revision`、`rules`、最近 8 个 `history` 版本和各节点的 `proxies` 回执。管理面包含明文匹配条件，应限制访问权限。以当前版本作为 `expected_revision`，向同路径 PUT 全量规则。例如首次启用以下观察策略。

```json
{
  "expected_revision": 0,
  "rules": [
    {
      "id": "orders", "priority": 10, "mode": "observe",
      "match": {"source": "192.0.2.0/24", "user": "order", "db": 0, "access": "read", "key": "order:", "key_type": "prefix"},
      "qps": 5000, "burst": 1000, "max_request": 65536, "input_bps": 1048576, "output_bps": 4194304
    }
  ]
}
```

- `targets` 是 Proxy token 数组，留空表示当前及后续纳管的全部节点。单条规则可设 `disabled`，定时用 Unix 秒 `starts_at`（含）和 `expires_at`（不含），0 表示不限。无需 Core 在线即可到期。确保节点时钟同步。
- 规则 ID 唯一。按 `priority` 从高到低，同级按提交顺序，`observe` 和 `enforce` 各取首条匹配规则。仅观察统计模拟拒绝与模拟延迟。每类最多 128 条，规则 JSON 压缩空白后最多 64 KiB。
- 以 `{"expected_revision":1,"retry":true}` 补发当前版本。重复下发不重置额度。以 `{"expected_revision":1,"rollback":0}` 回滚，生成新版本并保留原始时间和节点范围。显式提交 `rules: []` 清空。空请求、null、冲突版本、重复或未知字段均拒绝。
- 目标和历史一起保存在 `/codis3/{product}/policies/rate-limit`。部分下发失败后目标仍然有效。节点状态为 `ready`、`behind`、`unconfirmed`、`unsupported` 或 `conflict`。定期采样向支持该策略的落后节点补发。已有进程在管理面故障时保持当前策略，新进程在纳管时重放。混合版本应先向已支持的节点灰度，旧节点不会执行限流。运行态接口 `/api/proxy/policies/{xauth}/rate-limit` 仅用于管理面同步与查询。

### 语义与限制

各条件取交集。`source` 支持 IP 或规范 CIDR。`user` 是 ACL 账号，未使用 ACL 时为 `default`。`command` 是已注册命令，`access` 可取 read 或 write，可能写入按写处理。键支持 exact、prefix 和仅含一个星号的 glob。二进制键可传 `key_base64: true`。按 [键提取规则](../pkg/proxy/traffic_keys.go) 识别，未知键语法不匹配键、slot 或 Group 条件。多键请求任一键同时满足键、`slot`、`group` 即命中整条命令，只扣一次额度。Group 取准入时的路由快照。slot 迁移期间请优先按 slot 保护。

QPS 与输入字节使用独立令牌桶。默认桶容量为一秒额度，可用 `burst` 覆盖 QPS 桶容量。输入按原始帧或重编码 RESP 长度计算。超出 `max_request`、QPS 或输入额度，整条请求在转发前返回 `ERR proxy rate limit exceeded`。下行字节按有序回复计费，容量为一秒，软限速每条最多延迟 250 ms，封顶计入 `capped`。大回复或并发高时可超过目标带宽，已执行的写入仍返回原结果。Reactor 只暂停相关连接。节点计数随进程重启或规则变更清零。

实现见 [匹配](../pkg/proxy/policy_match.go)、[准入和输出](../pkg/proxy/rate_policy.go)、[版本下发](../pkg/topom/topom_policy.go) 及 [控制台](../cmd/console/assets/policies.js)。以上功能与原 QPS 真机记录分开验收。

## 后端工作量与入口计费

[请求成本](../pkg/proxy/request_cost.go)随原生指标开启，口径见[共享字典](shared/otel_metrics_zh.md#proxy-请求成本)。命令通过前端准入后才建立观测。缓存全命中、实际分组与逐键回退分别按 0、分组数与未命中项计计划值。预估不是预留，一次多键请求仍只消耗一次前端 QPS 额度。

- [共享队列](../pkg/proxy/backend.go)取得位置后、发布前接手。空闲写端、已选定的独享连接和 Reactor 同样在不可撤销的交接点计入。按对象去重连接，不能由派发数推断已送达或已提交。
- [拆分打包](../pkg/proxy/shared_split.go)保留各帧引用。首个回复错误后继续收齐，断流释放剩余帧。发布方持有一份引用直至派发结束。最后一个持有者才记录整条请求，按键序返回原结果。
- [管线输入](../pkg/proxy/pipeline_budget.go)单独管理。前端放弃并释放最后一份输入后，迟到的队列清理不能再次扣减。后端仍持有的帧要等其完成，待读回复不再占用后端额度。见[交接及实收测试](../pkg/proxy/request_cost_test.go)。
- 没有新增拒绝、额度配置或调度。性能范围与可选限制留给 [KIBI-0015](issues/0015-request-cost.md) 的后续隔离验证。

## IP 连接保护

「安全与限流 → 治理策略 → IP 连接保护」管理 `connection-limit`，支持上文相同的灰度、定时、补发和回滚机制。与多维限流独立计版本。向 `/api/topom/policies/{xauth}/connection-limit` PUT 以下内容，可在首次发布时观察某个网段中每个 IP 的建连情况。

```json
{
  "expected_revision": 0,
  "rules": [
    {"id":"example","mode":"observe","source":"192.0.2.0/24","max_online":80,"new_per_second":20,"burst":40}
  ]
}
```

- `source` 可设 IP 或规范 CIDR，留空时匹配所有 TCP 来源。每个代理按对端 IP 独立计数，IPv4 映射地址自动归一。NAT、上游代理和负载均衡器可能把多个客户端合并成同一个来源。Unix socket 不适用。
- 原全局 `proxy_max_clients` 先检查。在注册锁内对每个来源判断 `max_online`（并发连接数）和 `new_per_second`（建连速率）。两者至少设置一项。突发额度 `burst` 默认等于每秒速率。关闭连接只归还在线名额。启用前已有的连接计入在线数，调低额度不会断开已有连接。
- 每种模式按优先级选择第一条匹配规则。执行模式超限时立即返回 `ERR proxy connection limit exceeded` 并断开，观察模式只记录 `would_reject`。每种模式最多记录 16384 个未恢复速率额度的规则与 IP 组合。满载时新来源按超限处理，计入 `saturated`。过期记录按建连请求回收。在线 IP 表的大小受实际在线连接数约束。
- 本规则在 AUTH 前生效，不限制 Core 的管理连接。先用单节点观察验证 NAT 影响，再启用执行模式。见 [连接策略](../pkg/proxy/connection_policy.go) 与 [注册表](../pkg/proxy/client_list.go)。

## IP 访问控制与地址组

在「安全与限流 → 治理策略 → IP 访问控制」创建地址组模板，再选择放行、拒绝或白名单。新策略默认仅观察。向 `/api/topom/policies/{xauth}/access-control` 发布或回滚的格式与多维限流相同。例如，以下规则在本机回环和示例网段外模拟拒绝连接，并排除网段内的一个地址。

```json
{
  "expected_revision": 0,
  "rules": [
    {"id":"office","action":"group","sources":["127.0.0.1","::1","192.0.2.0/24"]},
    {"id":"permit","action":"whitelist","mode":"observe","groups":["office"]},
    {"id":"exception","action":"deny","mode":"observe","sources":["192.0.2.42"],"priority":10}
  ]
}
```

- `group` 只定义地址集，不产生准入动作。地址为单个 IP 或规范 IPv4、IPv6 CIDR。组支持多处复用，不可嵌套或单独定时。规则可同时引用多个地址组和直接地址，取并集。不能删除仍被引用的组。变更组和规则在同一版本下发。每项最多 256 个直接地址，每条规则最多 32 个组，全策略展开不超过 4096 个地址项。
- 按优先级从高到低，同级按提交顺序。观察和执行各取第一条直接命中规则。allow 和 whitelist 命中放行，deny 命中拒绝。每种模式只要有生效中的 whitelist，未命中任何规则时默认拒绝，计入该模式优先级最高白名单的计数。只有 allow 规则时，未命中仍可访问。可在高优先级 deny 上设置 expires_at 做临时封禁，过期后回到下一条适用规则。
- `POST /api/topom/access-preview/{xauth}` 传入 `{"ip":"192.0.2.42","rules":[...]}`，按当前时间和各节点 token 试算假设版本，返回 allowed、rule、fallback、would_deny 和 observe，不改动配置或计数。试算不代表实际下发成功。请先核对业务 NAT、负载均衡器和探活流量的真实 TCP 来源，再在单台 Proxy 观察和执行。旧版节点不会自动获得访问保护。
- 在连接总数检查后、IP 连接预算和身份验证前判断。拒绝时回复 `ERR proxy access denied` 并断开。只影响新 TCP 会话，保留现有会话，不影响管理端口和 Unix socket。要清理已有连接请在会话页核实并单独终止。

## 高危命令管控

「安全与限流 → 治理策略 → 高危命令管控」支持观察、执行、定时、按节点灰度、补发和版本回滚。使用 `/api/topom/policies/{xauth}/command-control`。例如，仅观察指定账号对特定前缀的删除操作。

```json
{
  "expected_revision": 0,
  "rules": [
    {
      "id": "delete-guard", "mode": "observe", "action": "deny", "commands": ["DEL", "UNLINK", "GETDEL"],
      "match": {"user": "app", "db": 2, "key": "order:", "key_type": "prefix"}
    }
  ]
}
```

- commands 指定 1–64 个不重复的命令，忽略大小写。可用单个 match.command 代替列表。支持已注册的开放命令、具有显式配置开关的命令、指定子命令（如 CLIENT|KILL、XGROUP|DESTROY、MEMORY|USAGE、SCRIPT|LOAD、SCRIPT|EXISTS）及类别。类别为 @all（所有经此入口鉴权的命令）、@read、@write（含可能写入）、@script（EVAL、EVALSHA 及其只读形式，以及 SCRIPT）、@unknown（未注册的命令）。AUTH、QUIT 不参与。静态禁用的命令不能通过动态例外开启。
- 认证后先判断命令规则，再检查 QPS 和字节额度，随后才进入缓存、镜像和路由。观察和执行各自按优先级取首条命中。deny 命中执行模式返回 `NOPERM command denied by proxy policy`，计入 rejected。仅观察计入 would_reject。allow 仅跳过本类别下更低优先级的规则，不能代替 ACL 授权或绕过限流。
- match 与多维限流共用匹配语法。拒绝条件按任一声明键命中整条请求处理，多键不会部分执行。放行例外仅允许账号、来源、DB、命令和读写类别限制。未识别的键语法、脚本内部动态访问的键不能按键判断，需要禁止整类命令时不要附加键条件。
- 临时禁用可设置 expires_at。已有连接下一条命令即应用新版本，已送达后端的请求不撤回。审计和条件追踪使用 policy_denied / COMMAND_DENIED 区分这类拒绝。
