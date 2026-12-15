# 本地审计日志

「安全与限流 → 审计日志」按节点查询审计状态、管理操作和业务请求。默认关闭。Dashboard 和各 Proxy 独立启用、独立写文件。Dashboard 未开启本地写入时也可以汇总已开启的 Proxy。

## 启用和回退

各进程的 TOML 顶层可以增加以下配置，重启相应进程生效。

```toml
audit_enabled = true
audit_directory = "data/audit"
audit_file_bytes = "4mb"
audit_keep_files = 8
audit_days = 7
audit_queue = 4096
```

Proxy 还支持以下常驻规则。启用审计时默认记录写和可能写的命令。账号和 Key 前缀为可选交集。若只需要管理操作与临时采集，将 audit_writes 设为 false。

```toml
audit_writes = true
audit_write_user = ""
audit_write_prefix = ""
```

- 单文件 1–16 MiB，最多保留 1–64 个，轮转时需留一个新文件的额外空间。保留 1–365 天，按整个文件最后修改时间在启动、轮转和每小时检查，查询同时过滤过期记录。队列 64–65536 条。产品和组件地址决定目录，地址变化后旧目录需单独归档。关闭后不写入也不查询原文件，不自动删除。
- 使用专用、可信、仅服务账号可读写的目录，避免多个进程共写。新建目录 0700、文件 0600，按行写 JSON，轮转和正常关闭同步磁盘。客户端 IP、用户名、键指纹、节点和操作摘要属于敏感运维信息，目录、下载文件与管理网络均需保护。
- 请求路径仅计算摘要和非阻塞入队，不等待磁盘。单进程业务在途上限 4096 条，单会话待写回上限 1024 条。断开、队列满、过载、进程异常退出或文件系统故障可能丢记录。dropped 累计可检测到的丢弃，failures 计入存储异常，gap 是健康写入恢复时附带的缺口数量。未写完的缓冲、崩溃或曾经关闭的采集无法精确计数。不得作为绝对完整的合规证据。
- [告警中心](alerts_zh.md) 可按 Proxy 创建 audit-storage、audit-drops 和 audit-queue 模板，也可把 scope 改成 cluster 监控 Dashboard 本地审计。速率需要连续两次有效采集。历史监控支持 audit_storage_error、audit_dropped_total、audit_dropped_per_second、audit_failures_per_second 和 audit_queue_percent。

## 记录内容

管理操作覆盖 Dashboard 和 Proxy 的非 GET、非 HEAD 管理请求。Dashboard 拒绝控制台签名或授权时，所有方法均记为 `console_auth`、身份 `unauthenticated` 和状态码 403，不记录请求路径及自报身份。取已注册路由模板的固定部分、共享调用身份或服务端认证的账号、直连地址、产品、节点、耗时、HTTP 结果和操作前后状态摘要。摘要包括可用的拓扑、ACL、治理版本、QPS 等，不记录请求体、动态路径参数或完整配置。并发变更可能一起反映到摘要里。异步操作记录的是接口结果，关机只记受理，任务执行结果需查任务状态。共享 xauth 不能识别个人。

业务请求记录认证后的逻辑命令和最终回复类型、受控错误码、直连 IP、用户名、DB、会话、首个匹配键的指纹和槽、声明键数、准入检查到写回的耗时。无 ACL 时按 default 匹配，显示 (shared)。AUTH、QUIT 和 ACL 不进入业务审计，未知命令用固定标签。密码、值、脚本正文、原始错误和键名不写入文件。指纹按进程随机加盐，无法跨重启或跨节点关联。同一请求即使匹配常驻和临时规则也只记一次，多键拆分按原请求记一次。

## 管理接口

- `GET /api/topom/audit/{xauth}` 汇总本地和当前注册的 Proxy。可选 token 指定某台 Proxy 或 dashboard。单机路径为 `/api/proxy/audit/{xauth}`。绝对时间 from、to 为 Unix 毫秒，可选 kind 为 admin 或 request。user、ip、db、operation、key_id 和 outcome 精确过滤，operation 忽略大小写。limit 1–256，默认 100。按写入标识倒序，时钟偏差影响跨节点先后顺序。返回 next 时作为下一次 before 原样传递，保持相同条件。单次扫描有预算，允许空页带 next。
- `format=jsonl` 导出当前页，翻页和完整性标志见 X-Codis-Audit-Next、X-Codis-Audit-Incomplete 响应头。控制台直接导出当前可见页。查询冲突、损坏、缺失节点等情况会提示 incomplete。未启用的节点标记 disabled。旧节点可能未响应，需核对来源清单。
- 同路径 PUT `{"operation":"start","seconds":60,"match":{}}` 在已启用的 Proxy 临时追加全量业务审计，可给 token 灰度，10–3600 秒自动过期。match 使用[条件追踪](online_diagnostics_zh.md)的筛选语法，可限定账号、命令、IP、键或槽等。临时条件只在内存使用，下一次启动会覆盖同节点的临时条件。PUT `{"operation":"stop"}` 提前停止临时审计，常驻规则不变。先在单节点测试对吞吐和存储的影响。

## 真机验证脚本

在启用账号和分权的临时产品核对 FE 登录、未签名请求、管理员调限前后摘要及 Proxy 写审计。按 DB 和操作筛选 JSONL，检查指纹、来源完整性及明文脱敏。异步入队后轮询实际记录。

```bash
python3 scripts/validation/operations/run_operations.py --only ops-audit
```

按[独立运维验证](../scripts/validation/README.md#独立运维验证)准备本地 etcd 和构建产物，脚本自建并回收隔离环境。Linux 复验状态见[验证索引](validation/README.md)。
