# KIBI-0004 总时限 1 秒时首地址慢拨号占满时间

- 状态：Done
- 实现：已完成
- 评审：已通过
- 验证：已通过

2026-12-25，修复基线 `cab3d051b5`。本机复现、追加回归与独立评审已完成，证据见下方签收记录。

## 问题与优先级

- 优先级：中。关联 E25、E27、E38。
- 现象：总时限很短时，共享客户端把全部剩余时间给了首地址，首地址慢拨号会让备用地址没有尝试机会，直接超时。
- 短时限换址已修复。停服结果仍须核对原进程的有效证明。

## 修复前的复现条件

- Proxy 停服通知只有 1 秒预算（`pkg/proxy/stop_receipt.go:30`）。
- 共享客户端（`pkg/coreclient/transport.go:163`）为每次尝试计算超时时间时，只要剩余时间不超过 2 秒，首地址就可以占用全部剩余时间。
- 使用真实传输策略并模拟两个地址：第一个在连接建立前立即失败时，共拨号两次，第二个成功；改为第一次拨号等到本次截止才失败，两轮均只尝试一次，约 1 秒后超时。
- 未经过真实网络分区，未写出请求字节。原始步骤见第五阶段交付核对 §2 问题 3（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）。

## 约束

- 对尚未连接的短时限请求给备用地址预留实际时间；所有地址共享原截止时间。
- 对已发送或结果不确定的写入，只按原操作 ID 查询结果，不重发。
- 覆盖慢拨号、立即拒绝、发送后断链、TLS 校验失败及无备用节点。
- 不为每个地址重置总时限；停服通知的 1 秒预算不能按地址叠加。

## 代码入口（以 `67a224eb` 为准）

- `pkg/proxy/stop_receipt.go:30`：Proxy 停服通知使用 1 秒超时预算。
- `pkg/coreclient/transport.go:163`：共享客户端在剩余时间不超过 2 秒时，首地址可占用全部剩余时间。
- `cmd/core/leadership_http.go:237`：Core 核对当前进程后设置本地阻塞；当前仅作为阻塞线索。

## 验收标准

- 尚未连接的短时限请求在首地址慢拨号时为备用地址保留实际时间，最终能在原总时限内使用健康地址成功。
- 慢拨号、立即拒绝、发送后断链、TLS 校验失败及无备用节点分别有回归覆盖；所有地址共享原截止时间。
- 已发送或结果不确定的写入只按原操作 ID 查询，不产生重复提交。
- 复测代理停服通知及相关多地址客户端用例通过。

## 历史证据

- 第五阶段交付核对 §2 问题 3（[归档](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)）：两轮复现，立即失败时拨号两次并成功，慢拨号时只尝试一次并超时。
- 该核对同时说明本轮未经过真实网络分区、未写出请求字节，仓库内置回归全部通过与新增检查失败可以同时成立。

## 证据

- 原慢拨号耗尽 1 秒预算，首地址超时后没有下次尝试。[客户端](../../pkg/coreclient/transport.go)按剩余地址分享原请求截止时间，未连接时才允许尝试备用地址，未知写只查原回执。
- [TestShortStopReceiptBudget 和 TestShortBudgetStandardTransport](../../pkg/coreclient/budget_test.go)验证慢连接、立即拒绝、备用地址的实际剩余时间、原操作号和单地址。标准 HTTP 传输连接本机监听。另以[原生传输测试](../../pkg/coreclient/transport_test.go)覆盖已发送断链、回执核对和 TLS 失败。
- [真实 Proxy 停服](../../cmd/core/election_proxy_integration_test.go)核对原版本、凭据与停服记录，切换 Master 后证明保留，所有入口停止时仍限制写入。

按[构建说明](../build_and_release_zh.md#共享-core-的隔离验收)使用独立临时 etcd 3.7.4 和本次源码构建的 KibiKV Server 9.2.2 复测。初次复现与复核见[本机独立评审记录](0001-core-ha.md#本机独立评审记录)。

### 签收记录

初审在真实停服后用原 Proxy 身份向两个地址查询同一操作号，均返回 404。原因是停服证明与操作回执存储分离。[同事务提交](../../pkg/models/etcd/proxy_stop.go)后，[真实停服断链](../../cmd/core/election_proxy_integration_test.go)观察到一次 PUT 和一次成功的原号 GET。两个节点可核对原号，同号异文或其他身份无权复用。独立复核通过。新增结果未知分支沿用 `kibikv_core_write_outcome_unknown_total`，用户侧按原号核对。

## 下一步

本机范围关闭。若原反例复现，按原条件重开。Linux 部署、生产网络和恢复时限仍由母事项单独验收。

## 关联

- Issue：[KIBI-0001](0001-core-ha.md)（母事项）· [事项索引](README.md)
- ADR：[ADR-0001](../adr/0001-core-ha.md) · [ADR 索引](../adr/README.md)
- Spec：[SPEC-0001](../specs/0001-core-ha.md) · [规格索引](../specs/README.md)
- 归档：[第五阶段交付核对](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md) · [Core HA 归档索引](../specs/core-ha/README.md) · 路线图：[研发路线图](../roadmap_zh.md) · 流程：[workflow_zh.md](../workflow_zh.md)
