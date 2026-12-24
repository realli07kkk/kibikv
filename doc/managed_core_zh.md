# 共享 Core 的多集群管理

**共享控制面按集群选择协议。** 持久模式由一个进程管理清单里的集群，异常退出后人工接管。租约模式由多节点共享清单，按集群选出管理主，默认只读演练。生产切换前另做真实环境验收。部署步骤见[共享 Core 运维指南](../site/content/docs/operations/managed-core.md)。

## 运行对象和边界

| 对象 | 作用域 | 代码 |
| --- | --- | --- |
| CoreNode | 监听、节点 TLS、信号、进程采样、etcd 集群身份。启动时独立拉起每个集群。首次全部失败则退出 | [node.go](../cmd/core/node.go) |
| ClusterRuntime | 独立的 Topom、API handler、锁、缓存、任务、Redis 和 Proxy 连接池、etcd 客户端与 RPC 观测器 | [managed.go](../pkg/topom/managed.go)、[topom.go](../pkg/topom/topom.go)、[scoped.go](../pkg/utils/rpc/scoped.go) |
| 集群身份 | 名称定位兼容前缀，UUID 与正整数部署代次参与授权、存储和资源归属。首次由运维清单指定并持久占位，禁止跨名称重用、隐式改代 | [managed.go](../pkg/models/managed.go)、[目录事务](../pkg/models/etcd/managed.go) |
| 全局资源 | 一套 etcd 内对共享集群生效。稳定安装 ID 由可信清单提供，在线核对 Server run_id 或 Proxy token、启动时间、管理与业务地址 | [resources.go](../pkg/models/etcd/resources.go)、[GroupAddServer](../pkg/topom/topom_group.go)、[registerProxy](../pkg/topom/topom_proxy.go) |

不传 `--clusters` 时沿用单机启动和配置。`--clusters` 与单机配置参数互斥，清单接受 `ManagedPersistent` 和显式配置 `core_ha` 的 `ManagedLease`。合法但重复的名称或 ID、无法解析的节点 JSON、公共监听或公共 etcd 故障属于节点级错误。独立 TOML、集群证书、归属冲突和存量拓扑核对失败只关闭相应集群的入口。运行中修改清单不会自动迁移集群。SIGHUP 重新读入同一节点及同一组身份，只启动已停止或曾失败的实例。

## 管理归属与运行锁

| 持久记录 | 条件及含义 |
| --- | --- |
| `/kibikv/control/v1/clusters/{id}` 与 `/codis3/{name}/management` | 同一事务双写，保存身份、模式、生命周期和部署授权密钥的指纹，要求同值且同 mod_revision。名称占位在旧前缀内，兼容单机只需访问自己的前缀 |
| `/codis3/{name}/topom` | 仍使用 create_revision 和 owner_id 标识持有者。只允许无锁且无 restore 时获取。兼容单机比较名称占位版本，仅可进入未登记或显式 Transferred 的集群。共享写入另比较两个目录版本 |
| `/kibikv/control/v1/resources/{servers或proxies}/{resource_id}` | 安装身份、所属部署、目标拓扑键、启动身份、别名、操作号和状态。版本取 mod_revision |
| `/kibikv/control/v1/aliases/`、`bindings/{id}/`、`released/` | 全局端点和运行身份索引、集群反向索引及释放记录。地址按 IP 或规范主机名和端口归一，DNS 等价名需显式列出 |

- 初次登记与单机获取持久锁同时比较名称占位、锁及恢复标记。先进入 Pending，拒绝未完成的 slot 操作、提升、选举、PITR 或残留 Sentinel 监控。按成员核验现场和归属，部分失败保留占用。同身份重试核对通过后进入 Active，再抢持久锁并开后台任务。Active 表示允许托管，运行状态仍以持锁及初始化成功为准。
- 停止或手工解除孤锁只影响 `topom`。退出共享管理需要停机隔离和预期目录版本。交接先进入 Draining，拒绝新锁，核对绑定状态后进入 `LegacySingle/Transferred`，保留原名称、ID 和已绑定资源。需要重新纳管时用 `reenroll` 回到 Pending。持久模式必须通过专用操作迁入租约模式，禁止根据锁的有无隐式选择协议。
- 取锁、写入和人工处置入口分别见 [lock.go](../pkg/models/etcd/lock.go)、[core.go](../pkg/models/etcd/core.go)、[cluster_op.go](../cmd/core/cluster_op.go)。只允许受信任的节点及操作员访问控制目录。旧程序不会检查管理标记，需要事先回收凭据。不得手工删除或单独恢复其中一侧记录。

