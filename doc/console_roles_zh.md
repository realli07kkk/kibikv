# 控制台账号与按集群分权

默认不开启。管理账号属于 Console，和业务客户端 ACL 独立。开启后 Console 按登录身份筛选集群、校验路由，Core 复核调用者、集群、角色和签名。原有 xauth 继续生效。直接访问 etcd、Proxy 管理端和后端的凭据及网络权限应由部署方单独隔离。

## 共享 Core 的授权

[共享 Core](managed_core_zh.md) 强制启用签名。Console 在同一路由快照按 `cluster:<UUID>` 授权，按原集群名称授予的权限和通配权限均不继承。全局管理员仍负责账号管理。共享服务密钥按 ID、部署版本号和角色派生。签名在构造完整集群路径后执行，Core 验证后才拆前缀。原生多地址模式由 Console 服务端签名发现目录，浏览器传入的目录和节点转发头会被删除。每个目标单独签名，角色只授权集群允许的操作。切换 Master 仅限显式授权的集群管理员或对应 Admin 服务。部署与回退见[使用指南](../site/content/docs/operations/managed-core.md)。下文共用服务子密钥、按集群名授权及关闭签名仅适用于单机模式。

### 共享 Core 值班权限

[Core 高可用](../cmd/console/assets/core-ha.js)的 Master 与候选信息允许该集群已授权的五类账号读取。集群管理员可按当前选主版本切换 Master、核对并归档历史操作并按版本归档。共享任务允许集群管理员操作，运维和 DBA 可读，审计员与集群管理员可查共享操作审计。控制面动作还需通过 [Core 二次校验](../cmd/core/leadership_http.go)。全局管理员登记或停止管理集群使用受保护的节点 CLI 和 etcd 凭据，网页权限不授予节点访问权。

## 部署和回退

改名后保留旧子密钥文件名与签名身份。签名密钥路径按 `KIBIKV_CORE_KEY_FILE`、`KIBIKV_DASHBOARD_KEY_FILE`、`CODIS_DASHBOARD_KEY_FILE` 的顺序取首个非空值。已有账号目录保持原路径，以下步骤仅在初始化新部署时创建账号。

1. 先升级同一信任域内的 Console、Core、Proxy、HA 和 admin 工具，准备独立于静态资源目录的私有目录。每个目录只允许一个 Console 实例读写。通过安全的标准输入提供一行初始口令，长度为 12 至 256 字节。目录必须尚不存在，初始化不会覆盖旧数据。

   ```sh
   ./bin/kibikv-console --init-console=/etc/kibikv/console < /protected/initial-password
   ```

