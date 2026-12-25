---
title: 控制台指南
weight: 50
description: 从集群名出发，核对客户端入口、存储组和 slot 的实际归属。
---

使用[内置演示](/docs/quick-start/console/)熟悉页面，或打开本地集群的 `http://127.0.0.1:9090/`。操作前在「当前集群」中核对名称与环境。带 `mock=1` 的地址只修改模拟数据。

接入[共享 Core](/docs/operations/managed-core/) 时，管理员需要按集群 ID 分配权限。旧名称和通配权限不能直接访问共享集群。

## 在当前页面打开帮助

点击顶栏问号，查看当前页面或子页的操作要点和 Core 构建信息。管理员在 Core 设置 `docs_base_url` 后会出现对应文档、[故障排查](/docs/troubleshooting/)和[版本说明](/docs/reference/versions/)入口。部署地址可包含内网站点子路径。未设置时保留本地提示。

总览、在线诊断和 RDB 数据分析会把所选子页写入地址。交接时可复制页面地址，先确认接收方有对应集群的权限。打开时重新加载数据，历史筛选、未提交的操作和预览内容都不会随地址保存。

## 按控制台菜单找操作

| 控制台菜单 | 常用操作 |
| --- | --- |
| 集群总览 | [历史监控与导出](/docs/monitoring/history/) · [告警中心](/docs/monitoring/alerts/) · [监控链路](/docs/monitoring/coverage/) |
| Proxy 实例 | [上线、刷新与下线](/docs/operations/proxies/) |
| Group 与 Server | [添加副本与同步复制](/docs/operations/groups/) · [配置副本读](/docs/operations/read-routing/) |
| slot 分片 | [按范围迁移 slot](/docs/operations/slots/) · [容量预测](/docs/operations/capacity/) · [智能均衡](/docs/operations/balance/) · [调速](/docs/operations/migration-pace/) |
| Sentinel 高可用 | [配置 Sentinel 与主库切换](/docs/operations/ha/) |
| 安全与限流 | [ACL](/docs/operations/acl/) · [Proxy 限流](/docs/operations/proxy-qps/) · [治理策略](/docs/operations/policies/) · [AUTH 解锁](/docs/operations/auth-guard/) · [证书](/docs/security/tls/) · [审计](/docs/security/audit/) |
| 在线诊断 | [排查延迟、热点和会话](/docs/monitoring/) · [限时热键缓存](/docs/operations/hot-key-cache/) |
| 参数管理 | [对比节点、使用模板与回滚](/docs/operations/parameters/) |
| Core 高可用 | [查看 Master、选主版本与接管限制](/docs/operations/managed-core/#在-console-核对高可用) |
| 任务中心 | [定时任务](/docs/operations/tasks/) · [Proxy 滚动升级](/docs/operations/rollout/) |
| RDB 数据分析 | [单文件与多组对比](/docs/operations/rdb/) · [备份归档](/docs/operations/backup/) · [S3 校验](/docs/operations/s3/) |
| PITR 数据闪回 | [按 AOF 时间戳恢复一个组](/docs/operations/pitr/) |
| 数据迁移 | [迁移预检、同步、校验与切换](/docs/migration/) |

右上角用户菜单的「管理账号与授权」用于[控制台登录和分权](/docs/security/)。按故障现象找操作，请从[集群运维](/docs/operations/)进入。

## 找到应用地址

在「Proxy 实例」查看在线状态和业务地址。将应用配置中的主机与端口对照这一列。检查管理地址能否由 Core 访问。仅看进程存活不能确认已收到 slot 表。

![内置 Mock 的 Proxy 实例列表，可核对地址与状态]({{% image-url "console-proxies.png" %}})

## 从键定位到服务器

1. 通过业务入口执行 `SLOTSHASHKEY 'cart:{42}'`，得到 slot ID 136。
2. 在「slot 分片」找出包含 136 的区间，记下 Group ID 和是否正在迁移。
3. 在「Group 与 Server」打开对应组，核对主库地址、各副本的复制源和健康状态。读请求还可能受读路由策略影响。

![内置 Mock 的 slot 分配视图，实际组号以当前集群为准]({{% image-url "console-slots.png" %}})

## 变更前后核对

高风险操作先[导出操作计划](records/)。执行后从原任务或已刷新的状态页生成结果核对单，结合审计和实际业务证据复查。

提交均衡计划前先核对来源组、目标组和 slot 范围。如预览后拓扑发生变化，请刷新并重新评估。提交后跟踪队列，等待 slot 稳定，再用业务账号抽查读写。具体流程见[集群运维](/docs/operations/)。

真实集群中缺少操作入口时，先请管理员检查[集群角色](/docs/security/)，再核对功能开关和组件版本。
