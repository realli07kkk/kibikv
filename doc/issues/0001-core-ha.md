# KIBI-0001 Core 多集群高可用（母事项）

- 状态：Validating
- 实现：部分完成
- 评审：有遗留
- 验证：部分通过

## 范围与阶段版本

- 契约依据：冻结的 v4.0 与 v4.1（v4.1 全文仅 §1–§4 四节，两版重叠处以 v4.1 为准）；E01–E45 来自 v4.0，E46–E55 来自 v4.1。v4.1 只覆盖其列出的条款，验收要求与实测结果分开记录。
- 第五阶段不在 v4.0 第 12 节原列的四阶段内，按[共享 Core 专题](../managed_core_zh.md)的「第五阶段在线添加集群与值班视图」定义。
- 设计演进：v1.0（每个数据集群各自部署多节点 Core）→ v2.0（共享控制面、持久锁）→ v3.0（原生多地址接入、按集群租约）→ v4.0（冻结完整方案）→ v4.1（评审修订、第一阶段实施契约、E46–E55）；v1.0–v3.0 仅为历史设计演进，不作为实现契约；评审原文见归档 [review-v3.md](../specs/core-ha/review-v3.md)、[review-v4.md](../specs/core-ha/review-v4.md)。

| 阶段 | 提交快照 | 设计来源 | 已交付要点 |
|---|---|---|---|
| 一 · 集中管理与隔离 | `22621674` | v2.0 + v4.1 §1、§3 | 共享进程、独立运行实例、ClusterID 与全局资源归属、持久锁互斥（E46）、受控交回 |
| 二 · 控制面 HA | `d424cb8d` | v3.0 + v4.0 §5/§9 + v4.1 §2 | 分集群租约选主、续租与 KV 独立监督、受限接管、原生多地址与单跳转发 |
| 三 · 数据面 HA | `93af0fad` | v4.0 §6.5–6.7/§7.4 + v4.1 §2 | 内置巡检、隔离代次、受保护升主与三方迁移许可是隔离演练 |
| 四 · 运维接管 | `acaa027e` | v4.0 §8 + v4.1 | 共享任务、定时窗口、已有 RDB 归档、核对与回退；修复交付核对的四个旧问题 |
| 五 · 在线添加集群与值班视图 | `67a224eb` | [共享 Core 专题](../managed_core_zh.md)第五阶段 | 动态目录、Console 高可用页、共享任务页与审计视图、术语统一 |

设计来源列中的 v2.0、v3.0 为当时的历史设计，不是实现契约；阶段契约依据为冻结的 v4.0、v4.1 及[共享 Core 专题](../managed_core_zh.md)第五阶段定义。

快照 `67a224eb` 与基准规则、E 编号及统计见 [SPEC-0001](../specs/0001-core-ha.md)。

## 四个旧问题的复测

第四阶段提交前交付核对列出的四个问题，已在第四阶段 `acaa027e` 修复，并在第五阶段 `67a224eb` 版本上重跑通过，不再计为当前缺陷：

- 已领取但未发送的任务阻断排空：`TestSharedWindowAndRollback/before-submit`。
- 定时备份核对后无法再次启用：`TestSharedWindowAndRollback/after-submit`。
- 第 161 项任务已提交却因返回完整列表被误报为未知：`TestSharedLargeListReturnsBoundedReceipt`。
- 回执回收无法越过前 512 项：`TestSharedReceiptPagination`。

## E01–E55 统计与当前状态

- 统计（第五阶段交付核对）：13 项有本机主要路径证据、25 项部分覆盖、8 项缺实现、6 项待专项；另有 3 项 E 行标记「复现」，为 E20、E22、E25。一个场景可含多个条件，不以行数计算完成率。
- E 行标记「复现」的 3 项与事项关联：E20、E22、E25；[KIBI-0002](0002-directory.md) 关联 E07、E20、E22、E25（E22 行同时记录目录一致性与纯动态部署问题，兼对应 [KIBI-0003](0003-deploy.md)）；[KIBI-0004](0004-deadline.md) 关联 E25、E27、E38。另有一个容量诊断用例本轮通过，结论是预算会保守拒绝超额预留，运行中重排仍缺（E53）。
- E46 为 v4.1 第一阶段必验项，`TestManagedPersistentE46AndHandoff` 已在本机通过。
- 逐项证据与剩余条件见第五阶段交付核对（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）；本事项不重复整表。

