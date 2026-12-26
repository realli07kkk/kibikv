# KIBI-0013 能力阶段、依赖与运行准入

- 状态：Done
- 实现：已完成
- 评审：已通过
- 验证：已通过

## 背景与目标

P1。现在由[部署渲染](../../deploy/render.py)、[Core 启动](../../cmd/core/admission.go)、[控制计划](../../pkg/models/leadership.go)和[操作入口](../../cmd/core/slot_transfer.go)分别承担部分检查。需要让维护者知道哪些规则应当一致，哪些只能在实际操作前确认。用户应能分辨版本不支持、配置未启用、依赖未满足及运行证据不足。

## 改动设计

### 统一声明和分层检查

1. 先登记四项能力。为每项标明稳定名称、作用域、配置来源、适用管理模式、引入与变更版本、依赖及互斥、最低可读写协议、回退限制、证据链接和负责检查的入口。布尔、模式枚举和依赖条件保留原配置形态。默认值仍由现有配置源提供。
2. 以已有 Go 模型中的策略判定为依据，导出可供部署工具、帮助和文档核对的非敏感约束。只导出静态规则和拒绝类别，部署工具不加载运行凭据。对相同输入比较 Go 与部署预检的共同结论。部署侧刻意更严格的部分逐条登记。
3. 分开给出「版本支持」「配置意向」「运行许可」。任一必要条件失败均不能启动相应危险动作。部署离线检查无法判定的条件显示待在线核对。成员身份、进程、目录或控制计划变化使旧判定失效，执行入口在提交前重验。展示结果不能作为授权令牌。
4. 以试验、受控试点、稳定、弃用描述成熟阶段。试验进入试点需最小故障和回退证据，稳定需满足该项冻结的支持矩阵与独立评审。变更默认值、提高最低版本、弃用和移除分别审查，必须有旧配置行为、影响范围、替代办法和过渡版本。不能从代码存在、版本号或一次测试推断成熟度。

| 首批能力 | 静态判据 | 在线判据与拒绝边界 |
| --- | --- | --- |
| 在线 slot 迁移 | `online_slot_moves` 依赖 `metadata_writes`，切换模式限 `off` 或 `observe` | 核对全部入口、源和目标身份、许可及适用范围。缺一方或能力未知时拒绝新操作，已受理操作保留原号核对 |
| Master 迁出 | `rebalance_masters` 为节点清单布尔项，变更按现有重启流程 | 必要候选都支持且启用，再检查试排、维护、预留、未决任务和交回事务。能力不明时不迁出，普通选主独立 |
| 共享任务 | `shared_tasks` 依赖任务启用，归档、投递及并发按已有规则核对 | 只允许有资格的 Master 领取，未确认通知不重发。关闭新任务不能丢弃在途记录 |
| 主库自动切换 | [切换策略](../../pkg/models/failover.go)校验模式与超时。部署模板继续只接纳 `off` 和 `observe` | 独立隔离平台的准入和持续证明另验。观察样本、探针、租约与配置开关均不能代替隔离 |

### 升级与回退

先用现有数据生成差异报告，再启用共同静态检查。需要新协议时先让读取方支持旧值和未知值，完整升级必要参与者后再启用新行为。无可靠版本证据时维持原限制。回退先停新操作，按原 ID 确认在途结果、维护和锁，检查旧版可读写范围。不能仅关闭配置绕过共享管理归属。

## 非目标

不引入远程开关中心、热改控制计划、自动开启试验能力或通用表达式执行器。本项不调整现有能力的默认值或生产权限。

## 兼容与观测

