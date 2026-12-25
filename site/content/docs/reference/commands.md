---
title: 命令兼容性
weight: 10
description: 把 Redis 命令清单分为可路由、需复核和已阻止三类，检查开关、标签与权限。
---

## 离线预检

在与部署版本一致的 KibiKV 源码目录中，使用 Python 3 执行。输入可以是脱敏的 `INFO commandstats` 文本，也可以每行只写一个命令名。子命令用 `CLIENT|LIST` 这样的完整名称，`FUNCTION|LOAD` 会直接标为阻止。无需连接实例，不要输入请求参数。发布函数库请走[独立的管理入口](../../operations/parameters/#管理-valkey-函数库)，再按需开放业务调用。

```sh
printf 'GET\nSINTER\nKEYS\n' | python3 scripts/validation/proxy/check_commands.py -
```

这个示例有意包含一条禁用命令，预期退出码为 1。

| 输出 | 示例 | 怎么处理 |
| --- | --- | --- |
| `routed` | `GET` | 已知单键路由，仍需验证数据类型和权限 |
| `review` | `SINTER` | 人工核对参数、标签、子命令和功能开关 |
| `blocked` | `KEYS` | 名称未知或明确拒绝，先确认替代方式 |

检查实际清单时，用 `python3 scripts/validation/proxy/check_commands.py --strict commandstats.txt`。普通模式遇到未知或拒绝项返回 1，严格模式还会对待复核项返回 1。输入为空或格式错误返回 2。

## 未知扩展如何处理

旧配置继续按首个参数尝试路由未知命令。上线前从应用收集实际命令，逐项核对后端实现与键位置。若要拒绝未登记命令，可在一台已从流量入口移除的 Proxy 上配置以下模式并重启。

```toml
proxy_unknown_commands = "reject"
proxy_single_key_extensions = []
```

确认扩展只访问一个键且该键是首个参数后，才把命令名加入列表。最多 256 项，名称忽略大小写，不能重复或覆盖内置命令。登记不会安装扩展或授予权限，仍按可能写入和 `@UNKNOWN` 处理，不能用于事务或客户端跟踪。无键、多个键或动态选键的扩展不能这样声明。

验证已知读写、拒绝未登记命令的 `ERR unregistered extension command` 和实际目标键。离线表不读取实例自己的登记列表。回退时恢复原配置，`proxy_unknown_commands = "legacy"` 恢复旧兼容方式。

## 在线查证

客户端需要 `CLIENT TRACKING` 或 `CLIENT CACHING` 时，先检查[失效推送与连接预算](../../operations/proxy-tuning/#启用客户端缓存失效)。

应用需要确认写入复制或落盘时，先看 [WAIT、WAITAOF 的会话和配额要求](../../operations/proxy-tuning/#确认复制和落盘)。

连接池如需归还前清理连接或解除等待，先确认 [RESET 和 CLIENT UNBLOCK](../../monitoring/sessions/#解除等待或重置会话) 已分别开启。

先用 `COMMAND INFO GET CLIENT|LIST CONFIG|SET` 核对可见范围。第三项应为空。用 `COMMAND LIST FILTERBY PATTERN 'client|*'` 观察当前代理开关。命令发现不代替权限和同标签检查。`PING hello` 可回显消息，`INFO server memory` 查一台后端。形如主机加端口的首参保留按地址探测语义。

例如 `CLIENT LIST USER default DB 0 NOT-TYPE pubsub SKIPME yes` 查看本 Proxy 上符合所有条件的其他连接。可按 IP、ID、NAME、ADDR、LADDR、LIB-NAME、LIB-VER、FLAGS 和对应 NOT- 条件筛选。MAXAGE、IDLE 输入正秒数，匹配年龄或空闲时间达到阈值的会话。`TYPE primary` 和 `master` 等价，代理没有该类客户端。过滤条件不要重复。

协议断连需开启 `client_extensions_enabled` 与 `client_kill_enabled`。默认只可精确指定一个 ID 或地址。需要按组合条件批量操作时再开启 `client_kill_filter_enabled` 并限制账号权限。务必先用相同条件 LIST 检查范围，优先逐个 ID 操作。KILL 总会跳过调用者。关闭新增开关并重启即可恢复精确断连限制。

## 常见限制

- `CONFIG`、`FLUSHDB`、`FLUSHALL`、`BGSAVE`、`SHUTDOWN` 等管理操作不能通过业务端口执行。需要遍历键时先评估下表中的 `SCAN` 选项。
- 一些命令会拆分，另一些命令要求所有声明键（含目标）在同一迁移单元。使用[同一标签](/docs/development/)，未加标签时只能重复同一个键。
- 先对照[配置默认值](/docs/reference/defaults/)再测试客户端首次连接、重连和超时。即使 Server 本身支持某条命令，Proxy 仍可能限制参数和路由。

## 升级前检查写入目标

- 已启用 `same_tag_writes_enabled` 的入口会增加 `MSETEX`。先核对业务权限。演练时执行 `MSETEX 2 basket:{42} 1 saved:{42} 2 NX EX 60`，两个键均不存在时返回 1，任一已存在则返回 0。不要拆成多条写入。
- 排序和地理写入要给目标键加与源键相同的标签。可用 `SORT_RO orders:{42} BY weight:{42}:* GET #`，不能把星号放到标签前。旧版本写入后读不到的键应先核对各主库的 slot 归属，不要盲目重写。
- `PFDEBUG` 只允许有键的子命令。需要变更节点 SIMD 设置时走节点管理渠道。`LOLWUT` 查询 slot 0 主库。已使用命令管控的集群可按 `ACL|WHOAMI` 单独配置策略。

## 启用跨 slot 查询前

在单台已隔离的入口上核对[跨 slot 求交示例](/docs/development/#在隔离环境验证跨-slot-求交)。按[配置默认值](../defaults/)检查 `cross_slot_max_keys`、`cross_slot_max_primaries`、`cross_slot_max_results` 和 `cross_slot_max_bytes`。重复键也计入键数。`cross_slot_timeout` 包含等待前序请求、建连、认证、读取和汇总时间，超过 `cross_slot_concurrency` 的进程并发上限时返回 `BUSY`。

LCS 每个输入最长 64 KiB，矩阵最多 2,097,152 个单元。集合、有序集合和 LCS 还需按实际读取方式授予 SSCAN、TYPE 与 ZSCAN 或 GETRANGE 权限。先验证超限和拒绝路径，再扩大流量。

## 命令与能力限制表

{{< include file="shared/proxy_commands_zh.md" >}}

预检只识别命令名。上线前请在隔离集群验证真实参数、脚本中的键和账号权限。