## 资源事务与恢复

1. 对未列入清单的目标，在访问前拒绝。Server 只读准入比对启动身份后先持久置为 Reserved。确认排他之后才能补发函数或同步 ACL。Proxy 在纳管前只做 model 和认证探测。
2. 正式加入时对比本届锁、目录、拓扑键版本、资源与全部别名版本。同一事务写入拓扑、Bound、别名、反向索引和操作号。禁止通过普通 Create 或批量更新绕过成员事务。提交结果不明时回读，失败后不自动撤销可能已产生副作用的预留。
3. 成员移除和 Releasing 同事务提交。归属仍排他，等运维停止并隔离该集群、排尽旧入口与任务后，按绑定版本显式释放。释放复查拓扑及归属版本，保留释放历史。重启只允许通过 `refresh-boot` 改同一安装实例的启动身份，同时推进目录版本，让旧清单失效。Proxy 重新标为待初始化。
4. 排他覆盖已纳管的共享集群。兼容单机在历史命名空间内仍能独立扩缩容，未改造的控制面、带外直连及未登记的别名必须由部署方隔离。etcd 条件事务不撤销已经发出的外部命令。停止或隔离证明由操作员负责。稳定 ID 没有硬件证明，清单和带外核对是信任前提。

## 接入、文件与观测

[Console 路由](../cmd/console/main.go)在同一份路由快照上匹配名称、ID 与代次。[授权](../cmd/console/console.go)只接受 `cluster:<UUID>` 授权，剔除 forward 后再拼入路径并签名。原名称与通配授权不能传入共享集群。服务密钥先按 ID 和代次派生，再按角色派生。Core 验证完整 URI、请求身份和权限后拆前缀。旧 xauth 仍按集群名称生成。没有默认目标和跨集群自动转发。多地址访问见下节。各节点直接接入，不需要前置代理。

进程级日志配置与调试、Sentinel、自动故障切换、跨端点数据迁移、RDB 分析、备份、PITR 和 Proxy 滚动发布暂不开放给共享实例。启用备份、PITR 或设置滚动发布文件会拒绝该实例。用户文件写入节点私有目录下的 `{id}/{generation}`，不扫描旧单机目录。独立审计、监控历史和任务仍需本地持久化。etcd 存量拓扑和待处理记录与本地队列是两类数据。

[采集器](../pkg/telemetry/provider.go)与[快照](../pkg/telemetry/snapshot.go)以同一进程实例 ID 输出，节点仅采集一份进程数据和各集群在线状态。集群指标附带独立资源属性，详见[指标字典](shared/otel_metrics_zh.md)和[监控说明](opentelemetry_zh.md)。

## 第二阶段控制面高可用

**共享清单，分集群选主。** 一套 Core 的所有节点配置同一组租约集群。管理请求可以发给任一节点。订单的管理主可以在 A，支付的管理主可以在 B。A 故障时，仍持有有效任期的 B 无需交回支付集群。分布取决于当时的容量和竞争结果，恢复节点不会抢占现任者。单机与持久模式继续保留原有操作范围。

### 取权与退位

