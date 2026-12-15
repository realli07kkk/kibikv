# KibiKV Proxy 热 key 缓存

KibiKV Proxy 支持对显式配置的 string 热 key 做进程内短 TTL 读缓存。该能力默认关闭，用于缓解少量高频 `GET` / `MGET` 请求对后端 Redis 的读放大。

## 自动热点准入和退出

入口为「安全与限流 → 治理策略 → 自动热点缓存」。默认没有自动规则。先用观察模式检查候选数量、读写比例和溢出，再选择少量节点执行。仅业务明确允许读取 TTL 内旧值时启用执行模式。控制台的流量采样与本策略独立。手动规则和静态白名单优先。

`GET /api/topom/policies/{xauth}/auto-cache` 查看版本和节点反馈。PUT 沿用治理策略的修订号、补发、停用和历史回滚。规则及前缀会保存在协调器的策略历史中，勿在前缀中填写敏感内容。下例仅观察。

```json
{"expected_revision":0,"rules":[{"id":"catalog","mode":"observe","db":0,"prefix":"catalog:","window_seconds":10,"min_reads":100,"max_writes":0,"min_hit_percent":30,"ttl_ms":200,"max_value_bytes":8192,"max_keys":16,"accept_stale":false}]}
```

- DB 必填。前缀为非空文本，最多 128 字节，同 DB 的有效范围不能重叠。最多 8 条规则，总准入上限 128 键。执行时设置 `mode=enforce` 和 `accept_stale=true`。可用 `targets` 指定读缓存的灰度节点。只处理 1 到 512 字节的键。
- 每台 Proxy 独立统计成功的 GET 和 MGET 字符串读取，按键计数。每条规则 16 个分片，每个窗口每分片最多 128 个键，存放进程内加盐摘要和计数。候选表满时跳过新键并累计溢出。观察模式的预计准入按窗口累计，不做缓存填充。执行时按读取次数从高到低选择新候选，下一次正常读取才能填充。未存储候选原始键名。
- 窗口 5 至 60 秒，最低读取次数至少 2，写入上限最多为该阈值的四分之一。值 TTL 10 至 5000 毫秒，单值上限不超过 64 KiB，仍受进程的单值、条目数与总字节预算限制。读取不足门槛的一半、写入超限、命中率过低、值不合格时在评估时退出。槽变更会立即使原资格不可用，迁移和锁定时跳过。自动值沿用手动规则的 ACL 复核与回填校验。
- 自动规则版本分发到所有已注册 Proxy。灰度范围之外的节点也按执行规则前缀发送可枚举键的写后失效。所有节点都要开启 `hot_key_cache_broadcast_enabled` 并绑定 Dashboard。每 3 秒核对进程、版本和摘要、回调地址、在线状态及采样新鲜度。出现不一致时主动暂停，联系不上时授权最迟 12 秒到期。采样新鲜度上限取采集超时的 3 倍与 10 秒的较小值。时钟需同步。广播队列丢弃或回调失败使来源节点暂停 15 秒，Dashboard 采集到该状态后暂停其他节点。
- EVAL、EVALSHA 和 FCALL 仍清空本机当前 DB 的缓存。显式声明的键参与自动缓存写入计数，成功回复后按规则广播这些键。失效通知仍为尽力而为，脚本对未声明键的写入、绕过代理直写、通知延迟和采样间隙都可能产生 TTL 内旧读。自动规则会增加命中前缀的解析、哈希和广播负载。请观察 `automatic.state`、`eligible`、`keys`、`exit_reasons`、广播失败和预算拒绝。停用或回滚会清除对应自动值与候选状态。手工清理值则保留策略，后续访问可再填充。
- 策略执行见 [auto_cache.go](../pkg/proxy/auto_cache.go)，授权条件见 [topom_auto_cache.go](../pkg/topom/topom_auto_cache.go)。本地回环用例 `TestAutoCacheClusterLease` 覆盖灰度外写入、通知后回读、节点失联和回滚。

## 驻留条目、预算和实际收益

