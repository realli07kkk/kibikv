# KibiKV 入口与后端 TLS

管理客户端优先读取非空的 `KIBIKV_CORE_TLS_*`。未设置或留空时依次读取 `KIBIKV_DASHBOARD_TLS_*` 和 `CODIS_DASHBOARD_TLS_*` 的对应项。升级无需改动已有证书路径。详见[环境变量对照](kibikv_rename_migration_zh.md)。

Proxy 的客户端 TCP 端口、Core 管理端口、Console 浏览器端口可分别启用 TLS，均默认关闭。支持 TLS 1.2 及以上版本。客户端验证服务端证书链、有效期和主机名。配置客户端 CA 的入口还要求客户端提供可信证书。证书校验与业务 AUTH、ACL、[控制台账号](console_roles_zh.md) 及 xauth 独立。协议选择参考 [OWASP TLS 指南](https://cheatsheetseries.owasp.org/cheatsheets/Transport_Layer_Security_Cheat_Sheet.html)。

## 监听配置

在对应的 proxy.toml 或 core.toml 中设置下列项。每个组件应有独立的私钥。示例表示要求双向认证，单向 TLS 将客户端 CA 留空。

```toml
tls_cert_file = "/etc/kibikv/tls/server-chain.pem"
tls_key_file = "/etc/kibikv/tls/server.key"
tls_client_ca_file = "/etc/kibikv/tls/clients.pem"
```

Console 使用 `--tls-cert-file=FILE --tls-key-file=FILE` 和可选的 `--tls-client-ca-file=FILE`。所有文件采用 PEM，证书链中叶证书在前。使用进程用户可读且组和其他人均无权限的普通私钥文件，例如 0600。不要将密钥放进 Console 静态资源目录。部分配置、无效或过期的叶证书、私钥不匹配、无法加载的 CA 会阻止启动。

- 启用后原端口只接受加密连接。Proxy 先进行 IP 和连接准入，最多 128 个并发握手，每次最多 5 秒。握手前的拒绝直接关闭连接。会话收发字节按应用层统计。
- TLS 使用 Go 的加密连接和 legacy 读写循环，支持原始帧透传。若同时选用实验性 reactor，启动时记录切换提示并使用 legacy，避免 epoll 和额外的监听端口绕过加密。Unix socket 不接受这组配置。
- 通往后端、镜像或 Sentinel 的连接另行配置，应独立限制管理网络。etcd 的 TLS 单独配置。启用 Proxy TLS 后要同步切换业务客户端和探活方式，集群发现返回的地址仍为 host:port。

## Proxy 管理端双向 TLS

Proxy 的管理端口可独立开启双向 TLS，不改变业务端口的协议和数据面引擎。默认三项都为空，沿用明文 HTTP。请将管理网络与业务网络隔离，尤其是旧的 `/proxy` 和 `/debug/` 路由。启用后该端口的全部路由都需要可信客户端证书，原有 xauth 检查继续生效。

在 proxy.toml 同时配置三项，使用独立于业务客户端的管理 CA。

```toml
admin_tls_cert_file = "/etc/kibikv/admin/proxy-chain.pem"
admin_tls_key_file = "/etc/kibikv/admin/proxy.key"
admin_tls_client_ca_file = "/etc/kibikv/admin/clients.pem"
```

[共享 Core](managed_core_zh.md) 在节点清单中配置唯一监听证书，在各集群条目下分别指定 Proxy 管理信任和客户端证书，独立建池。以下环境变量用于单机和直连工具。

在单机 Core 和直连 Proxy 的 `kibikv-admin` 进程同时设置 `KIBIKV_PROXY_ADMIN_TLS_CA_FILE`、`KIBIKV_PROXY_ADMIN_TLS_CERT_FILE`、`KIBIKV_PROXY_ADMIN_TLS_KEY_FILE`。分别指向服务端 CA、管理客户端证书链和私钥。CA 也可设为 `system`。进程内所有 Proxy 管理请求共用同一套信任配置，地址仍为 host:port。启用前核对证书 SAN，维护窗口内同步切换所有受管节点和调用方。连接失败不会降级到 HTTP。直接用浏览器访问 Proxy 管理链接时也要安装管理客户端证书。

## Core 调用方

Core 启用 TLS 后，在调用它的 **Console、kibikv-admin、kibikv-ha、kibikv-proxy** 进程上设置环境变量。地址仍使用 host:port。Console 同一进程下的 Core 采用相同协议和信任配置，需要不同信任域时分开部署。

| 变量 | 作用 |
| --- | --- |
| `KIBIKV_CORE_TLS_CA_FILE` | 指定信任的 CA 文件，或填 `system` 使用系统根证书，同时启用 HTTPS。未配置这组变量时保持 HTTP |
| `KIBIKV_CORE_TLS_CERT_FILE` | 双向 TLS 所需的客户端证书链 |
| `KIBIKV_CORE_TLS_KEY_FILE` | 与客户端证书成对配置的私钥 |

例如公告地址为 IP 时证书需含相应的 IP SAN。管理请求通过独立连接池发送，TLS 失败不会重试明文，服务调用方拒绝跟随重定向。管理角色的 `KIBIKV_CORE_KEY_FILE` 仍然是单独的签名凭据。Proxy 外发指标不使用管理客户端证书。

## 核对和轮换

1. 在维护窗口按调用关系同步配置。可以先以单个独立 Proxy 地址验证客户端、AUTH、流水线和流量治理，再切换业务。混合明文、TLS 节点时应分离发现和接入地址。管理链路检查 Console 转发、HA、Proxy 上线和缓存失效回调。
2. 在「安全与限流 → TLS 证书」核对 Console 直接监听、Core 及各 Proxy 客户端及管理入口的 SHA-256 指纹和到期时间。Console 状态来自 `GET /console/tls`，Core 和 Proxy 客户端状态来自模型中的 `tls` 字段，Proxy 管理入口使用 `admin_tls`。旧版本未上报和未开启时均无指纹。Proxy 是登记快照，重新上线后再核对。30 天内到期时页面提示，时间按浏览器计算。
3. 入口证书在进程启动时读取。轮换 CA 时先部署同时信任新旧签发者的证书包，再分批替换叶证书并重启。确认所有新连接和指纹后移除旧根。回退应一起恢复调用方的信任设置和监听配置。无需调整 Valkey。
4. 可运行 `go test ./pkg/proxy -run '^$' -bench '^BenchmarkProxyTLSSelect$' -benchmem` 测量复用加密连接执行本地 SELECT 的耗时。该基准不包含连接建立、后端访问及跨机网络，生产容量需另行压测。

## 后端连接

[出站配置](../pkg/utils/tlsconfig/peer.go)提供三组独立的 CA、客户端证书链和私钥，后缀均为 `_ca_file`、`_cert_file`、`_key_file`。CA 留空且无证书时沿用明文，设为 PEM 路径或 `system` 时启用 TLS 1.2 及以上。双向认证再成对设置证书和私钥。启动加载并验证，按实际拨号地址检查 DNS/IP SAN，握手失败不发认证命令，不重试明文。只对启用的链路生效。

| 前缀 | 进程与适用范围 |
| --- | --- |
| `backend_tls` | Proxy 共享转发、ACL 身份池、内存采样、事务、阻塞、订阅、全局查询等独享连接。Core 组准入、状态、运维、ACL、主库切换、slot 迁移 RPC、HTTPS 快照导出、current 迁移端点。HA 继续调用 Core。 |
| `sentinel_tls` | Core 与 Proxy 的 Sentinel 管理、轮询和事件订阅。Sentinel 自身监控主库的连接按其本机配置。 |
| `mirror_tls` | 仅 Proxy 的命令镜像。独立于业务与主库证书，防回环检查在握手前执行。 |

- Proxy 开启后端 TLS 也强制使用 legacy，避免 reactor 直接访问 TCP 描述符。启用前统一同一集群所有主库和副本的端口、证书和公告地址。不同端点不共享私钥。外连文件路径在配置输出中隐藏。
- 内核按[构建说明](build_and_release_zh.md)启用 `BUILD_TLS=yes`，服务端的 `tls-port`、`tls-ca-cert-file`、`tls-cert-file` 和 `tls-key-file` 独立配置。跨节点复制及 Sentinel 监控使用 `tls-replication yes`，透明分片的同步和异步 slot 迁移通过 `connTypeOfCluster()`，对应 `tls-cluster yes`，仍保持 `cluster-enabled no`。切换时也要处理原有连接和明文端口，不能只切换 Core。
- 迁移工作进程使用[受信端点格式](../pkg/migration/endpoint_tls.go)，手填的外部端点可以用 `data_migration_external_tls_ca_file` 指定独立的 PEM 信任库或 `system`。仅对显式启用 TLS 的端点生效，不向外部发送集群的客户端证书。详见[数据迁移](data_migration_zh.md)。用 `KIBIKV_TEST_TLS_SERVER=/absolute/path/to/kibikv-server go test ./pkg/topom -run '^TestValkeyBackendTLS'` 对启用 OpenSSL 的本地临时内核执行双向 TLS、镜像、RDB、slot 迁移、复制与 Sentinel 回归。

## 外连证书预检与重载

在「安全与限流 → TLS 证书」按进程检查已载入的信任库摘要或 `system`、客户端叶证书摘要与有效期。[Core 接口](../pkg/topom/peer_tls.go)使用 `GET /api/topom/parameters/tls/{xauth}`，加 `?proxy=<token>` 只访问已登记的 [Proxy](../pkg/proxy/peer_tls.go)。分权沿用参数接口，只允许管理员或受信 CLI 发起 PUT。旧版 Proxy 无法重载，先升级。

1. 节点管理员在既定路径替换 PEM 文件。相同路径 PUT `{"action":"probe","scope":"backend","before":"<generation>"}`，可选 `sentinel`，Proxy 另有 `mirror`。不接收路径或地址。服务端只读候选文件，按当前实际目标去重后逐台验证，每次最多 512 个，8 路并发，每台最多 3 秒，共 10 秒。独立新连接发送无凭据 PING，PONG、NOAUTH 或 NOPERM 可证明对端接受 TLS 连接。此检查不验证业务账号权限。
2. 对照 `candidate` 的信任库和客户端证书、`probes` 的服务端证书和协议。仅 `ready=true` 时，5 分钟内 PUT `{"action":"reload","scope":"backend","before":"<generation>","checked_at":<预检秒时间>,"proof":"<预检摘要>","confirm":"RELOAD"}`。必须再次完成握手，验证当前配置版本、候选文件和目标及证书摘要，再原子更新该进程的一种外连身份。只有 `applied=true` 才算确认，失联时重新读取。实现见[加载和校验](../pkg/utils/tlsconfig/rotation.go)。
3. 不断开已建立连接。要淘汰旧连接需另行安排滚动重连。系统根更新、启停 TLS、路径变更、入口或管理证书替换仍按重启流程。独立迁移进程按任务文件中的路径自行打开证书，不随本次内存更新。预检失败后若磁盘内容已更改，先恢复文件再重启。

## 真机验证脚本

[ENV-05 后置复验](validation/env05_linux_regression_zh.md#传输加密与依赖)在 Linux 单机通过入口双向认证、加密后端、外连证书重载及外部端点迁移。`tls-migration` 检查两个端点、错误 CA 拒绝和迁移键读回，详见[数据迁移](data_migration_zh.md#真机验证脚本)。[后续三机](validation/env05_linux_regression_zh.md#加密传输与三成员换证)另验 etcd 3.7.4 两类端口 mTLS、RBAC、拒绝未受信连接和同一 CA 逐成员更换叶证书，核对多数派读写及两个业务入口。未演练 CA 根替换。

入口部分需要 openssl，验证 Console、Core、Proxy 管理与业务端双向认证，重启轮换后比对指纹。另两项需将 `KIBIKV_TEST_TLS_SERVER` 指向同版 `BUILD_TLS=yes` 内核。检查复制、镜像、HTTPS 导出、slot 迁移、Sentinel 发现，以及错误 CA、无效证明和旧配置版本拒绝。热重载后重新握手确认新身份。

[联调用例](validation/script_coverage_zh.md)包括 `ops-ingress-tls`、`tls-backend`、`tls-reload`。
