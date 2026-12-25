# KibiKV Core 多节点高可用改造方案

**架构评审稿 v1.0**　·　2026-12-24　·　基线 `master @ 2f98c8af77797516f0682a5638e72219cb78e728`

> **建议决策**　保留一个 `kibikv-core` 可执行文件，每个 product 部署 3 个常驻实例，共用现有外部 etcd。每个 product 同时只有一个任期可提交管理写入。先实现安全让位、接管和拒绝旧命令，再开启故障自动接管。第一版允许明确标出的危险操作暂停，不能用“选主成功”代替“集群已恢复”。

本文按当前源码、配置、测试定义和工程文档设计。下文的接口、配置、时限、状态名和里程碑均为提案，路径相对仓库根目录。本文没有修改工程、运行故障演练或测得切换时间。

## 1. 交付目标与取舍

### 1.1 要解决的故障

当前版本的 Core 异常退出后，etcd 会保留持久锁。运维要隔离旧进程，核对锁创建版本并人工释放。目标是让常见的进程退出、主机宕机、升级重启、单侧网络分区在条件满足时自动恢复管理服务，避免误切主、误解锁、重复迁移和重复执行运维任务。

| 维度 | 建议决策 | 代价或边界 |
|---|---|---|
| 一致性 | 复用外部 etcd 3.7.x，当前 Go 客户端锁定 v3.7.4。以 product 为选主粒度 | etcd 失去多数派时暂停控制面写入。恢复多数派后重新确认归属 |
| 部署 | 推荐 3 个 Core 分散部署，最低 2 个可形成主备。etcd 生产建议 3 或 5 成员 | 仲裁发生在 etcd。仅余 1 个 Core 时，它仍可通过 etcd 多数派竞选 |
| 结构 | 维持模块化单体。进程常驻，按任期创建控制器、池和调度器 | 不引入 Core 间复制日志、第二套 Raft 或共享可写本地目录 |
| 入口 | 首版读写管理请求统一走已就绪 Leader。备节点只有探活、角色、受限诊断 | 不依靠备节点分摊管理查询。可先预热只读信息，接管时重新验证 |
| 可用范围 | 允许独立资源部分恢复。不能证明范围独立时保持整个相关操作关闭 | 不承诺所有功能同时恢复，也不能只因一台故障 Server 无响应就永远阻止故障处理 |
| 数据面 | 已上线 Proxy 沿用有效路由，业务请求不增加 etcd RPC | 被锁 slot、过期策略样本、后端故障和新 Proxy 上线仍可能受影响 |
| 兼容 | 保留原有单节点持久锁模式为默认，HA 显式启用 | 同一 product 不允许两个选主协议同时运行。升级有一次受控的管理面维护窗口 |

**首版验收目标**　在同一健康 etcd 集群、目标可达、无未决危险动作、正常规模的固定测试拓扑下，计划切换以 5 秒内为工程目标，非计划切换以 15–30 秒为初始预算。分别记录首次发现故障、获得新任期、首个可信只读响应、首个成功管理写入和所有资源恢复时间。以最后一次成功的旧主探测到新主实际写入并读回的间隔统计管理中断，记录探测间隔。不得把 TTL 当作恢复上界。已提交的 etcd 元数据在原多数派存续条件下以零丢失为目标，未确认外部操作和本地文件单独核算。

### 1.2 运行视图

```text
 Console / Admin / kibikv-ha / Proxy 回调
             │ 发现就绪地址，或通过只选 Leader 的负载均衡
             ▼
    ┌────────────────┐      ┌────────────────┐      ┌────────────────┐
    │ Core A         │      │ Core B         │      │ Core C         │
    │ Leader         │      │ Follower       │      │ Follower       │
    │ 本届 Topom     │      │ 观察、预热     │      │ 观察、预热     │
    └──────┬────┬────┘      └───────┬────────┘      └───────┬────────┘
           │    └──────────────┬────┴───────────────────────┘
           │                   ▼
           │       外部 etcd 多数派 · 选主、元数据、操作证据
           │
           ├── 带任期的管理请求 ──► Proxy / Server
           └── 受限外部动作 ──────► Sentinel / Shake / 主机任务

 业务客户端 ────────────────────► Proxy ─────────────► Server
```