1. [模式切换](../pkg/models/etcd/election.go)只允许从已停止、已登记且资源归属已确认的 ManagedPersistent / Active 迁入。对目录、名称、无锁、无恢复标记和控制配置做条件事务。配置与两份目录同版，保存 etcd 身份、协议、候选地址、容量与清单指纹。管理密钥、后端认证及策略不一致的候选无法加入。清单指纹含所有租约集群的身份及需求，候选集合或资源需求变化要协调更新。
2. [容量检查](../cmd/core/admission.go)对完整配置及逐个去掉一台节点的配置试排，优先大集群并做有界回溯。每个节点在竞选前互斥预留活动集群、Server、Proxy 和并发恢复名额。竞选失利归还预留，首次检查结束或退出释放恢复名额。预算不能代替实测，实例放置碎片、异构机器和极端拥塞仍需人工排空及重新规划。
3. 每次竞选申请独立租约，用无锁条件创建原 `/topom`。身份由集群、代次、etcd 集群 ID、节点名、启动 UUID、owner、lease、建键版本和阶段版本组成。即使写入返回成功也要回读。结果未知时只确认原身份，仍不确定则放弃专属租约。Watch 只唤醒线性读取，超时、断流和压缩都重新读取。不同 etcd 身份或本进程已确认版本倒退会阻断本轮。冷启动无法证明同一身份下的历史从未回退，灾备恢复需隔离所有旧执行者并核对目录、回执和资源。
4. [监督器](../cmd/core/election.go)独立执行有时限的 `KeepAliveOnce`、另一连接上的 KV 核对和实际管理串行通道内的快照自检。续租没有无人消费的后台响应流。任一确认失败先撤销写资格。两轮周期没有进展就关闭写入口，三项中任一超过截止即取消本届，停止续租。计时从请求发出算，迟到确认不能重新激活旧引用。正常让位用预期任期和操作号一次提交。异常清理不依赖强删锁，监督清理超时留日志并由进程探针暴露。
5. 退管与主动让位分开。`drain-lease` 条件写入 Draining 和 `drain_id`，立即废止原目录版本下的写权，候选停止争抢。第二阶段没有允许跨任期执行的旧任务，收尾限于锁消失后由运维按同一排空号和最新目录版本执行 `abort-drain` 或 `disable-lease`。两者互斥。没有在线升级协议、自动迁出或自动续跑外部操作。

### 接管边界

[快照和提交](../pkg/models/etcd/term_store.go)使用同一事务取集群前缀与绑定反向索引，按版本核对主记录和别名。超出读取上限、版本低于请求下界、任期或目录不符均拒绝使用。快照对旧 Store 仅提供读取。管理主通过 [LeaseView](../pkg/topom/lease_view.go) 解码拓扑、ACL、QPS、治理策略、路由日志、待处理 slot、操作账本、调速与占用，复探 Server 身份与复制角色。持有 Proxy 的集群还要求完整 slot 表和有效路由。未决提升、复制、迁移、Sentinel、归属或入口异常会阻止 Ready。现有业务连接继续沿用已生效的路由。

| 阶段 | 允许的动作 |
| --- | --- |
| 待机或无法确认 | 受权的本机诊断、目录发现、独立权威回执查询。权属明确时允许单跳转发 |
| `recovering` | 受限重建、只读复探、安装入口任期、稳定配置与写回准入证明 |
| `recovery_only` | 诊断、继续核对。无旧任务执行许可。重新核验目标后才能进入恢复阶段 |
| `ready` | 管理主提供模型、概览、拓扑、统计、健康、slot 和部分配置读取。允许受权让位。显式开启元数据写时仅允许新建空组、删除无引用空组 |

[Proxy 控制入口](../pkg/proxy/control.go)对受管进程默认拦截全部旧管理写。启动时由只读协调器核实目标集群和当前任期。先单独安装任期，再验证完整 slot 批次、身份和签名。冷启动在核验和初始化成功后上线。在线进程只核对稳定路由，不重启或覆盖冲突主库证据。每次准入挑战绑定唯一随机值，回执验证后按任期和原 Proxy 版本写入 `admission_epoch`、配置摘要及停服凭证摘要。启动身份变化会清除旧回执。停服通知只触发阻塞，不能据此移除入口或选择新主。需控制面广播的热缓存、Sentinel、自主提升与迁移仍须停用。

### 原生多地址与结果核对

