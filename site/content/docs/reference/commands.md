---
title: 命令兼容性
weight: 10
description: 把 Redis 命令清单分为可路由、需复核和已阻止三类，检查开关、标签与权限。
---

## 离线预检

在与部署版本一致的 KibiKV 源码目录中，使用 Python 3 执行。输入可以是脱敏的 `INFO commandstats` 文本，也可以每行只写一个命令名。无需连接实例，不要输入请求参数。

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

## 常见限制

- `CONFIG`、`FLUSHDB`、`FLUSHALL`、`BGSAVE`、`SHUTDOWN` 等管理操作不能通过业务端口执行。需要遍历键时先评估下表中的 `SCAN` 选项。
- 一些命令会拆分，另一些命令要求所有声明键（含目标）在同一迁移单元。使用[同一标签](/docs/development/)，未加标签时只能重复同一个键。
- 先对照[配置默认值](/docs/reference/defaults/)再测试客户端首次连接、重连和超时。即使 Server 本身支持某条命令，Proxy 仍可能限制参数和路由。

## 命令与能力限制表

{{< include file="shared/proxy_commands_zh.md" >}}

预检只识别命令名。上线前请在隔离集群验证真实参数、脚本中的键和账号权限。
