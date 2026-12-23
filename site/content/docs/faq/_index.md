---
title: 常见问题
weight: 110
description: 按现场症状排查控制台、拓扑、客户端、监控与迁移问题。
---

## 控制台能打开，为什么看不到真实数据？

检查地址中有无 `mock=1`，它会启用演示数据。真实环境检查 FE 的 Dashboard 清单或 etcd 发现地址、登录账号的产品角色和 Dashboard 的活动状态。演练集群使用 `9090` 端口，步骤见[本地建群](/docs/quick-start/cluster/)。

## 怎样判断是哪一层限流？

| 业务返回或现象 | 优先检查 |
| --- | --- |
| `ERR proxy access denied` | [IP 准入规则](/docs/operations/ip-access/) |
| `ERR proxy connection limit exceeded` | [单 IP 并发与建连速度](/docs/operations/connection-limit/) |
| `ERR proxy qps limit exceeded` | [每台 Proxy 的总 QPS](/docs/operations/proxy-qps/) |
| `ERR proxy rate limit exceeded` | [多维限流的请求大小、输入额度和 QPS](/docs/operations/rate-limit/) |
| `NOPERM command denied by proxy policy` | [高危命令管控](/docs/operations/command-control/) |
| 登录后只能访问部分键，或 SELECT 后 DB 不变 | [ACL 权限和 DB 绑定](/docs/operations/acl/) |

## PING 成功，为什么 SET 还失败？

先确认连接的是 Proxy 业务端口。用 `SLOTSHASHKEY` 确认目标 slot，在「slot 分片」检查它是否已分配、锁定或正在迁移。`TRYAGAIN slot is locked` 表示该 slot 当前受限。再核对后端健康、写权限和策略。不要对未知结果的写入无限重试。

## SDK 报 HELLO 或 CLIENT 命令不可用

检查客户端实际发出的握手。先选普通模式、RESP2，按需调整客户端自动上报。需要 RESP3、连接命名或 Cluster 发现时，分别核对[命令兼容性](/docs/reference/commands/)和所有入口代理的开关。

## CROSSSLOT 明明落在同一组，为什么仍然报错？

相同 Group 可能拥有许多 slot，同一 slot 也可能含有不同标签。要求同一迁移单元的命令会检查原始键或标签，目标键也参与。参考[集合求交示例](/docs/development/)。修改应用的键名不会自动迁移旧数据。

## Dashboard 启动提示已有锁，能直接删除吗？

不能凭启动失败判断锁已失效。先确认产品名和 etcd 地址，使用 `kibikv-admin --etcd-config=连接文件 --product=产品名 --show-lock` 只读查看持有者与 revision。排查重复启动和网络隔离。未确认原实例已完全退出且不会恢复前，保留锁并联系集群管理员。按[持久锁恢复流程](/docs/operations/metadata/)核对实际持有者。

## 历史监控为空，代表没有请求吗？

先看实时概览，再检查 Dashboard 是否启用了历史采集、目录是否可写、样本是否过期。跨机器部署时还需核对本地目录。参见[监控与诊断](/docs/monitoring/)。

## 迁移显示追平，可以立即切换吗？

先停写，核对每个分片的最终确认位置，再执行结束后的逐键校验与业务抽样。完整步骤见[停写与业务切换](/docs/migration/cutover/)。命令镜像可能丢失投递，不能代替这个过程。

## 已经每天归档，为什么备份仍然过期？

归档读取已有 RDB。检查各组的文件生成时间、采集时间和过期阈值。先恢复生成新快照的流程，再[归档并做恢复检查](/docs/operations/backup/)。
