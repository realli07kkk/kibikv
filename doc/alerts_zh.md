# 告警中心

租约模式只复用已配置 Webhook 投递共享任务的已知最终状态。渠道确认独立于任务结果，重新选主后不会重发结果未知的通知。详见[共享 Core 运维接管](managed_core_zh.md#第四阶段运维接管)。

在「集群总览 → 告警中心」按模板创建规则、查看告警、认领、静默、恢复通知和检索历史。默认关闭。只需在 Core 配置中开启并重启。先不配外发渠道即可在本地试用。

```toml
alerts_enabled = true
alert_directory = "data/alerts"
history_period = "15s"
```

- 复用[监控帧](history_monitoring_zh.md)，周期 5 秒至 5 分钟，可单独启用告警。开启后会采集当前帧，受鉴权保护的 Prometheus 接口也会提供最近指标。仅开启历史才会将监控快照落盘。
- 按集群隔离，每个目录仅供单台 Core 写入。文件上限 4 MiB，临时文件写完再替换。最多 128 条规则、512 个活动实例和最近 512 条处理记录。规则、静默截止时间、告警和历史随文件恢复，换机须迁移目录。文件异常不会覆盖损坏数据，启动后显示存储错误。运行时写盘失败会继续评估，管理变更必须写入成功才生效。关闭功能重启即可停止采集告警，保留原文件。
- 不稳定的 slot 流量、缺测、超过两个采样周期的间断以及进程重启均打断持续计时。已触发的告警缺测时保留，可手工关闭。下一次收到正常值才判定恢复。达到 512 个活动实例上限且有新告警时，按最后采样时间优先归档已缺测超过两个周期、当前仍未出现的迁移任务和错误码。只对未指定具体资源的规则生效。历史显示“缺测归档”，不发恢复通知。事件只记录发生时刻与资源，不转发详情。
- 认领会停止重复提醒，保留恢复通知。静默和抑制期间保留状态，暂停发送，结束后仍触发的未通知告警将在下一次采集通知。若触发和恢复均在抑制期内，仅记录历史。编辑或停用规则会取消旧实例并重新计时。规则与通知渠道独立，未指定渠道只记历史。

数据迁移按 `migration/<任务 ID>` 采集。模板 `migration-failed` 包含失败和异常停止，`migration-lag` 监测运行中已接收未确认的积压，`migration-stale` 监测运行中持续采不到状态。事件模板 `migration-reconnect` 记录轮询发现新的重连尝试，`migration-check` 记录校验差异、失败或需复核。模板需要在告警中心保存为规则才生效。

`acl-drift` 使用节点的 `acl_managed_drift`。仅受管对象缺失或与同版本基线不一致时为 1。全量摘要因未托管账号而不同时独立提示。详见 [ACL 巡检](kibikv_acl_zh.md#摘要巡检和定向修复)。

内核模板 `rdb-save`、`aof-write`、`aof-rewrite` 分别监测最近一轮状态，`rdb-duration`、`aof-duration` 监测当前操作达到 600 秒。`fork-latency` 监测最近一次 fork 至少 100 ms，直到出现新值才更新判断。`fragmentation` 只按碎片率持续 300 秒判断，健康报告另有绝对字节门槛。`priority-refused`、`script-evictions` 使用两次采样之间的速率。模板需保存后才生效。

## 配置渠道

将需要的 `[[alert_channels]]` 置于所有顶层参数之后，替换示例值，每个渠道一个表，最多 32 个。仅信任 Core 本地管理员设置的目的地，限制配置文件权限，避免把凭据提交到代码库。接口仅返回名称。Webhook 会发送集群、资源、规则、级别、时刻和指标等信息。将通用 HTTP 地址仅用于受控的本地接收器，外部地址使用 HTTPS。

```toml
[[alert_channels]]
name = "ops"
type = "webhook"
url = "https://example.invalid/kibikv"

[[alert_channels]]
name = "feishu-ops"
type = "feishu"
url = "https://open.feishu.cn/open-apis/bot/v2/hook/REPLACE"
secret = "REPLACE"

[[alert_channels]]
name = "wecom-ops"
type = "wecom"
url = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=REPLACE"

[[alert_channels]]
name = "mail-ops"
type = "email"
smtp = "smtp.example.invalid:587"
implicit_tls = false
from = "kibikv@example.invalid"
to = ["ops@example.invalid"]
username = "REPLACE"
password = "REPLACE"
```

通用 Webhook 使用 JSON POST，主体含 `product` 和 `record`，2xx 为成功，不跟随重定向。[飞书自定义机器人](https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot?lang=zh-CN) 支持签名，未启用签名时省略 secret。企业微信使用[群机器人文本消息](https://developer.work.weixin.qq.com/document/path/91770)。两种机器人都检查返回码。邮件默认要求 STARTTLS，直接 TLS 设 implicit_tls 为 true，要求有效证书，最多 16 个收件人。不需要认证时同时省略 username 和 password。

异步队列最多 128 条通知，按序投递，每个渠道 5 秒超时，已入队的通知不会被后续静默撤回。查看历史区分已发送、失败、部分失败、丢弃和重启时结果未知。投递失败不会自动重放，可用重复间隔持续提醒。丢弃计数包括超出活动实例上限的采样和通知队列已满的记录。

## 管理 API

`GET /api/topom/alerts/{xauth}` 返回状态、模板、支持的作用域与事件、渠道名、规则、活动实例及倒序历史。用同路径 PUT 更新，每次携带读到的 `expected_revision`。单次不超过 16 KiB。所有时间为 Unix 秒。

```json
{"expected_revision":0,"op":"save","rule":{"id":"memory","scope":"group","metric":"memory_percent","op":"ge","threshold":85,"severity":"warning","for_seconds":120,"repeat_seconds":1800,"channels":[]}}
```

- `save` 按规则 ID 新建或替换。级别 info、warning、critical。指标名按历史监控，比较 gt、ge、lt、le、eq，持续 0–86400 秒，重复 0 或 60–86400 秒。可填 resource 精确匹配如 group/1。用 event 替代 scope、metric、op、阈值及计时字段可订阅运维事件。disabled 暂停，inhibit_by 指向同一资源或集群总计上的另一条指标规则，拒绝循环依赖。每条规则最多 8 个渠道。
- `delete` 携带 id，先解除其他规则对它的依赖。`silence` 携带 id 和 until，最多 30 天，填 0 解除。
- `ack` 认领已触发实例，`close` 关闭已触发且缺测的实例，两者携带 incident_id。标识来自当前 active 中的 id。

## 真机验证脚本

通过真实会话数触发父子规则，验证静默与抑制，解除静默后认领并关闭会话，核对回环 Webhook 的触发、恢复通知及历史投递结果。未接入外部渠道。

[联调用例](validation/script_coverage_zh.md)包括 `ops-alerts`。

## 处置建议与故障窗口

[处置目录](../pkg/alert/guides.json)按 `scope.metric` 和 `event.kind` 关联全部模板，直接挂载到[用户排障索引](../site/content/docs/troubleshooting/_index.md)。[链接生成](../pkg/alert/guides.go)使用 Core 受信的站点根地址和当前集群，不传入 xauth。链接仅附在视图副本及通知，历史不补写现行阈值。通用 Webhook 的 `record.guide` 为增量字段，机器人与邮件附加处置文本。配置方法和时间窗见[用户说明](../site/content/docs/monitoring/alerts.md)。

[生成器](../deploy/observability/dashboards.py)把趋势图 UID、面板号和单位写入 `pkg/alert/panels_gen.json`，随 Core 编译。调整面板后重新生成并核对同版模板。事件不指向指标面板。自定义指标无匹配时保留通用建议。核对 `go test ./pkg/alert`、看板检查及站点目录，不用面板 ID 推断业务恢复。