这里有三个独立概念。etcd 自己的 Raft Leader 负责协调器共识，Core Leader 对产品管理负责，Server 主库决定业务数据写入位置。切换 Core 不触发 Server 提升，不重置 Sentinel 的 `config-epoch`，也不把 `kibikv-ha` 当作 Core 选举器。多数派故障语义见 [etcd 故障处理](https://etcd.io/docs/v3.7/op-guide/failures/)。

## 2. 当前实现与主要缺口

以下是按基线源码核对的关键路径。符号比行号更适合实施时定位。

| 位置 | 已有行为 | 改造重点 |
|---|---|---|
| `cmd/core/main.go:129–195` | 创建一个 Topom，抢锁冲突每 2 秒重试，超过上限退出 | HA 模式使用常驻角色循环，冲突属于正常待机。配置或鉴权拒绝要明确报错 |
| `pkg/topom/topom.go:248–358` | `New` 创建连接池、管理器、监听、审计和 OTel，启动 `serveAdmin`。管理监听早于拿锁 | 监听归进程持有。备节点不实例化有可写副作用的管理器 |
| `pkg/topom/topom.go:364–439,460–595` | `Start` 同时抢锁、加载、纠正同步状态、开放在线状态并启后台任务。`Close` 关闭监听、池、存储、观测并释放锁 | 拆开取权、恢复、发布服务、停止任期、进程退出，避免同一对象反复启停 |
| `pkg/models/store.go:280–386`、`pkg/models/etcd/lock.go` | 具备条件创建、恢复标记互斥、未知结果回读、按创建版本释放 | 保留原协议。新增携带租约且核对完整身份的选主事务 |
| `pkg/models/etcd/core.go:20–55`、`client.go:391–455,693–741` | `BindCore` 在客户端设置可变 owner，写入按锁创建版本比较，部分记录另有业务和 MVCC 版本检查 | 旧协程若复用重新绑定的客户端可能借到新任期。每届独立写客户端，所有批次保留比较 |
| `pkg/topom/route_dispatch.go:77–109` | `confirmOwnershipContext` 明确把 `info.Lease != 0` 判作失权 | 按模式核对预期租约。直接给旧锁附 Lease 会使现有检查失败 |
| `pkg/topom/topom_api.go:35–80,212–235` | 路由统一登记，部分鉴权路径对非 GET/HEAD 检查 `IsOnline`，等待期可认证关机 | 统一按操作定义准入，覆盖无 xauth 视图、会生成票据的查询、后台调用和已进入的请求 |
| `pkg/topom/topom_proxy.go:221–389`、`pkg/proxy/router.go:637–710` | FillSlots 已带创建版本和序号。路由检查有 Proxy 全局最高任期与单 slot 顺序控制 | 独立推进管理任期，覆盖无路由变化的接管、非路由写、Proxy 重启和延迟消息 |
| `pkg/topom/route_journal.go`、`operation_ledger.go`、`recovery.go` | 有路由意图、分入口回执、有限操作记录、只读核对和人工归档 | 将核对结果用于恢复决策，保留不确定记录。一次采样无法证明旧进程已停 |
| `pkg/utils/redis/client.go:443–565`、`pkg/topom/failover.go` | 复制变更通过 MULTI/EXEC，迁移和计划切主直接下发后端命令 | 处理连接复用、事务排队、异步任务和外部命令迟到。etcd 事务管不到这些动作 |
| `pkg/topom/topom_data_migration.go:208–251`、`pkg/ops/evidence.go` | 构造迁移管理器会加载本地记录。操作账本只有摘要和有限进度 | 备节点构造阶段不能把本地旧任务当成可执行队列，也不能按本地目录推断其他节点的进程状态 |

**为什么选单键事务**　现有 `/topom` 同时承担产品锁、地址发现和 Epoch 来源。单键比较创建可保留这三个约定，还能把 `/restore` 互斥条件放进同一个事务。复用 `pkg/models/etcd/lease.go` 的租约原语，但 `PutWithLeaseIfAbsent` 只检查键不存在且只返回成败，不能原样充当选主事务。Proxy 在线登记会补建失踪的记录，Core 丢失领导键后必须结束旧任期。

## 3. Kubernetes 源码对照与设计修正

采用 [Kubernetes v1.38.0 发布标签](https://github.com/kubernetes/kubernetes/releases/tag/v1.38.0)。以下链接固定到该标签，client-go 使用同一仓库 `staging/src` 内的版本。核对了控制器管理器、选举库、锁、写入控制、队列、两个控制器及测试源码。这里只借鉴运行机制，不引入 Kubernetes API Server 或 client-go 依赖。

### 3.1 先分清三种行为

| Kubernetes 路径 | 源码中的实际行为 | KibiKV 选择 |
|---|---|---|
| 常规选主，默认开启 | 初始化独立的选举客户端，获取 Lease 后回调启动控制器，续约超过期限失败时结束。KCM 默认失权路径执行非零退出 | 首版确认失权后永久封闭该任期。完成清理才回到待机，清理超时让守护程序重启 |
| `LeaderElectionRecovery`，v1.38 Alpha，默认关闭 | 写入通道先关闭，可暂停的队列停取任务。只尝试续回原持有记录，发现缺失或已易主就结束。恢复原租约后可再开放写入 | 吸收写入拦截和队列暂停。第一版不在失权后原地恢复原任期，避免复用不确定的 Server 指令、票据和 worker |
| `CoordinatedLeaderElection`，Beta，默认关闭 | 候选对象带二进制及模拟版本，交由独立协调者按版本等条件选主。KCM 开启此模式时忽略上述恢复特性 | 实现产品级协议兼容检查。首版不引入另一个仲裁控制器，不给业务操作拆独立 Leader |

依据见 [KCM 特性默认值](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/controller-manager/pkg/features/kube_features.go#L80-L85)、[协调选主默认值](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/features/kube_features.go#L2353-L2356)、[KCM 回调](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L425-L454)、[恢复与协调选主互斥](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L1001-L1013) 和 [协调选主策略](https://kubernetes.io/docs/concepts/cluster-administration/coordinated-leader-election/)。另外，`ControllerManagerReleaseLeaderElectionLockOnExit` 也是默认关闭的 Alpha 开关，应将优雅释放单独设计和测试。

### 3.2 沿调用链看哪些机制值得搬过来

**① 常驻进程与控制器分离。** [Run](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L232-L317) 先创建健康检查、HTTP 服务，再定义当选后的运行逻辑。[节点身份与选举回调](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L328-L455) 用主机名加进程 UUID，[leaderElectAndRun](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L1025-L1077) 组装锁、时限、回调与探活。选举开启时，控制器上下文在当选路径内创建。KibiKV 应先拆 `New`，把有写能力的连接池和任务管理器放在任期里。备节点可提前建立只读缓存，但不能复用旧写实例。

**② 选主与续期的并发模型。** [LeaderElector.Run](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L284-L303) 获权后异步调用 `OnStartedLeading`，本身继续续期。[回调约束](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L222-L244) 明确停止回调可能在从未当选时触发。因此不能在停止回调里无条件解锁或假设任务全部结束。KibiKV 由一个串行角色循环处理事件，每个事件附任期标识。启动和恢复工作异步执行，续租不等待缓存加载、网络探测或拓扑锁。

**③ Kubernetes Lease 与 etcd Lease 语义不同。** [LeaseLock.Get/Create/Update](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/resourcelock/leaselock.go#L41-L96) 经 Kubernetes API 更新一个有 `resourceVersion` 的对象。[tryAcquireOrRenew](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L749-L821) 在本地租约仍有效时优先乐观更新，失败后重读，依据记录变化和本机观察时长判断竞争时机。KibiKV 直接使用 etcd 服务端租约和事务。只要领导键仍存在，就不能根据本地超时覆盖它。KeepAlive 成功也不能证明键没有被删除或换绑。

**④ 严格区分“尝试恢复”与“新获权”。** [renewWithRecovery](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L421-L486) 在失败后先关门再通知。[tryRecover](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L547-L609) 只更新仍由本身份持有的记录，不创建新记录。KibiKV 遇到明确失权立即销毁旧任期，所有晚到回执只能用于审计。未来若要优化短暂网络抖动，只能在同一持有者、同一创建版本、同一租约且未宣布失权时恢复，外部动作仍需重新核对。

**⑤ 把写入限制放到出口。** [createClientBuilders](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L942-L969) 给控制器客户端统一包装 transport，[WriteGate](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L334-L350) 明确不能把选举客户端也拦住。[写入关闭与注册顺序](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/writegate.go#L82-L132) 先撤销在途请求，再同步通知可暂停组件。[RoundTrip](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/writegate.go#L148-L194) 只放行安全方法，拦截新写并尝试取消在途写。KibiKV 除 HTTP 还有 Redis 协议、文件、子进程和通知，必须在这些出口统一执行任期检查。取消网络调用并不能撤销对端已经执行的动作。

**⑥ 缓存就绪与控制器启动分开。** KCM 在 [BuildControllers](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L729-L779) 登记可暂停控制器，在 [RunControllers](https://github.com/kubernetes/kubernetes/blob/v1.38.0/cmd/kube-controller-manager/app/controllermanager.go#L828-L928) 错峰启动、等待关闭并报告超时控制器。启动 informer 不等于缓存已同步。[DeploymentController.Run](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/controller/deployment/deployment_controller.go#L189-L221) 与 [NamespaceController.Run](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/controller/namespace/namespace_controller.go#L199-L244) 分别等待所需缓存后才启动 worker。KibiKV 需要独立的拓扑一致性、任期隔离、执行证据和后台调度四项就绪判定。

**⑦ 只排资源键，每次重新算目标。** [workqueue.Add/Get/Done/Pause](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/util/workqueue/queue.go#L243-L344) 通过 dirty 和 processing 两组状态合并重复事件。同一键执行中又发生变化，完成后再排一次。暂停会阻止取新任务，已经出队的任务仍需单独取消。[Deployment 错误分类](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/controller/deployment/deployment_controller.go#L508-L541) 和 [Namespace worker](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/controller/namespace/namespace_controller.go#L144-L196) 展示成功清除退避、明确等待、限速重试的不同路径。KibiKV 可用在路由修复和配置补发。切主、清库和截断 AOF 这类一次性动作只允许队列触发核对，禁止自动重复命令。

**⑧ 探活和交权各有边界。** [Check](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L834-L862) 对非主节点可以返回健康。该检查不能直接充当负载均衡的写入口。[ReleaseOnCancel 的前提](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L170-L175) 要求先结束临界区，[tryRelease](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L628-L663) 释放前重新读取持有者。KibiKV 需要主动排空、比较释放、接管时重做目标隔离，三者分别处理不同风险。

### 3.3 参数如何借鉴

KCM 的 `LeaseDuration / RenewDeadline / RetryPeriod` 推荐值是 15 / 10 / 2 秒，且验证租期大于续期截止、续期截止大于带抖动的重试周期。见 [默认值源码](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/component-base/config/v1alpha1/defaults.go#L35-L45)、[检查逻辑](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L74-L104) 和 [KCM 参数表](https://kubernetes.io/docs/reference/command-line-tools-reference/kube-controller-manager/)。

KibiKV 建议取相同量级作为故障测试起点。这里的 2 秒用于兜底查询及竞争重试，etcd KeepAlive 流按 SDK 实际节奏工作。为避免误用，不把固定 5 秒续租写成协议。租约确认、领导键所有权确认和业务任务超时要分别计时。

> **最重要的区别**　[client-go 包注释](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection.go#L17-L36) 明确指出其选主不提供 fencing。[etcd 对外部资源的说明](https://etcd.io/docs/v3.7/learning/why/)同样要求资源端参与校验。KibiKV 对 Proxy 和 Server 的保护比选出一个 Leader 更重要。

## 4. 进程结构与角色生命周期

### 4.1 推荐的代码边界

保留 `pkg/topom` 现有业务方法，先用组合对象隔离生命周期，避免一次重写全部控制器。下表中的新文件及类型为建议命名。

| 归属 | 拟设对象与文件 | 拥有的资源和职责 |
|---|---|---|
| 进程 | `cmd/core/main.go`、`pkg/topom/node.go` 的 `CoreNode` | TLS 监听、路由、认证、审计、进程级 OTel、节点身份、信号、当前任期只读指针 |
| 选主 | `pkg/models/client.go` 增加独立小接口，`pkg/models/etcd/election.go` 提供实现，`pkg/topom/election.go` 驱动状态机 | 读锁、观察、竞争、续期、降级、释放。只暴露选主操作，禁止给业务模块无约束写客户端 |
| 任期 | `pkg/topom/term.go` 的 `LeaderTerm` 持有本届 `Topom` | 不可变任期身份、专属写客户端、任期 context、连接池、控制器组、在途登记与关闭完成信号 |
| 写入控制 | `pkg/topom/write_gate.go`、`pkg/topom/takeover.go` | 入口按操作准入，出口按任期及资源许可提交。恢复阶段只开放检查、隔离与受控修复 |
| 调度 | `pkg/topom/controllers.go`、`pkg/topom/reconcile_queue.go` | 按依赖触发、限并发、暂停、取消、排空、公开最后成功时间和阻塞原因 |
| 发现 | `pkg/models/topom.go`、拟增 `pkg/corediscovery` | 复用产品模型、解析任期与就绪状态、刷新客户端。Proxy 包继续只依赖接口，etcd 实现从命令入口注入 |

保留已有 `topom.New` 与 `Start(false)` 的单实例和测试语义，逐步抽出内部构造器。HTTP handler 由常驻节点托管，每次请求只获取一次当前届实例和可释放的在途引用。失权后旧引用再也拿不到新届写权限。不要在同一对象里重置 `closedFlag`、复用 `exit.C` 或把旧客户端再 `BindCore` 到新版本。

### 4.2 状态转移和资源所有权

```text
启动 ──► Follower ──► Candidate ──► Recovering ──► Leader
             ▲            │              │            │
             └── 竞争失败 ─┘              └─────┬──────┘
             ▲                                ▼
             └──── 清理完成 ◄──────────── Demoting ──► 清理超时退出
```

| 角色 | 允许的工作 | 明确禁止 |
|---|---|---|
| Follower | 节点探活、观察任期、可选只读预热 | 打开任务队列、发送采样和通知、修复元数据、主动管理后端 |
| Candidate | 创建本次租约、条件抢锁、确认结果 | 管理写入和控制器启动 |
| Recovering | 加载持久状态，核对未决操作，推进受控目标的最低任期，记录恢复决定 | 一般业务管理变更、直接启动原有 `resumePromotions` 或任务 Tick |
| Leader | 按已确认的资源范围提供服务，启动已满足条件的控制器 | 向未隔离资源发冲突命令，让未决任务绕过恢复判断 |
| Demoting | 拒绝新写、取消任期、收尾、必要时有条件释放 | 接收新任务、自动回到同一旧任期、借新任期补写旧回执 |

因为 `Topom.Start` 目前会在加载后紧接着启动多类周期任务，必须拆成“载入快照 → 隔离与核对 → 发布可服务状态 → 启动调度”。在 `Recovering` 中内部写权限只给明确列举的恢复动作，例如标记中断同步、归档已证实的回执。恢复代码同样受当前任期约束。

### 4.3 生命周期并发规则

1. 选举循环不获取 `Topom.mu` 或 `topoWriteMu`。角色切换串行化，关闭写入只更新本地状态并取消 context，慢 I/O 放在后续清理阶段。禁止在持有 Topom 状态锁时等待 worker 退出。
2. 所有 HTTP、定时器、Sentinel 订阅、重试器和子进程启动先登记在途引用。关闭与登记在同一短临界区决断。先封闭新引用，再等待已登记引用，避免等待开始后新任务穿入。
3. 每届生命周期只减不增。过期 goroutine 即使在下一届运行时返回，也只能关闭自己的资源。旧实例不能写新缓存、重开写门、更新新一届指标或关闭新监听。
4. 选举通道与业务写入通道分离，降级时能够继续做必要的归属核验。退出超时要记录未结束的控制器、资源和操作号，退出进程。进程退出本身不能证明远端工作已停止。

## 5. etcd 协议与租约

### 5.1 键、身份和生命周期

以下路径均相对 `/codis3/{product}`。尽量沿用已有键。

| 键 | 生命周期 | 约定 |
|---|---|---|
| `/topom` | 单机为持久，HA 绑定本届专用租约 | 保留 `admin_addr`、`owner_id` 及原 Topom 字段。HA 增加协议版本、node_id、boot_id、phase 和部署代号。Epoch 从键的 create_revision 读取 |
| `/restore` | 现有恢复标记 | 所有抢锁事务必须比较它不存在。存在时阻止接管和调度 |
| `/core-ha/config` | 新增，持久 | 运维显式启用，记录模式、集群身份、产品部署代号、最低协议及允许的配置代次。停用和灾备重置受专门权限控制 |
| `/core-ha/members/{node_id}` | 可选，独立短租约 | 展示节点地址、启动标识、版本、能力和最近状态。绝不据此判定领导权或删除锁 |
| `/core-ha/guards/{scope}` | 新增，持久 | 仅用于现有日志无法覆盖的外部动作。记录资源互斥、操作 ID、请求摘要、阶段、任期和结果，随故障保留 |
| `/core-ha/schedules/{id}`、`/core-ha/runs/{id}` | 后续新增，持久、有界 | 小型定时定义与执行归属。敏感参数用受控引用。保留清理下界，防止历史窗口重复执行 |
| `/route-journal`、`/operations`、`/pending-slots`、`/create-some`、`/pending-acl-users` | 原有持久状态 | 分别保留路由意图、任务证据和未完成动作。禁止随租约删除，已有事实不另存第二份 |

`node_id` 标识部署节点，`boot_id` 每进程随机生成，`owner_id` 每次独立竞选重新生成，同一次结果未知的确认过程保持不变。完整任期身份为产品、部署代号、etcd 集群身份、创建版本、owner_id、lease_id。跨集群或灾备恢复时先拒绝不同代号，禁止把不同 etcd 历史中的 revision 直接排序。

### 5.2 从待机到当选

1. 只读核对集群身份、HA 协议、节点配置和管理地址。线性一致读取 `/topom` 与控制记录，记录响应头 revision `R`。有有效持有者时从 `R+1` 观察。遇旧持久锁报告协议冲突，不自动删锁。
2. 键缺失时加入短随机抖动。申请独立 Lease 并开始消费续租响应。事务同时比较 `Version(/topom)=0`、`Version(/restore)=0` 和允许竞选的配置版本，满足才写入绑定 Lease 的 `phase=recovering` 记录。竞争失败释放本次落败租约并回到观察，不能把正常待机当成启动失败。
3. 事务成功提取新键的创建版本。响应丢失时线性一致回读，必须同时匹配本次 owner、租约、集群、协议和创建版本。无法确认时保持禁写。若放弃本次尝试，停止其续期，确保该租约不再可生效再发起新一轮，防止延迟的创建请求留下无人管理的锁。
4. 恢复完成后，用同一键条件更新为 `phase=ready`，保留原 Lease 和创建版本，不删键重建。每次更新比对预期创建版本、租约和记录修改版本，禁止更换所有者。若发布回执丢失，先读回核实再开放本地入口。发布与本地就绪之间的短窗口只允许返回暂不可用。
5. 新增和现有的元数据写、删除、批量写每批都要在同一事务内核对本届归属和允许状态，继续保留业务 revision、MVCC 比较及恢复标记条件。控制记录变更会使旧许可失效，重新计算事务操作数、字节预算和分批界限。批次部分成功要回读整个受影响范围，不能重新选 slot。

建议将未变的锁内容按其 `mod_revision` 一并约束，防止键未删除但值被改写。状态切换引起的版本变化只能由该任期内的串行发布操作承接，旧阶段拿到的凭证自动失效。etcd 的 Lease 失效会删除关联键，Watch 可能延迟或因压缩取消。权威判断来自线性一致读和条件事务，参见 [etcd API](https://etcd.io/docs/v3.7/learning/api/) 与 [一致性保证](https://etcd.io/docs/v3.7/learning/api_guarantees/)。

### 5.3 续租、失联与切换

- **正常运行**　专用通道消费 KeepAlive。按建议每 2 秒独立线性核对领导键，遇异常更快复查。维护最近有效续租、最近成功核对、最近尝试三种单调时间。Watch 只负责唤醒，断流按 revision 接续，历史被压缩则重新读取全量并从新版本之后观察。
- **可疑状态**　续租流异常、归属核对超时或发现快照失真，立即撤下写就绪，暂停派发、取消可取消的在途写。若只是短暂错误，在 10 秒截止前取得新鲜租约确认和同一身份的线性核对，重新核实受影响资源后才恢复。存疑期间保持禁写。把“可疑”实现为任期内暂停标记，不能只靠 HTTP 探活。
- **明确失权**　键消失、身份或租约变更、租约已失效、部署代号变化，或任一必要确认超过截止，立即进入 Demoting。关闭状态不可逆，等待下一轮获得新创建版本。晚到的旧 KeepAlive 不能重新开门。任期检查要在发起实际操作时检查时间新鲜度，避免暂停的进程恢复后先跑业务协程。
- **计划切换**　校验目标可竞选和当前无禁止交权的操作，撤下入口，继续续租并限时排空，提交最后回执后比较释放旧锁。只有确认放弃成功才以已让位返回。第一版通过原主短暂退避让其他节点竞争，不承诺指定接班者。排空超时时取消主动释放，保持禁写并告警，退出时停止续租，由接管协议处理不确定动作。
- **多数派丢失**　停止新的管理写入，拒绝本地强选。不要假定等待一个 TTL 后锁已删除。多数派恢复后重新读取锁与配置，旧持有记录仍存在时等待其合法释放或过期。进程异常退出不能作为旧 Server 操作结束的证据。

## 6. 防止旧主继续操作集群

### 6.1 用一次网络分区说明正确顺序

假设 A 持有任期 101，它能访问 Server，但与 etcd 断开。B 后来获得任期 118。即使 B 已经写入 etcd，某个 Server 也可能还没见到 118。此时只校验“任期不小于本地最大值”，仍可能让 101 的请求生效。

| 时刻 | A 或网络中的旧动作 | B 的处理 | 必须成立的结果 |
|---|---|---|---|
| T0 | 已登记组 7 的升主意图，回复未知 | 待机 | 升主意图不随租约消失 |
| T1 | A 失联或整个进程被暂停 | 等领导键失效后条件竞争 | 禁止基于超时强删锁 |
| T2 | 任期 101 的包可能仍在路上 | B 取得 118，仅进入恢复，冻结组 7 的冲突动作 | 新任期可写受限的恢复记录，不能向组 7 发第二条升主 |
| T3 | 旧包可能先于隔离到达 | 对相关入口与后端推进最低任期，确认旧动作已终止或分类为未决 | 在隔离确认前发生的结果一律重新检查 |
| T4 | A 恢复，旧包或回执迟到 | 按实际角色、复制关系、主库证据和路由回执作决定 | 已确认新任期的目标拒绝旧命令，旧回执不能完成新操作 |
| T5 | 无法确认某一目标 | 保持该组或全部关联资源受限，暴露原因 | 不以缺少响应证明已停机，不因接管超时放宽条件 |

**接管的安全边界是目标已经确认新任期，且此前未完成动作已被排除或隔离。** 对跨两个组的迁移，覆盖源组、目标组、所有相关 Proxy 和两端已有执行器。对产品级 ACL 涉及全部纳管节点。无法证明影响范围时，阻断产品级冲突写入。仅记录一个全局 Epoch 无法解决跨目标竞争。

### 6.2 各层职责

| 层次 | 必须做的检查 | 不能解决的问题 |
|---|---|---|
| Core 本地 | 入站请求、后台调度与实际出站前检查任期、许可、取消信号与资源冲突 | 进程暂停、已发出的网络包 |
| etcd | 将任期比较与元数据写、意图登记、互斥占用放在同一事务 | 外部目标已经接受的命令 |
| Proxy / Server | 接受经认证的新任期，拒绝旧任期和非法重放。隔离与效果提交在同一串行边界 | 推进任期前已经完成的变化、独立后台任务 |
| 外部系统 | 支持目标端拒旧、经验证的旧执行者隔离，或明确人工核对 | 对无法证明停止的动作不得承诺无条件自动接管 |

**外部动作记录**　每次有副作用的操作先固定操作 ID、资源范围、预期拓扑版本、请求摘要、目标进程和任期。先保存意图，再以事务标成“可能已发送”并占用目标，确认成功才允许发包。收到真实回执后按原任期与操作版本比较提交。响应丢失或执行者崩溃按 `unknown` 保留，不能从目标列表删除。相同 ID 不同摘要拒绝，相同 ID 同摘要返回记录或核对中。明确未发可重新安排，未知结果只触发核对。跨组占用应在同一事务内获得，超预算时改用产品级互斥或拒绝，禁止拿到一半就执行。

已有 `route-journal`、组提升状态、`operations` 等是各自动作的事实来源。可直接表达互斥和结果的路径不重复登记。新记录只覆盖缺失的外部动作，跨记录有一致性要求时一次提交，或先写保守占用、最后清理，经测试证明每个中断点都不会开放冲突写。

### 6.3 Proxy 的完整管理任期

1. 在 `pkg/proxy/proxy_api.go` 新增受认证的能力查询与任期接管操作。确认产品、部署代号、Core 身份、Epoch、Proxy token 与本次启动标识。任期推进采用独立操作，不能依赖本轮碰巧下发了某个 slot。普通管理请求只接受已经安装的当前任期，禁止由任意大数字隐式提升。
2. 在现有 `DispatchEpoch / DispatchSeq` 外增加管理面统一校验。保留 slot 内顺序、同版本内容冲突和 Sentinel 主库裁决。其他资源采用各自 revision 或范围序号，拒绝跨任期旧请求，避免全局单序号误伤并行的独立发布。
3. 覆盖 ACL、QPS、策略、Sentinel 配置和重订阅、读路由采样、自动缓存租约、排空升级、启动、停机、断会话、清统计以及回调地址修改。按真实路由登记表生成覆盖测试，新增未分类写路由直接使测试失败。Admin 直连的管理写需转经 Leader 或受明确的应急隔离流程约束。
4. 在请求解析后、实际替换状态或启动异步动作前再次核对。隔离确认必须和状态提交串行，耗时网络不占状态锁。若旧动作已经进入执行段，等其完成或明确报告未决。不能仅在 HTTP 中间件检查一次。
5. 重启后默认关闭管理写，先核验当前任期及目标进程身份，再恢复纳管。可由 Proxy 用只读协调器通道验证，或通过可信的独立管理通道完成引导。禁用 HA 下的无版本初始化旁路，拒绝将首个旧请求当作新任期。原单机 `--fillslots` 和兼容逻辑保持原语义。
6. 更新管理任期时安全刷新 Core 回调地址。`StartWithCore` 当前仍用 `dashboard` 查询参数，保留原协议，另加带任期的地址更新，避免为了切换回调而重新启动 Proxy。检查缓存失效广播、停服回执和发布修复。旧回执按原进程和任期核对，不能直接当作当前停服证据。

### 6.4 Server、Sentinel 和外部 worker

**推荐目标实现**　对内嵌 KibiKV Server 增加独立的管理连接身份和任期校验。第一阶段先划清覆盖面，完成保护的功能才允许自动恢复。需要兼容普通业务命令和现有单机部署。不得在 Redis 普通请求路径上增加 etcd 访问。

- **身份与引导**　HA 启用时分离 Core 管理身份、Proxy 服务身份、Server 间迁移身份和业务 ACL。受管理的命令必须经专用身份和受校验的任期会话提交，不能保留同凭据的裸指令旁路。目标单独验证推进任期的来源，绑定产品、部署、进程和 owner。建议由独立只读协调器观察进程在本机受保护通道安装经核实的任期，或采用可验证的外部隔离。不能让旧 Core 自报一个未来任期。缺少可信引导时保持受限。
- **落地方式**　优先评估复用 Go 侧 etcd 驱动提供可独立部署的本机任期验证服务，Server 只负责本机通道与执行检查。该服务属于后端自动接管的可选依赖，先以原型验证复杂度。对已有可靠带外隔离的部署，可先采用主机隔离方案，避免立即新增守护进程。若两者均不可用，受影响的变更转人工。禁止把部署在旧 Core 上、随旧 Core 一起暂停的心跳当成隔离证明。
- **执行原子性**　检查 `extern/valkey-9.2.1/src/server.c` 的 `processCommand`、`multi.c` 的 `execCommand` 和 `pkg/utils/redis/client.go` 的 `SetMaster`。管理连接绑定任期和本机 run_id，在执行点检查。MULTI 排队后发生换届，EXEC 必须在任何子命令执行前整体拒绝。重连、重新认证、池复用和异步回调重新验证。任期切换后拒绝旧连接新动作。
- **异步执行**　检查 `slots.c`、`slots_async.c` 中源端出站连接、目标 RESTORE、ACK、异步批次和最后删除源键的边界。已发出的批次不能当作天然可取消。暂停新批次、核对执行器和回执，确认两端结果后再继续。`pkg/proxy/forward.go` 也使用迁移命令，必须区分业务迁移转发与 Core 调度，不能统一封禁所有 SLOTS 命令。
- **能力检测**　扩展 `pkg/topom/engine_capabilities.go` 和 `topom_valkey_check.go`，验证实际协议能力、进程和启用状态。若新增命令，同步命令 JSON、生成流程、Proxy 禁用表和能力清单，不手改 `commands.def`。原生 Server 不具备保护时不得静默回退。
- **独立 Sentinel**　它仍能自主选举。Core 的 `SENTINEL FAILOVER`、MONITOR、REMOVE 等管理动作必须与其自身选举分开。无目标端保护时先隔离旧 Core 对 Sentinel 的管理访问并核对未决选举，不能只凭 Core 任期重发。保持原 config-epoch、成员身份及多数响应规则。
- **不可撤销动作**　外部隔离证据应能对应旧节点、启动标识、执行范围和结果，如受控关机并禁止自动重启，或覆盖全部管理出口和既有连接的独立隔离。隔离后还需核对已经生效的动作。旧 Core 不可达、一个进程 PID 不存在、租约超时均不足以证明外部工作已停止。

**首版边界**　先交付 etcd 元数据与已完成隔离的 Proxy 路径自动接管。Server 变更仅在受保护或旧执行者已被可靠隔离且结果已核实的范围内开放。若生产目标要求旧 Core 主机仍存活时自动恢复全部后台动作，目标端协议与外部执行器保护必须列为正式上线前置条件。

## 7. 接管流程与控制器重构

### 7.1 成为 Leader 前的检查顺序

| 顺序 | 恢复步骤 | 失败处理 |
|---|---|---|
| 1 | 确认本届锁、产品配置、租约、集群 ID、协议版本和没有恢复标记 | 归属丢失即退出本届，未知时禁止对外写 |
| 2 | 获取固定 revision 的完整拓扑及目标配置。包括所有 slot、组、Proxy、Sentinel、ACL、治理策略及维护标记 | 快照被压缩则整轮重读。记录损坏、缺少关键状态时阻止就绪，禁止空表上线 |
| 3 | 加载 pending slots、路由日志、操作账本、ACL 待处理项、调速配置、调度占用和迁移状态，生成受影响资源集合 | 任何可能遗漏的互斥范围按全局冲突处理 |
| 4 | 在与普通调度隔离的恢复路径上，建立新任期许可，核对目标身份和旧执行器 | 记录成功目标、未决目标、拒绝原因。不能将上一届回执直接复用 |
| 5 | 调用并扩展 `Topom.recovery`，读取 Proxy 的实际 slot、入口状态与 Server 角色、上游、复制历史、Sentinel 证据 | 多点结果有时间差。`Changed`、所有权不明、进程变化或确认过期均需重算 |
| 6 | 对照持久意图分类。安全补发只覆盖稳定路由。切主、迁移、维护和未决外部动作交给各自状态机 | 不清空保护标记，不因为有一笔成功回执就跳过其他入口 |
| 7 | 再次条件核验本届身份和拓扑版本，发布就绪范围，开放管理入口，再按依赖启动调度 | 失权时销毁本届。恢复超时保留可诊断状态，禁止故障节点之间不停抢锁 |

当前 `pkg/models/etcd/restore.go:143` 的 `TopologySnapshot` 只覆盖恢复标记和 Group、Proxy、Slot 三个目录。应另设接管读取接口，用同一 MVCC revision 分页读取相关集合并限制返回字节数。备机 Watch 缓存仅用于预热。首版可直接回源，等实测加载占主要时延后再引入增量预热。不要把启动 Watch 成功视作读全。

**部分可用的判据**　具备完整的产品级状态、已确认写主身份、能封闭未知影响范围，才允许发布 `ready`。另报 `degraded` 与 `blocked_scopes`。所有管理写必须拿到对应资源许可。涉及全部 Proxy 的 slot 归属调整不能绕过失联但可能仍接流量的入口。某个 Server 下线时保留诊断、隔离和经核实的故障恢复路径。缺乏跨组冲突分析能力的首版，采用更保守的产品级禁写，不能用假成功绕过。

### 7.2 从周期轮询过渡到按资源核对

保留目前可靠的拓扑写串行化和各业务状态机。先在现有 `runPeriodic` 上加入任期和停止控制，再按收益逐个拆出控制器。不要一次重写所有后台任务。

| 控制器 | 当前入口 | 新的触发和并发边界 |
|---|---|---|
| 观测 | `RefreshRedisStats`、`RefreshProxyStats`、历史采集 | 只允许当前任期更新本届样本。分散启动并限并发。后者会触发配置修复，要把采样与修复拆开 |
| 主库观察 | `rewatchSentinels`、`resumePromotions`、`failover.go` | 订阅只入队组 ID。按组重新核对，切主与迁移共享组互斥，禁止失权回调改写当前拓扑 |
| 路由修复 | `retryPendingSlots`、`reconcileRoutes`、`route_dispatch.go` | 按入口和受影响 slot 范围合并。保留全量周期校验，强制先记录意图再分发 |
| 迁移、复制 | `ProcessSlotAction`、`ProcessSyncAction`、`newSlotActionMigration` | 每个动作只允许一个执行器，互斥包含源和目标组。批次前检查任期，失权取消后交回恢复记录 |
| 策略 | `reconcileProxyConfig`、`refreshACLInspection`、`sendReplicaSamples`、`renewAutoCache` | 以 Proxy 身份及策略种类排队。业务版本、进程标识、缓存有效期分别校验，防止过期样本复活 |
| 运维 | 任务 Tick、备份调度、告警、PITR 和 Shake | 定时触发与实际执行分开。每次派发先取得持久执行许可。通知另有去重键 |

**队列规则**　只存稳定的资源标识，不缓存可以直接执行的命令闭包。每次处理从本届最新快照重算目标。已在处理的键变脏只再排一次。暂态失败采用有上限的退避和抖动。身份冲突、失权、未知结果分开处理，不能一律重试。队列容量有界，溢出保留“需要全量核对”状态，实际意图仍以持久记录为准。恢复与日常任务分别限并发，给续租和健康检查保留独立资源。

### 7.3 接管决策表

| 发现的状态 | 允许自动执行 | 必须阻止 |
|---|---|---|
| 稳定拓扑，部分 Proxy 下发回执丢失 | 核对真实路由、身份、摘要及新任期，按最新目标补发 | 用旧快照覆盖新主库证据，直接清除 `legacy` 或 `unknown` |
| `pending` 且证据证明从未发出 | 重新检查依赖、审批和范围后领取 | 看到旧状态名就假定无外部效果 |
| Slot 已迁移部分数据 | 确认源、目标、锁定、真实剩余键及旧执行器后从原状态机推进 | 直接解除 slot 锁、盲目重选目标或重放未核对批次 |
| 复制动作停在 `syncing` | 保留 `failInterruptedSyncActions` 标记失败和复制身份的既有行为，回读实际上游 | 自动再发一条改变复制关系的命令 |
| 主库提升或计划切换进行中 | 按 `topom_group.go`、`failover.go` 现有证据复核角色、复制身份和配置代际。保留 `ha_unsubmitted` 的严格适用条件 | 票据跨任期复用，未知状态重复 FAILOVER，重置 Sentinel 代际 |
| ACL 可能只更新了后端 | 检查 `pending-acl-users`、目标 revision、实际用户和 Proxy 确认，按原顺序补偿 | 仅凭 etcd 最终 revision 断言后端未变 |
| BGSAVE、AOF 重写、协调快照 | 核对 run_id、计数、状态、共同窗口与文件证据。已触发的暂停按原约定自行到期 | 重发未知命令、主动解除别的暂停、把不完整快照标成成功 |
| 已运行的发布、滚动升级 | 以操作号、目标顺序、计划摘要、已确认前缀和真实版本复核 | 仅因换机没有本地任务就重复升级、排空或停机 |
| PITR 已进入维护 | 保留 `pitr_job_id` 与 slot 锁，展示原节点、组和待核对证据。首版 HA 不启动跨机 PITR | 自动截断、重启、清锁或把共享磁盘当作同一 PID 空间 |
| Shake worker 已启动 | 核对启动身份、源目标、进程与写入结果。缺少受控隔离时保留互斥、人工处置 | 只查父 PID 就重启同步，重复执行清库，按旧进度假定可续跑 |

## 8. 共享状态、任务和本地文件

当前 `/operations` 只保存有限证据，`pkg/ops/evidence.go` 的冲突判断也有具体适用范围。`doc/runtime_and_recovery_zh.md` 规定最多保留 256 项。已有 `RecoveryAck` 只归档旧记录，保持这一语义。不能把人工归档等同于解除维护、后台进程停止或远端命令已成功。

| 状态 | 首版处理 | 后续演进 |
|---|---|---|
| 拓扑、角色证据、配置目标和未决标记 | etcd 权威，按同一版快照重建。任期前未完成操作必须保留 | 需要时拆分热点记录，按对象管理版本 |
| 运维队列和定时任务 | 启用 HA 前核清原节点本地队列。未完成共享化的自动调度禁用或显式阻断启用 | 小型定义、下一次触发及执行占用进入 etcd，大正文通过版本化受控引用获取 |
| 备份、RDB、迁移和 PITR 文件 | 保留节点归属与文件可用状态，明确显示“仅在原节点” | 备份与报告可用对象存储和校验过的清单。私密 spec、密钥和原始日志不进选主键或账本 |
| 历史监控、告警、审计 | 本地历史按节点分段，切换后展示缺口。核心角色、告警去重与通知状态需独立记录 | 已有 OTel 外部后端用于跨节点查询。若需 Console 连续历史，再设计外部查询适配，不假定已有导出可直接回读 |
| 临时预览票据、统计、连接、进程停服回执 | 换届失效，重新采样、预览或确认 | 禁止跨进程冒用旧实例身份 |

**定时任务协议**　以产品、任务 ID 和计划触发时间构造唯一执行键。任务定义变更保留版本，指定生效窗口，避免一个时间点被旧版和新版各执行一次。运行记录先以当前任期和“该次尚未领取”为条件创建，再保存发送阶段与目标结果。切换后只自动补领能够证明未发出的任务，错过的时间窗口按任务类型明确跳过或补一次。没有外部幂等支持时只保证不盲目重发。告警通知要区分已提交、已确认与未知，避免静默丢弃或重复轰炸。

**容量与升级**　设置记录数、单条大小、每事务操作数、待核对容量和最短去重保留期。优先清理终结且确认的记录。容量耗尽时拒绝新危险操作并告警，不能淘汰活动互斥。迁移本地定义时选定唯一来源节点，先只读预览、去重、核对摘要和权限，成功导入后封存旧队列。后续进程启动禁止自动导入同一目录。

## 9. 管理入口、发现与兼容

### 9.1 探活、状态和错误契约

| 拟新增接口 | 成功条件及用途 |
|---|---|
| `GET /health/live` | 进程和角色循环有进展。Follower 正常返回 200，不能因为 etcd 暂不可用就触发集体重启 |
| `GET /health/ready` | 本节点完成本地初始化和配置核对，可作为候选运行。用于部署，不用于选写主 |
| `GET /health/leader` | 当前是已完成全局恢复的 Leader，租约和归属检查新鲜，写入口开放。其余返回 503。负载均衡只使用这个探针 |
| `GET /api/topom/leadership/{xauth}` | 受鉴权查询本机角色、可信 Leader、任期、可用范围、最近确认年龄、阻塞原因与节点能力。允许读备机状态，不返回凭据 |
| `PUT /api/topom/leadership/step-down/{xauth}` | 仅授权管理员，需携带预期任期、操作号和显式确认。发起本届让位，异步查询结果，不接受任意重定向地址 |

复用端口和 TLS。探针只返回最小状态，敏感详情仍走原有产品权限及服务签名。保留现有 `/api/topom/health/{xauth}` 给 HA 组件查询数据面健康。HA 模式对角色错误建议 HTTP 503 配稳定错误码 `not_leader`、`recovering`、`leadership_uncertain`，资源被阻断或预期任期不符返回 409。保留原有鉴权失败与普通业务错误协商。每个请求在实际提交时仍需检查任期，不能只靠负载均衡健康缓存。

### 9.2 每个调用方都要能换主

| 调用方 | 基线行为 | HA 改造 |
|---|---|---|
| Console | `cmd/console/main.go` 的 DynamicLoader 当前按 5 秒刷新，有失败退避，静态配置为固定地址 | 首版保留批读与游标，识别 phase 和创建版本。遇角色错误合并一次即时刷新，刷新失败可展示带过期标识的地址，不把它当作写许可。静态入口配只路由 Leader 的服务地址 |
| Admin | `cmd/admin/core.go` 以给定地址创建客户端，先取 Model。`cmd/admin/admin.go` 可直接查看和移除锁 | 保留 `--core`，增加明确的产品发现入口，避免与现有协调器运维参数歧义。`--core-list` 只展示就绪入口，诊断另列所有节点。HA 锁拒绝通用 `--remove-lock` |
| kibikv-ha | `cmd/ha/main.go` 从一个 `--core` 地址构造客户端 | 支持动态发现或稳定服务地址。Core 暂不可用不能记作 Server 故障。换主清除旧轮故障推断，重新取健康状态及定向复探，再按原规则请求提升 |
| Proxy | `cmd/proxy/main.go` 通过 etcd 自动上线时读取地址，运行期保存 Core 回调地址 | 新主任期安装后刷新地址，处理缓存失效、停止回执和注册。Leader 切换不清空有效路由，也不能让一个旧地址把正在服务的 Proxy 强制下线 |
| 自动化与运维脚本 | 可能依赖固定地址、手工解锁或只检查进程存活 | 改为识别模式、角色和就绪状态。禁止把删除租约锁作为重启前置动作 |

**重试约定**　明确无副作用的读请求，发现更高任期后最多自动重试一次。变更请求必须先判断是否被接收。若响应未知，以操作号查询原结果，无法证明未执行就停止重放。对于没有操作号的旧请求，切换时返回明确的不确定状态。请求 ID 绑定产品、调用身份、操作类别和摘要。重新解析目标时执行产品、证书与服务身份校验，重建签名，不向响应里任意给出的地址转发凭据。

**Console 的边界**　按 `doc/console_roles_zh.md`，现有账号私有目录限单个 Console 实例读写。先交付单个 Console 随 Core 切换和稳定入口支持。多 Console 共用登录、会话、审计和账号状态需要单独设计，禁止直接把同一目录多机可写挂载。Core 各实例应持有一致的产品权限配置和可轮换的受信服务身份。

## 10. 配置、上线与回滚

### 10.1 最小配置面

沿用 `pkg/topom/config.go` 的 `DefaultConfig`、`Config`、`Validate` 及现有 `--etcd-config`、`--host-admin`。下列字段均为提案，当前不能直接使用。首版只暴露必要的运行参数。

| 提议字段 | 建议初值 | 约束 |
|---|---|---|
| `core_ha_enabled` | `false` | 未开启时保持持久锁。与产品控制记录不符则拒绝竞选 |
| `core_node_id` | HA 必填 | 每节点稳定唯一，不能将监听地址当成进程身份 |
| `core_lease_ttl` | `15s` | 取整数秒，核对服务端实际授予结果。专供领导键 |
| `core_renew_deadline` | `10s` | 从最近有效确认计算，严格小于租期。与独立核对 RPC 时限、续租回执节奏和抖动预算联合校验 |
| `core_retry_period` | `2s` | 观察中断兜底和竞争退避基数，不能控制 SDK 心跳。核对请求建议单独设 1 秒预算，避免默认长超时阻塞 |
| `core_drain_timeout` | `10s` | 计划让位的最大排空等待。等待时要续租，超时不视为已排空 |

首次启用前比对所有节点的产品、部署代号、etcd 集群 ID、支持协议、关键策略、路由和迁移设置、服务身份版本、时区、文件依赖及可达地址。节点路径、证书实例和日志目录可以不同。禁止发布秘密、密码散列、私钥或完整配置。离线预检检查本机输入，在线预检另核对真实成员和目标能力。配置样例由 `go run ./cmd/core --default-config` 生成。同步 `deploy/render.py`、systemd、Ansible 和 Admin 部署预检。

### 10.2 迁移顺序

1. **保留单机行为发布兼容版本。** 在原模式升级 Admin、Console、HA、Proxy、Server 和 Core，先让各端识别新能力并支持拒绝混用。核对已有自动重启、开机脚本和锁清理脚本。
2. **盘点和预检。** 记录产品元数据、旧任期、节点身份、版本、Proxy 路由、主库证据、维护锁和本地任务。归档目标配置和必要本地目录。`--config-dump` 只涵盖其已有范围，不能替代完整状态备份。含未决危险动作时阻止迁移。
3. **控制面维护窗口。** 暂停新变更、任务、外部 HA 发起的操作和旧版自动拉起，排空原主并确认持久锁正常释放。遇旧锁残留走原恢复流程。禁止自动把持久锁转租约锁。
4. **封闭旧版本入口。** 回收旧 Core、Admin 和自动化可写凭据，限制直连后端的权限，再创建 HA 控制记录。老二进制不认识新的模式键，仅靠该键无法防止旧进程趁空窗抢回持久锁。新版单机抢锁也必须原子比较 HA 未启用。
5. **激活及演练。** 先验证一个 HA Core 的恢复与拒旧能力，再启动其余候选，检查唯一 Leader 和两个健康备机。完成计划让位、旧请求拒绝和回调地址核验后，按功能逐项恢复后台调度。若要求无单候选窗口，可先让三个节点以禁止竞选的状态启动，再统一开放。
6. **后续滚动升级。** 先升级备机，检查协议交集。计划让位后升级旧主，最后提升最低兼容版本。遇互不兼容的协议版本必须停止自动竞选迁移，不进行隐式降级。

### 10.3 回滚与灾备

- **最短回退路径**　先降为一个兼容 HA 协议的候选，继续保留任期保护。解决发布问题后再恢复其余节点。
- **回到持久锁模式**　暂停竞选，停止全部 HA 进程和自动拉起，隔离旧执行者，确认租约键消失且无未决操作，保存账本和水位。使用受控迁移解除目标端 HA 强制校验，再切换模式并恢复一个兼容的 Core。禁止让运行中的新旧协议争抢空键。若目标端或元数据已无法安全降级，保持单候选 HA，不能强行启动旧二进制。
- **空产品导入**　`RestoreTopology` 首批要求空前缀。导入必须先于 HA 初始化、成员注册与启动。已有 `/restore` 时拒绝写入任何会干扰恢复的成员记录，保留原分批比较机制。不能为绕过校验删除已有记录。
- **etcd 快照回退**　检测集群身份变化、revision 倒退、遗留锁或目标记录高于当前任期时停止自动接管。隔离旧集群和所有旧写者，核对丢失窗口中的实际外部效果。按 [etcd 灾备指南](https://etcd.io/docs/v3.7/op-guide/recovery/) 评估提升 revision 及标记压缩，显式建立新部署代号、重新验证受控节点和缓存，禁止自动降低拒旧水位。

## 11. 可观测性与操作体验

核对了 `doc/opentelemetry_zh.md` 的变更检查项与 `doc/shared/otel_metrics_zh.md`。当前 `kibikv_coordinator_lock_held` 表示最近一次所有权确认，不能解释为已对外就绪。建议保留单机含义，补充 HA 主动核对的计量条件，独立发布写入就绪。现有锁争用失败指标在正常待机时应与真实故障区分。现有注册和租约年龄描述面向 Proxy，不直接当作 Core 的租约健康。

| 提议指标 | 类型 | 统计口径 |
|---|---|---|
| `kibikv_core_leader_ready` | Gauge | 每实例是否开放 Leader 入口。0 或 1，按 product 和实例聚合 |
| `kibikv_core_election_attempts_total` | Sum | 每次逻辑竞选计一次，区分成功、竞争失败、明确拒绝和结果未知，SDK 内部重试不重复计 |
| `kibikv_core_leadership_losses_total` | Sum | 每届最终退位一次。区分让位、续期超时、被替换、租约失效、进程退出等有限原因 |
| `kibikv_core_lease_ack_age_seconds` | Gauge | 距本届最近有效续租响应的单调时间。尚未取得响应或无本届时缺测 |
| `kibikv_core_takeover_duration_seconds` | Histogram | 从确认取权到就绪、放弃或失败，按阶段和结果分类。另由独立探针统计用户可见中断 |
| `kibikv_core_blocked_resources` | Gauge | 按资源类型和原因统计未通过恢复检查的数量，覆盖配置、组、入口及任务 |
| `kibikv_management_fence_rejections_total` | Sum | 按组件、操作类别和拒绝原因区分旧任期、缺少任期、进程变化、同号冲突。Server 无原生 OTel 时由其接入层记录可观察拒绝，避免重复计数 |

操作号、原始地址、owner、Lease ID 和 Epoch 进入受控日志与状态查询，不作无限增长的指标标签。所有节点上报进程和选主指标，只有当前 Leader 发布产品级汇总，避免重复统计。核对 `pkg/topom/telemetry.go` 监控帧自动导出、单位映射、共享字典、Grafana 生成器与告警测试。

**值班视图**　Console 展示当前主节点、候选、最近一次切换原因、任期、恢复耗时、受限范围和下一步核对入口。无主持续超过目标、多个实例同时报告就绪、续租年龄接近截止、未决记录增长、反复让位分别告警。多主信号需核对采样新鲜度和 etcd 权威记录，不能让监控自动删锁或再次切换。

## 12. 实施拆分与合入条件

| 阶段 | 改动范围 | 本阶段可证明的结果 |
|---|---|---|
| P0 契约与基线 | 枚举 Core 管理路由、所有后端变更出口、子进程、定时器、Admin 直连路径，建立旧版兼容测试 | 每个动作明确负责模块、操作范围、任期检查点、幂等及恢复方式。未分类动作禁入 HA |
| P1 生命周期 | `cmd/core`、`pkg/topom/topom.go`、API 路由、控制器组、专属客户端 | 保持单机行为。模拟多次取得和丢失任期，不泄漏监听、协程、连接或任务。旧句柄无法借用新任期 |
| P2 选主与只读接管 | `pkg/models`、`pkg/models/etcd`、角色循环、快照读取、锁诊断和预检 | 三个实例可在隔离测试产品上竞争，能处理结果未知、恢复互斥、重建观察和主动让位。生产写入仍未开放 |
| P3 写入保护与 Proxy | 通用写入控制、操作记录、Proxy 管理任期、回调地址、路由和策略 | 非路由请求也拒旧，跨重启引导可信。具备安全范围内的接管能力，未保护路径明确阻断 |
| P4 Server 与运维任务 | 后端旧主隔离原型、命令与事务执行边界、迁移两端、外部操作保护、任务去重 | 按能力逐项通过网络分区和迟到命令测试。未达标的功能不得标为自动恢复 |
| P5 调用方与发布 | Console、Admin、HA、Proxy 发现，部署模板、预检、升级、回滚、仪表盘、两套文档 | 能找到新主，写请求无重复执行，操作员可定位阻塞原因。完成新旧版迁移演练 |
| P6 Linux 验收 | 三机、真实进程暂停和网络分区、外部业务探针、滚动升级 | 按拓扑与场景出具脱敏证据，分列管理面中断、数据面影响和未覆盖项目 |

**首个可评审原型**　优先做 P0、P1，再在独立测试命名空间做 P2。与此同时用最小场景验证 “A 下发复制事务后暂停、B 获权、A 恢复提交 EXEC”。若无法在目标端拒绝旧事务，就把可靠主机隔离列为该环境的必要条件。不要先开放自动选主再补外部动作保护。

### 12.1 必测故障矩阵

| 编号 | 场景 | 通过条件 |
|---|---|---|
| E01 | 3 个 Core 同时启动、不同产品并行 | 同产品仅一届有提交能力，另两台长期待机。不同产品互不阻塞 |
| E02 | 创建已提交但回执丢失，随后又丢读回 | 保持禁写，按原身份确认。无重复任期、无无条件删除 |
| E03 | 正常让位、旧释放请求晚到、原主再加入 | 旧请求不能释放新锁。旧实例不自动抢回。无重复控制器 |
| E04 | Leader 被强制终止，或进程暂停超过 TTL 再恢复 | 备用节点可接管。旧协程、旧连接、延迟回执不能改变已隔离目标或新账本 |
| E05 | 只隔离 A 到 etcd，仍允许 A 访问 Proxy 和 Server | 对照两届命令和目标执行记录。隔离前的不确定动作被核对，隔离后旧命令被拒 |
| E06 | etcd 自身 Leader 切换、丢失及恢复多数派 | 无法确认时停写。没有根据本地 TTL 强制覆盖锁。恢复后验证唯一持有者 |
| E07 | Watch 中断、历史压缩、回读失败、快照回退 | 同一历史断流可重建。跨集群或版本倒退停止并进入人工灾备流程 |
| E08 | 旧定时器阻塞，下一届在同进程启动，暂停时并发注册 worker | 旧引用不能获取新写权限，暂停期间新增 worker 不启动，退出超时可诊断 |
| E09 | Proxy 未更新 slot 时换主，混合新旧批次，重启后旧请求先到 | 各管理写路径统一拒旧，非法批次不部分生效。合法 Sentinel 证据不被覆盖 |
| E10 | 一个仍接流量的 Proxy 不可达，或旧停服回执重放 | 受影响拓扑变更保持阻塞，不将缺失响应当作安全下线 |
| E11 | 旧主 MULTI 已入队、EXEC 晚到，异步迁移已发 RESTORE 但 ACK 丢失 | 旧事务不得部分执行。未决迁移不重复删除源键，不误解锁 |
| E12 | 计划切主、HA 提升、Sentinel 选举与 Core 换届重叠 | 保留原选举证据，不能重复升主、反向覆盖角色或仅凭入口健康恢复写入 |
| E13 | 备份、清库迁移、PITR、滚动升级执行中失权 | 无重复危险动作。维护 ID、互斥和待核对范围保留。换机看不到文件时明确显示 |
| E14 | 缓存旧地址、请求返回途中换主、客户端重试与服务签名 | 读请求有界刷新，旧写未知时查询结果。不得重复提交或绕过鉴权 |
| E15 | 持久锁残留、旧版自动重启、通用解锁命令、导入恢复并发、回滚 | 两种协议不会并行接管。恢复标记有效，回滚后原单节点检查仍通过 |
| E16 | 指标缺测、备节点长期待机、就绪切换与异常退位 | 可区分“健康备机、无主、恢复中、部分受限、可写”，产品统计不重复 |
| E17 | 同任务窗口的并发领取、任务账本满、旧目录重新挂载 | 仅一次有效领取。容量不足拒绝新动作，既有占用不丢，旧任务不复活 |

### 12.2 回归与证据要求

- **本地确定性交错**　扩展 `pkg/models/store_lock_test.go`、`store_lock_fault_test.go`、`pkg/models/etcd/lock_integration_test.go`、`lease_integration_test.go`、`pkg/proxy/dispatch_version_test.go` 和 `pkg/topom` 下的 `coordinator_recovery_test.go`、`sync_recovery_test.go`、`operation_ledger_test.go`、`ha_shutdown_test.go`。用可控时钟、阻塞点和消息次序模拟竞态，不依靠概率性睡眠。参考 Kubernetes [释放冲突测试](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/leaderelection_test.go#L751-L852) 和 [在途写及并发注册测试](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/client-go/tools/leaderelection/writegate_test.go#L145-L330)。
- **构建与功能**　先执行受影响包的定向测试和竞态检查，再按 `doc/build_and_release_zh.md` 使用真实 etcd 与仓内构建的 Server 进行集成回归，执行 `make gotest`。记录 `KIBIKV_ETCD_SERVER_BINARY` 与 `KIBIKV_TEST_KIBIKV_SERVER` 是否设置，不能把跳过当作通过。另测部署渲染、权限表、指标与用户站。
- **Linux 验收**　沿用 `doc/validation/linux_validation_sop_zh.md`。现有三机表只在 H1 运行一个 Core，需先为本功能补齐三 Core 角色、端口和就绪表并按项目要求确认拓扑变化。三台同时部署 Core 与 etcd 时，整机断电还会影响同机 Proxy 和数据节点，必须和单进程故障分开报告。使用独立业务探针，在稳定路由与迁移中分别记录请求结果。浏览器优先 Ego Lite。真机登记与清理按 SOP 执行。
- **留存证据**　每轮保留脱敏的锁创建版本与阶段、目标进程、入口任期、任务意图和实际执行次数、变更前后路由与复制身份、管理中断分段、业务错误和回滚结果。按故障类型汇总多次结果并列失败样本。无真实目标端证据时，不签收防旧主能力。

## 13. 文档同步与最终上线判断

实施时更新 `doc/architecture_zh.md`、`capability_boundaries_zh.md`、`runtime_and_recovery_zh.md`、教程、FAQ、部署与升级说明、任务及故障恢复专题。新设工程专题需要登记 `doc/README.md`。历史 etcd 持久锁契约保留版本边界。指标字典和用户引用保持单一来源。同步 `doc/operations_coverage_zh.md`、用户站部署、元数据恢复、主副切换、任务接管、Console 和监控指南，更新索引，执行 `python3 site/check.py` 并核对 HTML、搜索和 agent 输出。

上线前按三项独立结论签收。

1. **能否自动选主**　主机、进程和协调器异常时，只有一个有效写入任期，失败方能长期待机。
2. **能否安全接管**　所有承诺恢复的动作具备可验证的拒旧或隔离机制。无法核实的动作对用户可见且保持阻断。
3. **能否恢复服务**　真实 Console、Admin、HA 和 Proxy 能发现新主，任务结果与后端实际状态一致，单机兼容、迁移和回滚经过验证。

建议第一轮评审先确认自动恢复的功能范围和目标端隔离方式。即使选主测试全部通过，只要旧主仍能提交冲突命令，就不能把对应功能标成自动高可用。