- [Console](../cmd/console/native.go) 用同一信任域的根密钥签名发现目录，只使用配置的地址。对浏览器按 UUID 过滤。Admin 和 Proxy 由 [RPC 签名入口](../pkg/utils/rpc/core_signing.go)选择同一个[客户端](../pkg/coreclient/transport.go)。每次尝试重新签名，地址轮转、短期故障退避和管理主提示都只在已配置池内生效。集群恢复不会摘除整个节点。禁止带着密钥跟随重定向。配置换址需按部署窗口重启加载。
- [管理 HTTP 入口](../cmd/core/leadership_http.go)先鉴权再核对权属，转发时绑定原签名、目标和任期，接收者再次鉴权。已有一跳却不是本机主管时返回 503。受权状态标注来源、采样时间、确认年龄、当前管理主和阻塞原因。当前拓扑读必须核对任期及固定版本，支持 `min_revision` 或 `X-Kibikv-Min-Revision`。操作查询可由任意合格候选线性回读。
- 允许的管理写只涉及 etcd 原子变化。网关或服务客户端在首次发送前生成 UUIDv7，操作号、方法、完整路径、身份和载荷受签名保护。提交前比较目录、配置、恢复标记、锁的创建与修改版本、租约和业务版本。目标修改、操作号占用与终态回执同一事务提交。按原调用者和角色读取，冲突或过期返回 409。首次执行窗口 5 分钟，容忍签发时间最多领先 30 秒，依赖节点时钟同步。每个集群每代上限 65536 条，满后拒绝新操作，暂不自动清理。回执只说明元数据事务已提交。
- 请求可能已写出时，后续地址只查询原号。查到同一请求摘要且已提交才能报告成功。404、结果无法确认、存储不可用都不能推断原请求没有执行。跨进程重启后应携带原操作号或原提交版本，地址池内存不承担持久化。

### 第二阶段验证范围

| 场景 | 回归与证据 |
| --- | --- |
| 多集群、让位、停写、容量与观测 | [Core 集成测试](../cmd/core/election_integration_test.go)覆盖三进程六集群、强制终止、成批恢复、空组事务、读下界、权限和单跳约束。另以独立连接故障和串行通道阻塞验证监督截止，核对本机 OTLP 样本。两台真实 Server 同时报主时只限制异常集群，人工建立复制后原任期恢复 |
| 旧主恢复与真实业务 | [暂停与恢复](../cmd/core/election_proxy_integration_test.go)在 Unix 上暂停进程直至租约失效，以真实 Server 及受管 Proxy 核对旧任期拒绝、准入回执、原连接读值和入口丢失。 [Proxy 写路由](../pkg/proxy/control_test.go)按实际注册表检查所有旧 PUT、混合批次、冷启动和重放 |
| 权属、回滚和协调器故障 | [租约事务](../pkg/models/etcd/election_integration_test.go)覆盖丢建锁回执、再丢回读、旧释放、历史压缩、过期、排空和回退。[三成员 etcd](../pkg/models/etcd/election_quorum_integration_test.go)终止主成员并暂停另一个成员，检查失去及恢复多数派 |
| 多地址与权限 | [客户端](../pkg/coreclient/transport_test.go)注入断连、截断、转发结果未知、异摘要、证书失败。[Console](../cmd/console/native_test.go)验证登录、签名目录、授权过滤及服务头隔离 |

本地联调用 `KIBIKV_ETCD_SERVER_BINARY` 和 `KIBIKV_TEST_KIBIKV_SERVER` 指定测试二进制。缺少它们时相应用例会跳过。另用独立构建的 Core、Admin、Proxy 和 Console 验证了登记、迁入、Proxy 冷启动阻断旧写、登录授权、增删空组、让位、关停接管和回退后的分组保留。测试地址均为本机回环。没有完成跨主机独立故障域、全量网络分区、生产峰值容量、灾备快照恢复或 Linux 发布验收。

### 第二阶段本机记录

2026-12-24 在 macOS 使用 etcd 3.7.4 和 KibiKV Server 9.2.2 验证。`make gotest` 通过 58 个含测试的包。另启真实依赖运行 29 个定向 `-race` 用例。为复测竞选与接管，设置上述两个环境变量后可运行 `go test -race -count=1 ./cmd/core ./pkg/models/etcd ./cmd/proxy ./pkg/proxy ./pkg/coreclient ./cmd/console -run '^Test(Lease|ControlCold|NativeDirectory|UnknownOnly|AddressPool)'`。

