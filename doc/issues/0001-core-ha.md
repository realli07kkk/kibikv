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

以下统计以 `67a224eb` 为准。后续修复和新增验收分别见[第一轮实现](#本轮实现与证据)和[本机独立评审记录](#本机独立评审记录)。未对旧归档的 55 项重新打分。

- 统计（第五阶段交付核对）：13 项有本机主要路径证据、25 项部分覆盖、8 项缺实现、6 项待专项；另有 3 项 E 行标记「复现」，为 E20、E22、E25。一个场景可含多个条件，不以行数计算完成率。
- E 行标记「复现」的 3 项与事项关联：E20、E22、E25；[KIBI-0002](0002-directory.md) 关联 E07、E20、E22、E25（E22 行同时记录目录一致性与纯动态部署问题，兼对应 [KIBI-0003](0003-deploy.md)）；[KIBI-0004](0004-deadline.md) 关联 E25、E27、E38。当时容量诊断只确认预算会拒绝超额预留，未覆盖运行中重排（E53）。
- E46 为 v4.1 第一阶段必验项，`TestManagedPersistentE46AndHandoff` 已在本机通过。
- 逐项证据与剩余条件见第五阶段交付核对（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）；本事项不重复整表。

## 未交付边界

- 集中管理与隔离：双集群独立身份、权限、文件、资源占用和动态登记有本机证据；目录落后与纯动态部署已有本机修复（见 0002、0003）；已补分批迁入旧授权、资源事务丢回执和重复释放演练。生产身份清单与真实异常进程的隔离仍须现场核实。
- 自动选主：三进程管理六个空拓扑集群有本机证据，单节点退出只接管受影响集群；已有任务排空、逐集群节点维护和单次迁出回归。满载重排与多机故障仍未签收。
- 安全接管：稳定拓扑可接管，不明状态会限制管理写；按资源限制操作、持久停服证明、真实迁移与 Sentinel 协同、独立隔离平台和原主库重新加入仍缺生产证据。
- 恢复服务：原生多地址、管理读写和共享任务在已开放范围有本机证据；短时限慢连接已有回归（0004），节点换址、生产组合故障与故障到业务读写恢复的实测未完成。
- 数据面：`auto` 仅本机演练，运行准入不允许缺少独立隔离平台的 `auto`，部署模板仅允许 `off`/`observe`；Proxy 停服记录已能跨选主版本核对，所有入口停服仍限制接管；已补受限单入口的同步和半异步真实请求，发行版未开放在线 slot 迁移。
- 运维接管：共享任务只开放健康汇总、再均衡预览、指定入口只读探测和已有 RDB 归档；不含 PITR、滚动发布、数据迁移、主动备份、后台快照、暂停写、AOF 重写、恢复或 S3 上传；结果未知只核对，不自动续跑破坏性动作。
- 环境与验证：没有完成 Linux 三机、生产部署、物理隔离、长稳或压测；第五阶段提交后核对未重跑浏览器，本机 Ego Lite 页面演练记录见[共享 Core 专题](../managed_core_zh.md#本机验证范围)，与提交后核对分开。旧 ENV-05 结果对应 `3733bc45` 加工作区修复，不代替本阶段验收。
- 首版明确不做：跨多套 etcd 管理、在线复用旧名称、自动续跑不确定危险任务、强持久化复制（`replica_ack`/`durable_ack` 属后续增强）；异步复制不提供零丢失承诺。

## 交接与专项门槛

顺序、依赖与门槛见[研发路线图](../roadmap_zh.md)第二至四节；本事项保留以下交接要点，不重复 E 编号清单。

1. **本机签收**　已在本机修复 [KIBI-0002](0002-directory.md)（目录落后，高）、[KIBI-0003](0003-deploy.md)（纯动态清单渲染，高）、[KIBI-0004](0004-deadline.md)（短总时限换址，中），复测静态、动态、混合模式与 Console 路由收敛。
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

2026-12-25，macOS arm64，Go 1.27.5。以下记录对应 `21d1fca1` 之后、提交为 `cab3d051b5` 的源码、测试、部署模板检查和文档。依赖临时编译的 etcd 3.7.4、同版仓内 Valkey 9.2.2 与 Node.js。[构建说明](../build_and_release_zh.md#共享-core-的隔离验收)列出复测命令。最先使用的历史本机二进制缺少 `kibikv-control-grant`，未计为通过。改用本次基线源码重建的临时 Server 后复测。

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
- 本轮 `govulncheck ./...` 与 `go build ./...` 通过。当时 npm 在线审计未完成。四个直接依赖的安装版本与锁文件一致，AngularJS 仍为 1.8.3，历史 high 例外未解除。不能据此认定前端依赖通过最新审计。

## 续作范围与验收

基线 `cab3d051b5`，2026-12-25。沿用 [SPEC-0001](../specs/0001-core-ha.md) 与 [ADR-0001](../adr/0001-core-ha.md)。此前 84 个文件已在该提交落盘。先完成下列不依赖 Linux 机器的实现与故障回归，证据按实际执行环境和阶段分别记录。

1. E41、E53。容量不足时，允许显式开启受控迁出。目标须先预留本地预算，原 Master 复核同一计划和实际状态，阻止维护冲突及未决操作，交回后不能有两位有效持有者。目标退出或计划失效时可回退到普通选主，不能遗留永久占位。
2. E11、E12、E30、E36、E40、E47、E48、E55。把迁移许可落实到实际执行点，验证真实请求、批次撤销、迟到 ACK、改址和重启。核对 Sentinel 多数结果和配置版本，保留冲突锁，禁止两套提升来源并行。
3. E28、E29、E37、E43、E44、E49–E52。提供独立隔离执行端的接入与本机拒绝测试，验证失权、错误代次、重复提交与复入。缺少独立平台和生产准入时，部署模板仍限制为 `off` 或 `observe`。
4. 补齐可用的 Console 依赖及公网故障诊断证据，核对指标字典、看板、操作指南。排除 Linux 真机、压测和对任何生产主机的断电或部署操作。外部审计、真实故障域和非实现者评审分别登记，不能代签。

### 控制面和数据面追加回归

独立评审要求验证关闭后迟到的维护号、派发前出现排空、同一选主版本内阶段改变和其他集群抢锁后的旧迁出计划，均不得产生新副作用。停服操作与账号回执共享去重和保留期规则。

追加验收要求是对 `rebalance_masters` 只接受布尔值，在临时 etcd 上用真实角色核对交回权限。缺少其他集群比较权限时保留原锁，具备所需只读权限后允许交回，同时验证不能修改其他集群。

E48 追加覆盖目标确认写入但尚未复制即发生故障。用曾成功复制基准键的副本做对照，切断其复制连接后执行迁移。在收到目标的 RESTORE 回复后、源删除前令目标进程退出。同步与半异步均须保留源键、未决批次和入口锁，拒绝提交，不得认为副本继承了该键。

补验 E19、E23、E33、E34、E39。两集群同一任务号必须各自通知和审计，多个旧名称或通配授权只能按明确的 UUID 迁入。资源预留、绑定及释放丢失事务回复后从独立客户端查询，其他集群不能提前复用别名。旧版本重复释放不得误删新占用。停止并重新注册一套选主实例后，重复关闭旧实例并触发其延迟采集，核对另一集群跨越租约周期的读写、续租与指标。

## 本机独立评审记录

2026-12-25，macOS arm64、Go 1.27.5、临时 etcd 3.7.4 与仓内 Server 9.2.2。初审基于 `21d1fca1..cab3d051b5`，后续实现为 Console 资源及审计 `ffb59927424e`、共享 Core 与 Proxy `f296fbe8235d`。[补充用例](#补充用例与验证范围)只增加测试与本页记录，不依赖未提交的实现。三名独立只读评审者分工核对，未参与实现。以下按其复现与复核记录整理。

- 缺陷初审在 `cab3d051b5` 的独立源码快照上追加反例，签收 [0003](0003-deploy.md#签收记录)，退回 [0002](0002-directory.md#签收记录) 和 [0004](0004-deadline.md#签收记录)。控制面复核者对补丁独立运行 Core、Console、多地址客户端和 etcd 四包定向 `-race`，28 个顶层用例通过且无跳过。三项满足各自本机标准，归档。全静态清单全部停用后不能冷启动，未推论 systemd 或真实公网行为。
- 控制面复核覆盖[维护重放与排空](../../pkg/models/etcd/handoff_test.go)、[源锁变更与过期预留](../../pkg/models/etcd/relocation_test.go)、[容量重排](../../cmd/core/election_integration_test.go)及[忙碌候选](../../cmd/core/placement_test.go)。使用模拟计费、两个真实 Core 和临时 etcd。初审用错误分类注入区分权限拒绝和提交结果未知，随后增加临时 etcd 的独立角色回归。工程与用户说明均补了权限、保留记录和回退条件。
- 数据面独立复核分批运行 22 个不同顶层测试，均通过且无跳过。[真实请求](../../cmd/core/guarded_move_integration_test.go)两个转发方式各 13 个子场景，补了同址重启、最高版本冲突、数据库数量、跨 slot 派发、关闭与扫尾交错、归属提交丢回执与明确拒绝。对 [恢复动作](../../pkg/failover/fence_test.go)核实结果未知后重建执行者不能重复调用。该组分别验证三 Sentinel 选举和迁移证据注入。随后两种转发方式分别增加源 slot 非空不得提交的反例，共 28 个子场景。
- [联合演练](../../cmd/core/move_election_integration_test.go)在运行中的 Core 下按游标确认 13 批。经过 20 秒的进展期限，Master 的选主版本保持不变。目标副本由三个本机 Sentinel 进程中的多数确认，新主版本和进程身份明确后，原先未锁定的入口立即冻结，旧许可失效。此后主动释放管理锁，新 Master 进入 `degraded`，保留 slot 锁、游标 13 和变更记录。未搬迁键留在源端，新主未接收迟到写。显式观察和交回不构成跨机隔离或自动监听签收。
- Console 独立复核对照锁文件、发布压缩包和独立安装树，核对新运行脚本、许可与元数据。运行脚本与包元数据按字节一致，入库时许可证仅去除末尾多余空行。8 项 Console 竞态测试、6 项分发检查、4 项审计脚本测试及前端控制器回归通过。修复 Ansible 合并安装遗留旧版、嵌套发行包漏检及透传上游同名响应头。Ansible 仅核对 YAML，未部署。

### 复测方法和结果

- 按[共享 Core 隔离验收](../build_and_release_zh.md#共享-core-的隔离验收)设置两个独立可执行文件。`make gotest` 通过 59 个含测试包，`make test-managed-ha` 通过 12 个竞态检查包和 7 项部署渲染测试，`go vet ./cmd/... ./pkg/... ./internal/...` 通过。临时服务仅在本机回环运行。未进行 Linux、生产、物理隔离或压测。
- 联合演练早期的短观察窗口出现过多数身份未确认。[Sentinel 实现](../../extern/valkey-9.2.1/src/sentinel.c)的常规 INFO 刷新间隔为 10 秒。测试取 30 秒租约、20 秒进展期限和最多 16 秒观察窗口，不更改 Sentinel 参数。修正后 `go test -race -count=2 -run '^TestManagedMigrationElectionOverlap$' ./cmd/core` 连续通过，独立复跑一次通过。
- [迁出权限测试](../../pkg/models/etcd/relocation_test.go)启用临时 etcd 认证。仅具本集群权限时交回事务被拒且锁保持原版本。补充其他集群必要键的只读权限后可交回，改写其他集群的锁仍被拒绝。共享任务启用且对方已就绪时，缺少任务键读取权限同样保留原锁。补充该键读取权限后允许交回，改写任务仍被拒绝。两种场景以 `-race -count=3` 通过，独立复核各通过一次。部署清单用布尔值、字符串和数字交叉检查。
- 经明确授权向 npm 官方审计。旧锁文件 1 项 high，替换为 `@brickhouse-tech/angular-lts` 1.10.20 后报告总数为零。独立目录 `npm ci --ignore-scripts --no-audit --no-fund`，`npm audit signatures` 核验 8 个包。删除历史 high 例外，新增依赖和许可随构建交付。
- 通过 Makefile 发布清单生成临时 Console 目录，70 个文件。Ego Lite 2.3.1 在空 Core 列表加模拟数据下核对实际加载版本，切换任务、Group、安全、总览与放大趋势图，检查正常及部分受限页面，未观察到资源加载失败。登录态 [52 个引用](../../cmd/console/assets_test.go)按 identity 和 gzip 两种编码逐字节核对。[HTTP 契约](../../cmd/console/http_contract_test.go)验证本地命中与上游 503 分离。历史公网异常缺少同期逐请求记录，无法追认根因。
- 工程文档、内部阅读站与用户站检查均通过，检查 24 个内部页面、96 个用户页面、64 项运维任务。看板清单、可观测性测试和前端控制器回归通过。
- 指标覆盖见[字典](../shared/otel_metrics_zh.md)。使用既有等待切换、目录核对、竞选耗时、写结果未知和 HTTP 路由维度，按新说明更新看板与[用户指南](../../site/content/docs/monitoring/grafana.md)。批次未决和隔离状态保留在协议记录中。

### 补充用例与验证范围

在 `f296fbe8235d` 上补充以下测试，沿用同一组临时依赖和 `-race -count=1`。补充用例未改变运行行为和用户操作，指标通过现有快照、已确认写入计数和独立接收端核对。无需新增用户页面或指标。

| 范围 | 已核对 | 仍需区分 |
| --- | --- | --- |
| E19 | [TestSharedTaskAndAuditIsolation](../../cmd/core/work_integration_test.go)使用两个集群、两个入口和两个真实 HTTP 接收端。同名任务、相同频道与发起人，分别收到一次对应 UUID 的通知，审计各自只出现自己的请求号和一次确认事件 | 本机通知接收端，未连接外部告警服务 |
| E23、E34 | [TestNativeGrantBatchIsolation](../../cmd/console/native_test.go)按三个账号分批迁入 UUID 授权，核对旧会话、待迁账号、文件重载和同名异 ID。旧名称和通配均不产生隐式访问 | 现场账号清单和混合版本回滚需按部署环境复核 |
| E33、E39 | [TestSharedResourceLostReply](../../pkg/models/etcd/managed_integration_test.go)丢弃预留、绑定、移除和正式释放的真实事务回复。成员变化读回确认并核对计数。独立连接检查归属、操作号、拓扑和地址索引版本。重新占用后原号重复释放失败，新占用仍在 | 故障注入在事务返回处，未操作生产资源 |
| E39 | [TestSharedLateCollectionAcrossRestart](../../cmd/core/election_integration_test.go)重启一套选主实例，重复关闭旧实例并延迟采集。另一集群跨越完整租约周期持续读写和续租，锁和选主版本不变。新旧实例互不注销，最终按集群 ID 各收到一条就绪数据 | 用本机 OTLP 接收端验证最终快照，未核对生产长时间曲线 |
| E48 | [TestManagedMigrationLive](../../cmd/core/guarded_move_integration_test.go)中的 `ack-before-replication` 在两种转发方式下实测。副本已同步基准键，断开复制后缺少迁移键。目标确认 RESTORE 后退出，首次冻结只有源确认，排空后再取得入口确认。目标未确认，游标仍为 0，源键保留，提交和重放均被拒绝 | 未模拟目标最终比对完成到源删除之间的故障，不承诺异步复制零丢失 |

两种转发方式各 15 个子场景，合计 30 个。`go test -race -count=1 -run '^TestManagedMigration(Live|ElectionOverlap)$' ./cmd/core` 通过。E48 两种转发方式另各连续通过三轮且独立复跑通过。新增的授权、任务和资源用例由另一名独立评审者执行，三项通过无跳过。两个入口增加就绪检查后，独立评审者再跑通知隔离和延迟采集用例，两项通过，无跳过或竞态报告。补充的 15 个跨包定向测试覆盖进程退出、旧授权、跨集群隔离、回执到期与分页回收。

最终测试版本再次通过 `make gotest` 和 `go vet ./cmd/... ./pkg/... ./internal/...`。按上方构建说明设置两个临时依赖后，`go test -count=1 ./cmd/core` 全包通过。增加就绪检查后另跑 `go test -race -count=2 -run '^TestShared(LateCollectionAcrossRestart|TaskAndAuditIsolation)$' ./cmd/core`，两轮都通过。前面的 `make test-managed-ha` 结果对应补充用例加入前的实现，新增测试已在对应包单独复跑。

## 下一步

1. 三个子事项按本机门槛归档。母事项仍在实施，补验跨主机身份、实际权限分配、多入口与生产数据面接入。
2. 在独立平台提供持续隔离与故障域证明后，再接入生产自动切换。在线迁移仍需多入口、完整命令集和部署级撤销验收，Sentinel 联动在此之前保持拒绝。
3. Linux 三机和容量、长稳、性能验收独立排期。不得由本机结果推导生产恢复时限。

## 关联

- Issue：[KIBI-0002](0002-directory.md) · [KIBI-0003](0003-deploy.md) · [KIBI-0004](0004-deadline.md) · [KIBI-0005](0005-valkey.md) · [KIBI-0006](0006-etcd.md) · [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR-0002](../adr/0002-valkey.md) · [ADR-0003](../adr/0003-etcd.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 路线图：[研发路线图](../roadmap_zh.md) · 归档：[Core HA 归档索引](../specs/core-ha/README.md) · 流程：[workflow_zh.md](../workflow_zh.md)
