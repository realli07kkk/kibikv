# Mac 原生观测环境

面向 Apple Silicon Mac 的本地功能验证。脚本直接运行五个原生程序，使用 macOS 自带的 curl、bsdtar、ps 和 Python 3.9 以上版本的标准库。首次安装需要访问 GitHub 发布服务和 Grafana 下载站。无需管理员权限、全局安装或常驻系统服务。

## 启动与验证

在仓库根目录执行。首次 `start` 自动补齐缺失的程序和 Grafana 签名日志插件。如需提前准备，可单独运行 `python3 deploy/observability/stack.py download`。

```sh
python3 deploy/observability/stack.py start
python3 deploy/observability/stack.py status
python3 deploy/observability/stack.py verify
```

- `status` 同时检查本目录保存的进程身份和服务就绪状态。全部就绪时退出码为 0。已经健康的实例会被复用。
- `verify` 检查 Grafana 三个数据源，再向本机 Collector 的 OTLP/HTTP 入口各发送一个合成指标、日志和 Span。三个后端都能读回本轮样本时输出 trace ID。指标名为 `kibikv_otel_probe`，服务名为 `kibikv-probe`。检查 gRPC 端口连通性时不发送业务请求。
- 在 [Grafana](http://127.0.0.1:3000) 用 `admin` 登录，初始密码存放在本目录的 `.runtime/grafana-admin-password`，仅当前用户可读。选择 Explore 后切换数据源。若已在 Grafana 内更改密码，可通过环境变量 `KIBIKV_GRAFANA_PASSWORD` 为 `verify` 提供新密码，脚本不会写回该值。
- 结束开发后执行 `python3 deploy/observability/stack.py stop`。脚本核对命令行与进程启动时间后发送 SIGTERM。停止保留数据和密码，可再次运行 `start`。不需要在终端保持前台任务。

这是独立的接收和查询环境。启动它不会运行 KibiKV、开启业务采样、抓取管理接口或自动接入 SDK。现有产品的指标通道见[历史监控](../../doc/history_monitoring_zh.md)。用开发程序接入时，选择一个本机 OTLP 入口即可。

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
