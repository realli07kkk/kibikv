---
title: 部署前离线检查
description: 在替换配置或重启前，按开发、预发和生产档检查 Dashboard 与 Proxy 的管理网、身份、TLS、目录、资源和备份。
weight: 5
keywords: [deployment-preflight, staging, production, Ansible, systemd]
---

在 **Dashboard 和每台 Proxy 所在的主机**，用该进程的账号、工作目录、环境变量和同版本的 `kibikv-admin` 分别检查。一次只传一份组件配置。命令只读取本机文件，不启动服务、不连接集群、不写入拓扑，也不初始化遥测。

多机部署先用[集群清单](../plans/)核对端口、slot、副本与故障域。部署后可以用同一清单比对实际拓扑。

## 选择检查档位

| 档位 | 哪些情况会失败 |
| --- | --- |
| `development` | 配置无法加载、指定的证书或密钥无效、产品名或网段不匹配。缺少安全配置通常只告警 |
| `staging` | 还会拒绝未知字段、过宽的配置权限、未限定的管理地址、缺少认证或加密链路 |
| `production` | 还会检查资源上限、状态目录、迁移及 PITR 工具、定时归档策略 |

这些档位只影响预检。直接启动程序仍按原来的配置规则执行。可以先用示例熟悉输出，`development` 返回成功时仍可能有多项告警。

```sh
./bin/kibikv-admin --deployment-preflight=development --proxy-config=config/proxy.toml
```

## 在服务账号下检查

先按[管理账号与服务身份](/docs/security/)和[TLS 连接方向](/docs/security/tls/)分发文件。下例产品名为 `orders`，管理地址应落在 `10.20.0.0/24` 内。请按实际环境替换路径和网段。

**Dashboard** 需要 `console_gateway_key_file` 指向网关根密钥，并提供访问 Proxy 管理端的客户端证书。

```sh
export KIBIKV_PROXY_ADMIN_TLS_CA_FILE=/etc/kibikv/tls/proxy-ca.pem
export KIBIKV_PROXY_ADMIN_TLS_CERT_FILE=/etc/kibikv/tls/dashboard-client.pem
export KIBIKV_PROXY_ADMIN_TLS_KEY_FILE=/etc/kibikv/tls/dashboard-client.key
./bin/kibikv-admin --deployment-preflight=production \
  --dashboard-config=/etc/kibikv/dashboard.toml \
  --etcd-config=/etc/kibikv/etcd.toml --product=orders --admin-cidr=10.20.0.0/24
```

**Proxy** 只持有分配给自身的子密钥。下例经 Dashboard 上线，不使用 etcd 注册。Dashboard 要求双向 TLS 时，另配 `KIBIKV_DASHBOARD_TLS_CERT_FILE` 和 `KIBIKV_DASHBOARD_TLS_KEY_FILE`。

```sh
export KIBIKV_DASHBOARD_KEY_FILE=/etc/kibikv/keys/codis-proxy.key
export KIBIKV_DASHBOARD_TLS_CA_FILE=/etc/kibikv/tls/dashboard-ca.pem
./bin/kibikv-admin --deployment-preflight=production \
  --proxy-config=/etc/kibikv/proxy.toml --product=orders --admin-cidr=10.20.0.0/24
```

使用 etcd 注册或发现时，给预检传入与启动时相同的 `--etcd-config`、`--etcd` 参数。端点优先采用 `--etcd`，其次为连接文件，Dashboard 再回退到 `coordinator_addr`。预发和生产档要求生效端点使用 HTTPS，并提供客户端证书或用户名和口令。请使用独立的连接文件保存凭据。

## 按检查名排障

退出码为 0 且 JSON 的 `passed` 为 `true` 表示该档位通过。检查未通过时返回 1，按 `findings` 中 `level` 为 `error` 的条目修复后重跑。参数冲突等用法错误会在生成报告前退出。报告不回显配置值。

### 配置文件与权限

遇到 `config` 时，对照同一版本示例核对字段名、类型和开关组合。遇到 `config.permissions` 或 `etcd.permissions` 时，确认配置是普通文件，不能是符号链接。只允许服务账号读写，权限可设为 0600。

### 产品名与管理网

- `product_name.demo` 提示沿用了示例名或原有隐式名。新产品明确指定名称。**升级时保留原名**，用 `--product` 显式核对。
- `admin_addr` 需要具体的私网或回环 IP 和非零端口。`admin_cidr` 不匹配时核对管理网段，网段参数只能进一步收窄范围。

