# KibiKV 用户文档站

这里是当前版本的中文用户指南，供应用开发者、DBA、运维人员和外部 Agent 使用。可以直接阅读下列源稿。完整的站内链接、共享参考表、配置默认值和图片由 Hugo 构建时解析。

## 从任务开始

| 栏目 | 推荐入口 |
| --- | --- |
| 集群介绍 | [KibiKV 是什么](content/docs/introduction/_index.md) · [与 Redis、Redis Cluster 和 Codis 的区别](content/docs/introduction/compare.md) |
| 快速开始 | [选择体验方式](content/docs/quick-start/_index.md) · [预览控制台](content/docs/quick-start/console.md) · [本地搭建双组集群](content/docs/quick-start/cluster.md) |
| 安装部署 | [安装部署](content/docs/deployment/_index.md) · [选择参考拓扑与集群核对](content/docs/deployment/plans.md) · [部署前离线检查](content/docs/deployment/preflight.md) · [Console 集群发现与管理入口](content/docs/deployment/discovery.md) · [同代升级与回退](content/docs/deployment/upgrade.md) |
| 应用开发 | [连接 Proxy、读写与多键操作](content/docs/development/_index.md) |
| 控制台 | [定位业务地址与 slot 归属](content/docs/console/_index.md) · [操作计划与结果核对单](content/docs/console/records.md) · [运维助手排查](content/docs/reference/agent.md) |
| 集群运维 | [集群运维](content/docs/operations/_index.md) · [共享 Core、在线添加集群、在线 slot 迁移、值班核对与任务接管](content/docs/operations/managed-core.md) · [ACL 用户与 DB 绑定](content/docs/operations/acl.md) · [Proxy QPS 限流](content/docs/operations/proxy-qps.md) · [多维限流与带宽控制](content/docs/operations/rate-limit.md) · [治理策略与回滚](content/docs/operations/policies.md) |
| 准入与保护 | [IP 访问控制与地址组](content/docs/operations/ip-access.md) · [IP 连接保护与建连限速](content/docs/operations/connection-limit.md) · [高危命令管控](content/docs/operations/command-control.md) · [AUTH 防暴破与解锁](content/docs/operations/auth-guard.md) |
| 读路由与缓存 | [智能读写分离](content/docs/operations/read-routing.md) · [限时热键缓存](content/docs/operations/hot-key-cache.md) · [自动热点缓存](content/docs/operations/auto-cache.md) · [命令镜像](content/docs/operations/mirror.md) |
| Proxy 与接入 | [Proxy 上线与下线](content/docs/operations/proxies.md) · [Proxy 注册与客户端发现](content/docs/operations/discovery.md) · [连接配额、Pipeline 与客户端缓存](content/docs/operations/proxy-tuning.md) |
| 存储与高可用 | [Group 与复制同步](content/docs/operations/groups.md) · [Server 兼容性、准入与持久化](content/docs/operations/server.md) · [Sentinel、计划切换与故障提升](content/docs/operations/ha.md) · [恢复目标与演练复盘](content/docs/operations/resilience.md) · [全局扫描与内存排查](content/docs/operations/inspection.md) |
| slot 迁移与容量 | [slot 迁移与 Action 队列](content/docs/operations/slots.md) · [容量预测与评估](content/docs/operations/capacity.md) · [智能均衡](content/docs/operations/balance.md) · [slot 迁移调速与暂停](content/docs/operations/migration-pace.md) · [扩缩容与 Rebalance](content/docs/operations/scale.md) · [压测与容量基线](content/docs/operations/benchmark.md) |
| 配置与任务 | [参数、模板与回滚](content/docs/operations/parameters.md) · [任务中心与定时调度](content/docs/operations/tasks.md) · [Proxy 滚动升级](content/docs/operations/rollout.md) · [管理命令速查](content/docs/operations/admin.md) |
| 数据保护 | [RDB 分析与历史对比](content/docs/operations/rdb.md) · [备份归档、协调快照与恢复演练](content/docs/operations/backup.md) · [S3 异地备份与校验](content/docs/operations/s3.md) · [PITR 数据闪回](content/docs/operations/pitr.md) · [etcd 元数据与锁恢复](content/docs/operations/metadata.md) · [接管后待核对事项](content/docs/operations/recovery.md) |
| 安全管理 | [安全管理](content/docs/security/_index.md) · [入口 TLS、双向认证与证书轮换](content/docs/security/tls.md) · [管理与业务审计日志](content/docs/security/audit.md) |
| 监控与诊断 | [监控与诊断](content/docs/monitoring/_index.md) · [健康诊断报告与日常巡检](content/docs/monitoring/health.md) · [请求延迟与慢请求采样](content/docs/monitoring/latency.md) · [热点与流量分析](content/docs/monitoring/traffic.md) · [条件追踪与错误码](content/docs/monitoring/trace.md) |
| 会话、日志与通知 | [客户端会话与连接终止](content/docs/monitoring/sessions.md) · [Server 慢日志与大请求](content/docs/monitoring/server-logs.md) · [历史趋势、快照与指标导出](content/docs/monitoring/history.md) · [Grafana 看板图解](content/docs/monitoring/grafana.md) · [独立探测与外部告警](content/docs/monitoring/availability.md) · [OpenTelemetry 指标字典](content/docs/monitoring/metrics.md) · [告警规则、静默与通知](content/docs/monitoring/alerts.md) |
| 数据迁移 | [迁移前检查](content/docs/migration/_index.md) · [选择模式](content/docs/migration/modes.md) · [单机](content/docs/migration/standalone.md) · [Redis Cluster](content/docs/migration/redis-cluster.md) · [KibiKV](content/docs/migration/kibikv.md) · [RDB 快照](content/docs/migration/rdb.md) · [限速与断流处理](content/docs/migration/tuning.md) · [逐键校验](content/docs/migration/verify.md) · [停写与切换](content/docs/migration/cutover.md) · [排错](content/docs/migration/troubleshooting.md) · [API](content/docs/migration/api.md) |
| 技术参考 | [参考入口](content/docs/reference/_index.md) · [命令兼容性](content/docs/reference/commands.md) · [常用配置](content/docs/reference/defaults.md) |
| 故障排查 | [按影响定位](content/docs/troubleshooting/_index.md) · [监控链路](content/docs/monitoring/coverage.md) · [版本与变更](content/docs/reference/versions.md) |
| 业务故障 | [连接和拒绝](content/docs/troubleshooting/access.md) · [slot 与路由](content/docs/troubleshooting/routing.md) · [延迟](content/docs/troubleshooting/latency.md) · [容量和热点](content/docs/troubleshooting/capacity.md) · [复制](content/docs/troubleshooting/replication.md) |
| 运维故障 | [主库切换](content/docs/troubleshooting/failover.md) · [管理锁与任务](content/docs/troubleshooting/control.md) · [备份](content/docs/troubleshooting/backup.md) · [迁移](content/docs/troubleshooting/migration.md) · [监控与通知](content/docs/troubleshooting/monitoring.md) |
| 常见问题 | [按症状排查](content/docs/faq/_index.md) |

