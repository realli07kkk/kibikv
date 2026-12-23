---
title: 入口 TLS、双向认证与证书轮换
weight: 10
description: 配置入口、Valkey 后端、镜像和 Sentinel 的 TLS 与双向认证，核对证书指纹。
---

## 先画出连接方向

| 入口 | 服务端配置 | 哪些调用方同步调整 |
| --- | --- | --- |
| FE 浏览器端 | `--tls-cert-file`、`--tls-key-file`，双向时增加 `--tls-client-ca-file` | 浏览器、反向代理与探活 |
| Proxy 客户端 TCP | `tls_cert_file`、`tls_key_file`，双向时增加 `tls_client_ca_file` | 应用连接池、业务探活与运维客户端 |
| Dashboard | 与 Proxy 业务端同名的独立配置 | FE、Admin、HA 和 Proxy |
| Proxy 管理端 | 同时配置 `admin_tls_cert_file`、`admin_tls_key_file`、`admin_tls_client_ca_file` | Dashboard 和直连管理端的 Admin，必须双向验证 |

每个服务独立保存 PEM 证书链和私钥，保护私钥权限。按实际公告地址检查证书 SAN，使用 IP 访问时要验证 IP SAN。切换后原端口只接受加密连接。业务 TLS 不会自动加密 Server、etcd、Sentinel 或命令镜像链路。

## 配置管理客户端

Dashboard 的调用方通过 `KIBIKV_DASHBOARD_TLS_CA_FILE` 选择信任 CA 或 `system`，双向认证另配 `KIBIKV_DASHBOARD_TLS_CERT_FILE`、`KIBIKV_DASHBOARD_TLS_KEY_FILE`。管理身份签名仍单独配置。

Proxy 管理端的调用方分别使用 `KIBIKV_PROXY_ADMIN_TLS_CA_FILE`、`KIBIKV_PROXY_ADMIN_TLS_CERT_FILE` 和 `KIBIKV_PROXY_ADMIN_TLS_KEY_FILE`。同一 Dashboard 的所有受管 Proxy 共用这套连接设置，切换前核对全体节点。配置地址保持 `host:port`。

## 轮换与回退

1. 在「安全与限流 → TLS 证书」记录各入口的指纹和到期时间。未上报不能直接判为未开启。若 TLS 在前置网关终止，还需检查网关证书。
2. 更换 CA 时先部署同时信任新旧签发者的证书包，再替换叶证书并按组件重启。入口证书在启动时读取。
3. 用新连接验证业务读写、FE 登录、Proxy 重新上线、Dashboard 调用和回调。重新登记后复核指纹，确认所有调用方完成切换后再移除旧根。
4. 遇到信任失败时同步恢复监听和调用方配置。不要跳过证书校验。

## 加密后端连接

这三条链路独立开关。每组都留空时保留明文。在维护窗口先准备支持 TLS 的 KibiKV Server 和受信 CA。确认每个实际拨号地址都能匹配证书 SAN，尤其是发现或切主后返回的 IP。只在隔离环境演练，预留回退窗口。

1. 在 Server 配置 `tls-port`、`tls-cert-file`、`tls-key-file` 和 `tls-ca-cert-file`。双向认证使用 `tls-auth-clients yes`，为跨节点连接准备客户端身份。复制和 Sentinel 到主库需设置 `tls-replication yes`，同步和异步 slot 迁移需 `tls-cluster yes`。保持 `cluster-enabled no`。确认可用后再关闭旧的明文入口。
2. 分别在 Proxy、Dashboard 设置下列配置。每个进程使用独立身份，私钥权限例如 0600。单向认证仅需 CA，系统根可填 `system`。同一产品所有受管节点应统一协议，地址填写 TLS 监听的 `host:port`。

```toml
backend_tls_ca_file = "/etc/kibikv/tls/servers.pem"
backend_tls_cert_file = "/etc/kibikv/tls/client-chain.pem"
backend_tls_key_file = "/etc/kibikv/tls/client.key"
```

3. 使用 Sentinel 时单独配置 `sentinel_tls_ca_file`，双向认证再配 `sentinel_tls_cert_file` 和 `sentinel_tls_key_file`。镜像只在 Proxy 配置 `mirror_tls_ca_file` 及可选的 `mirror_tls_cert_file`、`mirror_tls_key_file`。这些选项不继承主库证书。启用后端 TLS 的 Proxy 使用 legacy 引擎。
4. 重启后检查节点状态，验证业务读写、阻塞命令、主从同步、Sentinel、slot 迁移和 HTTPS 归档。TLS 错误不会重试明文。检查链、地址、时钟、文件权限以及监听端口。回退须同步恢复受管地址、Server 和各调用方配置。[当前产品迁移](../../migration/kibikv/)还需升级工作进程。手填地址使用独立的[外部端点 TLS](../../migration/#外部端点-tls)。

## 验证和重载外连证书

仅用于已开启的后端、Sentinel 或镜像 TLS。入口证书继续按重启流程。管理员先在受管进程的原路径原子替换 PEM 文件，保留旧文件副本。控制台不接收私钥或文件名。

1. 在「安全与限流 → TLS 证书 → 后端 TLS」选择 Dashboard 或一个 Proxy，核对当前信任库和客户端指纹。点目标链路的「验证」，按候选文件对进程当前使用的地址建立新连接。一次至少一个、最多 512 个目标。检查服务端指纹、有效期、地址匹配、协议和状态。此步骤不使用业务口令。
2. 全部通过后，5 分钟内点「重载这条链路」。复核进程、链路、候选信任库和客户端证书，确认后等待再次验证和重载回执。文件、拓扑或对端证书变化时重新预检。逐进程操作，避免一次改动全体节点。
3. 用新连接验证读写。已有连接不会被强制关闭，需要彻底撤销旧身份时另行安排滚动重连。失败先检查磁盘上的证书与链，恢复旧文件后再验证，避免重启时读取错误配置。老版本组件、系统根更新和修改文件路径需重启。
