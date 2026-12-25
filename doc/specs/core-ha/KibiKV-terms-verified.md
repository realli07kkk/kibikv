# KibiKV 术语统一核对记录

2026-12-24 · 本地工作区 acaa027e 加未提交变更 · [doc/terminology_zh.md](../../../doc/terminology_zh.md)

按原报告顺序逐组核对，47 组共 133 项显示文案和代码引用检查通过。表中位置指向本轮源码，结果属于静态核对。运行时抽查范围另列。

## 运行与兼容性验证

- 仓库 `make gotest` 通过，59 个含测试的包报告成功。随后对 Console、Admin、Core、Proxy 和配置兼容包做了不使用结果缓存的复测。
- Console 的 Node.js 回归覆盖版本校验、归档与取消、状态解释、旧 JSON 键和错误提示。46 个 Console JavaScript 文件通过语法检查。
- 用户站 96 页、64 项运维任务、中文搜索和 Agent 输出通过。额外核对生成网页中的 977 个带片段的站内链接，未发现缺失锚点。
- 监控 17 项测试通过。对比修改前模板生成的 16 个看板，296 个面板、265 个查询目标的表达式，以及筛选变量和告警映射保持一致。Core、Proxy 的默认配置与生成内容一致，解析值与改动前相同。
- 本机 Ego Lite 使用临时只读模拟接口和内置 Mock 检查页面及确认框。未提交任何操作，未进行 Linux 真机和生产集群验证。

## 按原报告顺序核对