2. 初始账号是 `admin`，在所有集群上有管理员权限。目录权限为 0700，密钥文件为 0600。将 `gateway.key` 安全分发到每个受管 Core，设置 `console_gateway_key_file` 为其文件路径。根密钥只给 Console 和 Core。账号文件和 Console 审计保留在 Console。备份时保护整个目录。
3. 内部调用方分别设置进程环境变量 `KIBIKV_CORE_KEY_FILE`。每个进程只接收对应子密钥。共用根密钥的集群接受相同的服务身份，隔离不同运维域时独立部署 Console 和密钥。
   - `codis-admin.key` 允许管理工具调用 Core API。
   - `codis-ha.key` 允许读取模型、健康检查，并将副本提升为主库。
   - `codis-proxy.key` 允许读取模型、上线、上报本进程的[停服回执](runtime_and_recovery_zh.md#ha-提升与入口停服)和转发缓存失效。
4. 在维护窗口协调重启。Console 保留原有发现和监听参数，追加 `--console-auth-dir=/etc/kibikv/console`。浏览器入口必须使用 HTTPS，可按 [TLS 配置](tls_zh.md) 开启内置监听和管理链路加密。使用受信反向代理终止 TLS 时限制 Console 明文端口的访问。保护各组件之间的链路。确保主机时间同步。
5. 先验证未登录访问 `/list` 返回 401、直接访问 Core 的 `/topom` 返回 403，再登录检查授权集群、HA、Proxy 上线和缓存失效。配置不匹配会拒绝调用，旧版 Core 无签名校验，不能混用。管理模式下 Core 的 debug 入口也不对外开放。
6. 轮换时备份目录，离线更换同一套根密钥和子密钥，保持账号文件，重启相关进程。回退需先恢复外层网络准入，再同时撤下各进程的上述配置。撤下后恢复原共享入口，原有账号限制随之失效。

## 操作约定

[控制台请求](../cmd/console/assets/console.js)转发到集群时带 `X-KibiKV-HTTP-Errors: 1`。仅对该请求，[Console](../cmd/console/main.go)将 Core 业务错误 HTTP 800 转为 422，保留原 JSON 正文，避免不支持 800 的中间节点丢弃错误信息。原 401、403、其他状态及未协商的调用不变。这个请求头不授予任何权限。见 [Console 协议回归](../cmd/console/http_contract_test.go)和[线上页面补验](validation/env05_linux_regression_zh.md#控制台七项补验)。

[接管后待核对事项](../site/content/docs/operations/recovery.md)在分权模式下只允许集群管理员和持有授权子密钥的管理工具。普通任务查看权限不包含其他模块的操作记录。

从右上角用户菜单进入「管理账号与授权」。一个集群指定一个角色，明确指定优先于 `*`。没有匹配授权的集群不可访问。只有 `*` 上的管理员可以新增、停用、重置密码和删除账号。编辑密码留空沿用原密码。更新携带 `expected_revision`，版本冲突需重新读入。系统保留至少一名有效的全局管理员。最多 256 个账号、每人 128 项授权、全部 4096 项授权。

| 角色 | 可以执行的操作 |
| --- | --- |
| reader 只读 | 查看集群、slot 和拓扑、历史、健康、告警和诊断 |
| operator 运维 | 只读能力及会话处理、诊断采集、治理策略、限流、缓存、告警与 AUTH 解锁 |
| dba 数据管理 | 只读能力及拓扑变更、迁移、RDB、PITR，可查治理状态 |
| auditor 审计 | 基础拓扑和状态、查询审计，无变更权限 |
| admin 管理员 | 集群管理、ACL、系统配置及审计管理，服务内部回调另行授权 |

Console 账号接口有 `POST /console/login`、`POST /console/logout`、`GET /console/me`、`GET|PUT /console/accounts`，另有全局管理员和全局审计员可查询的 `GET /console/audit`。Console 登录和账号操作自动启用本地异步审计。按 4 MiB 文件轮转，保留上限 8 个文件、30 天。集群的管理操作记录需要按 [审计说明](audit_zh.md) 在 Core 另行开启。队列或存储故障会导致日志缺口。

### 实例信息查询

Group 和 Sentinel 的实时查询分别使用 `/api/topom/group/info/{xauth}/{addr}`、`/api/topom/sentinels/info/{xauth}/{addr}`，后者可追加 `/monitored`。只能查询当前集群已登记且角色相符的地址。旧版不带 `{xauth}` 的链接保留响应结构，改为读取最近一次采样，无可用样本时返回错误。启用分权后两种入口都校验签名和角色。

## 身份与失效

- 口令以独立 24 字节随机盐和 600000 次 PBKDF2-HMAC-SHA256 派生结果保存，参考 [OWASP 口令存储指南](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html)。Console 同时验证最多 4 个登录请求，每个直连 IP 一分钟内最多尝试 10 次，成功后清空该 IP 计数。经过网关时限流按网关地址统计。
- 最多 4096 个本地会话，有效期 8 小时。重启、退出或账号变更后原会话失效。Cookie 使用 Secure、HttpOnly 和 SameSite=Strict。写接口检查来源及 `X-Codis-Console: 1` 请求头。参见 [会话管理](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html) 和 [CSRF 防护](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html)。
- Console 转发时去除外来身份头，依角色用 HMAC 绑定身份、集群、方法、Host、URI、Content-Type 及 JSON 摘要。允许时钟偏差 30 秒。单个 Core 进程在有效期内拒绝重放，最多保留 65536 个随机数，满时拒绝新请求。JSON 管理请求体最多 8 MiB。流量、延迟和 QPS 配置的 PUT 请求体另限 8 KiB。RDB 上传仍为流式传输，签名只覆盖请求元数据，文件内容完整性依赖受保护的传输链路。
- 新增集群管理 API 统一通过 [registerConsoleRoutes](../pkg/topom/topom_api.go) 注册。先核对 [服务端路由权限](../pkg/consoleauth/roles.go) 和 Console 入口，再独立审阅[各接口应允许的身份](../pkg/topom/testdata/console_routes.txt)。运行 `go test ./pkg/topom -run '^TestConsoleRoutePermissions$'`，按实际注册的方法和路径检查漏项、残留、重复、GET 对应的 HEAD、尾斜杠、五种角色和三种服务身份的签名与验签，并拒绝未知身份。此表不替代处理函数内部的集群、状态、地址与 xauth 约束。
- 管理账号和会话逻辑在 [console_users.go](../cmd/console/console_users.go)，签名校验在 [proof.go](../pkg/consoleauth/proof.go)。组件启动前可用[离线预检](build_and_release_zh.md#部署前离线检查)检查本机身份文件，实际集群授权和密钥派生关系仍需在线核对。

## 真机验证脚本

在一次性 Console 私有目录初始化管理员，检查安全 Cookie、未授权集群拒绝、reader 改为 operator 后旧会话失效、未签名访问拒绝和签名 CLI 读取 1024 个 slot。Console 登录走 HTTPS，不写入已有账号目录。

[联调用例](validation/script_coverage_zh.md)包括 `ops-console`。