在「在线诊断 → 限时热键缓存 → 驻留与收益」按节点查看。静态缓存和临时规则共享一个进程级预算。配置 `hot_key_cache_max_bytes = "64mb"` 可增加字节限制。默认 `"0"` 继续使用条目数和单值上限。新配置从重启 Proxy 后生效。

按键长度、解码值容量、预编码回复帧容量及条目、键、回复和指针的固定结构大小计费。帧按长度单独分配。先预留增量再发布，预算不足时按 Clock 淘汰，单次填充最多尝试淘汰 64 项，超大或仍无空间时跳过填充并累计预算拒绝。已过期但未回收的条目仍占预算。Go 分配器、map 桶、临时编码、索引以及排队回复仍持有的旧值不计入，进程内存限制应另行规划。

- `cache_usage` 和规则视图的 `usage` 提供 `entries`、`resident_bytes`、`budget_bytes`、`budget_rejected`、`served_keys`、`served_bytes` 和 `avoided_requests`。后 3 项只在通过授权和有效性复核后计数。完整命中一次 GET 或 MGET 算节省一次逻辑读取，部分命中只统计命中的键和字节。按此口径无法推算分片内聚合、授权请求或实际 QPS 降幅。
- 临时规则展示各键从生效至今的命中率和自上次刷新后的增量命中率。没有可比数据时显示横线。历史监控另存节点和集群驻留字节及节省读取速率，无键名。
- `GET /api/topom/proxy/cache-entries/{xauth}?target=<token>&limit=50` 只查一台 Proxy。可按 `db`、`slot` 过滤，每页 1 至 128 条，翻页用上次返回的 `next` 作为 `after`。只显示采集时未过期且槽版本相符的条目。剩余毫秒是快照，填充编号和带盐指纹在进程重启后重置。多页查询期间可能发生替换或过期。
- 清理只使缓存值和在途回填失效，不删除后端数据，也不撤销规则。清理后下一次读取可以重新填充。操作会增加后端读负载，建议从单个节点开始。使用下面的规则 PUT 接口并带上最新 `expected_revision`、`target`、`db`、`confirm_clear=true` 和 `accept_stale=false`。
  - `clear_entry` 指定单台 Proxy 及查询结果的 `entry_id` 和 DB。编号已过期或已被替换时移除数为 0。
  - `clear_key` 另传 `key_base64`，按 DB 和原始键清理目标节点或 all。
  - `clear_all` 使用 `db=0` 作为固定占位，清理指定节点或 all 的所有数据库。
- 核对 `targeted`、`confirmed` 和各节点的 `cleared.removed`、`cleared.bytes`。离线、旧版或超时节点不会被计为确认。多节点操作不保证原子性，确认后新的业务读也可能立即重新填充。

## 控制台限时规则

在 KibiKV Console 的「在线诊断 → 热点与流量」选择「可评估短缓存」，或从「限时热键缓存」手动添加。建议先选择一个 Proxy，观察目标键的命中、后端命令量、客户端 P99 与非热点开销，确认业务接受短暂旧值后再扩大范围。实际收益取决于读写比例、值大小和 ACL 校验成本。

1. 填写精确键名，支持 UTF-8 或 Base64，长度为 1 至 512 字节。从候选进入时 DB 已固定，并用本轮盐校验键指纹。重新采集后旧指纹作废。
2. 选择单个 Proxy 或全部已注册节点，指定值 TTL（10 至 5000 毫秒）和规则时长（10 至 3600 秒）。确认允许短暂旧值后才会下发。已在静态白名单中的键不能重复添加，未分配槽、锁定或迁移中的槽不接收新规则。
3. 核对每台 Proxy 的实际状态。跨节点更新可能部分成功。网络超时后先刷新核对。执行「撤销此节点」可独立停止某节点的规则。到期和撤销会清除对应缓存，并拒绝旧令牌回填。每台节点保留最近 64 项结束记录，仅含规则元数据和统计。
4. 规则按 DB 与原始键精确匹配，适用于该代理上有权限的全部业务账号。每台 Proxy 最多 128 条，且受 `hot_key_cache_max_entries` 上限约束。动态与静态条目共享容量。动态规则的单值上限取配置值与 64 KiB 的较小值。动态规则按开始读取时刻计算 TTL，空字符串保持为空字符串，nil 不缓存。静态规则在 RESP2 下沿用原有空值编码，RESP3 下 GET 和 MGET 均返回空字符串。

