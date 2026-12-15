---
title: 客户端会话与连接终止
weight: 40
description: 按来源、账号和积压找出异常连接，排查独享连接占用，按精确身份终止会话。
---

## 定位谁占用了连接

从「在线诊断 → 客户端会话」选择目标代理，按 IP、账号、DB、最后命令或空闲时间筛选。按 IP 或账号分组，核对无响应节点。每台代理分别分页，分组结果覆盖该节点匹配的全部连接。

- 看短连接风暴时查最近 10 个完整秒的建连统计，已经关闭的短连接也计入。页面筛选不会改变这项统计。建连提醒和 IP 备注保存在当前浏览器。
- 按 QPS 看上一完整秒，按字节看连接整个存续期的累计收发量，按积压看等待按序返回的请求。高累计量不一定表示当前仍有高流量。
- 展开「独享后端连接」，核对会话、账号、用途、后端和配额。阻塞命令、订阅和事务可能长时间占用。遇到 `BUSY`，同时核对[进程、账号和节点三个上限](/docs/operations/proxy-tuning/)。

管理接口的会话行及分组会分别统计以下字节数。零值可能省略。

- `receiving_bytes` 表示已收到、尚未交给请求的输入，包含半包。
- `request_bytes` 表示已受理、尚未释放的请求输入。`backend_bytes` 是其中已进入共享后端队列或仍在等待后端回复的部分，同一请求的多个分片只算一份输入。两列不能相加。
- `reply_bytes` 表示待交付回复的计费字节。

结合该台 Proxy 的 [Pipeline 水位与拒绝计数](/docs/operations/proxy-tuning/#用字节控制积压) 判断是否存在慢读。不要把总流量当作当前积压。

## 必须断开时

优先修复异常客户端，或先实施[新连接保护](/docs/operations/connection-limit/)，避免断开后集中重连。操作需要管理权限，并在相应 Proxy 的启动配置开启 `session_admin_kill_enabled`。该授权和 Redis 协议的 `CLIENT KILL` 分开。

1. 在当前页逐条选择，核对节点、进程、会话 ID、地址、用户和 DB。勾选后暂停自动刷新。每批最多 128 个目标。
2. 确认对阻塞、订阅及事务的影响后点击「终止已选连接」。已转发写入可能已经生效。
3. `requested` 表示已请求中断。`stale` 需重新选择，`disabled` 检查节点开关，`unconfirmed` 先查节点状态。再次查询会话与新建连接，核对是否已被应用重建。

## 从业务连接核对

`CLIENT INFO` 只看本次连接，`CLIENT LIST` 只看当前 Proxy。若确实需要业务侧精确断连，先评估权限，再同时启用 `client_extensions_enabled` 与 `client_kill_enabled`。按 ID 或地址终止只匹配当前代理上的其他连接。没有统一 ACL 时普通账号也可能调用，日常处置优先使用上面的控制台入口。

## 解除等待或重置会话

两个开关均在 Proxy 配置中设置，默认关闭，修改后重启。先在单个离线或灰度节点检查。

- 要解除独享 List、ZSet 或 Stream 等待，同时开启 `client_extensions_enabled`、`blocking_commands_enabled` 和 `client_unblock_enabled`。服务账号须可执行 INFO SERVER 和 CLIENT ID，控制账号须有 CLIENT UNBLOCK 权限。[复制和落盘等待](../../operations/proxy-tuning/#确认复制和落盘)也可解除，此时可用对应的等待开关代替阻塞开关。给控制操作预留一个独享连接。未使用统一 ACL 时，所有可调用的客户端都可能影响其他会话，先限制入口。
- 在同一台 Proxy 用 CLIENT ID 或「客户端会话」核对目标 ID。从第二个连接发 `CLIENT UNBLOCK 123 TIMEOUT`，返回 1 表示原等待按超时结束。改用 ERROR，原调用会收到 `UNBLOCKED`。返回 0 时确认是否已结束或连错代理。权限不足、配额满或状态不明时不要自动重试数据操作。
- 连接池归还前可按需启用 `session_reset_enabled`，发送 `RESET`，等到 `+RESET` 后再复用。未提交的事务和订阅会撤销，数据库恢复 0，协议回到 RESP2，名称和登录身份清空。原 ID、驱动名称和版本保留。按应用要求重新认证、选择 DB 和协商协议。
