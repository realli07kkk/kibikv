# ADR-0004 控制面决策、数据面保护与验收边界

- 状态：已采纳
- 关联：[KIBI-0007 至 KIBI-0017](../issues/README.md) · [SPEC-0002](../specs/0002-engineering-contracts.md)
- 范围：KibiKV `0f363650` 上的工程改进选择。保留[既有共享 Core 决策](0001-core-ha.md)与[冻结规格](../specs/0001-core-ha.md)。各项实现和验收结果由对应事项记录。

2026-12-26 采纳下列设计的[本轮实施边界](../specs/0002-engineering-contracts.md#本轮实施边界)。保留现有数据格式、业务命令和生产准入条件。新限额的启用与实机结论不在本次决策中。

## 背景与历史依据

多集群共享一个 Core 后，重复核对会消耗同一节点的预算，目录、锁、任务和入口确认却各有不同的有效范围。部署和回退也需要对照旧程序、老数据和运维查询。借鉴 Kubernetes 的分类、版本和验证方法时，需要明确每种机制允许影响的决策。

## 决策与备选项

| 议题 | 拟采用及代价 | 未选方案与原因 |
| --- | --- | --- |
| [容量试排](../issues/0007-placement.md) | 有界搜索保留不确定结论，必要条件剪枝，交回前重读。资源紧张时可能暂缓迁出 | 单纯调大上限仍可能超时。通用调度插件和全局调度者会增加生命周期、协调和故障恢复成本 |
| [必验清单](../issues/0008-conformance.md) | 稳定条款对应独立实跑事件。维护测试映射和环境证据需要额外评审 | 仅按测试名前缀或总数判断，遗漏与新增用例可以相互抵消 |
| [状态条件](../issues/0009-conditions.md) | 原字段兼容，补充有来源和时效的三态诊断。需要维护状态变化及授权范围 | 一个总健康分无法区分未启用、受限、过期和失败。将每个条件写回 etcd 会增加写入及过期状态治理 |
| [后台调度](../issues/0010-reconcile.md) | 去重核对提示，按集群轮转。保留低频完整读取及独立监督。需处理唤醒、取消与并发上限 | 所有工作统一自动重试会重复执行外部动作。全部依赖定时全量处理会让热点和无变化对象竞争资源 |
| [版本检查](../issues/0011-consistency.md) | 在各自可比的版本范围内维护读取下界。证据不足时补读或明确等待，增加部分读延迟 | 一个全局版本无法说明某个入口已执行。全量缓存直接驱动写决策会扩大陈旧样本的影响 |
| [兼容性](../issues/0012-compatibility.md) | 固定历史样本并验证安全回写。需维护支持矩阵和可复现旧版本 | 仅测当前序列化往返无法发现旧端吞掉新字段。无条件逐字节相等会误报普通对象的无关顺序 |
| [能力准入](../issues/0013-feature-gates.md) | 静态依赖共享，执行前动态复核。升级可能需要先部署兼容读端 | 只用远程开关会把启用意愿等同于具备能力。只靠离线渲染无法证明真实参与方状态 |
| [指标稳定性](../issues/0014-metric-stability.md) | 历史契约、事件序列和旧查询分别核对。迁移期间可能增加有限的双发成本 | 从同一字典同时生成当前面板和全部预期，不能识别共同漂移 |
| [请求成本](../issues/0015-request-cost.md) | 先测实际后端命令数，只有可预判的普通读请求才考虑整条预留。计量本身要验证热路径成本 | 照搬多级公平队列会增加阻塞与顺序风险。子请求逐个拒绝会造成部分执行 |
| [计划退出](../issues/0016-shutdown.md) | 主动维护分阶段，异常失权立即停写。需要保留核对入口和有界清理时间 | 所有退出统一等待可能延长旧任发令窗口，全部立即断开则无法合理收尾计划维护 |
| [包依赖](../issues/0017-import-boundaries.md) | 按具体生产包及真实构建图检查，测试与适配层单列。需维护目标环境和例外 | 禁止整棵目录导入会阻断合法的驱动装配。只查字符串会漏掉传递路径 |

## 范围与后果

继续使用 KibiKV 自带的控制面和 etcd 条件事务。引入 CRD 或 Operator 会增加第二套期望状态、部署前提和管理权交接，目前没有必须依赖 Kubernetes 运行的需求。Kubernetes 的客户端选主实现明确不提供旧任隔离保证，不能用它替换现有选主版本校验、停服证明或独立隔离。业务数据转发继续使用本地已生效路由。

改动可按事项独立采用或撤回。只读观察先于改变执行路径，任何时刻同一动作只由一个执行者负责。若验证发现无法保持兼容、无法合理界定资源上限或无法提供可靠证据，保留旧行为，记录该条未签收及遗留影响。新旧控制协议不可互读、不可安全回写或需要新的共享写权限时，另行评审相应决策。

## 验收标准

- 每项都有一个可以使错误实现失败的反例和一个保留原行为的对照。联合修改需覆盖[联合场景](../specs/0002-engineering-contracts.md#验收引用)。
- 观察失败不得扩大权限，重新排队不得造成重放，计划变更不能覆盖已确认的新状态。回退后继续保留未决证据。
- 架构决策是否采纳、代码是否交付、实机是否签收分别记录。未具备外部条件的条款保留待验证。

## 证据

Kubernetes 参考快照为 `783f01b4c3573962b732ef55706da85e1a717f09`。以下均为该仓库内相对路径，可按符号复核，未引入其代码或依赖。

| 机制 | 参考位置 |
| --- | --- |
| 失败分类与重排 | `staging/src/k8s.io/kube-scheduler/framework/interface.go` 的 `Code`，`pkg/scheduler/framework/preemption/preemption.go` 的 `findCandidates`，`pkg/scheduler/backend/queue/scheduling_queue.go` 的 `isPodWorthRequeuing` |
| 测试清单与兼容性 | `test/conformance/walk.go`、`hack/verify-conformance-yaml.sh`、`staging/src/k8s.io/apimachinery/pkg/api/apitesting/roundtrip/compatibility.go` 的 `runPreviousVersionTest` |
| 条件、队列与读取下界 | `staging/src/k8s.io/apimachinery/pkg/api/meta/conditions.go` 的 `SetStatusCondition`，`staging/src/k8s.io/client-go/util/workqueue/queue.go` 的 `Add`、`Done`，`pkg/controller/replicaset/replica_set.go` 的 `EnsureReady`、`WroteAt` 调用 |
| 依赖和版本 | `staging/src/k8s.io/component-base/featuregate/feature_gate.go`、`test/compatibility_lifecycle/cmd/feature_gates.go`、`hack/tools/instrumentation/stability-utils.sh`、`cmd/import-boss/main.go` |
| 并发、退出和隔离边界 | `staging/src/k8s.io/apiserver/pkg/util/flowcontrol/request/width.go` 的 `WorkEstimate`、`staging/src/k8s.io/apiserver/pkg/server/genericapiserver_graceful_termination_test.go` 的退出顺序断言、`staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go` 的包说明 |

## 下一步

[请求成本](../issues/0015-request-cost.md)只采纳计量。启用新限额前需另行对照隔离环境的性能、资源上限与拒绝语义。[计划退出](../issues/0016-shutdown.md)的外部摘流和停止窗口在受控部署中复核。Linux 与生产准入仍按原流程判定。

## 关联

[事项索引](../issues/README.md) · [规格与验收入口](../specs/0002-engineering-contracts.md) · [ADR 索引](README.md) · [研发路线图](../roadmap_zh.md#工程改进提案)
