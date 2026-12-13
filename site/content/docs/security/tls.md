---
title: 入口 TLS、双向认证与证书轮换
weight: 10
description: 分别配置浏览器、业务客户端、Dashboard 以及 Proxy 管理端口，核对证书指纹。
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
2. 更换 CA 时先部署同时信任新旧签发者的证书包，再替换叶证书并按组件重启。证书在启动时读取。
3. 用新连接验证业务读写、FE 登录、Proxy 重新上线、Dashboard 调用和回调。重新登记后复核指纹，确认所有调用方完成切换后再移除旧根。
4. 遇到信任失败时同步恢复监听和调用方配置。不要跳过证书校验。