运行期规则可在静态开关关闭时单独启用，不改 TOML 或 etcd。原始键仅下发到指定 Proxy，API 视图不返回原始键或值。Dashboard 重新启动后可以通过回读查看仍在运行的规则，Proxy 重启后该节点的临时规则消失。新加入节点不会自动接收旧规则。

**一致性边界**　直接写主库、失效广播关闭或失败、其他代理没有同样的缓存配置，均可能使读取返回 TTL 内的旧值。灰度时未配置该键的节点不会主动广播该键的失效。缓存不能解决副本落后，也无法保证读己之写。ACL 启用时仍对命令执行 `ACL DRYRUN`，一次命中可能仍有授权往返。只有动态规则启用时，无关的常规单键只读命令仍可走原始帧直通。写请求保留失效检查。

### 扩大范围与回滚

在「规则批次」按 ID 查看覆盖数。扩展保留原截止时间，已有相同 ID 的节点跳过下发。节点失联、重启或注册后刷新并补发即可，前提是至少一个节点仍有该规则。调整 TTL 会清除该批次的旧值和在途回填资格，保留累计计数。部分续期成功后先统一到期时间，再扩展。整批撤销对所有已注册代理执行，需核对未确认节点，离线代理的原规则最晚到原截止时间失效。

Dashboard 使用进程期随机密钥封装键，密文只跟随 Proxy 活动规则，不进入历史、统计、etcd 或控制台响应。管理端通过每轮随机挑战比较同 DB 的键。Dashboard 重启后可继续续期和撤销，扩展时若提示需要键名，请在上方输入原键并按批次操作。旧版 Proxy 无法核验的规则需先升级或逐节点撤销。对于历史遗留的同键多 ID，页面提示冲突，整批撤销包含已核实的关联 ID。同一 ID 指向不同键时只允许逐节点排查处理。

### 管理 API

`GET /api/topom/proxy/cache-rules/{xauth}` 返回当前组合修订号、逐节点配置和统计，`PUT` 必须携带读到的 `expected_revision`。目标为代理 token 或 `all`。下面以 DB 1、键 `hot` 为例，使用时替换修订号和目标标识。

```json
{"operation":"add","expected_revision":"<revision>","target":"<proxy-token>","db":1,"key_base64":"aG90","ttl_ms":250,"seconds":300,"accept_stale":true}
```

可额外指定本轮完整的 `fingerprint`。下发后核对 `rule_id`、`targeted`、`confirmed` 和各节点状态。撤销前再读取当前修订号。

```json
{"operation":"revoke","expected_revision":"<revision>","target":"<proxy-token>","db":1,"id":"<rule_id>","accept_stale":false}
```

在同一 PUT 接口使用以下操作。每次先刷新组合修订号，所有操作都携带 `db`、`expected_revision`、`target`、`accept_stale` 和目标 `id`。

| operation | 作用 |
| --- | --- |
| `expand` | 显式允许旧读，向指定节点或 all 补发。若 `needs_key` 为真，另传 `key_base64`。已有规则按 unchanged 计入 confirmed。重复 add 相同 DB、键和 TTL 也会沿用原 ID 和到期时间 |
| `renew` | 目标 all，显式允许旧读，另传 `ttl_ms` 和从现在起算的 `seconds`。仅调整原本持有该 ID 的节点 |
| `revoke_batch` | 目标 all，`accept_stale=false`，撤销整个批次，包括已验证同键的历史 ID。原 revoke 仍仅按指定 ID 撤销 |

Dashboard 通过 `/api/proxy/cache-rules/{xauth}` 与各目标 Proxy 独立校验修订号。广播状态为已连接仅说明回调地址与本地参数齐备，仍需关注实际广播失败和丢弃计数。命中字节为值的载荷，命中次数按已通过本地授权的键计，MGET 一次可包含多次命中。跳过数包含超出单值大小和过期等回填失败，不能用它推算全部回源量。