- 强制终止 3 个 Core 中的一个后，6 个空拓扑集群中只有 2 个更换任期。末轮从进程终止到两者均在 etcd 标记 Ready 且本机主管探针通过用了 5.72 秒。测试用租期 5 秒、截止 3 秒、重试周期 1 秒。该单轮观测不代表生产切换时限。
- 独立阻塞管理串行通道和关闭 KV 连接，两个集群仍收到新续租确认，随后分别因进展和权属截止失权。末轮约 3.20 秒观察到两者取消，约 7.89 秒确认两把旧锁均已失效。测试覆盖了成功进展与下一次调度之间的停写窗口、迟到确认和 etcd 已发布但本机尚未放行的短暂差异。
- 真实 Proxy 的路由用例与六集群并发用例分开执行。单组 1024 个 slot 下，原业务连接在暂停时及接管后读到原值。三成员 etcd 多数派演练单独执行。跨节点丢响应由客户端故障注入模拟。
- [规则生成器](../deploy/observability/rules.py)和看板离线用例通过。独立 VictoriaMetrics 导入三组各三节点的合成序列，验证唯一就绪主管、零主管、两份就绪样本、容量不足、恢复阻塞和全体缺测。未演练通知送达。

## 第三阶段数据面高可用

**交付边界**　多节点发行入口支持按集群关闭或观察，受保护升主仅在隔离演练中开放。管理主自动接管沿用上一节的租约。生产自动切主仍需平台准入。单机管理、旧配置、独立 HA 和普通 Server 的原有行为保持兼容。

### 内置巡检与操作权限

- [策略](../pkg/models/failover.go)归入各集群的 `core_ha`，[控制计划](../cmd/core/admission.go)与 etcd 登记值逐字段比对。默认 `off`。`observe` 只读复探并报告候选。旧轮询值通过 [import-ha](../cmd/core/cluster_op.go) 一次换算，调整巡检周期不会放宽断链阈值。显式申请 `auto` 需要 `external_fence`、断链和排空上限、独立平台及匹配清单。服务入口没有默认驱动，清单不能注入驱动、命令、主机或绕过检查。
- 每届 [tenure](../cmd/core/election.go) 独占一个 [FailoverController](../pkg/topom/failover_controller.go)，复用本集群的串行管理通道和稳定巡检样本。可疑组另建短连接，握手和 INFO 共享一个截止。跨任期不复用样本。缺测、认证或命令错误、进程改变、仍在线的复制链、历史分叉、加载、全量同步及过龄均不得用作候选证据。沿用 [PromotionCandidate](../pkg/topom/ha_candidate.go) 的排序。
- [租约入口](../cmd/core/leadership_http.go)拒绝旧 HA 身份。待机不发起巡检。遇到 Sentinel、未决计划切换、备份恢复、复制或迁移动作，保留现场并报告限制。共享模式尚未纳管外部 Sentinel。Proxy 在管理冻结内记录更高选举代次与冲突地址，不覆盖锁定地址。稳定路由上的原有选举仲裁保持不变。
- `--leadership` 的 `failover_mode` 表示期望策略。当前管理主的 `failover` 另列样本时间、任期、组判定、操作号、隔离代次、阶段和阻塞原因。`metadata_writes` 仅授权既有空组操作，不授权升主。仍有待复入记录时写就绪为假。

### 切换、隔离与复入

[协调器条件事务](../pkg/models/etcd/failover.go)同时写入原有分组的 `promoting`、`managed_failover` 与 `/codis3/{name}/core-ha/failover`，读取要求版本和内容一致。每集群串行处理一项切换，普通写和排空退管在归档前均受限。既有单机恢复路径跳过受管动作。候选、旧主、成员身份、入口启动版本、完整 slot 范围及复制证据不得随重试改变。

| 持久阶段 | 允许推进的条件 |
| --- | --- |
| Preparing | 已在受限任期复探、确认登记与无冲突，平台通过预检。向全部已准入的 Proxy 发布本组锁，等待旧引用归还 |
| EntryFrozen | 全部入口签收，重新核对候选和剩余窗口，由独立执行端停止精确绑定的旧进程并保持重启闭锁。缺少任何入口都阻塞，本版不使用停服回执豁免 |
| OldPrimaryFenced、PromotionPermitted | 持续隔离、候选、全入口锁和当前任期再次核对。隔离后失败保留锁和证据，禁止自动退回原主 |
| PromotionPossiblySubmitted | 先记可能送达，再由执行端记录唯一提交并使用专用连接发一次。连接断开、进程退出或换届后只查原记录。只有真实新主进程、原复制历史和偏移、持续隔离与已提交证据同时吻合才能继续 |
| RoleConfirmed、RouteConfirmed | 复用分组成员重排规则，不把其他副本加入读池。先锁定下发新路由，核对所有入口后再分发解锁。失联、冲突、旧代次或部分回执不标成功 |
| Completed | 复核实际角色、稳定路由和持续隔离，恢复业务探针。旧主仍处于隔离中。隔离失证后进入受限，向可达入口请求重新冻结并告警。失联入口无法保证同步冻结 |

