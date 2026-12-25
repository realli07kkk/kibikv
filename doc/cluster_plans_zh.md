# 集群清单与就绪核对

[六份可运行输入](../deploy/plans/)同时作为[用户站场景](../site/content/docs/deployment/plans.md)和 [Admin 用例](../cmd/admin/cluster_plan_test.go)的事实来源。按用途解释布局，保持现有组件配置、单组件预检和 etcd 检查独立。清单不写回配置或元数据，没有 SSH、安装、注册和故障注入步骤。

- 版本 1 使用 `product`，版本 2 使用 `cluster_name`。输入和输出各保留该版本唯一的字段，禁止跨版本混用。两者共用原拓扑、域和端口校验。见[兼容测试](../cmd/admin/cluster_plan_test.go)。
- [解析与核对](../cmd/admin/cluster_plan.go)使用严格 JSON，最多 1 MiB、512 个具体主机 IP、1024 段闭区间。先核对身份、地址、端口、故障域、唯一主库、声明的副本和覆盖。HA、加固和观测示例要求至少三个奇数 etcd 成员、不同域的入口和跨域副本。启用 Sentinel 时至少覆盖三个域。隔离目标禁止副本、入口和 Sentinel。输出最多 128 项，优先保留阻断错误并记录省略总数，拒绝回显不可信文件和后端错误。warning 不改变通过标记。
- [Admin 参数](../cmd/admin/args.go)只允许附加显式 Core。离线在初始化遥测之前返回。在线要求指定地址与清单匹配，以清单集群身份发起一次鉴权 GET，复用 `admin.core` 遥测。失败不转为离线成功。
- [Recovery](../pkg/topom/recovery.go) 仅在 `placement=1` 返回同一拓扑快照中的各个 slot 的属主、入口地址、Sentinel 列表及有限能力标记。沿用单轮互斥、八个执行器、四秒总截止和持锁复核。普通请求不返回 placement。INFO 新增加载、全量同步状态，读取实际角色、复制历史和位点。入口必须确认进程、接流和路由摘要，未确认动作、缺字段、旧协议、采样变更均阻断。单次异步位点差只提示，不能推断 RPO 或强一致性。
- [集成测试](../pkg/topom/recovery_test.go)核对实际 Proxy 路由、鉴权和同轮布局。Admin 测试核对六套模板、未知输入、错误目标、缺失证据和单次只读访问。未对外部 etcd 成员、Console 登录、真实故障域、业务端重连或隔离空库作在线结论。另见[接管后待核对事项](../site/content/docs/operations/recovery.md)及[场景对照](../site/content/docs/deployment/plans.md)。

[ENV-05 三机核对](validation/env05_linux_regression_zh.md#环境与边界)使用同一子网的三个独立主机，手工对照离线清单和在线结果。双组交叉复制、两入口在线租约、业务 slot 与客户端发现、4 路探针都在故障前后核对。[后续补验](validation/env05_linux_regression_zh.md#部署与观测)另核对跨机 Webhook 回执。三台位于同一可用区，未覆盖跨区故障和实际通知平台。

## 独立观察点

- [业务探测](../cmd/admin/probe.go)和[用例](../cmd/admin/probe_test.go)以 `--probe=keys|sample|metrics` 复用离线清单与 [sharding.Slot](../pkg/sharding/hash.go)。只接受具体 IP 的业务端口，按一组一个固定标签计算，忽略无 slot 的组。每个组合一个临时连接，校验专用键，凭据从环境加载。仅在显式探测时建连，不接 Core，不生成遥测依赖。并发 4、每对 2 秒、全程 12 秒，预算耗尽只发布时间与覆盖，不伪造零延迟。入口与主机的 IPv6 一律使用规范短写，产物使用集群、入口和组的固定标签，不包含身份或键值。
- [外部规则](../deploy/observability/rules.py)读取离线清单输出，按预期目标检测单点缺测、全部入口明确读回失败、主机和 etcd 采样、进程心跳及投递失败。目标清单不以监控库当前仍有样本的集合替代。告警路径与[用户手册](../site/content/docs/monitoring/availability.md)固定对照。判定告警引擎、外部通知和跨网业务可达需要独立证据。
- [时间线](../deploy/observability/timeline.py)在本地读每轮样本，按清单逐入口和组严格对照，拒绝漏组、重复、乱序和混入其他集群。跨故障起点的连接不计首次恢复。缺乏基线、采样断裂、未知状态、二次失败或无后续业务验收均限制结论。RPO 只依赖独立对账与连续水位。参见[故障矩阵](../site/content/docs/operations/resilience.md)和[回归用例](../deploy/observability/test_availability.py)。报告不包含集群名或地址。
- 本地功能核对使用 macOS 回环地址、独立临时 etcd 3.7.4 与内嵌 Valkey 9.2.2，按演示、开发两份清单替换为临时端口。观察归属变化、同步完成态 `synced` 和新连接专用键读回。按每份布局取缺键、读回和连续确认样本，将真实样本传给复盘工具。用模拟起点标记分析窗口，未提供应用验收和写入流水，RTO 与 RPO 均保持未知。该结果不覆盖多机隔离、切换时延、故障注入或生产验收。
