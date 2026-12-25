# KIBI-0003 纯动态清单无法生成服务文件

- 状态：Proposed
- 实现：未开始
- 评审：待评审
- 验证：未通过

## 问题与优先级

- 优先级：高，影响第五阶段的首次部署。
- 现象：纯动态清单能启动 Core，但部署脚本拒绝生成服务文件；运维无法按清单安装服务。
- 现状：未修复。本项在 `67a224eb` 上两轮一致复现，未安装服务；不能据此声称已修、已部署或生产验收。

## 复现条件

- 用户指南允许设置 `cluster_directory` 并配置 `"clusters":[]`；Core 校验（`cmd/core/node.go:87`）接受该组合。
- 本机用相同清单启动 Core，连接临时 etcd，确认路由就绪。
- 调用 `render_managed`（`deploy/render.py:243`）却因 `not m.get("clusters")` 抛出 `managed Core requires a registered node and clusters`；两轮结果一致，未安装服务。
- 原始步骤见第五阶段交付核对 §2 问题 2（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）。

## 约束

- 将清单有效性的判断与 Core 对齐，不能只针对单一清单形态打补丁。
- 固定清单、纯动态、混合三种模式均应生成单元；两者同时缺失应拒绝。
- 继续校验候选身份、目录路径和允许的 HA 模式。
- 使用生成文件验证启动、登记第一项及移除最后一项。

## 代码入口（以 `67a224eb` 为准）

- `deploy/render.py:243`：`render_managed` 的 `not m.get("clusters")` 判断拒绝纯动态清单。
- `cmd/core/node.go:87`：Core 的清单校验接受 `cluster_directory` 与空 `clusters` 组合。
- 用户指南：`site/content/docs/operations/managed-core.md` 允许纯动态清单。

## 验收标准

- 固定清单、纯动态、混合三种模式均能生成单元；两者同时缺失时拒绝并给出明确错误。
- 候选身份、目录路径与允许的 HA 模式等既有校验保持。
- 使用生成的单元验证 Core 启动、登记第一项集群及移除最后一项集群。
- 增加覆盖三种模式与缺失组合的渲染回归测试并通过。

## 证据

- 第五阶段交付核对 §2 问题 2（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）：Core 接受清单且本机可启动，`render_managed` 两轮抛错，未安装服务。
- 该核对记录同时说明仓库内置回归全部通过与新增检查失败可以同时成立。
- 本项为复现登记，不代表已修、已实跑生产或已通过生产验收。

## 下一步

1. 将纯动态清单的渲染复现转为仓库回归，并补固定/混合/缺失组合用例。
2. 按约束修改 `deploy/render.py` 与相关测试，使渲染判断与 Core 校验一致。
3. 用生成文件在本机验证启动、登记第一项和移除最后一项；生产与 Linux 安装另行验收。流程见 [workflow_zh.md](../workflow_zh.md)。

## 关联

- Issue：[KIBI-0001](0001-core-ha.md)（母事项）· [KIBI-0002](0002-directory.md)（同批复现，E22 兼关）· [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 归档：[第五阶段交付核对](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md) · [Core HA 归档索引](../specs/core-ha/README.md) · 路线图：[研发路线图](../roadmap_zh.md) · 流程：[workflow_zh.md](../workflow_zh.md)