代码见 [Proxy 规则](../pkg/proxy/cache_rules.go)、[Dashboard 下发](../pkg/topom/topom_cache_rules.go)、[控制台](../cmd/fe/assets/cache-rules.js)。本地浏览器验证见 [限时规则用例](../scripts/validation/browser/tests/cache-rules.spec.js)，Linux 旧版静态缓存的结果不覆盖新增路径。

## 静态配置

在 proxy 配置中开启：

```toml
hot_key_cache_enabled = true
hot_key_cache_ttl = "1s"
hot_key_cache_max_entries = 1024
hot_key_cache_max_value_size = "64kb"
hot_key_cache_keys = ["hot-key-1", "hot-key-2"]
hot_key_cache_broadcast_enabled = false
hot_key_cache_broadcast_timeout = "100ms"
hot_key_cache_broadcast_queue_size = 1024
```

配置含义：

- `hot_key_cache_enabled` 控制静态白名单缓存，默认 `false`。临时规则由鉴权管理接口独立开启。
- `hot_key_cache_ttl` 从 Proxy 为该键开始本次读取时计算。排队、等待后端、合并回复和客户端背压都占用这一预算。回填时已过期的结果仍返回给原请求，不再入缓存。相同槽版本下，较早发起的读不能覆盖已驻留的较晚读取结果。读取发起顺序不能证明后端执行顺序，也不能消除复制滞后。
- `hot_key_cache_max_entries`：单个 proxy 进程最多保留的缓存条目数。
- `hot_key_cache_max_value_size`：单个 string value 的最大缓存大小，超过后直通返回但不缓存。
- `hot_key_cache_keys`：允许缓存的 exact key 列表，不支持通配符、prefix 或正则。
- `hot_key_cache_broadcast_enabled`：是否启用跨 proxy 写后失效广播，默认 `false`。
- `hot_key_cache_broadcast_timeout` 控制来源 Proxy 上报的超时。Dashboard 将请求预算限制在 10 毫秒至 1 秒之间，使用其中 80% 向下游发送。按目标和 DB 在 1 毫秒内合并去重，单批最多 1024 个 key、64 KiB 原始键名，最多 256 批待处理或在途，最多 16 个并发 HTTP 请求。过载记录失败并依靠 TTL 收敛。
- 手动纳管、自动上线和重新初始化都会设置回调地址。广播开启时 Proxy 统计字段 `broadcast_dashboard` 显示当前地址，空值表示尚未设置。Dashboard 在周期采样发现地址不一致时补发。
- `hot_key_cache_broadcast_queue_size`：source proxy 内部异步广播队列大小；队列满时丢弃本次广播事件，写命令响应不受影响。

## 行为边界

- 只缓存 Redis string 的完整 `GET` / `MGET` bulk value。
- 不缓存 nil bulk、Redis error、超过大小限制的 value。
- 不缓存 hash、list、set、zset、stream 或 module value。
- 不缓存 `GETRANGE`、`GETBIT`、`STRLEN`、`TTL`、`PTTL` 等派生读结果。
- [在线诊断](online_diagnostics_zh.md) 可单独采集热键、空值和本地命中。流量采集不会自行启用自动缓存策略。

## 一致性模型

缓存只存在于单个 proxy 进程内。通过同一个 proxy 执行 `SET`、`MSET`、`DEL`、`EXPIRE`、`PERSIST` 等写命令时，本地缓存会被失效；下一次读取会访问后端 Redis 并重新填充。

Legacy 会话在处理完前序写回复之前，同一条 Pipeline 中后续的 `GET` 和 `MGET` 会跳过本地缓存命中与回填，按原有路由访问后端。该处理不会改变副本读策略或多条并行后端连接的执行顺序。

客户端断开时，已入队的写仍可能执行。启用缓存的 Legacy 会话会在关闭客户端连接后等相关后端写结束，完成缓存失效。此时客户端无法从断连判断写入结果。

跨槽 `MSET`、`DEL`、`UNLINK` 可能在后续槽路由或后端执行失败前已经写入部分分片。Proxy 会等待已发出的请求结束并让涉及的本地缓存失效。整条命令仍返回错误，未确认成功的写入不广播，其他 Proxy 的旧值依靠 TTL 过期。