## 本地预览

在完整仓库中构建，保留同级的 `doc/`、`config/` 和品牌资源。站点使用独立 [Go 模块](go.mod)，锁定 [OINK](https://github.com/pgsty/oink) v1.9.1。本地验证使用 Go 1.27.4 和 Hugo 0.171.0。初次构建需要访问模块代理或预先准备好 Hugo 的模块缓存。无需 Node.js，也无需编译 KibiKV。

在仓库根目录执行下列命令，打开 [http://localhost:1313/](http://localhost:1313/)。按 `/` 搜索，`Ctrl+C` 停止。

```sh
cd site
hugo server --disableFastRender
```

## 发布前检查

页面名称、状态、告警和操作提示遵循[术语规范](../doc/terminology_zh.md)。发布前检查同时核对用户稿件、现行工程文档、项目 README、Go 注释、Console 和告警源文件。历史设计稿、历史验证记录及第三方目录保留原样。Go 注释检查跳过字符串和字符字面量，诊断消息仍按原范围单独核对。调整规则后运行 `python3 -B -m unittest discover -s site`。

回到仓库根目录运行。脚本在临时目录构建带 URL 前缀的生产站，核对本页目录、站内页面和资源路径、中文搜索、Agent 导航与全文、共享内容及发布范围。它还会比对两张运维表的任务名，检查 Proxy 的 `*_enabled` 开关能否在默认值页之外查到，以及共享命令表里的开关是否有配置来源和公开默认值。

示例检查覆盖用户指南、[工程索引](../doc/README.md)「历史背景」之前链接的顶层专题、Linux 验证 SOP，以及仓库、站点、压测和验证脚本的 README。历史设计与验证报告按原版本保留。工程材料仅供本地检查，不进入发布目录。

脚本用 Bash 的 `-n` 选项解析 `sh` 和 `bash` 代码块，用 Python 3 标准库解析 JSON。Python 3.11 及以上还检查 TOML，旧版会提示跳过。示例命令不会执行。外部链接、页内锚点、实际返回、交互和内容脱敏仍需按改动验证。

```sh
python3 site/check.py
```

| 相对站点根目录的路径 | 读者能得到什么 |
| --- | --- |
| `llms.txt` | 首页、各页摘要、机器导航与全文入口 |
| `navigation.json` | 含页面 URL 和 Markdown 地址的层级导航 |
| `index.md`、`docs/quick-start/cluster/index.md` 等 | 单页 Markdown，包含展开后的正文 |
| `docs/llms-full.txt` | 整个用户指南，按导航顺序附每页来源 |
| `offline-search-index.zh.*.json` | 浏览器本地全文搜索索引，文件名含内容摘要 |

正式构建时将 `SITE_BASE_URL` 设为实际对外 URL，包含部署子路径并以斜杠结尾。从仓库根目录运行下列命令。使用新的空目录避免残留已撤下的页面和索引，只发布该目录的内容。不要使用本地预览地址发布。

```sh
cd site
output=$(mktemp -d)
hugo --environment production --minify --panicOnWarning --printPathWarnings \
  --baseURL "${SITE_BASE_URL:?请设置正式站点地址}" --destination "$output" && echo "$output"
```

## 如何改文档

先读[两套文档的维护机制](../doc/README.md#两套文档的维护机制)。这里的 README 属于仓库入口，不会发布到站点。

- **页面与导航**。在 [content/docs](content/docs/) 的对应栏目新增 Markdown。栏目用 `_index.md`，页面用有含义的英文文件名。填写 `title`、`description`、同级唯一的 `weight` 并写正文。OINK 据此生成栏目目录、侧栏和前后页。增删或移动页面时同步本页入口和站内链接，检查 [hugo.yaml](hugo.yaml) 的顶栏菜单。仅[指南根页](content/docs/_index.md)声明 `LLMSFULL`。
- **运维覆盖**。按照[运维功能清单](../doc/operations_coverage_zh.md)核对控制台菜单与命令行。集群运维、安全管理和监控与诊断的栏目页手工组织任务入口，每个子页都要从所属栏目正文直接可达。跨栏目复用同一操作页。新增入口后运行 `python3 site/check.py`，再从站内搜索核对功能名称和报错。
- **首页**。[content/_index.md](content/_index.md) 提供摘要和 Markdown 入口，[data/home.yaml](data/home.yaml) 提供 OINK 首页区块与按钮。调整推荐路径时一起检查。
- **共享表格**。只把经过审阅、可单独阅读的片段放在 [doc/shared](../doc/shared/)。在工程文档与索引中链接原文件，在 [hugo.yaml](hugo.yaml) 把单个文件挂到 `assets/shared/`，用户页用 `{{< include file="shared/proxy_commands_zh.md" >}}`。共享片段避免依赖仓库相对链接、脚注或图片，相关链接放在各自的外层文档。
- **指标字典**。功能变更时按[指标检查清单](../doc/opentelemetry_zh.md#变更时的指标检查)核对已有解释和新增指标需求。[共享字典](../doc/shared/otel_metrics_zh.md)同时供用户页和 Grafana 模板使用。修改后在根目录运行 `python3 -B deploy/observability/dashboards.py`，核对受影响的专题入口、图解和排障说明。
- **配置**。以对应组件生成的 `config/proxy.toml`、`config/core.toml` 为输入。通过 [defaults.html](layouts/_shortcodes/defaults.html) 单独列举可公开的布尔、整数和带完整格式校验的时长、字节数与模式值，用 `{{% defaults "proxy" %}}` 展开。构建前确认输入是仓库示例，不使用生产配置。不要直接发布 TOML 或在正文重复维护默认值表。
- **链接与图片**。正文链接到站内页面，如 `[快速开始](/docs/quick-start/)`。只将指定截图挂载到 `assets/images/`，用 `![示例]({{% image-url "console-overview.png" %}})`，让网页和 Markdown 都能随部署前缀解析。图标由[品牌生成脚本](../assets/brand/README.md)同步。新页面不要引用工作区绝对路径或工程相对路径。
- **Grafana 截图**。每个 [`kibikv-*.json` 模板](../deploy/observability/dashboards/)在[看板图解](content/docs/monitoring/grafana.md)中配一张 `grafana-*.png` 主图。使用演示数据，按照[截图维护说明](../doc/opentelemetry_zh.md#指标字典与-grafana)更新。站点检查会核对 HTML 和 Markdown 是否都包含各模板的主图。
- **发布范围**。只接收面向用户的正文。保留设计、历史、内部路径、日志与真机证据在工程库中。不要将整个工程目录挂载为 `content` 或 `static`，也不要用 `search_exclude` 代替发布控制。更新主题时只改站点模块的版本与校验文件，复查上表所有输出。

## 分版本查阅

`params.version` 默认 `next`。每个版本使用该次源码自带的用户文档、配置和共享文件，在不同的站点根地址独立构建。用 `HUGO_PARAMS_VERSION` 设置手册标识，如 `next` 或对应修订。用 Hugo 的 `--baseURL` 区分根路径。不要把当前开发文档标成旧版本。预留 `latest` 给已核对的稳定版。

有实际存在的归档后，可在额外的 Hugo 配置中设置 `params.versions`，用 `name`、`version` 和 `url` 列出可选手册。站点使用 OINK 的版本菜单，默认回到对应版本首页，避免旧版没有同名页面。Core 的 `docs_base_url` 填版本站点根地址。`pkg/alert/guides.json` 单文件挂载，用户侧仅渲染范围、事件、处置主题和首项检查。控制台帮助中的文档路径由 `site/check.py` 校验。其 `check_editions` 在临时目录下用同一域名的两个版本路径构建手册，核对菜单中的当前版本与切换地址，测试配置不会进入用户站点。

六份参考拓扑从 `deploy/plans/` 逐文件挂载，由 [plan.html](layouts/_shortcodes/plan.html) 只展示选定清单。更新清单同时运行 Admin 模板测试。八个常用功能页开头维护适合场景、前提、代价、验证和停止五项。控制台演练从 Mock 场景表与[快速体验](content/docs/quick-start/console.md)交叉核对。
