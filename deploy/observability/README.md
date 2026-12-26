# Mac 原生观测环境

面向 Apple Silicon Mac 的本地功能验证。脚本直接运行五个原生程序，使用 macOS 自带的 curl、bsdtar、ps 和 Python 3.9 以上版本的标准库。首次安装需要访问 GitHub 发布服务和 Grafana 下载站。无需管理员权限、全局安装或常驻系统服务。

## 历史兼容检查

[只读基线](testdata/0f363650.json)来自同仓改动前提交。每行保留作用域、单位、类型、来源、标签、看板及说明与趋势查询的 SHA-256 前 96 位。告警模板源自该提交的 Go 序列化输出。`python3 -B -m unittest discover -s deploy/observability` 执行[契约检查](test_contract.py)，`go test ./pkg/telemetry ./pkg/alert` 核对旧桶、单位、实际事件及告警。例行检查不刷新历史。新枚举和标签先评估序列预算，再更新当前指标字典、生成物和测试。支持范围变更须另行记录版本与评审。

用 `python3 -B deploy/observability/replay.py /本机路径/victoria-metrics-prod` 在临时目录启动回环实例并执行旧查询。按旧指标、新旧指标同时出现、停发新增指标三个时间段导入合成样本，以限定时间窗的原始点数确认导入可见。分别核对旧查询、实例切换和新增路径序列，不读取现有服务的数据。脚本退出时关闭本轮进程，释放临时目录。未安装可执行文件时该项待验。此检查不经过 Collector 或 Grafana，传输和界面另验。

## 启动与验证

在仓库根目录执行。首次 `start` 自动补齐缺失的程序和 Grafana 签名日志插件。如需提前准备，可单独运行 `python3 deploy/observability/stack.py download`。

```sh
python3 deploy/observability/stack.py start
python3 deploy/observability/stack.py status
python3 deploy/observability/stack.py verify
```