保留规范旧配置和既有拒绝响应。旧解析器可能接受的重复字段、非规范大小写与错误类型在新版拒绝。升级前检查原始清单，不对节点名称做大小写转换，见[升级说明](../../site/content/docs/deployment/upgrade.md#核对租约模式的读写范围)。附加有限原因供 [Admin](../../cmd/admin/main.go) 与 [Console](../../cmd/console/assets/core-ha.js) 展示。配置意向与实际准入分别展示，权限不足不列细节。启动失败走既有诊断，在线拒绝按能力和原因核对现有指标，补齐不可区分的拒绝计数。实施时同步[能力边界](../capability_boundaries_zh.md)、[部署核对](../../site/content/docs/operations/managed-core.md)及[升级说明](../../site/content/docs/deployment/upgrade.md)。

## 验收标准

- [x] **0013-A** 四项分别输入缺省、关闭、有效开启、错误类型、未知值、缺依赖和互斥组合。对照 [test_render.py](../../deploy/test_render.py)、Core 配置和控制计划。共同静态条件结论一致，刻意更严格的拒绝有明确依据。
- [x] **0013-B** 构造未知依赖、循环依赖、重复能力、无证据的阶段提升、默认值漂移和直接删除旧项。检查给出具体能力、依赖链或受影响版本并阻止发布。
- [x] **0013-C** 老 Proxy、新 Core、候选部分升级、启动后替换进程及权限撤销分别注入。危险动作在首个副作用前拒绝，原有合法业务与无关集群继续运行。再次满足前提后只允许重新核对过的请求。
- [x] **0013-D** 试点中途关闭能力或请求降级，已提交任务、迁移和通知仍可按原号查询。旧程序无法安全处理未决状态时明确阻止回退。部署模板始终拒绝生产自动切换。

## 实施与评审

基线 `master@0f363650`。未提交依赖为同批模型与投影、`deploy`、Core 准入及能力报告、`pkg/topom` 入口重验、Console 和 [指标](0014-metric-stability.md)。评审者从每个实际操作入口反查绕过路径，分别核对离线检查、在线授权和既有拒绝。参见[版本样本](0012-compatibility.md)、[SPEC-0002 联合四](../specs/0002-engineering-contracts.md#验收引用)及 [ADR-0004](../adr/0004-engineering-boundaries.md)。

### 独立评审记录

2026-12-26，独立评审代理 review_compat 只读复核本批未提交代码、断言、两套文档和本机日志，未自行运行构建和测试。首轮未通过，发现字段校验、部署投影和未知输入处理分歧。二轮仍有 Unicode 折叠、节点原样身份与时长小数精度反例。补齐 39 组配置与 8 份原始 JSON 后，复核 Go、部署和九项渲染日志通过。未解除自动提升所需平台条件。仅绑定本地快照，不覆盖其他发行版、Linux 真机或生产。

## 证据

- 2026-12-26，darwin/arm64。`go test -race -count=1 ./pkg/models ./cmd/core ./pkg/topom ./pkg/models/etcd -run 'Test(ManagedFeature|ManagedMoveLiveEntry|SharedFragmentedPlacement|SharedWorkFences|LeaseDrainAndRollback|SharedOfflineImportRollback)'` 分批通过。`python3 -B -m unittest discover -s deploy -p test_render.py` 渲染测试通过。共享 39 组清单输入和 8 份原始 JSON，包括重复字段、非规范大小写、空模式、时长越界和节点大小写，另核对缺任务开关、缺通道、无独立隔离平台、重复键、默认漂移、循环依赖及无证据升阶。
- 真实回环模型接口拒绝旧协议、重启、令牌变更、跨集群和无响应，恢复后再次 GET，不复用旧回执。etcd 3.7.4 下混合候选不迁出，普通接管可用。有未决任务时回退拒绝，迁移和通知按原号核对。[部署组合](0012-compatibility.md)不扩大支持版本。投影未改变默认值或部署模板禁止自动切换的范围。
- 使用[状态接口](../../cmd/core/features.go)分别展示支持、意向和待核对或阻断。在线拒绝统计使用受控原因，巡检沿用原阻断累计。

复查增加 Unicode 大小写折叠、重复字段、节点原样匹配和小数时长解析边界。`go test -race -count=1 ./cmd/core ./pkg/models/etcd ./pkg/utils/httpx` 的对应子集及 `python3 -B -m unittest discover -s deploy -p test_render.py` 9 项通过。渲染器和 Core 共用输入与预期，不把自动切换当作已具备外部隔离。

[拒绝降级验证](../../cmd/core/election_integration_test.go)由 `TestManagedMigrationAllEntries` 在同步与半异步两入口冻结前调用，[待确认投递](../../cmd/core/shutdown_test.go)在接班后用同一方法核对。前者条件比较拒绝，后者返回 `ErrUnsafe`。两者的配置版本、管理模式、目录状态和原号回执版本、状态及摘要保持不变。`go test -race -count=1 ./cmd/core -run '^(TestSharedShutdownWithPendingDelivery|TestManagedMigrationAllEntries|TestSharedOfflineImportRollback)$'` 通过。撤销授权以 `TestNativeGrantMigrationAndRevoke` 与[目录撤销](0010-reconcile.md#证据)验证。旧入口、替换进程与恢复按[准入探测](../../pkg/topom/lease_view_test.go)和[控制回执](0011-consistency.md#证据)分层验证。review_compat 增量评审通过。

全量、专项和文档检查的共同环境、运行记录与输入指纹见 [SPEC-0002 本机复测](../specs/0002-engineering-contracts.md#本机复测)。

## 下一步

无。本事项按本机范围关闭。
