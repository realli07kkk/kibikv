# KIBI-0016 Core 与 Proxy 的计划退出和失权保护

- 状态：Validating
- 实现：已完成
- 评审：已通过
- 验证：部分通过

## 背景与目标

P2，关联 E03、E08、E10、E32、E38。[Core 停止路径](../../cmd/core/node.go) 收到终止信号后撤销节点路由就绪、取消目录和选主，随后限时关闭 HTTP。[计划交回](../../pkg/models/etcd/handoff.go) 已有按集群的排空与原号收尾。[Proxy 关闭](../../pkg/proxy/proxy.go) 需要先中断可能卡住的后端 I/O。目标是让主动维护有可验证的顺序，同时保持异常失权与紧急退出的保护。

## 改动设计

### 入口与退出顺序

计划维护从已有节点维护、切换 Master 和滚动升级入口开始。明确区分「维护一台候选」「退出整个 Core 节点」「下线一个 Proxy」。单集群交回不能摘除整个 Core。保留普通终止信号及直接关闭的现有兜底，不能将失权转入可延迟的正常排空。

| 阶段 | 共享 Core | Proxy | 完成依据 |
| --- | --- | --- | --- |
| 登记 | 按目标集群记操作 ID、原任和维护范围，整机退出冻结新增本地候选 | 绑定目标、启动标识与排空凭据，检查是否有冲突操作 | 同号重入读原记录，冲突 ID 拒绝，不混用不同组件的凭据 |
| 停止接单 | 整机退出撤销节点就绪，阻止目录刷新重新置为就绪。逐集群暂停竞选与新任务派发，保留核对入口 | 先按[滚动升级](../tasks_zh.md)撤出外部流量，复用[排空入口](../../pkg/proxy/rollout.go)拒绝新会话，等待旧连接迁走 | 检查真实接入结果和已接收工作清单。仅探针变红不能证明现有连接已退出 |
| 限时收尾 | 身份仍有效时只允许已提交工作的受限回写，按原号核对。租约与独立监督继续生效 | 等待已有请求、回复、阻塞与独享会话，分别记录还未结束的类别 | 不以队列为空代替后端已完成。超时保留未决范围，停止后续安装或放流 |
| 交回与停止 | 逐集群走原条件事务交回，核对新任及接管结果。持久模式沿用持久锁释放和人工核对 | 真正关闭监听、路由与后台工作后才调用[停服通知](../../pkg/proxy/stop_receipt.go)，由 Core 核对并持久记录 | 停服证明只排除原进程，不能据此宣告新入口已上线。未收到明确结果保留原号 |
| 终结 | 排空允许的在途 HTTP，结束本地资源及观测 | 已确认退出或已标记未决后，限时结束观测和审计 | 区分进程已退出、控制权已恢复、业务流量已恢复，分别留下证据 |

### 超时和中断

1. 入口受理时确定总截止，各阶段使用剩余时间并预留最终记录和关闭开销。外部服务管理器的停止窗口必须容纳所选流程。观察到更多请求、重复调用或换地址不能重置截止。排空凭据过期要重新核对，不得沿用过期排空证明安装。
2. 在途工作登记和拒绝新工作共用同一准入边界。执行 I/O 前检查资格。任何阶段失去选主资格、租约、独立确认或有效进展，立即撤销新发令资格，不等待排空倒计时。旧任不能代替新任完成交回，新任只能按原操作和现有证据收尾。
3. 计划退出超时沿用已定义的中止或待核对逻辑。取消仅在现有协议允许时生效。交回事务结果未知、Proxy 已闭停或已改变部署时，不自动恢复旧角色。节点退出不删除集群登记、资源或备份目录。
4. 保留 [Proxy 信号处理](../../cmd/proxy/main.go) 的再次终止能力和 `Close` 的中断顺序，防止持锁等待后端造成死锁。不得在强制退出前伪造审计完成或停服证明。

## 非目标

不保证强杀、断电和网络分区都能优雅结束。不会把进程退出、注册租约消失或连接断开当作旧主库持续不可写的证明。不改变故障切换和迁移许可。

## 兼容、观测与回退

复用原排空 ID、维护记录、选主历史和停服回执。新增诊断区分阶段、剩余在途类别、截止及待核对原因。复核 `kibikv_core_handoff_pending` 的既有含义，按需补退出阶段耗时及超时次数，最终状态另有审计或回执。维护[升级指南](../../site/content/docs/deployment/upgrade.md)和[滚动升级说明](../../site/content/docs/operations/rollout.md)。回退前确认未决操作和真实入口归属，防止两个进程同时上线。

