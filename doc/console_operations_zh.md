# 控制台演练与变更记录

## 当前页面、子页和路径

[Core 高可用](../cmd/console/assets/core-ha.js)的路由为 `leadership`。按当前集群签名读 Master、候选和受限状态。切换集群时丢弃上一轮请求结果，切换 Master 需确认当前 Master 及选主版本。“空分组增删”仅指无 slot 引用的空分组操作。退出 Master 的原因只覆盖响应节点本次启动后的记录。数据分组使用主库和副本，分开显示拓扑中的主库和 Sentinel 报告的主库。共享任务的核对入口见[任务中心](../cmd/console/assets/tasks.js)与[恢复边界](managed_core_zh.md#第五阶段在线添加集群与值班视图)。

[Router](../cmd/console/assets/console.js)沿用集群、页面和子路径。总览、在线诊断和 RDB 分析只接受各自支持的子页名称。选择子页后写入路由，直达链接和浏览器后退都按当前路由重建视图，表单与时间窗口不随地址保留。页面通过 [helpTopic 与 Guides](../cmd/console/assets/guides.js) 从固定表选操作提示和手册路径，[Shell](../cmd/console/assets/shell.js)按当前集群加载公开的文档根地址。关联地址不带凭据、xauth 或实际访问 URL。未配置时本地提示仍可用。可参考[页面导航](../site/content/docs/console/_index.md)。

## 演示数据

[Mock 服务](../cmd/console/assets/mock-api.js)只在 `mock=1` 加载。默认综合示例保留历史兼容。场景选择器切换到指定演示入口，重新创建当前浏览器内存态。模拟健康报告、告警、slot、Proxy、Sentinel、备份和迁移校验只用本地数据，不能作为真实后端能力证据。对应[演练入口](../site/content/docs/quick-start/console.md)及[浏览器断言](../scripts/validation/browser/tests/console.spec.js)。站点检查核对演练参数和路由。

## 高风险操作记录

[变更记录组件](../cmd/console/assets/change-record.js)统一使用白名单数值、受限枚举、固定步骤和人工核对清单。记录创建时冻结显示证据，不保存原始确认正文、请求载荷、任意返回对象、凭据、身份或路径。人工勾选与最多 12 位本地对照编号只存在于当前预览。页面摘要、可展开的 Markdown 与导出的 JSON 来自同一个记录对象。格式 1 的 JSON 字段名和 `unknown_fields` 维持兼容，界面和 Markdown 通过 `ChangeRecords.label` 显示当前名称。角色指生成记录时的会话，无法确定或传统管理模式时为未知。生成时间不等于服务端执行时间，记录没有自动关联任务、写入审计、改变权限或触发重试的能力。

- [确认框](../cmd/console/assets/ui.js)只有收到显式 `record` 描述才附加计划入口。确认、取消、过期和提交沿用原有流程。结果页的 `observation` 只说明当前状态，不能以任务受理或计划导出替代验收。
- [slot 分片](../cmd/console/assets/slots.js)记录范围、数量或预览组分布与当前 slot 统计。[主库计划切换](../cmd/console/assets/resource-detail.js)记录检查和当前回执，票据始终留在原提交流程。[任务中心](../cmd/console/assets/tasks.js)复用分批维护的预检和任务状态。
- [迁移创建](../cmd/console/assets/data-migration.js)与[完成报告](../cmd/console/assets/migration-check.js)区分范围、清空风险和校验差异。[PITR](../cmd/console/assets/pitr.js)保留截断秒及步骤数量。[参数组](../cmd/console/assets/parameters.js)只记修订、范围和差异数，不复制参数内容。
- 没有新增服务端变更调用、遥测上报或权限，未引入操作者与工单标签。外部用户见[记录说明](../site/content/docs/console/records.md)和[只读协助边界](../site/content/docs/reference/agent.md)。
