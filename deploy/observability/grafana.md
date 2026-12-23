# KibiKV Grafana 看板

这套模板服务于 KibiKV 原生 OpenTelemetry 指标。入口为 **KibiKV 00 · 全局总览**，UID 为 `kibikv-overview`。全部模板都在 `dashboards/`，压缩包中的 `otel_metrics_zh.md` 可以离线查询。仓库内的字典位于 `doc/shared/otel_metrics_zh.md`。

## 导入已有 Grafana

1. 添加 Prometheus 类型的数据源，指向可从 Grafana 访问的 VictoriaMetrics 根地址。配套开发栈使用 `http://127.0.0.1:8428`。先确认 Explore 能查询 `kibikv_process_uptime_seconds`。将数据源的采集间隔与实际导出周期对齐。
2. 进入 **Dashboards → New → Import**，逐个导入 `dashboards/` 内的 JSON，选择同一个目录。保留 UID 以便跨页跳转。如果同 UID 已存在，请先确认是否应当覆盖。文件预置和手动导入任选一种。
3. 打开总览，在「数据源」选择上一步的 Prometheus 数据源。模板默认选中配套环境的 `kibikv-metrics`，可改选其他 UID。选择产品和 Dashboard 实例，等两轮有效采集。确认采集帧有效、在线代理数和主库数符合当前拓扑。
4. 从顶部专题菜单下钻，确认时间和共用筛选项随页面传递。展开需要的分组。将鼠标移到面板标题旁的信息图标，可查原始指标、单位和计算边界。

## 文件预置

已有本机脚本会自动配置。其他环境可将 JSON 放入 Grafana 可读的独立目录，设置 Grafana 进程环境变量 `KIBIKV_DASHBOARDS` 指向该目录的绝对路径，将 `provisioning/dashboards/kibikv.yaml` 放入对应预置目录，再由管理员按环境流程加载。示例使用组织 1 和 KibiKV 文件夹。在共享环境先核对组织、目录和 UID。文件预置看板请另存副本后修改。

## 看板导航

| 编号 | 看板与用途 | UID |
| --- | --- | --- |
| 00 | 全局总览，识别时效与影响面 | `kibikv-overview` |
| 01 | 集群健康，对比产品的整体指标 | `kibikv-cluster` |
| 02 | 存储组与 slot，定位容量和热点 | `kibikv-topology` |
| 03 | 存储节点，核对角色、复制和内核状态 | `kibikv-server` |
| 04 | 持久化与内存，排查碎片和磁盘活动 | `kibikv-storage` |
| 05 | 代理入口，用地址查看 Dashboard 快照 | `kibikv-ingress` |
| 06 | 代理进程，按进程看采样、连接和镜像 | `kibikv-proxy` |
| 07 | Reactor 调度，检查队列和背压 | `kibikv-reactor` |
| 08 | 命令与策略，分开看规则、命令和错误码 | `kibikv-policy` |
| 09 | 控制面与 etcd，检查探测、锁和租约 | `kibikv-control` |
| 10 | 高可用与切换，核对故障确认、选举、主库地址和路由回执 | `kibikv-ha` |
| 11 | 数据迁移，检查作业进度和 Shake 读写 | `kibikv-migration` |
| 12 | 进程与遥测，按服务排查 SDK 导出与资源消耗 | `kibikv-runtime` |
| 13 | 主机与 etcd，按主机核对资源和仲裁观测 | `kibikv-infrastructure` |
| 14 | 备份与恢复，核对快照完整性与隔离目标执行 | `kibikv-recovery` |
| 15 | 业务入口可用性，逐入口和组核对验证键 | `kibikv-availability` |

13 和 15 需要额外采集。主机和 etcd 使用 `job=kibikv-node`、`job=kibikv-etcd`，两者都带 `product` 和 `host`。业务探测来自独立的 `kibikv-admin --cluster-plan=FILE --probe=metrics`，保留 `product`、`entry`、`group`。所有看板共用同一查询数据源。未接入的专题保持缺测。14 使用 Dashboard 原生观测，恢复记录仅在隔离目标侧可见。

## 读数与排障

- **空白面板**。先把产品和实例重置为 All，再把时间范围扩到进程的实际运行时段。只有 Proxy 和 Dashboard 带产品名。HA 与 Shake 通过自身实例筛选，进程与遥测看板按服务跨产品查询。演示链接选用独立的数据源与固定时间，查看真实数据时要同时切回正常数据源和近期时间。
- **标签匹配**。模板使用 `"kibikv.product"`、`"service.name"`、`"service.instance.id"` 等原生标签。示例查询为 `kibikv_monitor_qps{scope="cluster","kibikv.product"="demo-shop"}`。已改写标签名、指标名或直方图后缀的链路需要对应适配。旧的 `codis_` 抓取接口不提供完整数据。
- **层级重复**。产品、入口、组、节点可能描述同一份流量，每条资源查询都指定范围。不要将各层叠加。累计值的右轴虚线为每秒速率。多个实例先分别算速率再聚合。
- **主库地址核对**。在看板 10 按 Proxy 实例对照待复核组数、别名收敛次数和地址结果。待复核下降也可能是确认异主或接受新选举，需继续核对路由回执。
- **没有 P99**。检查样本数是否增加以及时间范围内是否至少有两个采样点。总和除以累计次数是累计均值。近期 P95、P99 由速率窗口内的直方图桶计算。GET 等请求的阶段分位数不能相加。
- **可选功能**。Reactor、在线诊断、热点采集、审计、主从压缩、etcd 登记和迁移作业各有启用或触发条件。无数据时保留缺测，不能直接判为健康。错误码、地址和规则标识按环境限制查看权限。
