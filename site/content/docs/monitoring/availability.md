---
title: 独立业务探测与外部告警
weight: 63
description: 在 Core 之外检查入口、各组验证键、主机和 etcd，识别信号中断和实际读取失败。
---

启用 `--otel` 规则后，`CoreTaskReview`、`CoreDeliveryPending` 和 `CoreTaskCapacity` 分别提示窗口待核对、通知持续积压和容量拒绝。按集群查询[共享任务](../../operations/managed-core/#共享任务和归档)，先保留未知结果与原节点证据。

如果只使用控制台，可以继续使用[内置告警](../alerts/)。需要监控 Core 自身停机或入口从应用网不可达时，在独立观察点执行以下步骤。探测不依赖 Core 在线，不负责自动修复。

## 1. 选择实际业务路径

在与应用相同的网络上准备同版 `kibikv-admin` 和一份已审查的[预期清单](/docs/deployment/plans/)。按实际集群、入口和 slot 表填写。拒绝从不可信来源读取目标地址。先执行离线命令，保护输出目录，清单包含内网地址。

```sh
umask 077
plan=./my-layout.json
./bin/kibikv-admin --cluster-plan="$plan"
./bin/kibikv-admin --cluster-plan="$plan" --probe=keys > probe-inventory.json
```

逐一核对 `entries` 和 `canaries`。每个持有 slot 的 Group 选择一个按 KibiKV 分片规则落入该组的专用键。单轮最多 256 对入口和组。不接受无入口的恢复目标。拓扑变化后先复核新旧布局，再重新生成清单和规则。

1. 为 `__kibikv_probe__` 前缀预留独立空间，核实 DB 和路由策略。由有权限的人在获准环境核对键不存在后，按 `key` 写入对应的 `expected`。使用条件写入防止覆盖已有值，按本地策略维护有效期。发现已有值不符时先调查归属。**探测命令自身没有写入步骤。**
2. 给专用身份授权连接握手、PING 和这些键的 GET。通过进程私有环境提供 `KIBIKV_PROBE_USER`、`KIBIKV_PROBE_PASSWORD`。启用 TLS 时设置 `KIBIKV_PROBE_CA` 为受信 CA 文件或 `system`，双向认证再提供 `KIBIKV_PROBE_CERT` 和 `KIBIKV_PROBE_KEY`。证书应匹配清单 IP。不要把口令、证书内容或业务键放入清单。未设 TLS 参数会使用明文连接。
3. 用 `--probe=sample` 采一轮。它对每对入口与组新建连接，握手后先 PING 再 GET。并发上限 4，单对限时 2 秒，整轮预算 12 秒。`started_ms` 和 `finished_ms` 为 Unix 毫秒，`duration_us` 是单调时钟耗时。输出不包含键值或原始错误正文。

```sh
./bin/kibikv-admin --cluster-plan="$plan" --probe=sample
```

| 结果 | 如何处理 |
| --- | --- |
| `ok` | 专用键读回一致。再查应用写入、真实 DB、重试和连接池，核对实际主库与 slot 表 |
| `missing` 或 `mismatch` | 检查 DB、有效期、淘汰、键归属、读副本与缓存，切勿自动补写掩盖现场 |
| `timeout` 或 `error` | 查业务网络、证书、身份、限流和目标组。另用清单在线模式核对实际路由 |
| `unknown` | 未在预算内取得结论。先核对规模、执行时间与采集重叠 |

清单里的组号代表预期。一次正确读回不能证明所有 slot 已收敛、写入也正常或不同入口读到了同一节点实际报告的主库。

## 2. 接到独立采集器

`--probe=metrics` 执行同一轮读取，标准输出为 Prometheus 文本。退出码 0 表示全部成功，1 表示有失败或未知，**这两种结果都要发布**。配置、读取清单或写输出失败为 2，保留旧文件并依靠时间戳发现中断。以下示例把结果原子替换到已配置的 textfile 目录。该目录须只允许受信账号写入。一次只运行一个采集任务，临时文件和目标文件放在同一文件系统。

```sh
set -eu
umask 027
dir=/var/lib/metrics-text
tmp=$(mktemp "$dir/.kibikv-probe.XXXXXX")
trap 'rm -f "$tmp"' EXIT
rc=0
./bin/kibikv-admin --cluster-plan=./my-layout.json --probe=metrics > "$tmp" || rc=$?
case "$rc" in
  0|1) chmod 0640 "$tmp" && mv -f "$tmp" "$dir/kibikv-probe.prom" ;;
  *) exit "$rc" ;;
esac
exit "$rc"
```

让采集账号能读取最终文件。每个集群、入口和组只保留一个来源，建议 30 秒一轮，抓取间隔应明显小于两分钟。主机和入口中的 IPv6 使用规范短写。标签重叠导致同一目标出现多套时序时，规则会报告缺测，先核对采集来源。确认采集端不会重命名 `product`、`entry`、`group`。如果复用主机采集器，避免目标层同名标签遮蔽文本内的集群标签。

| 外部指标 | 读数 |
| --- | --- |
| `kibikv_probe_timestamp_seconds` | 本轮结束时间。超过 120 秒或时钟倒退时不使用该结果 |
| `kibikv_probe_observed` | 有明确结论为 1，整轮预算耗尽时为 0 |
| `kibikv_probe_success` | 一致为 1，明确失败为 0，未执行时缺测 |
| `kibikv_probe_duration_seconds` | 从建连到结果的秒数。失败时也有耗时，未知时缺测 |

在同一查询数据源额外采集主机和 etcd 后，可打开[主机与 etcd 看板](../grafana/#13-主机与-etcd)。用 `job=kibikv-node` 抓取主机指标，`job=kibikv-etcd` 抓取成员指标，`host` 统一为清单 IP，`product` 对应集群名。主机需提供 CPU、MemAvailable、filefd、文件系统、diskstats、网络与 timex 系列，成员需提供 Leader、提案、WAL 与 peer 直方图。未启用的采集项留空。所有采集端点限授权管理网访问。

## 3. 在独立环境生成和核对规则

启用 `--otel` 后也会生成内置巡检失效、排空待确认、原主库隔离待核对和旧 HA 身份拒绝规则。收到告警先按集群 ID 查看当前 Master 的 [巡检状态](../../operations/managed-core/#内置观察)。

默认只生成逐入口、逐组缺测、读回失败以及同组所有入口读回失败规则。确认已采集相应数据再加 `--otel`、`--node` 和 `--etcd`。`--otel` 使用原生点号标签。共享 Core 以清单样本辅助判定采集中断。租约模式另按集群检查就绪 Master 数量、接管容量和恢复阻塞。先确认各节点均有近期样本，所有节点缺测时优先处理采集告警。磁盘阈值可选，必须按环境计算，配合 `--node --disk-percent=N` 使用。

```sh
python3 -B deploy/observability/rules.py probe-inventory.json > probe-rules.yaml
python3 -B deploy/observability/rules.py probe-inventory.json --otel --node --etcd > all-rules.yaml
```

两份文件选一份。在兼容 PromQL 和本环境标签格式的独立规则引擎中先校验语法，再按相同时间查询结果。为通知模板配置站点和 Grafana 根地址，分别拼接 `runbook_path` 和 `/d/` 后的 `dashboard_uid`。核对通知接收、认领、恢复以及规则引擎本身的心跳。

- 正常时，确认所有预期组合均有近期数据。观察点停止更新应触发缺测，不要依赖旧的成功值。
- 单入口失败查[业务连接](/docs/troubleshooting/access/)。同组全部入口失败查[slot 与路由](/docs/troubleshooting/routing/)。缺测目标不会被当作明确读回失败。
- Core 全部实例无样本、Proxy 全部实例无样本、采集数据已过期和外发异常分别判断。在隔离观察点验证通知通道，不与内置告警共用唯一故障点。
- 观察不到多数 etcd 成员只表示无法确认，先暂停变更，按[管理锁排查](/docs/troubleshooting/control/)核实。不要自动解锁或切换主库。

需要核算恢复时间时，保留每轮 `--probe=sample` 的整行输出并参阅[恢复目标与演练复盘](/docs/operations/resilience/)。
