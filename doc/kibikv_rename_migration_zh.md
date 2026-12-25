# KibiKV 组件改名和同代升级

KibiKV 从豌豆荚及 CodisLabs 的 [Codis](https://github.com/CodisLabs/codis) 独立演进。本次沿用同一份 Git 历史、MIT 许可与[作者记录](../AUTHORS.md)。新名称用于发行、命令、源码和文档。**已有集群保留原来的 `product_name`、etcd 地址与数据目录。**

本说明覆盖两次改名。首次品牌切换的基线为 `101a8ffc`，Core 和 Console 更名的基线为 `7d730c00`。以下流程适用于同代的 etcd 3.7、定制 Valkey 9.2.2 部署。先确认实际运行版本。使用 ZooKeeper、Consul、filesystem、Jodis 或早期 Redis 引擎的系统请先阅读 [etcd 版本分界](etcd_3_7_release_notes_zh.md)和[引擎变更](valkey9_release_notes_zh.md)。这些系统需要单独评估新建集群和[业务数据迁移](data_migration_zh.md)，不能靠改文件名完成跨代升级。

## 集群字段兼容

[同层别名校验](../internal/compat/aliases.go)先记录是否显式提供。Core、Proxy 读取 `cluster_name` 和 `cluster_auth`，分别对应 `product_name` 和 `product_auth`。Core 恢复源可用 `backup_restore_source_cluster` 代替 `backup_restore_source_product`。同层同值只输出字段名提示，不同值拒绝，包括显式空值。CLI 单机覆盖仍后于文件校验。`--clusters` 拒绝全局名称和凭据覆盖。

[CLI 兼容入口](../cmd/internal/cli/cluster.go)接受 `--cluster-name`、`--cluster-auth` 以及原有下划线拼写。Admin 的 `--cluster` 也可在元数据和离线检查中替代 `--product`。新建[拓扑清单](cluster_plans_zh.md)可以用 schema 2。先升级所有读端，再改自动化输入。混合版本保留原模板、协议、故障监控名称、授权身份、目录和指标标签。回退前还原旧拼写。新代码可用 `ValidateClusterName` 与 `ClusterDir`，旧符号继续转发到同一实现。

## Core 和 Console 更名

[Core](../cmd/core/main.go) 默认管理一个集群，可用[共享控制面](managed_core_zh.md)集中管理多个集群的拓扑与运维任务，继续使用 `pkg/topom` 和 `/api/topom/`。一个 [Console](../cmd/console/main.go) 可通过静态清单或 etcd 发现多套 Core。更名不改变组件分工、默认端口或锁的作用范围。

| 旧入口 | 当前入口 | 兼容范围 |
| --- | --- | --- |
| `kibikv-dashboard`、`kibikv-fe` | `kibikv-core`、`kibikv-console` | 原 Make 目标和命令继续生效，`--version` 显示当前组件名。源码编译入口改为 `./cmd/core` 和 `./cmd/console` |
| `config/dashboard.toml` | `config/core.toml` | 旧示例路径为相对链接。自有配置可继续通过 `--config` 指定原路径，构建时勿覆盖生产配置 |
| `--dashboard`、`--dashboard-config`、`--dashboard-list` | `--core`、`--core-config`、`--core-list` | Admin、HA、Proxy 和 Console 按各自支持的参数接受旧名。同一选项不能同时使用两种拼法 |
| `dashboard`、`fe` | `core`、`console` | 部署清单和验证集群清单可读取旧字段。静态发现由 Admin 输出 `name` 和 `core`，旧参数 `--dashboard-list` 仍输出 `name` 和 `dashboard`。Console 接受两代清单，拒绝冲突地址 |
| `kibikv_dashboard_<端口>.service` | `kibikv_core_<端口>.service` | systemd 启用时提供旧 KibiKV 与 Codis 别名。预发和生产模板需同时准备 `core.env` 和 `core.protected.toml` |
| `kibikv-dashboard-servers`、`kibikv-fe-servers` | `kibikv-core-servers`、`kibikv-console-servers` | 原主机组和角色名仍生效。新变量 `core_addr` 和 `kibikv_core_*` 可回退到 `dashboard_addr` 和 `kibikv_dashboard_*` |

升级时保留旧配置和账号目录。先确认旧进程停止、旧服务不会自动拉起，再启动新服务。旧名称的 PID 文件仍由管理脚本检查。Console 与同版 `assets/` 一起更新，浏览器刷新后核对集群列表。回退到旧二进制前恢复旧启动参数、变量名和静态清单。

对外协议和持久化数据继续保留 `dashboard` 相关标识，包括参数组的 `component`、审计来源、`dashboard_https`、`broadcast_dashboard` 和接管状态查询结果。Console 账号及审计沿用 `codis-fe` 存储标识。OTel 新服务名为 `kibikv-core`、`kibikv-console`，已有指标名保持不变，详见[观测说明](opentelemetry_zh.md)。

## 安装内容对照

| 旧入口 | 新入口 | 升级检查 |
| --- | --- | --- |
| `codis-server` | `kibikv-server` | 引擎仍报告 Valkey 9.2.2，保留原配置、工作目录和持久化文件 |
| `codis-proxy` | `kibikv-proxy` | 保留业务端口、管理地址、认证及路由开关 |
| `codis-dashboard` | `kibikv-core` | 原集群只运行一个持锁实例，沿用所有任务与归档目录 |
| `codis-admin` | `kibikv-admin` | 检查脚本路径和管理签名子密钥 |
| `codis-ha` | `kibikv-ha` | 保留 HA 模式、集群和访问凭据 |
| `codis-fe` | `kibikv-console` | 可执行文件、同级 `assets/` 和私有账号目录分别核对 |
| `codis-shake` | `kibikv-shake` | 与 Core 一起安装，核对 `data_migration_shake_bin` |
| `codis-bench` | `kibikv-bench` | 独立模块路径和压测脚本改用新名称 |

根 Go Module 从 `github.com/CodisLabs/codis` 切换到 `github.com/realli07kkk/kibikv`。下游 Go 项目需要同步更新自有包的 import、构建参数和版本注入路径。不要把上游 Codis 与 KibiKV 的同名 Go 类型混用。独立模块为 `github.com/realli07kkk/kibikv/tools/kibikv-bench`，构建入口为 `make -C tools/kibikv-bench build`。第三方模块保持原身份。远端改名和版本发布独立于本地构建，使用远端依赖前请核实仓库与版本确实可用。

- [完整构建](build_and_release_zh.md)默认生成上述新命令。原 Codis 构建目标仍可用。构建目录中的旧命令是同目录相对链接，打包和复制时需保留链接及其目标。`valkey-cli`、`valkey-sentinel`、`valkey-benchmark`、`valkey-check-aof`、`valkey-check-rdb` 保持原名。
- Core 优先使用配置指定的 Shake 路径，默认 `bin/kibikv-shake`。仅当标准文件名不存在时尝试同目录的另一名称。自定义路径、失效符号链接和无执行权的文件不会触发替换。服务的工作目录可能不同，建议设置绝对路径。
- `admin/kibikv-*-admin.sh` 提供旧入口链接。旧进程的 PID 文件、日志轮转和采集规则需要逐项核对。新日志文件以 `kibikv-` 开头。请先用原有的管理方式停止旧进程。
- [systemd 模板](../deploy/templates/)的新安装目录默认为 `/opt/kibikv`，实例目录使用 `<地址>_<端口>`。`kibikv_core_<端口>.service` 与 `kibikv_proxy_<端口>.service` 在启用时提供原 `codis_*.service` 别名。旧服务文件仍存在时，应先备份并检查名称、用户、权限、路径和自动重启策略。保留原单元并使用兼容命令，或停用旧单元后切换到新单元，避免两个管理器重复拉起同一实例。切换单元后重新加载 systemd 并核对实际的 ExecStart。
- [Ansible](../ansible/) 支持旧 `codis-*` 主机组和角色名。新部署使用 `kibikv-*`。原 `codis_dir`、`codis_install_dir`、`codis_server_workdir`、`codis_server_port` 可作为对应新变量的回退值。旧主机组继续沿用旧用户、路径和集群默认值。变更主机组前显式固定这些变量。角色只为缺失的旧入口建立链接，已有旧二进制和自定义链接请自行核对版本。角色会写配置和重启服务，升级时先在副本上渲染并审阅。
- Ansible 和 systemd 示例继续默认使用开发档。选择[预发或生产档](build_and_release_zh.md#部署前离线检查)时先在旧进程运行期间检查候选配置。保留原集群名、密钥和 etcd 命名空间，沿用旧示例名时用 `--product` 明确核对。为新旧版本分别保留匹配的管理工具，旧版 Admin 不识别新增的离线预检。

## 应当保持原值的契约

| 范围 | 保留项和原因 |
| --- | --- |
| 集群和拓扑 | `/codis3/{product}/` 下的组、slot、ACL、revision、拓扑锁、配置和在线记录定位同一个集群。禁止新建 `/kibikv` 前缀替代它 |
| 认证 | `Codis-XAuth`、`Codis-Token` 的输入和签名算法，以及 `X-Codis-*` 请求头、`codis-admin`、`codis-ha`、`codis-proxy` 服务身份及对应 `.key` 文件用于校验原有凭据 |
| Valkey 与客户端 | 原 `codis-enabled`、`codis-migration-auth-*`、`codis-rdb-export-*`，`SLOTS*`、`SLOTSMGRT*`、`SLOTSRESTORE*` 和 HELLO 的 `codis-proxy`。保持 CRC32、Hash Tag、1024 个 slot、迁移 ACK 和 DB 语义 |
| 备份和恢复 | `GET /codis/rdb/latest`、`X-Codis-RDB-Auth`、`X-Codis-SHA256`、对象元数据 `codis-sha256`。RDB、AOF、清单、任务文件与 S3 对象前缀不因改名重写 |
| API 和配置 | `codis_acl_enabled` 等 TOML 与 JSON 字段、管理路由、`topology/codis`、迁移端点 `kind="codis"` 和 `codis_scope`、部分可被程序识别的旧错误文本。界面中的 KibiKV 集群仍使用该拓扑类型 |
| 监控和本地状态 | 保留 `codis_` 指标、`codis_usage`、历史文件名、`/tmp/codis-rdb-analysis` 和 `/tmp/codis-data-migration` 等默认路径，防止看板、告警或本地记录断开 |
| 浏览器 | 保留 `__Host-codis-console`、`codis.console.` 等存储前缀。原 Mock 书签只在 `?mock=1` 下映射到新示例，实际集群名不改写。更新 Console 后刷新页面，注意下载文件前缀已变为 `kibikv-` |

新生成的 Core 与 Proxy 示例都**显式**使用 `product_name = "kibikv-demo"`。旧 TOML 省略该项时仍按 `codis-demo` 打开。原来使用 `codis-demo` 的集群也应保留旧名。将集群名改为新示例会切换命名空间并影响签名，可能看到空集群。

新旧环境变量同时设置时，非空新值优先。旧值仍会在新值为空时生效。撤销凭据或 TLS 设置前同时检查两套变量和进程管理器注入的环境。

| 新变量 | 原变量 |
| --- | --- |
| `KIBIKV_CORE_KEY_FILE` | 依次回退到 `KIBIKV_DASHBOARD_KEY_FILE`、`CODIS_DASHBOARD_KEY_FILE` |
| `KIBIKV_CORE_TLS_CA_FILE`、`KIBIKV_CORE_TLS_CERT_FILE`、`KIBIKV_CORE_TLS_KEY_FILE` | 依次回退到对应的 `KIBIKV_DASHBOARD_TLS_*`、`CODIS_DASHBOARD_TLS_*` |
| Console 启动脚本 `KIBIKV_ETCD_ENDPOINTS` | `CODIS_ETCD_ENDPOINTS` |
| `KIBIKV_ETCDCTL_USER` | `CODIS_ETCDCTL_USER` |
| `KIBIKV_ETCD_SERVER_BINARY`、`KIBIKV_TEST_KIBIKV_SERVER` | `CODIS_ETCD_SERVER_BINARY`、`CODIS_TEST_CODIS_SERVER` |
| 浏览器验证 `KIBIKV_CONSOLE_URL`、`KIBIKV_CLUSTER` 等 | [对应的 `CODIS_*`](../scripts/validation/browser/README.md) |

## 升级和验收

1. **做基线记录。** 记录版本、集群、各服务的可执行路径、工作目录、端口、用户、主库和副本、1024 个 slot 的归属、在线 Proxy、ACL revision 和正在运行的任务。核实 etcd 与业务数据备份可以恢复。单独保护配置、账号目录、密钥、监控、任务、备份目录与 S3 设置，避免密钥进入静态目录或代码库。
2. **在独立目录准备新版本。** 在干净检出中执行 `make`。默认配置会重新生成，不能直接覆盖线上配置。逐项比对原 TOML，保留未更名的配置和目录。验证新旧命令版本、文件属主、Console 静态文件和许可证。改名本身无需重启存储进程或转换数据。
3. **控制变更窗口。** 等待 slot 迁移、主库切换、Shake、备份、PITR 等任务稳定或结束。避免新的拓扑写入，协调 HA 和进程管理器。向原 Core 发送正常停止信号并确认进程退出。对改名前后的本地版本，管理接口 `--shutdown` 均曾在进程退出时返回 EOF。此时根据进程、日志和锁判断结果，不能据此强制删锁。
4. **核对持久锁。** 在已配置权限的管理机将下列变量设为现有集群的实际值，先执行只读检查。

   ```sh
   ./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --product="$PRODUCT" --show-lock
   ```

   正常停止后应返回 `null`。旧实例仍在运行、有新的持有者或锁状态未知时停止切换。异常遗留锁按[人工恢复流程](tutorial_zh.md)核对实例隔离和 `create_revision`。
5. **启动同一集群的 Core。** 配套部署 Shake。对比组、slot、ACL 与待处理任务。遇到空拓扑先核对集群、etcd 端点及权限，不执行初始化、恢复或 Rebalance。用 `kibikv-admin --core="$ADMIN_ADDR" --slots-status` 检查原有 slot 表。
6. **逐批切换其余进程。** 保持原认证和安全策略，先核对管理工具、HA 与 Console，再按容量逐个将 Proxy 从流量入口移除、更新、验收和恢复 Proxy。核查在线注册、客户端读写、监控、权限、备份清单及任务目录。更名切换期间不额外开启新协议或调整分片。

## 回滚

保留原二进制、Console 资源、配置和服务文件。停止新任务并核对所有进行中的变更。逐个将 Proxy 从流量入口移除，恢复旧 Proxy 和原管理组件。切换 Core 前同样等待当前进程退出、确认持久锁已释放，确保任一时刻只有一个持锁实例。恢复相匹配的旧 Core、Shake、Console、身份文件和环境变量。继续使用原集群名、etcd 与数据目录，复核 slot 表和业务读写。**回退程序不会撤销 slot 迁移、主库切换、数据写入或其他已完成的运维动作。** 不要用旧拓扑快照直接覆盖正在变化的集群。

## 验证范围和历史记录

首次从 Codis 切换品牌期间，在 macOS 隔离回环环境用改名前版本创建拓扑，再以当时的新版 Dashboard 和两代 Proxy 读取同一份数据、迁移 slot 并回退到旧 Dashboard。这项记录仅覆盖首次品牌切换。此验证面向同代升级，未覆盖任意上游版本、生产环境、跨主机故障或所有云对象存储。Linux 真机结果以[验证索引](validation/README.md)中每次记录的版本为准。

历史文档、早期截图和测试证据保留原标识。可在本地用 `git show 101a8ffc:README.md` 或 `git ls-tree 101a8ffc:doc/pictures` 查看改名前的首页和插图。当前品牌素材见[矢量源文件与导出方法](../assets/brand/README.md)。
