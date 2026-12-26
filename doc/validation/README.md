# 真机验证进度索引

**SPEC-0002 待验**　[工程改进专项](linux_validation_sop_zh.md#spec-0002-工程改进专项)覆盖 `26bf6f23` 汇总的 11 个事项和五个联合场景。[本机复测](../specs/0002-engineering-contracts.md#本机复测)已有 43 条通过证据，0015-B、0015-D、0016-D 仍待后续验证。本专项尚无 Linux 实测记录。

**共享 Core 待验**　[第五阶段核对](../specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md)对应 `67a224eb` 的本机证据，后续目录、排空、停服与受限接管回归只补充 macOS 本机证据。未签收 Linux 三机、生产自动切换或恢复时限。见 [KIBI-0001](../issues/0001-core-ha.md) 和[路线图](../roadmap_zh.md)。不得沿用 ENV-05 的结果；如需改变三机角色，必须按下方 SOP 先取得明确授权。

**最近一轮 Linux 记录**　[ENV-05 三机补验与修复](env05_linux_regression_zh.md#三机补验与修复)以 `master` 的 `3733bc45` 加工作区变更复验。最终选定步骤 **137 通过、0 失败、0 阻塞、2 项重复步骤跳过**。Linux Go 顶层 2111 通过、14 跳过。ego-browser 服务器场景 7/7。三成员 mTLS 轮换和分区恢复通过。未做压测，未重跑上轮外部安全审计。三台 ECS 及配套资源已[释放并复核](env05_linux_regression_zh.md#云资源释放核验)。

[Linux 真机功能验证 SOP](linux_validation_sop_zh.md) · [脚本索引](../../scripts/validation/README.md) · [任务与断言](script_coverage_zh.md) · [逐轮回归记录](functional_regression_zh.md#6-验证记录长期追加)

浏览器优先使用本机 **Ego Lite（`ego-browser`）**，Playwright 仅作备用。按[本地执行说明](linux_validation_sop_zh.md#本地-runner-执行)记录实际工具、切换原因和逐项证据。历史报告保留当轮工具。

## 全局未覆盖项（2026-12-23）

下表保留尚未签收的分支。各版本按[真机环境记录](#真机环境记录)追溯。本轮的[最终对账](env05_linux_regression_zh.md#最终对账与收尾)区分单机脚本、三机手工场景和浏览器用例。

| 类别 | 待验范围 | 已验证的行为及边界 | 记录位置 |
| --- | --- | --- | --- |
| 构建和部署 | arm64 完整 C/cgo 制品及原生运行、其他平台、生产安装 | 已验 amd64 原生构建和发行包，arm64 无内核包完成交叉编译和 ELF 核对。隔离 Ansible 五类角色与 systemd 模板实装通过 | [部署与观测](env05_linux_regression_zh.md#部署与观测) |
| 数据面与协议 | 逐命令逐客户端的完整兼容矩阵 | 两次各 29 项协议回归，14 条命令在迁移中与真实内核对照 56/56。另验跨机缓存失效、自动缓存灰度撤销、Tracking 失效、断连和 ACL 切换 | [数据面与迁移](env05_linux_regression_zh.md#数据面与迁移) |
| 安全 | 更换信任根、生产证书管理和上轮 AngularJS high 例外 | 三成员双端口 mTLS、RBAC、滚动叶证书轮换通过。已验策略拒绝与回滚、配额、精确解锁。AUTH 饱和仅构造内部计数表 | [TLS](env05_linux_regression_zh.md#加密传输与三成员换证) · [上次审计](env05_linux_regression_zh.md#传输加密与依赖) |
| 观测 | 生产存储、保留期、对外通知和容量上限 | 真实 Collector 两协议、三类信号、采集中断恢复，真实 InfluxDB 与 StatsD，跨机 Webhook 成功和失败回执 | [部署与观测](env05_linux_regression_zh.md#部署与观测) |
| 运维 | 云负载均衡、其他版本组合与持续流量下的综合均衡 | 已验在 HAProxy 上移除流量入口与两版 Proxy 前滚回退、第三组增删、带键 slot 迁移、元数据空产品恢复和防覆盖 | [部署与观测](env05_linux_regression_zh.md#部署与观测) · [数据面](env05_linux_regression_zh.md#数据面与迁移) |
| 备份和接管 | 真实云桶权限与容灾时限、截断系统调用内部时点 | 定时归档和 S3 兼容模拟服务分片通过，另验异机文件恢复。PITR 两个取消窗口和换机后核对旧记录通过，不支持自动续跑旧进程任务 | [闪回与恢复](env05_linux_regression_zh.md#闪回与恢复) |
| 网络与高可用 | 跨网段、跨可用区及更复杂组合故障 | 同子网已验私网 TCP 双向隔离、恢复保留原主、多候选、全部入口失联保护以及发布模板跨机 Sentinel。前轮硬断电超出断链保护时人工恢复 | [分区恢复](env05_linux_regression_zh.md#分区恢复与高可用) · [硬断电](env05_linux_regression_zh.md#高可用与恢复) |
| 控制台 | 静态资源间歇性公网 503 和早期中断的完整根因 | 已修复业务拒绝 800 的中间节点兼容。ego-browser 服务器夹具 7/7。前轮离线 84、单机 10、三机 5 项各自记录 | [控制台补验](env05_linux_regression_zh.md#控制台七项补验) |
| 性能 | Valkey 9.2.2 吞吐与 P50/P99 基线、阈值判定 | 已指定随机键空间，需在同一拓扑和负载下复测 | [压测指南](../../site/content/docs/operations/benchmark.md) · [历史局部结果](performance_10x_zh.md#13-执行记录) |
| 性能 | Mirror 主路径 P50/P99 延迟对比 | 已验跨机 Proxy 镜像和延迟、断连注入，未做主路径延迟对照 | [跨机镜像](env05_linux_regression_zh.md#数据面与迁移) |
| 稳定性 | A6 30 分钟长稳压测（`active_io_threads_num > 1`） | 只验证了 `io-threads 4` 下的功能并发共存 | [valkey9_codis_server_zh.md](valkey9_codis_server_zh.md) §5 |
| 测试债务 | `TestACLDBUnboundUserSelectTakesEffect` 曾在 ENV-03 间歇失败 | ENV-05 Linux 门禁及独立 12 轮通过。历史间歇失败未单独定位，继续观察 | [ENV-03 历史](valkey9_codis_server_zh.md#5-遗留项与明确未覆盖) · [本轮结果](env05_linux_regression_zh.md#单机功能覆盖) |

**不属于验证缺口的不支持项**：Codis 模式 forkless BGSAVE 在配置层拒绝。Path Hash 的字段级 RDB 分析推迟到 P4（格式消费与 key 计数已覆盖）。

`qps-backend-writes` 和 `TestProxyDestinationValkey` 已在本轮 Linux 套件与门禁复核，详见[单机全量](functional_regression_zh.md#616-env-05--单机全量)和[后置门禁](functional_regression_zh.md#617-env-05--门禁与后置加密验证)。

## 本地预检

2026-12-25 后续本机证据见 [KIBI-0001](../issues/0001-core-ha.md)。更新前端运行库后撤销历史 high 例外，npm 官方复查报告为零。[构建及审计说明](../build_and_release_zh.md)记录新的检查规则。此处只更新源码与本机结果，上方历史 Linux 缺口和 ENV-05 实测仍按原版本保留。

以下结果只用于定位实现与回归用例，不计入 Linux 验收。

- 2026-12-25 的[共享 Core 本机回归](../issues/0001-core-ha.md#本轮实现与证据)覆盖独立 etcd、临时 Server、接管与中断保护。另以测试证书更换出站信任根，核对 Console 登录后静态资源。生产证书管理、历史公网 503 仍未签收。后续前端审计见上方复查。

- [Mac 单次功能性能对照](mac_functional_10x_zh.md)记录不含固定标签扫描的 17 项本地功能、普通连接配对、分项回退和未验证项。
- [Valkey 9.2.2 管控与 Proxy 本机验收](valkey9_adaptation_local_zh.md)记录 `0612fe3c` 的实现、命令契约和当时的待验场景。后续按 [ENV-05 实测范围](env05_linux_regression_zh.md)判断。
- 2026-12-15 的[首轮复核](functional_regression_zh.md#68-local-2026-12-15)和[运维专项回归](functional_regression_zh.md#69-local-2026-12-15)对应当时的脚本集合。新增接管场景见[接管与权限复测](functional_regression_zh.md#610-local-2026-12-15)。

## 真机环境记录

按执行时间登记。环境状态为当轮结束时的记录，复用前须重新确认。ENV-04 为已占用的候选编号。

| 编号与日期 | 环境、版本与资源状态 | 结论及例外 | 证据 |
| --- | --- | --- | --- |
| ENV-01 · 2026-11-21 | 华为云 cn-east-3，Ubuntu 22.04 双机，`c99592b1`，filesystem、Redis 8.6.3，已销毁 | 引擎、slot 迁移、RDB、ACL、QPS 与 FE 的历史功能通过。PITR 部分通过，HA、性能未跑 | [双机报告](functional_regression_zh.md#62-env-012026-11-21linux-双机filesystem-coordinator) |
| ENV-02 · 2026-11-28 | 华为云 cn-east-3a，Ubuntu 22.04.5 三机，`3a5890d4`（该 SHA 已随历史改写，当前对应 `f9d7524e`）加工作树，etcd 3.7.4、Redis 8.6.3。当轮保留主机和 etcd，业务组件已停 | 三成员故障场景通过，使用 HTTP 和 RBAC。单机套件另有同日阶段一、二记录 | [协调器 A6](etcd_3_7_coordinator_a6_zh.md) · [同日回归与性能记录](functional_regression_zh.md#65-linux-2026-11-28-host1阶段一linux-单机套件浏览器待本地直连) |
| ENV-03 · 2026-12-04 | 华为云 cn-east-3a，Ubuntu 22.04.5，三台中一台执行单机套件，`c667a504` 加修复与脚本工作树，Valkey 9.2.1，已销毁 | 引擎 A0–A8 功能与集成、镜像、迁移及远端 FE 已登记。A6 长稳、性能和 arm64 未验。保留一项 Linux 偶发失败、PITR S17 与浏览器跳过项 | [引擎逐项结果](valkey9_codis_server_zh.md#3-a0a8-逐项结果) · [镜像](proxy_mirror_zh.md) · [全量记录](functional_regression_zh.md#67-linux-2026-12-04-env-03valkey-921--proxy-命令镜像一期全量回归4-轮收敛) |
| ENV-04 候选 · 2026-12-06 | 华为云两台 `ac9.8xlarge.2`，Valkey 9.2.1，实际对照 `21f0b174` 与 `4d9c56eb`，已释放 | 首次基线无效，重跑取得部分有效 A/B 数据。微基准仍有未达项，V4/V5 中止、V6–V8 未执行。不能外推当前版本 | [性能执行记录](performance_10x_zh.md#13-执行记录) |
| ENV-05 · 2026-12-23 | Ubuntu 22.04.5，3 台 4 vCPU / 8 GiB。master `3733bc45`，干净工作树，Valkey 9.2.2，etcd 3.7.4。首轮测试进程已停，三机用于后续复验 | **失败**。单机分次去重 139 / 3 / 0 / 3。ego-browser 离线 83、远端交互 10 项完成，另有静态加载与指针路径问题。三机专项 8/9，数据机故障人工恢复，页面 4/5。未压测 | [首次套件及浏览器](functional_regression_zh.md#611-env-05--单机首轮) · [单机续跑](functional_regression_zh.md#612-env-05--单机续跑) · [三机与故障时间线](functional_regression_zh.md#613-env-05--三机故障首轮) |
| ENV-05 · 2026-12-23 修复复验 | 复用原三机，master `3733bc45` 加未提交修复，独立产品和存储。测试服务已清理 | host2 软关机期间自动提升成功，原拓扑恢复。Go 顶层 2100 / 0 / 0 / 14，Python 74/74，Playwright 离线 84/84、三机直连 5/5。公网异常与前端审计例外见报告，未重做全量验收 | [三机修复复验](functional_regression_zh.md#614-env-05--故障修复复验) |
| ENV-05 · 2026-12-23 三机复验 | 复用原三机和同一子网，`3733bc45` 加工作区修复 | 14 项功能及故障场景、ego-browser 5 页通过。HARD 验证的是保护和人工恢复 | [三机闭环](functional_regression_zh.md#615-env-05--三机保护与恢复) |
| ENV-05 · 2026-12-23 单机全量 | host1 自建单机集群，浏览器使用独立产品 | 首轮 138 / 1 / 0 / 3。并发 slot 迁移计数用例失败。ego-browser 完整离线 84/84，远端 10/10，另 7 项仅限服务器。PITR S17 补查单列 | [单机全量](functional_regression_zh.md#616-env-05--单机全量) |
| ENV-05 · 2026-12-23 后置门禁 | 同版运行程序，修复单个测试并独立编译 TLS 内核 | Go 顶层 2102 / 0 / 0 / 14，TLS 3/3。与首轮按 ID 去重 142 / 0 / 0 / 3。未做性能测试 | [后置 TLS 与门禁](functional_regression_zh.md#617-env-05--门禁与后置加密验证) |
| ENV-05 · 2026-12-23 三机补验 | 原三机和同一子网，独立命名空间 | 完整分区发现 slot 锁残留，修复后受控复验。另验多候选、全入口保护、Sentinel、跨机缓存和镜像 | [三机现场](functional_regression_zh.md#618-env-05--三机分区补验) |
| ENV-05 · 2026-12-23 首次业务和补验 | 单机主套件，异机恢复和跨机接收器单列 | 95 / 2 / 0 / 0。PITR 取消误报和后继锁冲突。后续补验含部署、观测、迁移、ego-browser 7/7 | [首次及定点](functional_regression_zh.md#619-env-05--业务首轮与专项补验) |
| ENV-05 · 2026-12-23 修复后业务 | 重新创建单机临时产品 | 97 / 0 / 0 / 0，含 S17 | [业务复验](functional_regression_zh.md#620-env-05--业务修复复验) |
| ENV-05 · 2026-12-23 最终构建和业务 | 重新构建当前版本，独立运维产品 | 104 / 0 / 0 / 1，另验非 TLS 运维 26/26 | [整轮复验](functional_regression_zh.md#621-env-05--最终构建与业务) |
| ENV-05 · 2026-12-23 最终 TLS | 单机独立加密内核及三机 etcd mTLS。测试服务已停，三台 ECS 和配套资源均已释放 | 门禁和 TLS 7 / 0 / 0 / 1，Go 2111 / 0 / 0 / 14。三机逐成员换证、Tracking 及分区恢复通过 | [最终验收](functional_regression_zh.md#622-env-05--最终门禁与加密验证) · [释放核验](env05_linux_regression_zh.md#云资源释放核验) |

[旧部署契约](deployment_contract_zh.md)和 [ENV-03 当轮清单](realmachine_checklist_zh.md)保留历史布局。压测工具的原始需求见[采集与样本判定要求](perf_harness_requirements_zh.md)。

## 状态定义

| 状态 | 含义 |
| --- | --- |
| 未验证 | 明确没有在真机上跑过，或只有本地回归 |
| 部分通过 | 真机上跑过主要路径，但有未闭环项、跳过项或未覆盖的场景 |
| 已通过 | 真机上验证通过，遗留项已闭环或有明确记录的接受理由 |
| 待确认 | 本索引没有记录，需负责人确认后填写 |

## 维护流程

按 [SOP 的判定口径](linux_validation_sop_zh.md#判定口径)与[归档要求](linux_validation_sop_zh.md#归档与维护)追加脱敏报告，在本页更新版本、拓扑、状态、遗留项和报告链接。部署、执行、回收与报告模板只在 SOP 维护。
