# 计划切换与切换结果复核

业务操作见[切换指南](../site/content/docs/operations/ha.md#发起计划切换)。Core `planned_failover_enabled` 默认关闭。旧的手动提升、HA 故障复查与 Sentinel 自动切换保持原入口。锁定 slot 前还要检查该组有无待应用选举、待确认的主库下发或有效的主库冲突。成功复核后随组保存 Sentinel 配置版本或已确认的主库提升版本，详见[主库裁决](runtime_and_recovery_zh.md)。Proxy 禁止业务客户端发起 FAILOVER 和 SENTINEL FAILOVER。

[共享控制面](managed_core_zh.md#切换隔离与原主库重新加入)不受理此接口。已有计划切换、选举或受管提升会阻止第二个执行者，单机的自动恢复函数不会推进受管组记录。

## 请求和执行

[控制器](../pkg/topom/failover.go)提供 `PUT /api/topom/group/failover/{xauth}`。开启分权后允许集群 DBA、Admin 和签名管理 CLI，HA 服务身份不能调用。请求体上限 4096 字节，不接受自选地址、凭据、命令文本、FORCE 或用户指定超时。动作及字段如下。

| action | 其他字段 | 行为 |
| --- | --- | --- |
| check | group、index | 只读检查。无 Sentinel 时 index 为组内副本下标，从 1 开始。有 Sentinel 时为 0。若已有操作则返回 pending 和 id |
| start | group、ticket、confirm 为 FAILOVER | 仅消费同一操作者在本 Core 的 90 秒一次性预览。每组保留最新一份，最多 64 组。开始后返回 accepted 或回执不明的 unconfirmed |
| verify | group、id | 读回复制关系，核准后持久化主库顺序并同步路由。成功返回 switched |
| keep | group、id、confirm 为 KEEP | 仅在选举结束、原主库未变、复制历史和原配置版本仍匹配时发布原路由，返回 kept。不会向内核发送 ABORT |

[预检](../pkg/topom/failover_check.go)使用后台服务身份和配置的后端、Sentinel TLS。要求组有副本，复制没有待执行或进行中的动作，不处于 PITR、提升、slot 迁移或拓扑失同步状态，Proxy 没有待重新初始化标记。核对所有登记节点的进程、上游地址、内核角色、复制代号和偏移。主库报告的副本地址必须和拓扑一致。加载、全量复制、断链、未登记节点、地址别名不一致或副本尚未到达本次主库采样位置会阻止操作。

- 没有 Sentinel 时，核验身份后锁定 slot，在原主库的同一条已核验连接上查 COMMAND INFO FAILOVER 后发送 `FAILOVER TO host port TIMEOUT 10000`。不使用 FORCE。该超时仅约束等待同步阶段。
- 有 Sentinel 时，每台必须通过 COMMAND DOCS 确认 COORDINATED 参数，再通过 MYID、SENTINELS、CKQUORUM、MASTER、REPLICAS 核验。主库和各副本的进程标识、角色、地址、监控成员数量、quorum 和配置版本需吻合。每台报告的自身 ID 与其他成员的 runid 组合必须完全相同，成员不能重复，其他成员的 flags 必须为 `sentinel`。预检票据还绑定登记地址顺序对应的 MYID，锁定 slot 前后均须一致。只向登记的第一台提交一次 `SENTINEL FAILOVER <product>-<gid> COORDINATED`。目标由 Sentinel 选举，不移除监控组。独立部署的 Sentinel 需支持该语法及相应权限。

[内核 Sentinel](../extern/valkey-9.2.1/src/sentinel.c) 的 `sentinelIsQuorumReachable` 只跳过主观或客观下线的成员。刚发现的成员可能已经计入 CKQUORUM，但 `sentinelAskPrimaryStateToOtherSentinels` 会跳过尚未建立连接的成员。此时直接请求 COORDINATED 可能返回 OK，随后出现 `-failover-abort-not-elected`。检查失败时应先核对各台 `SENTINEL SENTINELS` 的成员身份、连接和公告地址，待收敛后重新预检。已提交的切换只能复核或按下面的保护条件保留原主库。

## 持久化与恢复

[拓扑记录](../pkg/models/group.go)将 planned 随 promoting 写入协调器。进入 prepared 前再验证一次，slot 锁下发所有相关 Proxy 后再次复核。索引为 -1，普通提升和旧的候选续跑逻辑均不能接管。先保存 Submitted 再发送一次。网络错误或进程中断可能使实际送达情况未知。确认期间拒绝修改该组成员、slot 迁移和增删或重写 Sentinel 监控。

[结果复核](../pkg/topom/failover_finish.go)由控制台触发或随现有 Core 每 5 秒的提升续跑执行。即使关闭新入口，已有记录仍可核对。后台不重复发起切换，不强制提升，不自动恢复未切换的原主库。新主库必须是允许的副本，其第二复制 ID 要覆盖锁定 slot 后记录的原主库水位，原主库已成为副本，Sentinel 模式还要求所有记录收敛到更新的配置版本。原主库保护等待期为 15 秒，Sentinel 场景还要覆盖观察到的最长 failover-timeout 及余量。

物理角色确认后先保存 finished，所有 Proxy 确认后清除切换状态。若部分 Proxy 已接收路由而另一些失败，保持停写并重试核对。新主库发布后关闭副本读标记。直接切换产生的级联副本仅在确认经原主库接收同一复制历史时安排带上游和进程校验的 Sync Action。复制关系、落盘配置及副本读重新启用由运维复核。切换中的进程重启、复制历史分叉或额外选举可能需要停写后人工恢复。处理完所有 pending 记录再降级 Core。

[ENV-05 单机](validation/env05_linux_regression_zh.md#单机功能覆盖)的 `ops-failover` 完成直接切换和三个同机 Sentinel 协调切换。[三机故障复验](validation/env05_linux_regression_zh.md#高可用与恢复)另验六次原主库回挂、复制追平与直接计划切回。[后续三机演练](validation/env05_linux_regression_zh.md#分区恢复与高可用)分别验证了跨机 Sentinel 选举和计划切回、多候选按同一复制历史的偏移选主。保留原主库的自动恢复仅适用于未提交的独立 HA 提升，不改变计划切换恢复规则。

启用 [OTLP 指标](opentelemetry_zh.md#协调器与故障切换)后，Core 通过额外的只读连接观察 Sentinel 选举，另计最终路由下发耗时。订阅结果不参与预检、切换或成功判定。

## 真机验证脚本

两组各一主一副本，一组直接计划切换，另一组由三个同机 Sentinel 协调。仅提交一次 start，等待显式复核或后台复核收敛，确认选举结果、复制上游和双代理读写。该脚本本身不注入主机级故障。

[联调用例](validation/script_coverage_zh.md)包括 `ops-failover`。