## 验收标准

- [x] **0016-A** 使用可暂停的阶段事件记录器逐步推进。计划退出启动后并发触发目录刷新、提交任务和注册连接，确认不再接收受限的新工作。单集群维护时其他集群仍可服务。
- [x] **0016-B** 对每个阶段分别注入失权、截止、重复停止与进程退出。失权后新增外部发令为零，重复关闭不泄漏、不重复释放，原号完成与中止互斥。卡住的 I/O 可被打断，超时记录可追溯。
- [x] **0016-C** 旧任退出前后分别丢失交回或停服回执。由另一节点查原号，一次动作最多一条有效终结记录。未确认时不自动再次提交、不恢复旧入口、不把全部停服当作切换许可。
- [ ] **0016-D** 用真实进程分别验证慢客户端、阻塞请求、路由更新与关闭交错、首次终止和再次终止。核对监听、旧连接、路由引用、进程与审计状态。外部负载均衡摘除和服务管理器时限另在受控部署验收。

## 实施与评审

基线 `master@0f363650`。未提交依赖为同批 [Core 退出](../../cmd/core/shutdown.go)、[Proxy 退出](../../pkg/proxy/shutdown.go)、[安装前核对](../../pkg/topom/rollout.go)、会话所有权、任务及专项测试。独立评审按 [SPEC-0002 联合三](../specs/0002-engineering-contracts.md#验收引用) 复核各阶段允许的最后一个动作和观察依据。取舍见 [ADR-0004](../adr/0004-engineering-boundaries.md)。

### 独立评审记录

2026-12-26，review_checks 只读对照未提交实现、专项清单与本机日志，未自行运行构建和测试。初审未通过。指出旧排空凭据跨轮生效、普通停服应答未核对、建锁中收到停止仍可能恢复写入、容量复核期间目标换代，以及交回成功后只忽略回包而未真实断流。五处修订经只读复评均通过，另识别等待旧工作后可能过期释放的缺口，修订后由 review_checks 核对首次停止的截止、实际过期零事务及撤租剩余时间，源码与清单增量复评通过。未把外部摘流与服务管理器时限计入本机验收。

## 证据

- 2026-12-26，darwin/arm64，etcd 3.7.4，KibiKV Server 9.2.2。本机 `go test -race -count=1 ./cmd/core ./pkg/models/etcd ./pkg/coreclient` 分批执行 `TestSharedShutdown*`、`TestSharedMaintenance*`、`TestSharedHandoff`、`TestLeaseThreeNodesSixClusters`、`TestLeasePausedCoreWithLiveProxy` 与 `TestShortStopReceiptBudget` 通过。迟到目录发布在修复前可恢复就绪，修复后被拒。暂停接单关闭阶段同时提交任务、刷新目录、重载和重复关闭，原任务通知在接班节点保持未知且只发一次。原号从旧任与新任均读到同一终结版本。单集群维护未改变另一集群的选主版本，超时和成功终结互斥。真实 Core 子进程覆盖第一次停止与慢 HTTP 下再次终止。
- `go test -race -count=1 ./cmd/proxy ./pkg/proxy ./pkg/topom` 分批执行 `TestProxySignalShutdown`、`TestProxyShutdown*`、`TestProxyClose*`、`TestReactorProxyClose*`、`TestRollout*`、`TestSharedInterruptedRollout`、`TestHAPromotesWithStoppedProxy` 与 `TestBlocking*` 通过。旧实现关闭后残留一个空闲会话，现为零。真实 Proxy 入口配合回环后端，挂起 GET、BLPOP、半包和拓扑更新，观察回执前旧连接及两个监听均已关闭。丢回复不重报，第二次信号打断收尾，未写虚假完成。暂停注册、过期或冲突凭据、取消与安装前失权均能阻止继续，未执行部署脚本。真实升级回归使用临时部署钩子。
- 初审反例在修复前分别出现旧排空复活、空包和错值误确认、启动中断后写入 `synced_failed`、新版安装只读一次目标。修复后执行 `go test -race -count=1 ./cmd/core ./cmd/proxy ./pkg/proxy ./pkg/topom`，按 `TestSharedShutdown*`、`TestSyncRecovery*`、`TestProxySignalShutdown`、`TestProxyShutdown*`、`TestRollout*` 和 `TestSharedInterruptedRollout` 分批通过。[部署前复验](../../pkg/topom/rollout_test.go)有 12 组末次探测和 18 组撤流、安装、恢复中断用例，校验临时脚本执行记录。旧协议按原凭据 PUT，冲突或过期均停止。Proxy 正常退出后从临时审计文件读到一次脱敏 SET，挂起的请求与路由引用归零。回执分别覆盖明确应答、断流、空包、空值、错值和超时。再次信号直接终止，不推断审计完成。
- [交回断流](../../cmd/core/election_integration_test.go)用回环转发器在真实 Core 提交后中断 HTTP。`TestLeaseThreeNodesSixClusters` 在 `-race` 下观察一次提交，客户端得到带原号的未确认，换任后在两个节点读到同一终结版本。
- [选主清理](../../cmd/core/election.go)与[条件释放](../../pkg/models/etcd/election.go)不再分配越过集群预算的新期限。`TestSharedShutdownReleaseDeadline` 将串行通道阻塞到首次停止后 3.1 秒，清理预算 3 秒。改前原锁被删除，修复后原锁与选主版本未变。`TestSharedReleaseRemainingBudget` 改前过期仍发起一次事务、撤租获得独立 1 秒。修复后过期发起零次，正常撤租继承剩余时间。`go test -race -count=1 ./cmd/core ./pkg/models/etcd -run '^(TestSharedShutdown|TestSharedReleaseRemainingBudget|TestLeaseIndependentWatchdogs|TestLeaseLostCampaignReply|TestSharedMaintenance|TestSharedHandoff)'` 通过。
- 退出按阶段日志和原有持久回执确认证据。会话、slot、字节、阻塞和独享剩余量由排空接口补齐。[既有指标](../shared/otel_metrics_zh.md)含义不变，终止中可能没有下一帧，不能据采集缺失判定成功。已同步[运行时](../runtime_and_recovery_zh.md#计划退出与停服确认)、[滚动升级](../tasks_zh.md#proxy-滚动升级)与用户指南。

- `TestProxyShutdownProcessPhases` 从实际排空登记、停止接单、监听关闭、会话关闭、回执确认到本地资源释放分别在测试子进程退出。第一处是测试插入的登记边界，其余来自真实 `Close`。父进程核对退出码和事件顺序，收到的通知依次为 0、0、0、0、1、1。`TestProxyShutdownDeadline` 每个关闭阶段并发请求再次关闭，初次关闭后全部返回，超时或仍有占用时没有通知。
- `TestSharedHandoffExitDuringDrain` 在交回已登记且通知未返回时终止原 Master，接班者两次查询仍为同一原号、原选主版本、摘要和终结版本，保留新锁。未知投递只发出一次，人工核对后解除未决。[条件事务](../../pkg/models/etcd/handoff_test.go)另验失权与过期登记、重复与冲突原号、完成、恢复与超时中止三分支的收尾拒绝。`-race -count=1` 分组通过。review_checks 增量只读复评认可上述证据，未将分层用例视作全部故障的交叉覆盖。

- [Core 子进程](../../cmd/core/shutdown_signal_test.go)分别在停止接单、HTTP 关闭、慢请求到达 10 秒截止及资源释放时退出。父进程先核实旧 Master 已就绪，退出后等待 B 接班，再用旧凭据尝试释放，均被拒绝，B 的锁和就绪保持。子进程在对应阶段注入租约、身份确认失效和进展超时，验证原截止不变、迟到重载被拒。根据复评意见启用共享任务，停前空队列可读，停后同一请求被拒且发令计数为零。真实非空投递另按上两项核对。
- [Proxy 子进程](../../pkg/proxy/shutdown_test.go)六阶段另拒绝错启动标识与过期排空凭据，开始关闭后也拒绝解除排空。`go test -race -count=1 -v ./cmd/core ./pkg/proxy -run '^(TestSharedShutdownProcessPhases|TestProxyShutdownProcessPhases|TestSharedShutdownWithPendingDelivery|TestProxyShutdownDeadline)$'` 通过。两个子进程入口均设置 `GORACE=halt_on_error=1`。review_checks 复核启用共享任务后的断言、十个阶段必验路径与结果，认可 B 的本机分阶段验收。未穷举多个故障同时发生的组合。

全量、专项和文档检查的共同环境、运行记录与输入指纹见 [SPEC-0002 本机复测](../specs/0002-engineering-contracts.md#本机复测)。

## 下一步

0016-D 的本机进程、信号、监听、连接、路由和审计用例已通过。待 Linux 真机受控部署核对从负载均衡移除 Proxy 的效果和服务管理器停止窗口。执行与记录见验证 SOP 的[负载均衡与停止时限](../validation/linux_validation_sop_zh.md#负载均衡与停止时限)。