[可选同标签写入和恢复](proxy_protocol_extensions_zh.md#同标签写入和单键恢复)也会失效缓存。RENAME 和 RENAMENX 处理源键和目的键，MSETNX 处理每个键，BITOP 只处理目的键，RESTORE 处理被恢复的键。条件写返回 0 时也会保守失效。

如果开启 `hot_key_cache_broadcast_enabled`，写命令经过某个 proxy 并成功返回后，该 source proxy 会把可精确枚举的 DB+key 失效事件放入本地有界队列；短窗口内相同 DB+key 会合并，然后异步上报给 dashboard/topom 管理面。dashboard/topom 再调用其余 online proxy 的 admin HTTP API，让目标 proxy 检查本地 allowlist 并删除对应缓存条目。这里的“刷新”是删除旧 entry 后等待下一次读请求从后端 Redis 重新加载，不会把新 value 主动写入所有 proxy。广播 API 使用 `keys_base64` 承载 Redis key 原始字节，避免非 UTF-8 key 被 JSON string 改写。

广播链路是 best-effort：广播队列满、dashboard/topom 不可达、目标 proxy admin API 超时、部分 proxy 下线或返回错误，都不会改变客户端写命令的响应；未收到通知的 proxy 仍靠 `hot_key_cache_ttl` 收敛。客户端直连后端 Redis Server 的写入也不会触发广播。因此该能力适合能接受短时间旧值的热点读场景，不适合要求跨 proxy 强一致的 key。

如果 proxy 通过 `--fillslots` 离线方式运行，没有 dashboard/topom 管理面地址，广播会自动退化为本 proxy 本地失效 + TTL 收敛。本文中的 admin 指 dashboard/topom 管理面和 proxy admin HTTP API，不指 `kibikv-admin` 命令行工具。

slot 处于迁移或锁定状态时，proxy 不从热 key 缓存返回结果；slot 映射更新后，该 slot 的本地缓存条目会被清理。

## 观测

开启热 key 缓存或已有缓存统计时，proxy stats JSON 中包含 `hot_key_cache` 字段，可查看：

- `enabled`
- `entries`
- `hits`
- `misses`
- `stores`
- `invalidations`
- `evictions`
- `broadcast_attempts`
- `broadcast_failures`
- `broadcast_dropped`
- `broadcast_coalesced`
- `remote_invalidations`

## 真机验证脚本

静态配置的验证由 [`../scripts/validation/proxy/run_proxy_functions.py`](../scripts/validation/proxy/run_proxy_functions.py) 的 `proxy-hot-key-cache` case 覆盖（该脚本共 7 个 case，其余属 `CLUSTER NODES` / `CLIENT LIST` / Stream 与 AUTH 防暴破）：allowlist 上的 key 在 proxy 1 命中缓存并记入 `hits`，随后经 proxy 0 写入，proxy 1 在 `hot_key_cache_ttl` 内读到新值（广播失效生效），同时核对 stats 的 `hot_key_cache` 字段。配置由 case 自己写入（`hot_key_cache_enabled` / `hot_key_cache_ttl` / `hot_key_cache_keys` / `hot_key_cache_broadcast_enabled`），结束时把 proxy TOML 原文件全文写回并重启 proxy。不覆盖客户端直连后端 Redis 的写入（那条路径只靠 TTL 收敛）。

```bash
python3 scripts/validation/env/setup_cluster.py --product kibikv-validation --groups 2 --replicas 1 --proxies 2
python3 scripts/validation/proxy/run_proxy_functions.py --cluster <cluster.json>
```

- 证据：`run_proxy_functions-<run-id>.json`（默认 `.runtime/realmachine/`）；退出码 0 = 全部 case passed、1 = 有 failed、2 = 仅 blocked / skipped。
- 历史记录（改名前的版本）：2026-12-04 ENV-03 Linux 真机通过（`proxy/run_proxy_functions.py`，Valkey 9.2.1，含跨 proxy 广播失效）；2026-11-28 macOS 冒烟只作预检。记录见 [validation/functional_regression_zh.md](validation/functional_regression_zh.md) §6.7。