- `status` 同时检查本目录保存的进程身份和服务就绪状态。全部就绪时退出码为 0。已经健康的实例会被复用。
- `verify` 检查 Grafana 三个数据源并逐一读取已预置的 KibiKV 看板，再向本机 Collector 的 OTLP/HTTP 入口各发送一个合成指标、日志和 Span。三个后端都能读回本轮样本时输出 trace ID。指标名为 `kibikv_otel_probe`，服务名为 `kibikv-probe`。检查 gRPC 端口连通性时不发送业务请求。
- 在 [Grafana](http://127.0.0.1:3000) 用 `admin` 登录，初始密码存放在本目录的 `.runtime/grafana-admin-password`，仅当前用户可读。选择 Explore 后切换数据源。若已在 Grafana 内更改密码，可通过环境变量 `KIBIKV_GRAFANA_PASSWORD` 为 `verify` 提供新密码，脚本不会写回该值。
- 结束开发后执行 `python3 deploy/observability/stack.py stop`。脚本核对命令行与进程启动时间后发送 SIGTERM。停止保留数据和密码，可再次运行 `start`。不需要在终端保持前台任务。

启动环境只运行接收和查询服务。要验证 [KibiKV 原生 SDK](../../doc/opentelemetry_zh.md)，请在新的终端中确认没有逐信号地址或凭据覆盖本机设置，再执行以下功能测试。它们在回环地址启动临时 Proxy、Core 和测试后端，使用内存协调器，无需业务集群。

```sh
env KIBIKV_OTEL_ENABLED=true KIBIKV_OTEL_SAMPLE_EVERY=1 \
  OTEL_EXPORTER_OTLP_PROTOCOL=grpc OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4317 \
  go test -mod=readonly -count=1 ./pkg/topom -run '^Test(HistoryAPI|TrafficCandidateMemory)$'
```

这条命令把环境变量限制在测试进程，采样比例只适用于少量测试请求。换用 HTTP 时同时将协议改为 `http/protobuf`、端口改为 `4318`。测试通过后还要检查接收端。等待写入可见，在最近五分钟内查找以下内容。

- VictoriaMetrics 查询 `kibikv_monitor_proxies_online` 和 `kibikv_proxy_request_duration_seconds_count{command="GET",stage="total"}`。
- VictoriaLogs 查询 `_time:5m service.name:="kibikv-proxy" "process.started"`。
- VictoriaTraces 选择服务 `kibikv-proxy`、操作 `redis GET`。按 `service.instance.id` 核对指标、日志和链路来自同一实例。两个测试会分别启动新实例。

日常部署的启用与关闭方式见[用户指南](../../site/content/docs/monitoring/history.md#接入-opentelemetry)。

## Grafana 看板

启动时自动读取 [16 张看板](dashboards/) 和[预置配置](provisioning/dashboards/kibikv.yaml)。打开 [KibiKV 总览](http://127.0.0.1:3000/d/kibikv-overview)，从顶部切换专题。面板提示与[指标字典](../../doc/shared/otel_metrics_zh.md)共用同一份说明。逐页截图和排查步骤见[用户站的 Grafana 看板图解](../../site/content/docs/monitoring/grafana.md)。其他环境的导入和变量见 [Grafana 使用指南](grafana.md)。

若只需要查看完整布局，在没有运行本机服务时执行下面的命令。

```sh
python3 -B deploy/observability/stack.py start --demo
```

使用命令输出的样例 URL，保持 `KibiKV Demo` 数据源和链接里的绝对时间窗口。该选项用已下载的原生 VictoriaMetrics 在 `127.0.0.1:18428` 额外启动一个独立实例，使用 `.runtime/data/demo`，保留两天。样例直接写入演示库，既有 OTLP 出口和常规数据源不变。样例只覆盖生成时刻之前一小时，不在后台持续写入。再次运行相同命令可生成新窗口。若只启动过普通环境，先在允许中断时停止，再以演示模式启动。运行中 `status` 和 `stop` 都会识别演示实例。

正常使用时把数据源切回 `VictoriaMetrics`，重置集群、实例和时间范围。默认启动不会创建演示进程。首次加装模板需要重启本机 Grafana，之后由文件预置自动刷新。

维护模板前先按[变更时的指标检查](../../doc/opentelemetry_zh.md#变更时的指标检查)核对统计口径和新增指标需求。修改共享字典或生成器后，在仓库根目录重新生成并校验模板。不要直接编辑生成的 JSON。

```sh
python3 -B deploy/observability/dashboards.py
python3 -B deploy/observability/dashboards.py --check
python3 -B deploy/observability/dashboards.py --check --bundle deploy/observability/.runtime/exports/kibikv-grafana.zip
python3 -B -m unittest discover -s deploy/observability
```

## 本机入口

| 组件 | 本机入口 | 作用 |
| --- | --- | --- |
| Collector | `127.0.0.1:4317`、`http://127.0.0.1:4318` | OTLP/gRPC 和 OTLP/HTTP。HTTP 信号路径为 `/v1/metrics`、`/v1/logs`、`/v1/traces`。健康检查用 `13133` |
| VictoriaMetrics | [VMUI](http://127.0.0.1:8428/vmui/) | 指标写入与查询，Grafana 使用 Prometheus 数据源 |
| VictoriaLogs | [日志查询](http://127.0.0.1:9428/select/vmui/) | LogsQL，Grafana 使用 VictoriaLogs 数据源插件 |
| VictoriaTraces | [链路查询](http://127.0.0.1:10428/select/vmui/) | 按 trace ID 查询，Grafana 使用 Jaeger 兼容接口 |
| Grafana | [本地界面](http://127.0.0.1:3000/) | 预置上述三个数据源 |

所有入口仅绑定 IPv4 回环地址。接收器和 Victoria 查询端未配置鉴权，仅供本机可信开发环境使用。不要写入生产密钥或原始业务数据。

## 文件与排障

- [包清单与安装](packages.py) 固定官方发布 URL 与 SHA-256。下载中断可重试，校验失败拒绝解包。更新版本前先停旧进程，再核对上游摘要、解包结构、签名插件和配置兼容性。
- [启动器](stack.py) 把安装包、解压目录、日志和数据分别放在 `.runtime/downloads/`、`.runtime/packages/`、`.runtime/logs/`、`.runtime/data/`。Git 忽略整个 `.runtime/`。当前版本在本机安装后含下载缓存约 2.6 GiB，另预留数据空间。安装成功后可以在停机时清理下载缓存，已安装的程序仍可离线启动。
- 三个 Victoria 后端都保留两天数据。[VictoriaLogs](https://docs.victoriametrics.com/victorialogs/#retention-by-disk-space-usage) 和 [VictoriaTraces](https://docs.victoriametrics.com/victoriatraces/#retention-by-disk-space-usage) 另设独立的磁盘清理阈值，每库 5 GB（5,000,000,000 字节）。两者定期清理旧日分区，至少保留最近两天的分区，实际占用可能超过阈值。运行时可在各自的 `/flags` 中核对 `-retention.maxDiskSpaceUsageBytes`。
- 当前 VictoriaMetrics 不支持按占用字节清理。`-storage.minFreeDiskSpaceBytes` 保护的是磁盘剩余空间，沿用默认值。进程日志、Grafana 数据库、安装包和整个 `.runtime/` 没有统一容量上限。不要随代码分发数据、密钥和运行记录。
- 端口冲突时先确认占用者。启动部分失败时只回收本次新增的进程。PID 被复用、记录损坏或启动命令不符时脚本拒绝停止对应进程，核查该目录的 PID 记录和实际进程后再处理。不要按进程名批量终止。
- 配置入口为 [Collector](otelcol.yaml) 和 [Grafana 数据源](provisioning/datasources/local.yaml)，修改后先停再启。若有信号未读回，先查 `.runtime/logs/collector.log` 和相应后端日志。Grafana 在 macOS 上可能记录读取 Linux `/proc` 失败，另以服务健康检查和数据源读回判断可用性。
- [合成样本与查询](smoke.py) 只访问回环地址。脚本离线测试可用 `python3 -B -m unittest discover -s deploy/observability`。Mac 上的合成验证不计入 KibiKV Linux 验收。

## 远端 S3 的边界

本脚本不读取 S3 凭据，也不向远端发送采样。根据 [Victoria 官方存储说明](https://docs.victoriametrics.com/victoriastack/quick-start/)，这三个后端把在线数据保存在文件系统，S3 适用于备份。把 `-storageDataPath` 改为桶地址不能让它们直接在桶里读写查询。[Grafana](https://grafana.com/docs/grafana/latest/setup-grafana/configure-grafana/#database) 另需 SQLite、MySQL 或 PostgreSQL 保存账号和看板。

| 目标 | 可行路径 | 仍需维护的状态 |
| --- | --- | --- |
| 仅保留原始遥测归档 | [Collector 的 AWS S3 exporter](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/v0.167.0/exporter/awss3exporter/README.md) 可分别写出三种信号，该版本均为 alpha | 对象文件仍需查询引擎或回灌，不能直接替代 Grafana 的三个数据源 |
| 三种信号的长期数据都放 S3 并支持在线查询 | 更换后端为 [Mimir](https://grafana.com/docs/mimir/latest/configure/configure-object-storage-backend/)、[Loki](https://grafana.com/docs/loki/latest/configure/examples/configuration-examples/#2-s3-cluster-exampleyaml)、[Tempo](https://grafana.com/docs/tempo/latest/configuration/hosted-storage/s3/)，隔离各自的桶或前缀，重配导出和查询 | 各服务仍有运行期状态，按部署模式准备写前日志、索引和缓存，另保留 Grafana 数据库 |
| Mac 不保存观测数据 | 将查询后端和 Grafana 放到远端，Mac 仅保留开发程序和本机 Collector，向受保护的远端 OTLP 入口发送 | 远端承担存储、权限、保留策略和查询，网络中断期间需明确队列和丢弃策略 |

以上为存储选型说明，当前本机配置只写本地。KibiKV [RDB 归档](../../doc/backup_zh.md) 的 S3 配置独立于这套环境。

## 独立观察与复盘

[外部采集约定](../../site/content/docs/monitoring/availability.md)给出从清单到专用键、文本指标和独立规则的步骤。`rules.py` 读取 Admin 离线输出生成 YAML，默认只包含业务读回与缺测，原生 OTLP 心跳、主机、etcd 和磁盘预算均显式选择。`timeline.py` 只分析已保存的逐轮 JSON 和业务对账证据，详见[恢复目标](../../site/content/docs/operations/resilience.md)。两者只依赖 Python 标准库，不启动后台进程。未接入外部采集时专题 13 和 15 保持缺测。

模板生成同时维护告警到面板的映射 `pkg/alert/panels_gen.json`。运行 `dashboards.py --check` 检查静态模板和映射，运行 `python3 -B -m unittest discover -s deploy/observability` 校验指标覆盖、演示数据、链接变量、缺测及复盘输入。
