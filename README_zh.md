<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/brand/logo-light.svg">
    <img alt="KibiKV" src="assets/brand/logo.png" width="350">
  </picture>
</p>

<p align="center"><strong>1024 Slots. One Logical Database.</strong></p>
<p align="center"><a href="README.md">English</a> · 简体中文 · <a href="site/README.md">用户指南</a> · <a href="doc/README.md">工程知识库</a></p>

# KibiKV

基于 Valkey 的分布式内存数据平台，提供透明分片、在线扩缩容、高可用、流量治理、可观测性与数据管理能力。

KibiKV 是基于 [Codis](https://github.com/CodisLabs/codis) 独立演进的开源项目。原项目由豌豆荚及 CodisLabs 开发。感谢 Codis 原作者和所有贡献者为本项目奠定技术基础。KibiKV 拥有独立的技术路线和发布周期，并非 CodisLabs 官方发行版本。

## 为什么选择 KibiKV

应用通过 Redis 客户端连接 Proxy。每个键由哪个分片处理，Proxy 通过本地 slot 表就能确定。容量不足时，运维人员可以新增一组服务器，审核迁移计划，在线迁移部分 slot，客户端继续使用原有入口。遇到慢请求，可以从同一个控制台检查路由、追踪延迟并调整流量策略。

**KibiKV** 的名称由 **Kibi** 和 **KV** 组成。Kibi 是二进制计量前缀，代表 2¹⁰，即 1024，呼应从 Codis 继承的经典 1024 个 slot 分片架构。KV 代表 Key-Value，体现项目作为分布式键值数据基础设施的定位。

## 一条请求如何找到数据

![带标签的键落在第 136 号 slot，Proxy 通过本地 slot 表找到 Group 1](doc/pictures/architecture.png)

收到 `GET cart:{42}` 时，Proxy 计算 `CRC32("42") % 1024`，得到第 136 号 slot。同样使用 `{42}` 的 `orders:{42}` 会在按标签迁移时一起移动。图中的分组只是示例，实际 slot 表由 Core 下发。外部 etcd 3.7.x 保存拓扑、配置和集群锁，业务数据保存在各个 Server 组中。

| 组件 | 职责 |
| --- | --- |
| `kibikv-server` | 基于定制 Valkey 9.2.2 存储数据，支持 slot 迁移、复制和持久化 |
| `kibikv-proxy` | 提供 Redis 协议入口，按 slot 路由请求并执行流量策略 |
| `kibikv-core` | 管理拓扑、在线扩缩容、配置和运维任务 |
| `kibikv-admin` | 通过命令行管理集群、检查元数据和恢复拓扑锁 |
| `kibikv-ha` | 检查健康状态，向 Core 发起带保护条件的副本提升请求 |
| `kibikv-console` | 提供 KibiKV Console 和管理 API 网关 |
| `kibikv-shake` | 使用内嵌 RedisShake 内核，每个数据迁移任务独立运行 |
| `kibikv-bench` | [独立压测工具](tools/kibikv-bench/README.md)，可核对负载的 slot 覆盖率 |

## 核心能力

- **在线扩缩容**时，可先审核[均衡计划](doc/smart_balance_zh.md)，再分批 slot 迁移并观察复制健康。启用**高可用**前需部署副本并配置故障转移策略。
- 通过**安全与流量治理**功能管理 [ACL](doc/kibikv_acl_zh.md)、集群角色与 TLS。按来源、账号、命令、键、slot 或组配置[多维限流](doc/proxy_qps_rate_limit_zh.md)，独立调整[读写路由](doc/read_routing_zh.md)、[热键缓存](doc/proxy_hot_key_cache_zh.md)与[命令镜像](doc/proxy_mirror_zh.md)。
- 通过[**在线诊断**](doc/online_diagnostics_zh.md)检查延迟、热点和客户端会话。对比[历史监控](doc/history_monitoring_zh.md)，处理[告警](doc/alerts_zh.md)，追踪[任务](doc/tasks_zh.md)与审计事件。
- **数据管理**覆盖[跨集群迁移与逐键校验](doc/data_migration_zh.md)、[RDB 分析](doc/rdb_analysis_zh.md)、[已有 RDB 归档](doc/backup_zh.md)。备份可以存到本地或上传至 S3 兼容存储并读回校验。[PITR 数据恢复](doc/pitr_flashback_zh.md)基于单个实例带时间戳的 AOF。多组归档不保证全局同一时刻的一致性。

## 快速预览控制台

![KibiKV Console 在内置 Mock 环境对比两个 Proxy 的历史趋势](doc/pictures/console-overview.png)

截图取自内置 **Mock**，图中数据仅用于演示界面。另见[登录页](doc/pictures/console-login.png)、[slot 分配](doc/pictures/console-slots.png)、[Proxy 实例](doc/pictures/console-proxies.png)和[窄屏导航](doc/pictures/console-mobile.png)。

在仓库根目录用空 Core 清单启动本地预览。这一步只需要 Go 构建环境与 Make。

```sh
make kibikv-console
demo_dir=$(mktemp -d)
printf '[]\n' > "$demo_dir/cores.json"
./bin/kibikv-console --listen=127.0.0.1:18080 --core-list="$demo_dir/cores.json"
```

打开[本地预览](http://127.0.0.1:18080/?mock=1#/kibikv-demo/overview)。刷新页面会重置 Mock 数据。按 Ctrl+C 结束预览。

## 构建与运行

建议在干净的检出目录构建。[根模块](go.mod)声明 Go 1.26.1，工具链为 1.27.5。完整构建还需 Make、C/C++17、autotools 和 Python 3，详见[构建与发布](doc/build_and_release_zh.md)。构建会刷新 `config/` 下的默认文件，线上配置应独立保存。

```sh
go version
make
./bin/kibikv-server --version
./bin/kibikv-proxy --version
./bin/kibikv-core --help
```

八个组件、Valkey 工具、控制台资源和许可文件都在 `bin/` 下。etcd 3.7.x 需要单独安装。将 `etcd` 放在 PATH 中后，可运行下面的检查。脚本启动隔离的本地进程，演练同步和半异步 slot 迁移，完成后关闭这些进程。

```sh
python3 scripts/valkey9_local_validation.py --etcd-bin "$(command -v etcd)"
```

需要保留运行中的集群时，请按[双组建群教程](site/content/docs/quick-start/cluster.md)启动独立 etcd 和各服务、接入控制台、分配 slot 并验证读写。请隔离管理入口，对外提供服务前先配置[身份认证](doc/console_roles_zh.md)与 [TLS](doc/tls_zh.md)。

## 客户端与协议边界

默认使用 RESP2。请按[命令兼容清单](doc/unsupported_cmds.md)核对多键操作、脚本和管理命令。[RESP3 协商、阻塞命令、Pub/Sub 和事务](doc/proxy_stateful_zh.md)需要显式启用，并受路由条件限制。部分 Cluster 发现命令可帮助兼容客户端找到 Proxy。KibiKV 不实现完整 Redis Cluster 协议、集群总线或 `MOVED` / `ASK` 路由。

## 组件改名与迁移

集群管控进程改为 `kibikv-core`，管理界面和 API 网关改为 `kibikv-console`。新部署使用 `config/core.toml`、`--core` 和 `--core-list`。发行包保留 `kibikv-dashboard` 和 `kibikv-fe` 兼容链接。升级时请成套替换 Console 程序和 `assets/`。

同代升级时，保留原 `product_name`、etcd 地址、`/codis3/{product}/` 元数据、凭据、数据文件和工作目录。构建产物为旧 `codis-*` 命令提供兼容链接。新示例显式设置 `kibikv-demo`，原配置省略集群名时仍沿用 `codis-demo`。

Go 引用已切换到 `github.com/realli07kkk/kibikv`。切换前阅读[升级与回滚清单](doc/kibikv_rename_migration_zh.md)。旧 ZooKeeper、Consul、filesystem 和 Jodis 部署需单独评估[协调器版本迁移](doc/etcd_3_7_release_notes_zh.md)。

## 文档与项目历史

**[用户指南](site/README.md)** 按当前版本的实际任务组织，提供[控制台体验](site/content/docs/quick-start/console.md)、[客户端读写](site/content/docs/development/_index.md)、[集群运维](site/content/docs/operations/_index.md)、[迁移与切换](site/content/docs/migration/cutover.md)和[常见问题](site/content/docs/faq/_index.md)。在 `site/` 运行 `hugo server` 可查看完整页面、搜索和 Agent 输出。

**[工程知识库](doc/README.md)** 保留[工程教程](doc/tutorial_zh.md)、[工程 FAQ](doc/FAQ_zh.md)、[架构总览](doc/architecture_zh.md)、[能力边界](doc/capability_boundaries_zh.md)和 [Linux 真机记录](doc/validation/README.md)。

Codis 奠定了代理与 1024 个 slot 透明分片的基础。本分支的存储引擎从早期 Redis 演进到定制 Valkey，协调服务统一到 etcd 3.7。代理增加了按策略路由和诊断能力，管理控制台整合了集群运维、监控、迁移、备份与恢复。[作者与贡献者记录](AUTHORS.md)及 Git 历史保留了原项目作者和后续贡献者的工作。历史测试数据只对应记录中的版本。

## 参与贡献

请在本分支所属仓库提交问题，附版本、部署拓扑和最小复现步骤，并移除凭据和业务数据。提交代码时请附针对性回归用例，说明兼容性影响。用户可见的变更应在同一次变更中检查两套文档，更新受影响的工程说明、用户步骤和共享来源，按[维护机制](doc/README.md#两套文档的维护机制)更新索引并验证。

```sh
make gotest
go vet ./...
make -C tools/kibikv-bench test vet
```

## 许可证

KibiKV 自有代码沿用 [MIT](LICENSE)，保留 [CodisLabs](MIT-LICENSE.txt) 和[豌豆荚](wandoujia_license.txt)的原始许可及版权声明。内嵌组件各自适用独立条款。再分发时请保留[第三方声明](THIRD_PARTY_NOTICES.md)以及 `licenses/` 和 `assets/node_modules/` 内的许可文件。
