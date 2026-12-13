# KibiKV Proxy AUTH 防暴力破解

KibiKV Proxy 支持对客户端 AUTH 失败按来源 IP 做临时锁定，覆盖 `session_auth` 单密码模式和 KibiKV ACL 模式。该能力默认关闭。

## 配置

在 proxy 配置中开启：

```toml
session_auth = "secret"

session_auth_bruteforce_enabled = true
session_auth_bruteforce_max_failures = 5
session_auth_bruteforce_lock_duration = "60s"
session_auth_bruteforce_admin = false
```

配置含义：

- `session_auth_bruteforce_enabled`：是否开启本 proxy 进程内的 session AUTH 失败保护，默认 `false`。
- `session_auth_bruteforce_max_failures`：同一客户端 IP 在当前失败周期内允许的连续错误次数。达到该次数后，该 IP 会被锁定。
- `session_auth_bruteforce_lock_duration`：锁定持续时间。超过该时间后，下一次 `AUTH` 会自动解除锁定并重新校验密码。

在单密码模式下，`session_auth = ""` 表示客户端无需认证，AUTH 不计入失败次数。启用 KibiKV ACL 后，guard 按 ACL 认证的结果计数，与 `session_auth` 的值无关。

## 行为边界

- 保护范围只覆盖 KibiKV Proxy 的客户端 `AUTH` 命令，不影响 `product_auth`、dashboard/topom `xauth`、etcd 连接文件里的 coordinator 凭据或后端 Redis auth。
- 锁定状态只存在于当前 proxy 进程内，不写入 coordinator，不跨 proxy 同步，proxy 重启后清空。
- 每个 Proxy 最多跟踪 4,096 个来源 IP。失败记录与锁定记录按到期时间分别维护。认证时立即检查当前来源是否到期，记录失败时分批清理其他过期项，读取统计时清完已到期的记录。达到上限时优先淘汰最近一次失败时间最早的未锁定来源。如果全部来源仍被锁定，则暂时拒绝新来源的认证，直到有锁到期或手动解锁。IPv6 来源按去掉区域标识后的地址计数。
- 锁定期间，单密码模式拒绝该 IP 未认证连接的 `AUTH`。ACL 模式还会拒绝已认证连接的重新 `AUTH`。
- IP 锁定保留已有会话身份。ACL 模式下被拒绝的重新 `AUTH` 也保留原身份。
- 如果 proxy 前面有 NAT、四层负载均衡或代理，多个真实客户端可能在 proxy 视角共享同一个来源 IP。
- AUTH 失败按 IP 分开计数，不按 ACL 用户名计数。另有独立的[新连接 IP/CIDR 访问控制](proxy_qps_rate_limit_zh.md#ip-访问控制与地址组)，手动解除 AUTH 锁定不会更改连接规则。

## 观测

开启该能力或已有统计时，proxy stats JSON 中包含 `session_auth_bruteforce` 字段，可查看：

- `enabled`
- `tracked_ips`
- `locked_ips`
- `failures`
- `locks`
- `unlocks`
- `saturated` 统计全表锁定时拒绝新来源认证或并发认证失败无法登记的次数。

stats 不包含完整 IP 列表，也不会输出客户端提交的密码。锁定和自动解锁事件会写入 proxy 日志，日志中只包含来源 IP、失败次数和锁定截止时间。

## 控制台与手动解锁

「安全与限流 → AUTH 防暴破」显示各 Proxy 的开关、连续失败阈值、锁定时长、跟踪来源数、锁定来源数、锁定表满次数及其他累计计数。未响应的节点单独标出。普通 stats 始终不含来源明细。

- 查看明细和手动解锁需在 Proxy 额外启用 `session_auth_bruteforce_admin = true`，重启后生效，仅开放给受信管理网络。未启用时控制台只有汇总。管理入口沿用 xauth 鉴权。
- GET `/api/topom/auth-guard/{xauth}`，可用 target 指定 Proxy token，ip 精确过滤 IPv4 或 IPv6，locked 默认为 true，设 false 同时查看未到阈值的来源。page 从 1 起，每节点每页 50 项，锁定优先，按到期时间排序。until_ms 为 Unix 毫秒。未锁定行没有 lock_id。
- 核实来源、NAT 影响和目标节点后，同路径 PUT `{"confirm":true,"token":"节点标识","boot":"进程标识","ip":"192.0.2.23","lock_id":"7"}`。四项标识来自同一条查询结果，lock_id 使用字符串。拒绝通配、进程重启、锁定已失效、锁定编号变化和重复解锁。单 Proxy 路径为 `/api/proxy/auth-guard/{xauth}`。管理面未确认时先刷新核对。
- 手动解锁只清除此节点当前锁定和对应失败累计，允许重新认证，不替客户端登录。历史累计 failures 和 locks 不回减。manual_unlocks 与自动到期 unlocks 分开统计。启用监控后 Dashboard 记录 auth_unlock 事件，事件不含来源 IP。启用本地审计后可查管理操作和结果。

## 真机验证脚本

本能力没有独立脚本，由 [`../scripts/validation/proxy/run_proxy_functions.py`](../scripts/validation/proxy/run_proxy_functions.py) 的 `proxy-auth-guard` case 覆盖（该脚本共 7 个 case，其余属 `CLUSTER NODES` / `CLIENT LIST` / Stream 与热 key 缓存）：连续 3 次错误 `AUTH` 后来源 IP 被锁定，锁定期间用正确密码 `AUTH` 仍返回 `ERR too many invalid AUTH attempts, try again later`，等 `session_auth_bruteforce_lock_duration=2s` 过去后自动解锁并认证成功，同时核对 stats 的 `locks` / `locked_ips` / `unlocks`。case 临时把 proxy 切到 `session_auth` 模式并关闭 `codis_acl_enabled`，结束在 `finally` 里把 proxy TOML 原文件全文写回并重启。不覆盖 ACL 模式下的锁定分支、NAT 后共享 IP 与新增的管理页与手动解锁。

```bash
python3 scripts/validation/env/setup_cluster.py --product kibikv-validation --groups 2 --replicas 1 --proxies 2
python3 scripts/validation/proxy/run_proxy_functions.py --cluster <cluster.json>
```

- 证据：`run_proxy_functions-<run-id>.json`（默认 `.runtime/realmachine/`）；退出码 0 = 全部 case passed、1 = 有 failed、2 = 仅 blocked / skipped。
- 历史记录（改名前的版本）：2026-12-04 ENV-03 Linux 真机通过（`proxy/run_proxy_functions.py`，Valkey 9.2.1，锁定与到期解锁）；2026-11-28 macOS 冒烟只作预检。记录见 [validation/functional_regression_zh.md](validation/functional_regression_zh.md) §6.7。