## 未交付边界

- 集中管理与隔离：双集群独立身份、权限、文件、资源占用和动态登记有本机证据；目录落后与纯动态部署未修复（见 0002、0003）；旧授权的批量核对、异常资源隔离仍缺证据。
- 自动选主：三进程管理六个空拓扑集群有本机证据，单节点退出只接管受影响集群；带在途任务的计划切换、单节点维护、容量不足时重新安排集群与多机故障待验。
- 安全接管：稳定拓扑可接管，不明状态会限制管理写；按资源限制操作、持久停服证明、真实迁移与 Sentinel 协同、独立隔离平台和原主库重新加入仍缺生产证据。
- 恢复服务：原生多地址、管理读写和共享任务在已开放范围有本机证据；短时限慢连接未修（0004），节点换址、生产组合故障与故障到业务读写恢复的实测未完成。
- 数据面：`auto` 仅本机演练，运行准入不允许缺少独立隔离平台的 `auto`，部署模板仅允许 `off`/`observe`；Proxy 停服证明仅使当前节点受阻；在线 slot 迁移的三方许可仅演练接线，未接入真实同步与半异步路径。
- 运维接管：共享任务只开放健康汇总、再均衡预览、指定入口只读探测和已有 RDB 归档；不含 PITR、滚动发布、数据迁移、主动备份、后台快照、暂停写、AOF 重写、恢复或 S3 上传；结果未知只核对，不自动续跑破坏性动作。
- 环境与验证：没有完成 Linux 三机、生产部署、物理隔离、长稳或压测；第五阶段提交后核对未重跑浏览器，本机 Ego Lite 页面演练记录见[共享 Core 专题](../managed_core_zh.md#本机验证范围)，与提交后核对分开。旧 ENV-05 结果对应 `3733bc45` 加工作区修复，不代替本阶段验收。
- 首版明确不做：跨多套 etcd 管理、在线复用旧名称、自动续跑不确定危险任务、强持久化复制（`replica_ack`/`durable_ack` 属后续增强）；异步复制不提供零丢失承诺。

## 全部后续工作

顺序、依赖与门槛见[研发路线图](../roadmap_zh.md)第二至四节；本事项保留以下交接要点，不重复 E 编号清单。

1. **眼前复现**：先转为仓库回归并修复 [KIBI-0002](0002-directory.md)（目录落后，高）、[KIBI-0003](0003-deploy.md)（纯动态清单渲染，高）、[KIBI-0004](0004-deadline.md)（短总时限换址，中），复测静态、动态、混合模式与 Console 路由收敛。
2. **控制面连续性**：计划切换与节点维护；按资源限制操作与长步骤有效进展监督；容量计划、运行中重排与受控迁出；目录、身份与分批升级/回退；可跨选主版本验证的 Proxy 停服证明；跨进程切换原因、候选在线状态、分资源阻塞与告警补齐。
3. **数据面与运维接管**：生产自动主库切换及独立隔离平台准入；在线 slot 迁移接入真实同步/半异步与源端持续隔离替代证据；Sentinel、计划切换与内置 HA/迁移重叠的收敛；真实中断 Shake、清库、PITR、备份与发布的原节点核对、人工结束与审计。结果未知不得自动重发破坏性动作。
4. **环境与授权**：先确认三台各有一个 Core 的角色、端口、凭据与就绪检查（现行三机表只在 H1 安排一个 Core），分别验证进程退出、整机故障、局部断网与 etcd 失去多数派；E41 容量试验需单独授权的隔离环境；记录 t0–t8、分位数、失败样本与长稳资源曲线。
5. **前置历史事项的遗留**：Valkey A6 长稳与性能基线等见 [KIBI-0005](0005-valkey.md)；etcd 契约范围外的平台与轮换项见 [KIBI-0006](0006-etcd.md)，不并入本事项验收。

## 验收标准

- 三个复现事项的临时用例转为仓库回归并通过，静态、动态、混合模式与 Console 路由发布逻辑复测通过。
- 各项后续工作按 [SPEC-0001](../specs/0001-core-ha.md) 引用的 E01–E55 与阶段退出标准具备可复查证据；未达门槛的自动能力保持拒绝或观察。
- 生产自动主库切换、在线 slot 迁移与 Linux 三机验收分别签收，不以本机结果替代。
- 母事项仅在五阶段及后续签收证据齐备后关闭；当前不满足 `Done`。

## 证据

- 原始设计与评审归档：[归档索引](../specs/core-ha/README.md)、[v4.0](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v4.md)、[v4.1](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v4.1.md)、[v3.0](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v3.md)、[v2.0](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v2.md)、[v1.0](../specs/core-ha/KibiKV-Core-HA.md)、[review-v3.md](../specs/core-ha/review-v3.md)、[review-v4.md](../specs/core-ha/review-v4.md)。
- 交付核对：[第四阶段提交前核对](../specs/core-ha/KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md)（四个问题已在 `acaa027e` 修复）；[第五阶段逐项核对](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)（快照 `67a224eb`，E01–E55 状态与三个复现）。
- 阶段提交：`22621674`、`d424cb8d`、`93af0fad`、`acaa027e`、`67a224eb`。
- 本机验证（第五阶段核对记录，macOS arm64）：`make gotest` 通过 59 个含测试包的普通测试汇总，未单独配置外部程序，不以其汇总替代真实依赖验收；`make test-managed-ha` 在显式设置 `KIBIKV_ETCD_SERVER_BINARY` 与 `KIBIKV_TEST_KIBIKV_SERVER`（临时编译 etcd 3.7.4 与仓内 KibiKV Server 9.2.2）下通过，含 8 个包竞态检查与 6 项渲染测试；提交后在同一临时依赖下 `go test -race -count=1 -json` 的 26 个定向顶层用例通过、0 跳过；三个复现由 4 个失败用例覆盖，改用 Go overlay 加载临时文件，未改业务代码。
- 现行工程说明：[共享 Core 专题](../managed_core_zh.md)、[架构总览](../architecture_zh.md)、[能力边界](../capability_boundaries_zh.md)、[真机验证索引](../validation/README.md)。
- 未执行：Linux/生产部署、物理隔离、长稳与压测；第五阶段提交后核对未重跑浏览器（本机 Ego Lite 页面演练另记，见[共享 Core 专题](../managed_core_zh.md#本机验证范围)）。

## 下一步

1. 将三个复现用例转为仓库回归，按 [KIBI-0002](0002-directory.md)、[KIBI-0003](0003-deploy.md)、[KIBI-0004](0004-deadline.md) 分别修复并复测静态、动态、混合模式。
2. 同步回归 Console 共享任务操作的参数与展示；补计划切换、进展监督、容量调度与持久停服证明。
3. 生产隔离平台与在线 slot 迁移分别立项验收；最后按三机故障矩阵执行 Linux 验收。
4. 相应准入门槛通过前，生产保留 `off`/`observe` 与结果未知时的人工核对。流程见 [workflow_zh.md](../workflow_zh.md)。

## 关联

- Issue：[KIBI-0002](0002-directory.md) · [KIBI-0003](0003-deploy.md) · [KIBI-0004](0004-deadline.md) · [KIBI-0005](0005-valkey.md) · [KIBI-0006](0006-etcd.md) · [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR-0002](../adr/0002-valkey.md) · [ADR-0003](../adr/0003-etcd.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 路线图：[研发路线图](../roadmap_zh.md) · 归档：[Core HA 归档索引](../specs/core-ha/README.md) · 流程：[workflow_zh.md](../workflow_zh.md)
