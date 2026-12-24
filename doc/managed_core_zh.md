# 共享 Core 的多集群管理

**阶段一，显式启用。** 一个进程、一处 HTTP(S) 监听，每个数据集群都有独立 Topom 和持久锁。节点管理清单里的全部集群。单个集群没有可用资源或启动失败时，其他集群仍能工作。节点进程异常退出会同时影响其中全部集群的管理操作。生产切换前另做真实环境验收。部署步骤见[共享 Core 运维指南](../site/content/docs/operations/managed-core.md)。

## 运行对象和边界

| 对象 | 作用域 | 代码 |
| --- | --- | --- |
| CoreNode | 监听、节点 TLS、信号、进程采样、etcd 集群身份。启动时独立拉起每个集群。首次全部失败则退出 | [node.go](../cmd/core/node.go) |
| ClusterRuntime | 独立的 Topom、API handler、锁、缓存、任务、Redis 和 Proxy 连接池、etcd 客户端与 RPC 观测器 | [managed.go](../pkg/topom/managed.go)、[topom.go](../pkg/topom/topom.go)、[scoped.go](../pkg/utils/rpc/scoped.go) |
| 集群身份 | 名称定位兼容前缀，UUID 与正整数部署代次参与授权、存储和资源归属。首次由运维清单指定并持久占位，禁止跨名称重用、隐式改代 | [managed.go](../pkg/models/managed.go)、[目录事务](../pkg/models/etcd/managed.go) |
| 全局资源 | 一套 etcd 内对共享集群生效。稳定安装 ID 由可信清单提供，在线核对 Server run_id 或 Proxy token、启动时间、管理与业务地址 | [resources.go](../pkg/models/etcd/resources.go)、[GroupAddServer](../pkg/topom/topom_group.go)、[registerProxy](../pkg/topom/topom_proxy.go) |

不传 `--clusters` 时沿用单机启动和配置。`--clusters` 与单机配置参数互斥，清单只接受 `ManagedPersistent`。合法但重复的名称或 ID、无法解析的节点 JSON、公共监听或公共 etcd 故障属于节点级错误。独立 TOML、集群证书、归属冲突和存量拓扑核对失败只关闭相应集群的入口。运行中修改清单不会自动迁移集群。SIGHUP 重新读入同一节点及同一组身份，只启动已停止或曾失败的实例。

## 管理归属与运行锁

| 持久记录 | 条件及含义 |
| --- | --- |
| `/kibikv/control/v1/clusters/{id}` 与 `/codis3/{name}/management` | 同一事务双写，保存身份、模式、生命周期和部署授权密钥的指纹，要求同值且同 mod_revision。名称占位在旧前缀内，兼容单机只需访问自己的前缀 |
| `/codis3/{name}/topom` | 仍使用 create_revision 和 owner_id 标识持有者。只允许无锁且无 restore 时获取。兼容单机比较名称占位版本，仅可进入未登记或显式 Transferred 的集群。共享写入另比较两个目录版本 |
| `/kibikv/control/v1/resources/{servers或proxies}/{resource_id}` | 安装身份、所属部署、目标拓扑键、启动身份、别名、操作号和状态。版本取 mod_revision |
| `/kibikv/control/v1/aliases/`、`bindings/{id}/`、`released/` | 全局端点和运行身份索引、集群反向索引及释放记录。地址按 IP 或规范主机名和端口归一，DNS 等价名需显式列出 |

- 初次登记与单机获取持久锁同时比较名称占位、锁及恢复标记。先进入 Pending，拒绝未完成的 slot 操作、提升、选举、PITR 或残留 Sentinel 监控。按成员核验现场和归属，部分失败保留占用。同身份重试核对通过后进入 Active，再抢持久锁并开后台任务。Active 表示允许托管，运行状态仍以持锁及初始化成功为准。
- 停止或手工解除孤锁只影响 `topom`。退出共享管理需要停机隔离和预期目录版本。交接先进入 Draining，拒绝新锁，核对绑定状态后进入 `LegacySingle/Transferred`，保留原名称、ID 和已绑定资源。需要重新纳管时用 `reenroll` 回到 Pending。第一阶段拒绝 `ManagedLease`，没有租约续期、全局 Leader、自动接管或跨节点恢复。
- 取锁、写入和人工处置入口分别见 [lock.go](../pkg/models/etcd/lock.go)、[core.go](../pkg/models/etcd/core.go)、[cluster_op.go](../cmd/core/cluster_op.go)。只允许受信任的节点及操作员访问控制目录。旧程序不会检查管理标记，需要事先回收凭据。不得手工删除或单独恢复其中一侧记录。

## 资源事务与恢复

1. 对未列入清单的目标，在访问前拒绝。Server 只读准入比对启动身份后先持久置为 Reserved。确认排他之后才能补发函数或同步 ACL。Proxy 在纳管前只做 model 和认证探测。
2. 正式加入时对比本届锁、目录、拓扑键版本、资源与全部别名版本。同一事务写入拓扑、Bound、别名、反向索引和操作号。禁止通过普通 Create 或批量更新绕过成员事务。提交结果不明时回读，失败后不自动撤销可能已产生副作用的预留。
3. 成员移除和 Releasing 同事务提交。归属仍排他，等运维停止并隔离该集群、排尽旧入口与任务后，按绑定版本显式释放。释放复查拓扑及归属版本，保留释放历史。重启只允许通过 `refresh-boot` 改同一安装实例的启动身份，同时推进目录版本，让旧清单失效。Proxy 重新标为待初始化。
4. 排他覆盖已纳管的共享集群。兼容单机在历史命名空间内仍能独立扩缩容，未改造的控制面、带外直连及未登记的别名必须由部署方隔离。etcd 条件事务不撤销已经发出的外部命令。停止或隔离证明由操作员负责。稳定 ID 没有硬件证明，清单和带外核对是信任前提。

## 接入、文件与观测

[Console 路由](../cmd/console/main.go)在同一份路由快照上匹配名称、ID 与代次。[授权](../cmd/console/console.go)只接受 `cluster:<UUID>` 授权，剔除 forward 后再拼入路径并签名。原名称与通配授权不能传入共享集群。服务密钥先按 ID 和代次派生，再按角色派生。Core 验证完整 URI、请求身份和权限后拆前缀。旧 xauth 仍按集群名称生成。没有默认目标和跨集群自动转发。前置代理、多地址重试和内置自动切主未在本阶段引入。

进程级日志配置与调试、Sentinel、自动故障切换、跨端点数据迁移、RDB 分析、备份、PITR 和 Proxy 滚动发布暂不开放给共享实例。启用备份、PITR 或设置滚动发布文件会拒绝该实例。用户文件写入节点私有目录下的 `{id}/{generation}`，不扫描旧单机目录。独立审计、监控历史和任务仍需本地持久化。etcd 存量拓扑和待处理记录与本地队列是两类数据。

[采集器](../pkg/telemetry/provider.go)与[快照](../pkg/telemetry/snapshot.go)以同一进程实例 ID 输出，节点仅采集一份进程数据和各集群在线状态。集群指标附带独立资源属性，详见[指标字典](shared/otel_metrics_zh.md)和[监控说明](opentelemetry_zh.md)。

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