| 序号 | 范围 | 已核对的内容 | 位置 |
| --- | --- | --- | --- |
| 01 | 角色与操作 | 高可用页使用“切换 Master”，分组概览使用“切换分组主库” | [cmd/console/assets/core-ha.js 第 15 行](../../../cmd/console/assets/core-ha.js#L15) · [cmd/console/assets/overview.js 第 817 行](../../../cmd/console/assets/overview.js#L817) |
| 02 | 角色与操作 | PITR 提示停止分组主库，列出目标地址和可用的分组信息 | [cmd/console/assets/pitr.js 第 220 行](../../../cmd/console/assets/pitr.js#L220) |
| 03 | 角色与操作 | 分别标注拓扑中的主库与 Sentinel 报告的主库 | [cmd/console/assets/resource-detail.js 第 149 行](../../../cmd/console/assets/resource-detail.js#L149) · [cmd/console/assets/resources.js 第 181 行](../../../cmd/console/assets/resources.js#L181) |
| 04 | 任务与恢复 | 归档前请操作者确认原执行节点已隔离 | [cmd/console/assets/core-ha.js 第 178 行](../../../cmd/console/assets/core-ha.js#L178) · [cmd/console/assets/tasks.js 第 138 行](../../../cmd/console/assets/tasks.js#L138) |
| 05 | 任务与恢复 | 取消本次执行并停止后续调度 | [cmd/console/assets/tasks.js 第 110 行](../../../cmd/console/assets/tasks.js#L110) |
| 06 | 任务与恢复 | 区分任务归档和仅通知记录归档 | [cmd/console/assets/tasks.js 第 139 行](../../../cmd/console/assets/tasks.js#L139) |
| 07 | Core 状态 | 空分组增删的范围和可用状态 | [cmd/console/assets/core-ha.js 第 26 行](../../../cmd/console/assets/core-ha.js#L26) · [doc/shared/otel_metrics_zh.md 第 80 行](../../../doc/shared/otel_metrics_zh.md#L80) |
| 08 | Core 状态 | 本节点上次退出 Master 的原因与记录范围 | [cmd/console/assets/core-ha.js 第 50 行](../../../cmd/console/assets/core-ha.js#L50) |
| 09 | Core 状态 | 原 Master 退出不能证明新 Master 已就绪 | [cmd/console/assets/core-ha.js 第 93 行](../../../cmd/console/assets/core-ha.js#L93) |
| 10 | 集群命名 | 一套 Core 管理多个集群，每个集群独立选主 | [site/content/docs/deployment/_index.md 第 38 行](../../../site/content/docs/deployment/_index.md#L38) |
| 11 | 集群命名 | 当前集群、按集群分配角色 | [cmd/console/assets/shell.js 第 23 行](../../../cmd/console/assets/shell.js#L23) · [site/content/docs/console/_index.md 第 7 行](../../../site/content/docs/console/_index.md#L7) · [site/content/docs/security/_index.md 第 40 行](../../../site/content/docs/security/_index.md#L40) |
| 12 | 集群命名 | PITR 与迁移页使用集群和分组主库 | [cmd/console/assets/pitr.js 第 434 行](../../../cmd/console/assets/pitr.js#L434) · [cmd/console/assets/data-migration.js 第 311 行](../../../cmd/console/assets/data-migration.js#L311) |
| 13 | 集群命名 | Grafana 使用集群筛选，保留查询变量 | [deploy/observability/dashboards.py 第 184 行](../../../deploy/observability/dashboards.py#L184) |
| 14 | 集群命名 | 管理命令帮助与探测错误使用集群名称 | [cmd/admin/probe.go 第 171 行](../../../cmd/admin/probe.go#L171) · [cmd/admin/args.go 第 198 行](../../../cmd/admin/args.go#L198) · [cmd/admin/main.go 第 102 行](../../../cmd/admin/main.go#L102) |
| 15 | 集群命名 | 按原始错误显示找不到集群或角色无效，修正 Proxy 日志 | [cmd/console/assets/console.js 第 322 行](../../../cmd/console/assets/console.js#L322) · [cmd/proxy/main.go 第 427 行](../../../cmd/proxy/main.go#L427) |
| 16 | 集群命名 | 集群与节点隔离的配置注释 | [pkg/topom/config.go 第 85 行](../../../pkg/topom/config.go#L85) · [pkg/proxy/config.go 第 250 行](../../../pkg/proxy/config.go#L250) · [config/core.toml 第 49 行](../../../config/core.toml#L49) · [config/proxy.toml 第 210 行](../../../config/proxy.toml#L210) |
| 17 | 角色与操作 | 主库内存、监控的主库数、异常主库数 | [cmd/console/assets/overview.js 第 762 行](../../../cmd/console/assets/overview.js#L762) |
| 18 | 角色与操作 | 主库和副本的读权重、转发统计和执行结果 | [cmd/console/assets/policies.js 第 10 行](../../../cmd/console/assets/policies.js#L10) · [cmd/console/assets/function-libraries.js 第 102 行](../../../cmd/console/assets/function-libraries.js#L102) |
| 19 | 角色与操作 | 副本复制落后与主库切换 | [pkg/alert/guides.json 第 3 行](../../../pkg/alert/guides.json#L3) · [site/content/docs/operations/ha.md 第 2 行](../../../site/content/docs/operations/ha.md#L2) |
| 20 | 角色与操作 | Sentinel 配置版本及地址冲突 | [cmd/console/assets/guides.js 第 19 行](../../../cmd/console/assets/guides.js#L19) · [site/content/docs/operations/ha.md 第 26 行](../../../site/content/docs/operations/ha.md#L26) |
| 21 | 角色与操作 | 健康报告指明分组主库的状态和角色 | [pkg/topom/health_report.go 第 196 行](../../../pkg/topom/health_report.go#L196) |
| 22 | Core 状态 | 部署版本号与进程启动标识 | [cmd/console/assets/core-ha.js 第 11 行](../../../cmd/console/assets/core-ha.js#L11) · [site/content/docs/operations/managed-core.md 第 120 行](../../../site/content/docs/operations/managed-core.md#L120) |
| 23 | Core 状态 | 距上次自检或恢复进展 | [cmd/console/assets/core-ha.js 第 49 行](../../../cmd/console/assets/core-ha.js#L49) · [doc/shared/otel_metrics_zh.md 第 96 行](../../../doc/shared/otel_metrics_zh.md#L96) |
| 24 | Core 状态 | 候选和备节点标注不代表在线 | [cmd/console/assets/core-ha.js 第 39 行](../../../cmd/console/assets/core-ha.js#L39) |
| 25 | Core 状态 | 恢复阶段的操作限制 | [cmd/console/assets/core-ha.js 第 136 行](../../../cmd/console/assets/core-ha.js#L136) · [cmd/console/assets/tasks.js 第 19 行](../../../cmd/console/assets/tasks.js#L19) |
| 26 | Core 状态 | 主库切换检查结果与断开时间 | [cmd/console/assets/core-ha.js 第 43 行](../../../cmd/console/assets/core-ha.js#L43) |
| 27 | Core 状态 | 无法判断、复制历史冲突和无合适候选的说明 | [cmd/console/assets/core-ha.js 第 105 行](../../../cmd/console/assets/core-ha.js#L105) |
| 28 | Core 状态 | 区分接管记录未启用、暂未获取、读取失败和无权查看 | [cmd/console/assets/core-ha.js 第 65 行](../../../cmd/console/assets/core-ha.js#L65) |
| 29 | Core 状态 | 解释迁移进程、目标端写入、文件状态和审计动作 | [cmd/console/assets/core-ha.js 第 119 行](../../../cmd/console/assets/core-ha.js#L119) |
| 30 | 任务与恢复 | 任务执行记录与执行记录版本 | [cmd/console/assets/core-ha.js 第 66 行](../../../cmd/console/assets/core-ha.js#L66) · [cmd/console/assets/tasks.js 第 140 行](../../../cmd/console/assets/tasks.js#L140) |
| 31 | 任务与恢复 | 已领取、已提交、已跳过和未发送 | [cmd/console/assets/tasks.js 第 152 行](../../../cmd/console/assets/tasks.js#L152) |
| 32 | 任务与恢复 | 执行结果确认与通知状态独立显示 | [cmd/console/assets/tasks.js 第 153 行](../../../cmd/console/assets/tasks.js#L153) |
| 33 | 任务与恢复 | 原执行节点、核实结果和影响范围 | [site/content/docs/operations/managed-core.md 第 147 行](../../../site/content/docs/operations/managed-core.md#L147) |
| 34 | 任务与恢复 | 已结束与尚未结束的任务、整批结果 | [cmd/console/assets/backups.js 第 129 行](../../../cmd/console/assets/backups.js#L129) · [cmd/console/assets/data-migration.js 第 41 行](../../../cmd/console/assets/data-migration.js#L41) · [cmd/console/assets/slots.js 第 377 行](../../../cmd/console/assets/slots.js#L377) |
| 35 | 任务与恢复 | 从流量入口移除 Proxy 后再等待会话退出 | [cmd/console/assets/tasks.js 第 46 行](../../../cmd/console/assets/tasks.js#L46) · [pkg/topom/rollout.go 第 142 行](../../../pkg/topom/rollout.go#L142) |
| 36 | 告警与监控 | 巡检结果缺失或过期的告警 | [deploy/observability/rules.py 第 98 行](../../../deploy/observability/rules.py#L98) |
| 37 | 告警与监控 | 区分 Proxy 流量暂停与原主库隔离 | [deploy/observability/rules.py 第 99 行](../../../deploy/observability/rules.py#L99) |
| 38 | 告警与监控 | 接管受阻与任务容量提示 | [deploy/observability/rules.py 第 103 行](../../../deploy/observability/rules.py#L103) |
| 39 | 告警与监控 | 样本有效时间和待确认项 | [deploy/observability/dashboards.py 第 319 行](../../../deploy/observability/dashboards.py#L319) · [pkg/topom/report_metrics.go 第 88 行](../../../pkg/topom/report_metrics.go#L88) · [pkg/topom/health_report.go 第 86 行](../../../pkg/topom/health_report.go#L86) |
| 40 | 操作说明 | 备份集同时停写、S3 清单和读取校验 | [cmd/console/assets/backups.js 第 28 行](../../../cmd/console/assets/backups.js#L28) |
| 41 | 操作说明 | 持久化、节点与 Proxy 的执行结果 | [cmd/console/assets/backups.js 第 128 行](../../../cmd/console/assets/backups.js#L128) · [cmd/console/assets/change-record.js 第 46 行](../../../cmd/console/assets/change-record.js#L46) |
| 42 | 操作说明 | 各分片同步进度 | [cmd/console/assets/change-record.js 第 30 行](../../../cmd/console/assets/change-record.js#L30) |
| 43 | 操作说明 | 分组中的键、已分配 slot 及可按 slot 统计的流量 | [cmd/console/assets/slot-inspection.js 第 31 行](../../../cmd/console/assets/slot-inspection.js#L31) · [cmd/console/assets/health-report.js 第 32 行](../../../cmd/console/assets/health-report.js#L32) · [cmd/console/assets/balance.js 第 15 行](../../../cmd/console/assets/balance.js#L15) |
| 44 | 操作说明 | 启用空分组增删与回退、排空操作 ID | [site/content/docs/operations/managed-core.md 第 216 行](../../../site/content/docs/operations/managed-core.md#L216) |
| 45 | 操作说明 | 在线添加集群、停止管理、原主库重新加入 | [site/content/docs/operations/managed-core.md 第 4 行](../../../site/content/docs/operations/managed-core.md#L4) · [doc/managed_core_zh.md 第 107 行](../../../doc/managed_core_zh.md#L107) |
| 46 | 操作说明 | 原主库重启后仍不能自行恢复写入 | [site/content/docs/operations/managed-core.md 第 237 行](../../../site/content/docs/operations/managed-core.md#L237) |
| 47 | 操作说明 | 恢复前检查和运维步骤 | [doc/architecture_zh.md 第 273 行](../../../doc/architecture_zh.md#L273) · [doc/pitr_flashback_zh.md 第 132 行](../../../doc/pitr_flashback_zh.md#L132) |

## 本机模拟界面

![Core 高可用](KibiKV-terms-leadership.png)

![操作归档确认](KibiKV-terms-archive.png)

![任务归档确认](KibiKV-terms-tasks.png)

![PITR 目标确认](KibiKV-terms-pitr.png)

![分组与主库](KibiKV-terms-group.png)
