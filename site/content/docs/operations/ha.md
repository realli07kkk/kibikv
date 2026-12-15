---
title: Sentinel 高可用与主副本切换
linkTitle: Sentinel 与主副本切换
weight: 150
description: 选择故障转移方式，识别异常主库，检查提升后的路由、复制和数据风险。
---

一个组至少需要合格的副本才有提升候选。先按[复制同步](../groups/)确认上游和进度。异步复制可能丢失尚未传到副本的写入。切换前准备隔离旧主的手段和业务核对办法。

## 谁负责选主

**已部署 Sentinel** 时，由 Sentinel 选举。在 Dashboard 配置核对 `sentinel_quorum`、`sentinel_down_after`、`sentinel_failover_timeout`、`sentinel_parallel_syncs` 和后端认证。进入「Sentinel 高可用」添加可达的 Sentinel。核对真实主地址与 Dashboard 的逻辑主库一致后才执行同步，再逐节点检查监控对象及状态。全量同步会按 Dashboard 拓扑重新配置监控，发生主库冲突时不要直接执行。下线 Sentinel 前确认剩余节点仍能满足选举与故障转移要求，移除后核对各节点监控清单。

若日志出现 `ignored stale or conflicting sentinel master`，在每台 Sentinel 上用 `SENTINEL MASTER <监控组名>` 比对 `config-epoch`、`ip` 和 `port`。同一轮监控期间，Dashboard 和 Proxy 会忽略代际倒退或同代际主地址冲突的组。此时各节点可能仍保留不同的路由。先停写、隔离旧主并核对复制历史，等各方收敛后再恢复。重启或重建监控会重新采集代际，不能用来解决主库冲突。

Proxy 收到 Sentinel 的新主地址后，受影响槽的普通读取暂时回主，严格副本读取仍会拒绝。核对新主和副本的复制关系、偏移及 Replica Group，完成[组拓扑同步](../groups/)并确认所有 Proxy 已更新，再检查副本流量与新主负载。

**未采用 Sentinel** 时，可以先让 `kibikv-ha` 仅巡检，观察各节点状态。下例关闭自动维护。

```sh
./bin/kibikv-ha --dashboard=127.0.0.1:18080 --interval=5 --no-maintains
```

确认管理签名、复探链路和故障隔离流程后再决定是否去掉 `--no-maintains`。启用 Sentinel 时 HA 不会同时选主。HA 缺样会复探，候选必须复制自旧主，复制历史可比，断链时长在允许范围内，且没有加载或全量同步。仍有副本连着旧主、候选不明或组在维护中都可能阻止切换。

HA 日志中的 `[T]` 表示采样超时。定向复探时，每个节点的建连、握手和 `INFO` 共用 200 毫秒，整次管理请求还需等待结果发布。遇到连续超时，先从 Dashboard 所在主机检查网络往返、TLS 握手和后端响应耗时。超时不能证明旧主已经隔离。对比多次检查时，按采样发起时间 `sampled_at` 判断先后。

## 主库信息不一致时

同一组中，Dashboard 的下发序号和 Sentinel 的 `config-epoch` 分开比较。Proxy 若先发现新主，会暂停相关副本读。普通重同步即使返回成功，也可能只推进了下发序号。遇到 `master_conflict`，先查[接管视图](../recovery/)和各 Sentinel 主地址、代际，核对复制历史并隔离旧主。Dashboard 观察到可信的新代际后会向相关入口更新路由。再次确认该组已同步、各入口实际主库一致。

只重建订阅不会清除组内已保存的代际。整套 Sentinel 更换或恢复旧快照后若代际倒退，先暂停相关变更、保留现场并核对监控历史。不要靠反复重启入口或提升另一台副本解除冲突。

## 发起计划切换

计划维护时可在 Dashboard 配置中启用 `planned_failover_enabled = true` 后滚动更新。默认关闭。启用分权时需要产品 DBA 或管理员权限。先确认所有节点支持计划切换，后端服务账号可读取 INFO、COMMAND INFO 和执行 FAILOVER。使用 Sentinel 时还需要各台的 COMMAND DOCS、MYID、SENTINELS、CKQUORUM、MASTER、REPLICAS 查询权限及协调切换权限。先在独立环境验证复制认证、TLS 和选举。

1. **停写并排空在途操作**，包括绕过 Proxy 的直连写入。确认没有迁槽、PITR、提升和待同步副本，所有副本在线且已追平，实际公布的地址与组内记录一致。保留切换前业务校验样本。
2. 进入「Group 与 Server」并打开组详情。在副本行点「计划切换检查」。已配置 Sentinel 时点「检查 Sentinel 协调切换」，由 Sentinel 决定目标。确认窗口列出原主、目标、复制偏移和受影响的槽及 Proxy 数。检查结果 90 秒内有效，过期或拓扑变化时重新检查。刚添加或重启 Sentinel 后，需等所有成员互连。若提示 `Sentinel voter identities disagree or peer links are not ready`，核对每台 `SENTINEL SENTINELS <监控组名>` 列出的其他成员 ID 和连接状态。即使 `CKQUORUM` 成功，也要等 `disconnected` 消失后再检查。
3. 确认后本组槽会锁定。切换可能导致请求等待或返回错误。**已受理仍需复核**。稍后刷新，或点「核对切换结果」。Dashboard 会核对新主、旧主转为副本、Sentinel 地址及所有 Proxy 发布结果。不要重复发起或叠加 Promote。
4. 若原主未变化且内核已结束切换，等待页面显示的保护时间过后，才可以选「核实并保留原主」。它会检查原复制关系，不能中止正在进行的选举。若进程已更换、复制历史不一致或部分 Proxy 未确认，保持停写，核对进程、上游、选举状态和各 Proxy 槽表。消除分歧再核对，不要直接删除协调器记录。
5. 完成后复核所有副本上游与偏移。直接切换时其他副本可能先通过原主接收数据，等待 Sync Action 完成。核对节点重启后的复制配置、所有 Proxy 路由及业务样本后再恢复流量。新主发布后副本读标记会关闭，需要时重新启用。关闭入口或降级前先处理完所有切换记录，切回旧节点需要新的检查与切换。

## 手动切换与收尾

1. 先停止相关写入或摘流，确认没有正在进行的迁槽、提升、闪回或自动选举。核对旧主能否写入，防止它恢复后接受流量。
2. 比对同一复制历史下各副本的偏移，确认目标后再使用提升操作。管理命令为 `--promote-server --gid=组号 --addr=目标副本地址`，会改变主库。结果不明先查实际主从关系。
3. 比对 Dashboard、所有 Proxy 和 Sentinel 中的当前主地址。手动提升后检查其余副本，按需创建同步动作。自动切换后也需确认已安排的同步任务结果。
4. 旧主需要单独隔离、核对分歧和重新接入。确认数据、复制进度及业务样本后再恢复写入和副本读。不要把旧主直接接回并覆盖未核对的数据。