[独立执行端](../pkg/failover/fence.go)使用按资源串行的独占状态目录。先验证当前执行权再判断幂等，隔离和接管分别递增独立代次。已提交的切换可换届重新声明隔离，原任期不能解除。提交前失权、无法证明是否发包或 `fenced_but_not_promoted` 必须保留原动作供人工复核。禁止删除记录、解除旧主闭锁或直接改组顺序。此版没有通用的人工强制继续接口。

旧主数据核对完成后，独立执行端按 `Fenced → RecoveryQuarantine → ReplicaVerified → Released` 逐步接受同任期、匹配证明版本的授权。复入时先封闭业务、只允许复制，核对新主、复制进度与只读限制。成功后将原动作归档到 `core-ha/history/{operation_id}`。重启改变的 run_id 不会被自动认领，保留 `recovery_only`，按身份变更流程排空、回到持久模式并核实 `refresh-boot`。异步复制可能丢失尚未复制的数据。

### 执行点和迁移边界

[受保护 Server](valkey_kibikv_server_zh.md)仅接受[专用本机授权](../pkg/failover/guard.go)。[入口协议](../pkg/proxy/control_route.go)按当前管理锁及操作版本自行回读目标。全部目标预检后发布锁，排空超时保留连接与旧引用，相同动作可以重查。稳定业务请求不访问 etcd。

[三方许可原型](../pkg/failover/migration.go)将集群、部署、迁移 ID、代次、slot、DB 范围、入口、路由与两端启动身份绑定。每个范围由单个执行服务独占。先持久化未决批次，再写目标。源端删除前重新验证真实 ACK、批次和许可。冻结、排空、核对逐方签收，未知结果保留 Review，旧代次不得触发删除。演练使用隔离的单键传输和锁定入口，未把此适配器接入线上 SLOTS 同步及半异步执行链。租约模式拒绝旧迁移，受保护 Server 拒绝无许可命令与专用读取器的迟到 ACK。缺少源或目标继承证据时不得换届续跑。

### 本地验证与生产准入

| 场景 | 可复查的证据与限制 |
| --- | --- |
| 观察、旧身份和独立授权 | [真实主从与双集群](../cmd/core/failover_integration_test.go)、[管理入口与 OTLP](../cmd/core/election_integration_test.go)、[候选判定](../pkg/topom/failover_controller_test.go) |
| 冻结与隔离 | [排空与选举冲突](../pkg/proxy/control_route_test.go)、[本机闭锁、未知回执、换届与复入](../cmd/core/failover_integration_test.go)、[迟到解除和版本拒绝](../pkg/failover/fence_test.go) |
| 旧事务及迁移代次 | 同一可执行文件验证受保护 MULTI 整体拒绝。[迁移演练](../cmd/core/migration_integration_test.go)在两种转发标记下检查成功、迟到、丢失和目标证据不符，未模拟真实生产流量或被替换的物理主机 |
| 部署和采集 | [构建目标](build_and_release_zh.md)、[渲染检查](../deploy/test_render.py)、[指标口径](shared/otel_metrics_zh.md)。单机包继续兼容 `kibikv-ha`，共享节点模板只启动 Core |

**本机记录（2026-12-24，macOS arm64）**　以 `d424cb8d` 为基线的第三阶段改动使用临时 etcd 3.7.4、单独构建的仓内 Valkey 9.2.2、真实 Proxy 及测试进程中的 Core。`make test-managed-ha` 显式传入两个二进制路径，启用 `-race`。演练分别使用 1 秒与 5 秒巡检，断链上限同为 60 秒。结果如下。

