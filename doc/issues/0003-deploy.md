# KIBI-0003 纯动态清单无法生成服务文件

- 状态：Done
- 实现：已完成
- 评审：已通过
- 验证：已通过

2026-12-25，修复基线 `cab3d051b5`。本机复现、追加回归与独立评审已完成，证据见下方签收记录。

## 问题与优先级

- 优先级：高，影响第五阶段的首次部署。
- 现象：纯动态清单能启动 Core，但部署脚本拒绝生成服务文件；运维无法按清单安装服务。
- 三种清单均可渲染，本机用生成单元的参数走完动态目录生命周期。

## 修复前的复现条件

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

## 历史证据

- 第五阶段交付核对 §2 问题 2（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）：Core 接受清单且本机可启动，`render_managed` 两轮抛错，未安装服务。
- 该核对记录同时说明仓库内置回归全部通过与新增检查失败可以同时成立。

## 证据

- 改前纯动态两种写法均触发拒绝。改后 [部署渲染](../../deploy/render.py)支持省略或清空静态数组并指定安全的绝对目录。固定、纯动态、混合和非法组合见[渲染回归](../../deploy/test_render.py)。本机 `python3 -B -m unittest discover -s deploy -p test_render.py` 的 7 个用例通过。
- [TestCatalogMultiAddress](../../cmd/core/catalog_multi_test.go) 读取生成单元的 `ExecStart` 参数，仅替换安装路径和进程测试入口，核对空目录、登记第一项、发现、排空、停用、移除最后一项。未安装或调用系统服务。

按[构建说明](../build_and_release_zh.md#共享-core-的隔离验收)使用独立临时 etcd 3.7.4 和本次源码构建的 KibiKV Server 9.2.2 复测。初次复现与复核见[本机独立评审记录](0001-core-ha.md#本机独立评审记录)。

### 签收记录

非实现者对 `cab3d051b5` 单独复核，[7 项部署回归](../../deploy/test_render.py)和[两种启动方式](../../cmd/core/catalog_multi_test.go)均通过。仅替换安装路径和进程测试入口，未安装或调用 systemd。工程与用户侧的清单要求一致，纯渲染变更没有运行时指标。

## 下一步

本机范围关闭。若原反例复现，按原条件重开。Linux 部署、生产网络和恢复时限仍由母事项单独验收。

## 关联

- Issue：[KIBI-0001](0001-core-ha.md)（母事项）· [KIBI-0002](0002-directory.md)（同批复现，E22 兼关）· [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 归档：[第五阶段交付核对](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md) · [Core HA 归档索引](../specs/core-ha/README.md) · 路线图：[研发路线图](../roadmap_zh.md) · 流程：[workflow_zh.md](../workflow_zh.md)
