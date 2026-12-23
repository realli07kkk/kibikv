---
title: 高危命令管控
weight: 70
description: 在指定账号、DB 和键范围内观察或拒绝危险操作，区分策略拒绝与 ACL 权限不足。
---

「安全与限流 → 治理策略 → 高危命令管控」可以在不轮换业务密码的情况下临时拦截命令。它在认证后、QPS 和带宽限制前执行。需要长期分配账号权限时使用[统一 ACL](../acl/)。

## 观察某个服务对订单键的删除

1. 新增规则，选「仅观察」和「拒绝」。用「填入删除命令」选中 `DEL`、`UNLINK`、`GETDEL`。
2. 限定账号、DB 和键前缀 `order:`，选择灰度节点和有效期。只在隔离环境使用可丢弃的测试键。**观察模式仍会执行原命令**，不要用真实业务数据试删。
3. 预览后发布。核对命中和 `would_reject`。确认正常清理任务没有误命中，再按需要切到执行。
4. 执行模式下被拒绝的命令返回 `NOPERM command denied by proxy policy`。可在[条件追踪](/docs/monitoring/trace/)和[审计日志](/docs/security/audit/)中对照请求结果。

## 检查遗漏与误拦截

- 多键命令任一声明键满足拒绝条件，整条请求都会被拒绝。脚本内部动态拼出的键无法按这个条件判断。需要限制脚本类别时，考虑 `@script` 并审查其覆盖范围。
- 可以按子命令设置规则，例如 `CLIENT|KILL`、`ACL|WHOAMI`、`PUBSUB|NUMSUB`、`COMMAND|INFO`。Sentinel 的 GET-MASTER-ADDR-BY-NAME 和 GET-PRIMARY-ADDR-BY-NAME 共用同一条匹配规则。`AUTH` 和 `QUIT` 不参与。例外放行可限定账号、来源或 DB，不能限定键、slot 或 Group。高优先级放行只跳过同类别更低优先级的规则，无法绕过 ACL、限流或代理静态命令限制。
- 已有连接从下一条命令开始使用新版本，已发往后端的操作不会撤回。结束处置时[停用或回滚](../policies/)，核对版本和拒绝增量。