- 观察模式连续两轮选出候选，未写升主记录，另一集群保持原任期。隔离平台拒绝预检时原主恢复后仍可直写，未触发提升。
- 在带外闭锁和全入口冻结后，实际命令成功但回执丢失。核对角色后 1024 个 slot 均切至新主，原业务连接读到已复制的值并能写入。模拟管理主任期丢失时，接管代次从 1 递增到 2，没有第二次发包。
- 隔离后复验失败保持原锁。模拟命令尚未送达时，实际角色仍是副本，连续复核不重发。失去持续隔离证据时，持久化冲突并重新冻结已解锁入口，旧解锁许可失效。复入路径另验关闭 TCP、只读副本追平和原动作归档。
- 兼容回归中的 26 项 `TestCommunication` 和原 Valkey `integration/kibikv-slots` 的 14 项均通过。服务渲染 6 项、观测工具 16 项通过。用户站另核对 HTML、中文搜索、Agent 全文和命令示例。未在实际 systemd 或 Grafana 服务部署。

**未验收项**　仅测试适配器持有本轮子进程句柄，模拟停机、闭锁和复入。Core 管理主失权通过取消当前任期注入。未验证物理断电、异机执行端、断电后持久性、故障域隔离和 Linux 多机。上线前需按 [Linux 验证 SOP](validation/linux_validation_sop_zh.md) 独立验收，旧版 Linux 记录不覆盖新增协议。

## 阶段一验证范围

| 验收项 | 本机回归入口 |
| --- | --- |
| 1、2、4、5、6、7 | [TestManagedNodeEndToEnd](../cmd/core/node_integration_test.go) 在同一进程用两个独立 Server、两个独立 mTLS Proxy、同组号、同 slot、同名 ACL 和一个错误配置验证隔离。验证停止和单独重启、拒绝跨域、旧队列及历史不加载 |
| 3 | [TestManagedAtomicOwnershipAndRelease](../pkg/models/etcd/managed_integration_test.go) 竞争重叠别名，检查拓扑与归属同版、移除后仍排他以及旧版本释放失败 |
| 6、7 | [Console 授权](../cmd/console/console_test.go)、[服务密钥和代次](../cmd/core/node_test.go)覆盖通配、同名改 ID、旧服务密钥和目录链接 |
| 8、9、10 | [子进程异常退出](../cmd/core/node_integration_test.go)与 [E46、存量导入、代次核对和受控交回](../pkg/models/etcd/managed_integration_test.go) |
| 观测 | [TestManagedClusterTelemetry](../pkg/telemetry/provider_test.go) 核对 OTLP 实收样本及共享进程指标。节点联调核对停止、异常和运行三种状态 |

集成测试显式使用 `KIBIKV_ETCD_SERVER_BINARY` 和 `KIBIKV_TEST_KIBIKV_SERVER` 指定本机程序的绝对路径。未设置依赖时相应测试会跳过。2026-12-24 本机 macOS 联调使用 etcd 3.7.4 和 KibiKV Server 9.2.2，重点用例通过竞态检测。未覆盖 Linux、多台主机、生产凭据迁移、断电或网络分区。该结果不构成高可用切换验收。

### 本地联调记录

- **CLI**　按运维指南的清单启动临时 Core。两个集群均建立 Group 1，Admin 读回两条带路径的发现记录。停 A 后 B 可新建 Group 2。A 从共享进程交回新版单机进程，再次纳管后两边仍可查询。
- **Console**　Ego Lite 连接独立的本机 Console。初始全局管理员列表为空，管理账号页可选择共享集群。给 orders 授权并重新登录后，列表只有 orders，模型查询分别返回 orders 200 与 payments 403。首次发现总览显示默认 etcd 地址，添加失败回归后改为显示实际连接配置，在浏览器复核与临时 etcd 地址一致。
- **观测**　OTLP 回归发现快照层重复上报进程时长与 goroutine 数，已收回节点采集。独立 VictoriaMetrics 合成样本验证 Grafana 查询可同时发现一个单机集群与两个共享集群，实例选择只有两个进程，运行与停止的读数分别为 1、0。未重拍 Grafana 界面，原图仍示意原有帧与租约面板。