### 身份与 TLS

- `product_auth` 需要非示例口令。`backend_auth` 检查后端服务身份，核对 `backend_auth_username` 和 `backend_auth_password`。二者都留空时沿用产品口令。
- 遇到 `client_identity` 或 `session_auth`，确保业务口令与产品和后端凭据隔离。未配置 `session_auth` 时开启业务双向 TLS。仅允许安装 ACL 无法保证启动时已收到启用的快照。
- 遇到 `tls`、`admin_tls`、`backend_tls` 或 `outbound_tls`，按入口、后端、Proxy 管理端双向 TLS 和已启用的镜像出口逐条核对 CA、证书有效期、私钥权限和密钥对。使用 Sentinel 时另行确认该链路的加密与身份。

### 资源上限和工作目录

- 遇到 `connections`、`pipeline_bytes` 或 `timeouts`，检查连接数、流水线长度、会话与全局字节预算、后端读写和客户端写超时。各项须为正，全局预算不小于单会话预算。允许 ACL 时还需设 `acl_backend_max_connections`。见[资源预算](/docs/operations/proxy-tuning/)。
- 为已启用的历史、任务、告警、审计、迁移及备份目录预先创建独立的绝对路径，权限 0700。迁移工作区移出默认临时目录。按启用项设置作业上限、PITR 超时和工具的可执行绝对路径。

### 备份归档

遇到 `backup_enabled`、`backup_source` 或 `backup_interval`，检查是否开启定时归档，并指定独立可读的来源目录或带认证的远程采集。过期阈值不能短于周期。检查保留天数、大小限制、S3 配置并关闭旧版下载。定时归档不会自动生成新快照，另见[备份归档](/docs/operations/backup/)。

## 接入已有部署

### Ansible

Dashboard 和 Proxy 分别用 `kibikv_dashboard_profile` 和 `kibikv_proxy_profile` 选择档位。预发和生产档从控制端的 `kibikv_dashboard_config_src`、`kibikv_proxy_config_src` 复制完整配置。通过相应的 `*_environment` 字典传入身份文件路径，通过 `*_etcd_config` 指定目标机连接文件。

先核对清单的产品名、服务地址与配置一致。角色会在替换配置前检查候选文件，并在重启前再检查已安装文件。只需检查时，在目标机运行安装目录下的 `admin/kibikv-dashboard-admin.sh preflight` 或 `admin/kibikv-proxy-admin.sh preflight`。

**预发和生产档的脚本会先进入安装根目录** `kibikv_install_dir`。执行 `preflight [FILE]` 时，相对文件名也从这个目录解析。升级前检查依赖原工作目录的证书和密钥路径，建议改用绝对路径。开发档仍使用调用者的工作目录。

### systemd

在示例的产品配置中设置 `deployment_profile`。预发和生产档不在产品 JSON 填写口令。在实例配置目录中自行放置 `dashboard.protected.toml` 与 `dashboard.env`，或 `proxy.protected.toml` 与 `proxy.env`。环境文件逐行填写上面的变量名和文件路径，不带 `export`。服务在启动前用 `ExecStartPre` 检查。升级前先单独运行预检，避免停止旧服务后才发现配置错误。

预发和生产档的预检与启动都指定实例目录中的 `etcd.toml`。Dashboard 必须准备此文件。Proxy 是否注册只看 `proxy.protected.toml` 的 `etcd_register_online`，`config.json` 的同名开关只用于生成开发档配置。

- 注册开启时准备 Proxy 自己的 `etcd.toml`。即便 JSON 写了 `false`，缺少该文件也会报 `etcd.config`。
- 注册关闭且没有使用 `--etcd` 发现 Dashboard 时，Proxy 和离线预检都不读取该文件，JSON 写了 `true` 也不会开启注册。单独提供 `--etcd-config` 不会触发自动上线。
- 已部署旧版单元时，重新渲染并核对 `ExecStartPre` 与 `ExecStart` 都指向同一份连接文件，再按现有流程更新单元和重启。

## 预检通过后

仍需确认实际网段隔离、证书与目标地址匹配、账号权限、存储卷持久性和可写空间。单独做 [etcd 在线预检](../#连接外部-etcd)、业务读写和授权拒绝验证，并在隔离环境恢复一份备份。离线检查无法确认对端握手、集群身份、已存在的 ACL 或备份数据是否可用。
