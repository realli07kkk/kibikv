# KIBI-0001 Core 多集群高可用（母事项）

- 状态：Implementing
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

以下统计以 `67a224eb` 为准。后续修复见本页“本轮实现与证据”，未对旧归档的 55 项重新打分。

- 统计（第五阶段交付核对）：13 项有本机主要路径证据、25 项部分覆盖、8 项缺实现、6 项待专项；另有 3 项 E 行标记「复现」，为 E20、E22、E25。一个场景可含多个条件，不以行数计算完成率。
- E 行标记「复现」的 3 项与事项关联：E20、E22、E25；[KIBI-0002](0002-directory.md) 关联 E07、E20、E22、E25（E22 行同时记录目录一致性与纯动态部署问题，兼对应 [KIBI-0003](0003-deploy.md)）；[KIBI-0004](0004-deadline.md) 关联 E25、E27、E38。另有一个容量诊断用例本轮通过，结论是预算会保守拒绝超额预留，运行中重排仍缺（E53）。
- E46 为 v4.1 第一阶段必验项，`TestManagedPersistentE46AndHandoff` 已在本机通过。
- 逐项证据与剩余条件见第五阶段交付核对（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）；本事项不重复整表。

## 未交付边界

- 集中管理与隔离：双集群独立身份、权限、文件、资源占用和动态登记有本机证据；目录落后与纯动态部署已有本机修复（见 0002、0003）；旧授权的批量核对、异常资源隔离仍缺证据。
- 自动选主：三进程管理六个空拓扑集群有本机证据，单节点退出只接管受影响集群；已有任务排空和逐集群节点维护回归，自动搬移已占用的 Master 与多机故障仍未签收。
- 安全接管：稳定拓扑可接管，不明状态会限制管理写；按资源限制操作、持久停服证明、真实迁移与 Sentinel 协同、独立隔离平台和原主库重新加入仍缺生产证据。
- 恢复服务：原生多地址、管理读写和共享任务在已开放范围有本机证据；短时限慢连接已有回归（0004），节点换址、生产组合故障与故障到业务读写恢复的实测未完成。
- 数据面：`auto` 仅本机演练，运行准入不允许缺少独立隔离平台的 `auto`，部署模板仅允许 `off`/`observe`；Proxy 停服记录已能跨选主版本核对，所有入口停服仍限制接管；在线 slot 迁移的三方许可仅演练接线，未接入真实同步与半异步路径。
- 运维接管：共享任务只开放健康汇总、再均衡预览、指定入口只读探测和已有 RDB 归档；不含 PITR、滚动发布、数据迁移、主动备份、后台快照、暂停写、AOF 重写、恢复或 S3 上传；结果未知只核对，不自动续跑破坏性动作。
- 环境与验证：没有完成 Linux 三机、生产部署、物理隔离、长稳或压测；第五阶段提交后核对未重跑浏览器，本机 Ego Lite 页面演练记录见[共享 Core 专题](../managed_core_zh.md#本机验证范围)，与提交后核对分开。旧 ENV-05 结果对应 `3733bc45` 加工作区修复，不代替本阶段验收。
- 首版明确不做：跨多套 etcd 管理、在线复用旧名称、自动续跑不确定危险任务、强持久化复制（`replica_ack`/`durable_ack` 属后续增强）；异步复制不提供零丢失承诺。

## 交接与专项门槛

顺序、依赖与门槛见[研发路线图](../roadmap_zh.md)第二至四节；本事项保留以下交接要点，不重复 E 编号清单。

1. **待独立评审**　已在本机修复 [KIBI-0002](0002-directory.md)（目录落后，高）、[KIBI-0003](0003-deploy.md)（纯动态清单渲染，高）、[KIBI-0004](0004-deadline.md)（短总时限换址，中），复测静态、动态、混合模式与 Console 路由收敛。
2. **控制面连续性**：计划切换与节点维护；按资源限制操作与长步骤有效进展监督；容量计划、运行中重排与受控迁出；目录、身份与分批升级/回退；可跨选主版本验证的 Proxy 停服证明；跨进程切换原因、候选在线状态、分资源阻塞与告警补齐。
3. **数据面与运维接管**：生产自动主库切换及独立隔离平台准入；在线 slot 迁移接入真实同步/半异步与源端持续隔离替代证据；Sentinel、计划切换与内置 HA/迁移重叠的收敛；真实中断 Shake、清库、PITR、备份与发布的原节点核对、人工结束与审计。结果未知不得自动重发破坏性动作。
4. **环境与授权**：先确认三台各有一个 Core 的角色、端口、凭据与就绪检查（现行三机表只在 H1 安排一个 Core），分别验证进程退出、整机故障、局部断网与 etcd 失去多数派；E41 容量试验需单独授权的隔离环境；记录 t0–t8、分位数、失败样本与长稳资源曲线。
5. **前置历史事项的遗留**：Valkey A6 长稳与性能基线等见 [KIBI-0005](0005-valkey.md)；etcd 契约范围外的平台与轮换项见 [KIBI-0006](0006-etcd.md)，不并入本事项验收。

## 本轮实施范围

基线为本地 master 的 `21d1fca1`。按 [SPEC-0001](../specs/0001-core-ha.md) 与 [ADR-0001](../adr/0001-core-ha.md) 继续上一节 1–3 项，先把三个反例加入回归，再补控制面连续性、迁移和运维接管。本轮仅在本机用回环服务和临时数据验证。不得接入 Linux 真机、执行压测、变更生产资源或用模拟隔离证明开启生产自动切换。保持既有单机和静态清单兼容。

本机验收按 0002–0004 各自标准和 E01–E55 分项取证。接管需核对旧主失权、唯一持锁、操作结果、容量预算和重启后的阻塞状态。管理写入结果未知时只核对。另查指标、用户文档和离线工具。真机、跨故障域隔离与独立评审分别登记。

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

## 本轮实现与证据

2026-12-25，macOS arm64，Go 1.27.5。本轮基于 `21d1fca1` 和同一工作区内未提交的源码、测试、部署模板检查和文档。依赖临时编译的 etcd 3.7.4、同版仓内 Valkey 9.2.2 与 Node.js。[构建说明](../build_and_release_zh.md#共享-core-的隔离验收)列出复测命令。最先使用的历史本机二进制缺少 `kibikv-control-grant`，未计为通过。改用本次基线源码重建的临时 Server 后复测。

| 范围 | 本机证据 | 尚未覆盖 |
| --- | --- | --- |
| E07、E20、E22、E25、E27、E38 | [目录](0002-directory.md)、[渲染](0003-deploy.md)、[换址](0004-deadline.md)已转入评审。[授权回归](../../cmd/console/native_test.go)验证名称、通配、UUID 和会话失效 | 真实服务安装和混合版本多机升级 |
| E03、E32 | [交回事务](../../pkg/models/etcd/handoff_test.go)覆盖等待、原主退出、超时禁止旧主写、同号互斥、跨选主版本历史。[节点演练](../../cmd/core/election_integration_test.go)核对暂停、原号恢复和其他集群。维护期间主动交回须拒绝 | 整机退出、跨机时钟偏差与基础设施故障 |
| E08、E31、E54 | [受限范围](../../cmd/core/work_integration_test.go)验证关联组拒绝、无关空组可增删、任务禁止与同一选主版本内恢复。独立续租、KV、进展截止和过期回执见 [Core 测试](../../cmd/core/election_integration_test.go) | 生产长步骤和跨地域故障 |
| E41、E53 | [容量计划](../../cmd/core/placement_test.go)覆盖 60/40 余量、40/60 需求、输入顺序、不可放置和版本过期。预算与本机预留同锁核对 | 实际满载和自动迁移已占用的 Master |
| E10、E38 | [停服与重新选主](../../cmd/core/election_proxy_integration_test.go)使用真实 Proxy 和回环连接，核对原启动身份、原证明、全部停服后受限 | 带外隔离、非合作入口与故障域证明 |
| E16、E24 | 已补选主历史、候选探针、受限资源、租约剩余和失败耗时。Ego Lite 以 Mock 打开正常及部分受限视图，核对提示和溢出。指标见[字典](../shared/otel_metrics_zh.md) | 真实 Collector、告警投递与运行期历史曲线 |
| E11、E36、E47、E48、E55 | [源进程失联](../../cmd/core/migration_integration_test.go)使用真实临时进程，冻结后在隔离证明失联、目标不确认和重启时均保留批次。同步与半异步参数在锁定 slot 上各执行单键搬迁。注入目标主库配置版本变化和计划提升证据，验证断线重连后旧 ACK 仍不可用。另跑单机真实多 DB 迁移、Sentinel 计划切换、迁移排空和选举路由 | 保护端在线批次及业务请求协议、共享 Sentinel 和内置自动提升的联合运行均未开放 |
| E13、E17、E35、E42 | [Shake](../../cmd/core/work_shake_integration_test.go)实际清库、全量、增量后中断，注入原进程账本并核对重复归档。另测[真实工具截断临时 AOF](../../pkg/topom/topom_pitr_test.go)、[Proxy 安装中断](../../pkg/topom/rollout_test.go)、[RDB 和通知中断](../../cmd/core/work_integration_test.go) | PITR 用受控依赖，发布用本地部署钩子。未在共享模式派发破坏性动作，也未进行跨机文件恢复 |

### 复测记录

- `make gotest` 通过，59 个包含测试的包。普通测试不会自动启动所有外部依赖。
- 按[隔离验收](../build_and_release_zh.md#共享-core-的隔离验收)运行 `make test-managed-ha`，11 个 Go 包的定向竞态检查和 7 个部署渲染用例通过。另执行受影响包的 `go vet`。
- `python3 -B deploy/observability/dashboards.py --check` 核对 16 个看板和 370 个指标，`python3 -B -m unittest discover -s deploy/observability` 通过 17 项。`node cmd/console/testdata/managed-console.cjs` 通过。
- `python3 -B doc/check.py`、`python3 -B doc/portal/portal.py check`、`python3 -B site/check.py` 通过。内部站核对 24 个页面，用户站核对 96 个页面、64 项运维任务、搜索、Agent 输出和双版本导航。

### 附加回归

- [Console 发布资源](../../cmd/console/assets_test.go)启动真实 HTTP 服务和已登录会话，按首页引用逐个检查 52 个静态文件，普通与 gzip 响应解码后均与文件一致。本机无法定位历史公网 503 的上游原因。
- [出站 TLS](../../pkg/utils/tlsconfig/rotation_test.go)使用本机测试证书与同一监听端口，覆盖双根过渡、新叶证书、失败保留原配置、切换服务端证书和撤下旧根。未接入生产证书服务。
- 本轮 `govulncheck ./...` 与 `go build ./...` 通过。npm 在线审计未完成。四个直接依赖的安装版本与锁文件一致，AngularJS 仍为 1.8.3，历史 high 例外未解除。不能据此认定前端依赖通过最新审计。

## 下一步

1. 由非实现者独立复核本轮工作区，优先检查目录证明、事务边界、旧进程回执和局部限制。三个子事项在评审签收前保留在办。
2. 在独立平台提供持续隔离与故障域证明后，再接入生产自动切换。在线迁移还需源、目标和入口的真实执行点全部支持版本化撤销，Sentinel 联动在此之前保持拒绝。
3. Linux 三机和容量、长稳、性能验收独立排期。不得由本机结果推导生产恢复时限。

## 关联

- Issue：[KIBI-0002](0002-directory.md) · [KIBI-0003](0003-deploy.md) · [KIBI-0004](0004-deadline.md) · [KIBI-0005](0005-valkey.md) · [KIBI-0006](0006-etcd.md) · [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR-0002](../adr/0002-valkey.md) · [ADR-0003](../adr/0003-etcd.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 路线图：[研发路线图](../roadmap_zh.md) · 归档：[Core HA 归档索引](../specs/core-ha/README.md) · 流程：[workflow_zh.md](../workflow_zh.md)
