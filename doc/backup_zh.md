# RDB 快照、备份归档与持久化任务

租约模式仅开放已有 RDB 的本地收集和只读复核。归档号和清单摘要进入共享记录，文件保留在原节点。配置和切换行为见[共享 Core 运维接管](managed_core_zh.md#第四阶段运维接管)。

「RDB 数据分析 → 备份归档」按 Group 收集已有文件，保存采集时的主库、副本和 slot 归属，检查文件，按需上传到 S3 兼容的对象存储。默认关闭。由持有集群锁的 Core 执行。常规归档不触发生成。可分别开启主动快照和单组 AOF 重写，不切换流量。

## 主动快照与重写

在 `backup_enabled=true` 的 Core 按需启用以下配置。使用 [持久化调度](../pkg/backup/persistence.go) 和 [引擎回执](../pkg/topom/engine_persistence.go)，不从业务端口开放管理命令。

```toml
backup_snapshot_enabled = true
backup_scheduled_snapshot = true
backup_interval = "24h"
backup_rewrite_enabled = false
backup_maintenance_parallel = 1
backup_maintenance_timeout = "30m"
backup_maintenance_window = "23:00-04:00"
```

- 三个开关默认关闭。定时生成依赖主动快照和非零归档间隔。调度到期后如不在窗口则延后，窗口按 UTC+8，包含起点不含终点，允许跨午夜，空值全天。仅约束新发起的节点任务，不中断进行中的保存和文件传输。并发 1–8，单节点超时 5 秒至 24 小时。归档复制阶段仍串行，受文件与总量预算限制。
- GET 目录返回 `topology_digest`、`targets`、`parallel`、`window`、`in_window` 和开关。PUT 原备份入口，传 `{"action":"snapshot","confirm":"SNAPSHOT","topology_digest":"<GET 返回值>"}` 对全部组执行 BGSAVE 并归档。单组操作加 `"group":1`，使用 `bgsave` 与 `BGSAVE`，或 `rewrite` 与 `REWRITE`。单组维护只保存回执，不生成备份集或替代保留期内的完整集。事件为 `persistence_done`、`persistence_failed`。
- 单组只操作当前主库。确认拓扑、角色、进程、后台任务及 forkless-policy=require-fork，记录 LASTSAVE，等待节点时钟跨过上次保存秒再发 BGSAVE。成功要求计数恰好递增一次、状态正常、LASTSAVE 更新，导出后再核对进程、保存计数和 RDB 内部 ctime。目录模式必须即时映射各主库实际 dump.rdb，普通的异步外部复制可能被判 `stale_export`。ctime 不能证明文件来源，目录和 HTTP 通道都需可信。
- BGREWRITEAOF 需要已启用 AOF，核对 aof_rewrites、调度标记、完成状态和最近写入状态。取消、超时或重启不撤销已经发出的命令，不重放未知结果。遇到 `unknown` 或 `review` 先从诊断检查。外部独立调度可能造成计数冲突。普通快照按组单独保存，组间业务写入可能交错。需要共同停写窗口时使用下述独立入口。

## 协调快照

仅支持手工操作，依赖 `backup_enabled`、`backup_snapshot_enabled` 和 `backup_coordinated_enabled`。备份接口提交 `{"action":"coordinated","confirm":"PAUSE-WRITES","topology_digest":"<GET 返回值>"}`。不允许只选单组、自动调度或复用普通快照的确认文本。`backup_coordinated_max_groups` 默认为 8，范围 1–64。所有组要同时 fork，使用该上限而非普通分批并发数。`backup_coordinated_pause` 默认 3 秒，范围 1–30 秒，整数毫秒，短于维护超时。

[编排](../pkg/topom/engine_coordinated.go)要求外部先停写并排空在途请求、完整分配 1024 个 slot、拓扑稳定、所有主库可用且进程唯一。开始前检查加载、主库切换、持久化、复制动作和已有暂停。在同一组的同一条连接上先发 CLIENT PAUSE 毫秒 WRITE，再从 INFO 读回暂停类型、原因和剩余时间。所有组确认暂停后才发 BGSAVE，所有组受理后再次检查进程、暂停、复制偏移和保存计数，并复核单调时钟预算及拓扑。准备阶段限 6 秒，准备及共同暂停阶段串行化 Core 拓扑写入。无论结果如何都不发 CLIENT UNPAUSE，等待内核独立到期。超时和取消不撤销已受理的保存。磁盘写入和文件传输期间不再持有拓扑写锁，继续核验生成时间、拓扑和进程。

[协调证据](../pkg/backup/coordinated.go)保留共同窗口 `snapshot_window`、原始拓扑摘要和各组回执，包括复制水位和确认 fork 时的剩余暂停。普通备份集的清单格式不变。只有完整有效的协调集才能完成归档及上传，校验与补传沿用原始证据。隔离目标可启用 `backup_restore_require_coordinated` 明确拒绝普通集，即使关闭该开关也会复核标记为协调集的证据。恢复前还要重新检查原始可信清单、每个文件和目标空库。该证据不是数字签名，不能证明不受信来源。跨分片业务操作必须由应用先排空，禁止旁路写入、外部改角色或并行暂停管理。绝对 TTL 仍按到期时间生效，不保证不同主机的文件时间相同。

## 选择来源

仅修改 Core 侧的配置。下例从已提供的目录采集，每 24 小时执行一次，备份目录建议使用独立受控的持久卷。

```toml
backup_enabled = true
backup_directory = "/var/lib/kibikv/backups"
backup_source_directory = "/srv/rdb"
backup_interval = "24h"
backup_stale_after = "36h"
backup_retention_days = 7
backup_max_file_bytes = "64gb"
backup_max_bytes = "512gb"
backup_s3_config_file = "/etc/kibikv/backup-s3.json"
backup_allow_legacy_download = false
```

- 目录模式只读取指定目录的 `<Group ID>/dump.rdb`，如 `/srv/rdb/1/dump.rdb`。组目录和文件都不接受符号链接。请让上游通过同目录原子替换发布完整的文件。文件与组的对应关系由运维方保证，采集时的主库记录不代表目录文件一定来自该节点。
- 将 `backup_source_directory` 留空可复用已经启用的[远程导出入口](rdb_analysis_zh.md)。Core 须已配置 `rdb_analysis_remote_fetch_enabled` 和密钥。只请求拓扑内确认的主库，共享拉取并发上限和 HTTP 超时。归档使用独立文件大小上限。原始导出链路使用 HTTP，需要隔离的可信网络。
- `backup_interval` 为 0 时仅手工执行。配置非零间隔时最少 5 分钟，启动后每 15 秒检查，首次调度即运行，之后从上一次定时任务创建时计时。手工操作不重置周期。单集群最多一个操作，忙时推迟到空闲，不积压补跑。
- 归档目录按集群哈希隔离，元数据和文件权限为 0600。备份记录包含数据库内容、键和节点拓扑，请限制目录权限并使用加密卷。不要放在 Console 静态目录、上传工作区或公共共享目录中。换机须在旧实例停止后迁移本地目录。只有备份的拓扑和数据文件保存在这里，管理锁、ACL、凭据和配置需要另外保护。

## 配置 S3 兼容存储

`backup_s3_config_file` 为空时只做本地归档。开启上传时，提前创建桶，并在 Core 主机创建权限 0600、仅服务用户可读的 JSON 文件。下面均为占位值，凭据不得提交仓库。该文件在每次上传或远端校验开始时重新读取，可原子轮换。不能从浏览器设置任意目标地址或密钥。

```json
{
  "endpoint": "https://s3.example.invalid",
  "region": "us-east-1",
  "bucket": "database-backups",
  "prefix": "daily",
  "path_style": true,
  "access_key_id": "REPLACE",
  "secret_access_key": "REPLACE",
  "session_token": "",
  "ca_file": "",
  "part_size_mib": 64,
  "timeout_seconds": 3600
}
```

- 使用 AWS SDK for Go v2 和 SigV4。请使用服务端要求的 region 及无桶、路径和查询参数的 endpoint，保持时钟同步。默认使用路径式寻址，需要虚拟主机寻址时设置 `path_style=false`。临时凭据填入 `session_token`。自签环境可用 `ca_file` 指定受信任的 PEM 根证书。拒绝重定向。仅回环或私网 IP 的路径式服务可显式启用 `allow_private_http=true`，此时备份内容会明文传输。
- 按桶和前缀授予 `s3:PutObject`、`s3:GetObject`、`s3:AbortMultipartUpload`。其他兼容服务应授予对应权限。请核对加密密钥授权及桶生命周期，配置清理异常中断后遗留的分片。参考 [Multipart upload](https://docs.aws.amazon.com/AmazonS3/latest/userguide/mpuoverview.html) 和 [GetObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html)。
- 单个文件不超过分片大小时直接 PUT。超过时顺序分片，失败尝试中止当前分片上传。分片大小 5–5120 MiB，默认 64 MiB，每个对象至多 10,000 片。单对象上传和读回共享 10–86400 秒的超时，SDK 对可重试的请求最多尝试 3 次。详见 [S3 分片边界](https://docs.aws.amazon.com/AmazonS3/latest/userguide/qfacts.html)。
- 目标需要支持 [条件写入](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)。客户端发送 `If-None-Match: *` 防止覆盖。使用兼容存储时请分别确认普通 PUT 和 CompleteMultipartUpload 都支持此条件，旧版服务可能仅支持前者。上传时对文件或每片发送 Content-MD5。上传后完整 GET，按 SHA-256 和长度复核，产生额外读取流量和费用。写入回执不明确时，只有远端已存在且完整内容匹配才接受。不会把多片 ETag 当成文件校验值。
- 远端布局为 `<prefix>/<product>/<备份集 ID>/group-<组号>.rdb`。所有组的文件核验通过后才写入同目录的 `manifest.json`，并同样读回核验。清单记录组、哈希、大小、生成时间和采集拓扑。单个对象存在不代表整套文件齐全。在本地详情可查看目的地与失败组。解决权限或网络问题后点击「上传至 S3」补传。已绑定的备份集禁止更换 endpoint、桶或前缀，支持凭据更新。
- 建议正式接入前用测试桶手工归档一轮，核对对象路径、权限、读回校验、清单和恢复演练。现有自动化测试通过本地 HTTP 和 HTTPS 兼容服务验证请求、重试和损坏检测，不代表已在具体云厂商完成生产联调。

## 检查、告警与保留

1. 已有 RDB 通过完整解码、文件长度检查和 CRC64 检查后原子归档，保留 SHA-256。文件未提供 CRC 时额外提示。手工校验重读本地文件并验证哈希，已启用上传的备份集还会完整读回远端对象。「恢复前检查」列出缺组、非当前引擎格式、slot 归属异常、拓扑变更、时间未知、时间差和过期情况。生成时间来自 RDB AUX ctime，采集时间另计。即使所有时间相同也不能保证全局一致。恢复前请在隔离环境演练。
2. 当前主库信息会与采集开始的拓扑比对。若采集过程发生变更，请重新归档。进程重启时未完成任务进入待核对状态，文件和清单按实际落盘情况复核，不自动重放上传。取消操作不会撤销已经完成的写入。取消 S3 复核时保留此前核验成功的状态，取消前已查明的失败仍会记录。
3. 本地保留 1–3650 天，每 5 分钟检查文件存在性、大小与保留期。[清理逻辑](../pkg/backup/manager.go)保护最近成功的完整集、待核对记录和未成功送达的副本。若最新完整集存在 slot 错位、采集拓扑不稳定、缺 CRC、快照时间未知等问题，还会保留最近符合隔离恢复基本条件的一套。即将清理旧完整集时，在锁外比对替代集的落盘清单和所有组的 SHA-256，再核对文件身份、大小和修改时间。前台任务或关停可以打断清理。清单与内存不一致时报告 `storage` 并停止派发，保留磁盘原件供核对。此复核不替代恢复演练。目录最多登记 512 套，文件总量另受 `backup_max_bytes` 限制。建议预留额外完整集的空间和顺序读取带宽。S3 已完成的对象由桶生命周期管理，Core 不删除。
4. 在[告警中心](alerts_zh.md)配置 `backup-missing`、`backup-stale`（含未知生成时间）、`backup-unavailable` 和 `backup-failed` 模板。事件 `backup_done` 和 `backup_failed` 可用于通知。启用[任务中心](tasks_zh.md)后可查进展。

## 接口

启用分权后，仅 DBA 和管理员能从控制台访问该模块。旧式管理接口的 xauth 不能代替网络访问控制，必须隔离。未启用分权时，原始下载默认关闭，只有另有鉴权保护的隔离管理网才考虑 `backup_allow_legacy_download=true`。下载前再次校验文件，响应包含 `X-Codis-SHA256`。

| 请求 | 行为 |
| --- | --- |
| `GET /api/topom/rdb-analysis/backups/{xauth}` | 当前状态、调度、可用性、缺组和备份集摘要 |
| `GET /api/topom/rdb-analysis/backups/{xauth}/{id}` | 文件、拓扑、校验状态与恢复前检查 |
| `GET /api/topom/rdb-analysis/backups/{xauth}/{id}/{gid}` | 下载指定组的本地 RDB |
| `PUT /api/topom/rdb-analysis/backups/{xauth}` | 提交 `{"action":"collect"}`，或用 `{"action":"verify","id":"备份集 ID","revision":8}` 操作已存在的备份集，动作可选 verify、upload、cancel。提交成功表示已受理，请轮询详情确认最终状态 |

## 独立集群恢复

仅在新集群的 Core 开启 `backup_restore_enabled`。还须启用归档、主动快照，指定 `backup_restore_source_product` 和绝对路径 `backup_restore_source_directory`。信任边界是预先核准、只读挂载的归档根目录，下面保留原集群 SHA-256 子目录、原始本地清单及对应 RDB。通过 [归档读取器](../pkg/backup/restore_archive.go) 打开，拒绝符号链接文件和不完整集。S3 的上传清单仅记录不可变采集结果，不能直接替代本地任务记录。来源与目标使用不同集群名、不同主机及独立凭据，确认没有 DNS 别名或端口转发指向原节点。

- 在目标原备份接口 GET 读取 `topology_digest`。PUT `{"action":"preflight","id":"<源备份集 UUID>","topology_digest":"<目标摘要>"}`。轮询 GET 的 `restore`，预检不改变目标数据。核对最早快照、跨度、预期键数和库数。成功后 10 分钟内 PUT `{"action":"restore","id":"<本次预检 ID>","topology_digest":"<目标摘要>","confirm":"<目标集群名>"}`。执行前重验源清单、每个文件、拓扑和进程启动标识。停止使用 `{"action":"stop_restore","id":"<当前任务 ID>"}`。
- [任务管理](../pkg/backup/restore.go) 和归档互斥，复用维护超时作为整次预检或恢复的上限。窗口限制恢复启动和每组写入。执行期间串行化拓扑变更，不接入代理、复制或 Sentinel。仍要求网络隔离和禁止外部写入。检查源目标的组号、1024 个 slot、VALKEY081、SHA-256、非零 CRC64、ctime、slot 归属、DB、关键配置和所有主库的空库。拒绝未确认迁移、集群元数据、模块值和无法静态解析的内容。
- [恢复器](../pkg/topom/engine_restore.go) 使用本地 RDB 解析器返回的原始值位置构造 DUMP，保留二进制键、绝对 TTL、Hash 字段过期、PathHash 和 Stream 消费组。单键或 DUMP 上限 64 MiB，数据库数 1–1024。原生函数库每组最多 256 个、总计 8 MiB，跨组源码摘要一致且目标无库才以 FUNCTION LOAD 加载。库会执行初始化代码，须自行审查来源。
- 逐组发 RESTORE ABSTTL，跳过已过期键，不覆盖冲突键。每组 BGSAVE 后，再对各组进行 DUMP、PEXPIRETIME、DBSIZE、SLOTSCHECK 和库摘要核对。读取期间过期、内存不足或并发变更均可能令校验无法通过。只有 `state=done` 且 `operation=restore` 代表应用成功。最新状态单独保存在目标集群 `restore.state`，中断后需要复核，不能续写或自动清理目标。审计和事件只记任务与状态，不记录键、源码、载荷。

## 真机验证脚本

检查维护窗口、AOF 重写、跨组停写和恢复准入。恢复到独立的本机空集群，回读两个 DB 的键值及绝对过期时间。通过回环 S3 小对象接收器核对清单、损坏检测和再次校验。仅调整两套临时归档副本的创建时间，核对过期删除和最新完整集保护。[ENV-05 补验](validation/env05_linux_regression_zh.md#闪回与恢复)另验定时归档、S3 兼容模拟服务两段上传及跨机文件恢复。未访问真实云桶，未核对云端权限或容灾时限。

[联调用例](validation/script_coverage_zh.md)包括 `ops-persistence`、`ops-coordinated`、`ops-restore`、`ops-archive`。

## 灾备就绪度与恢复历史

[Readiness](../pkg/backup/readiness.go)在已有目录快照上计算。各组文件时效允许不同批次，早于采样时刻超过时效阈值记过期，快照超过采集或采样时刻 60 秒记未知。候选只取拓扑稳定、逐组与逐个 slot 匹配、最新任务成功且满足 `restoreCandidate` 的同一完整集。比较最旧组生成时间，取该值较新的一套，同秒用 ID 消除歧义。当前拓扑改变时应复核原备份的历史用途，候选为空不等于档案已损坏。无需为刷新页面重新读 RDB 或访问 S3。

`verified_at` 也会在归档和补传完成时出现。独立回读要求候选最后一次操作是完整 `verify`，含本地校验及该集已配置的远端对象与清单。`remote_manifest` 取当时回执。[Core 视图和监控](../pkg/topom/backups.go)只对已知状态出样。PITR 按开关、当前活动 Sentinel 和拓扑初筛，不探测远端 PID，也不自动认定符合闪回条件。etcd、应用流水与业务验收独立保留。

[恢复记录](../pkg/backup/restore.go)保留 `restore.state` 顶层任务字段，同一次原子替换写入当前来源最近 20 次实际执行摘要。预检不进入历史，运行中重启为待核对，写盘异常不能记成功。旧记录没有来源和历史时只兼容读取顶层，旧版写回会失去新增字段，切换来源不会借用原有成功记录。耗时按墙钟记录，不能代表完整 RTO。见[证据用例](../pkg/backup/readiness_test.go)、[备份指南](../site/content/docs/operations/backup.md)和[指标字典](shared/otel_metrics_zh.md)。
