# KibiKV Console 前端

本目录是 `kibikv-console` 的完整静态前端，使用 AngularJS 社区维护版、Apache ECharts 6.1.0 和现有 Go 反向代理，无额外前端构建步骤。业务页面通过 `Api` / `ClusterStore` 访问数据；只有显式添加 `?mock=1` 时才启用 `mock-api.js`，不会请求真实 Core。

## 共享 Core

使用原生多地址与登录模式时，按 UUID 显式授权。`core-ha.js` 展示 Master、候选、接管和审计，`tasks.js` 区分共享任务执行记录与本地队列。切换集群或重新选主后，按原节点和选主版本核对记录。参见[操作指南](../../../site/content/docs/operations/managed-core.md)。使用 `?mock=1#/kibikv-demo/leadership` 查看正常视图，使用 `?mock=1&scenario=partial#/kibikv-demo/leadership` 核对部分资源受限时的分组、候选和历史。模拟场景不执行真实选主和切换。控制器回归使用 `node cmd/console/testdata/managed-console.cjs`。

## 部署到真实集群

在仓库根目录构建并复制静态资源：

```bash
make kibikv-console
```

Makefile 只发布运行所需的脚本、样式、图标与第三方许可信息。直接用 `--assets-dir` 指向源码树时，Console 仍会在启动时缓存该目录中的全部文件。增加运行时依赖后，请同步更新 Makefile 中的 `CONSOLE_RUNTIME_ASSETS`。

建议先更新 Core，再更新 Console。旧客户端可以省略下面的校验字段，旧 Core 无法提供相应保护。

- ACL 整量提交携带编辑时的 `expected_revision`。遇到冲突会保留草稿并回读最新版本。
- Rebalance 执行携带 `expected_plan`。按 slot ID 升序拼接十进制 `sid=gid\n`，每项以换行结束，计算 SHA-256 小写十六进制摘要。Core 在写入锁内核对重新计算的计划。
- 迁移使用当前 KibiKV 拓扑时，端点携带已确认的 `expected_groups`。Core 解析分片时核对主库和 slot 范围。

沿用原有的 Core 列表或 coordinator 配置启动，例如：

```bash
./bin/kibikv-console \
  --core-list=/path/to/core-list.json \
  --listen=0.0.0.0:18080
```

也可将 `--core-list` 替换为新的 etcd 动态来源，例如 `--etcd=URL[,URL...]` 或 `--etcd-config=FILE`。打开 `http://<host>:18080/`。

开发时可直接使用源码目录，避免反复复制 assets：

```bash
go build -o /tmp/kibikv-console ./cmd/console
/tmp/kibikv-console \
  --assets-dir="$PWD/cmd/console/assets" \
  --core-list=/path/to/core-list.json \
  --listen=127.0.0.1:18080
```

## 内置 Mock 预览

无需 Core 即可检查所有页面和交互：

```bash
cd cmd/console/assets
python3 -m http.server 8765 --bind 127.0.0.1
```

访问：

```text
http://127.0.0.1:8765/?mock=1#/kibikv-demo/overview
```

可在地址中追加 `scenario` 参数检查异常状态，例如 `?mock=1&scenario=partial#/kibikv-demo/overview`：

| scenario | 用途 |
| --- | --- |
| `normal`（默认） | 正常、告警、异常资源及完整业务数据 |
| `empty` | 无资源空状态 |
| `error` | 首次加载和请求失败 |
| `forbidden` | 403 无权限状态 |
| `partial` | 部分指标缺失 |
| `submit-error` | 写入请求失败；表单保留输入，Rebalance 预览仍可用 |

Mock 包含 `kibikv-demo`、`kibikv-order`、`kibikv-cache` 三个集群，以及 Proxy、Group、Sentinel、slot 分片、ACL、QPS Limit、RDB Analysis、PITR 与数据迁移页面。新增、编辑、确认和任务轮询均产生可观察结果；数据迁移页额外覆盖 KibiKV 拓扑预览、停止/删除已结束的任务与按 `offset` / `max_bytes` 分页的增量日志；Mock 变更只保存在当前页面运行态，刷新浏览器后重置。

旧的 Mock 书签仍可使用。仅当 `mock=1` 时，路由将 `codis-demo`、`codis-order` 和 `codis-cache` 分别映射到同名的新示例，真实模式不重写集群名。图标来自[品牌源文件](../../../assets/brand/README.md)。管理账号模式下，登录页使用编译内嵌的字标和图标，不开放受保护的静态资源。

## 状态与监控数据

- 筛选、排序、分页、侧栏和监控布局等偏好按集群保存到 `localStorage`；认证信息不会写入偏好或操作记录。
- 抽屉详情和编辑不会改变原列表的筛选、分页或滚动上下文。
- 实时概览的趋势图使用当前浏览器会话采集的数据。历史监控独立读取 Core 的[本地快照](../../../doc/history_monitoring_zh.md)。未启用或缺测时显示空状态。
- 页面切换和组件销毁时会清理定时器与图表实例，并忽略迟到请求；容器尺寸变化后图表自动调整。

真实模式保留 `codis.console.` 前缀。Mock 偏好、操作记录和任务 ID 使用独立的 `codis.mock.console.` 前缀。拓扑快照在重新进入页面时最多复用 5 秒，浏览器切到后台时暂停定时采样。集群列表每 30 秒重新发现，首次为空或当前集群不在列表时先间隔 5 秒重试两次。

## 本地回归

**首选 Ego Lite（`ego-browser`）。** 按本页的本地启动方式打开 Mock 或临时集群，依据[浏览器用例](../../../scripts/validation/browser/README.md)核对页面状态、操作反馈、请求失败及恢复。截图、窄屏和交互检查也优先使用同一任务空间。Linux 远端直连与证据要求见[验证 SOP](../../../doc/validation/linux_validation_sop_zh.md#本地-runner-执行)。

仅在首选工具不可用、无法覆盖所需操作或用户指定时，使用备用 Playwright。已安装其依赖和 Chromium 后，以下命令从仓库根目录启动拦截网络请求的离线回归，无需集群。

```bash
cd scripts/validation/browser
./node_modules/.bin/playwright test tests/console.spec.js --reporter=list
```

## 控制台截图

[登录页](../../../doc/pictures/console-login.png)使用临时 HTTPS 账号。以下图片由构建后的 Console 提供，数据来自内置 Mock。

[总览与历史监控](../../../doc/pictures/console-overview.png) · [Proxy](../../../doc/pictures/console-proxies.png) · [Group](../../../doc/pictures/console-groups.png) · [slot](../../../doc/pictures/console-slots.png) · [Sentinel](../../../doc/pictures/console-sentinels.png) · [窄屏导航](../../../doc/pictures/console-mobile.png)

需要复现既有批量截图脚本时，安装其 Playwright 依赖、Chromium 及 OpenSSL 后，在仓库根目录运行 `make kibikv-console` 和 `node scripts/brand/capture.cjs` 可更新这组截图。脚本仅监听回环地址，创建一次性自签证书和临时账号，使用空 Core 清单。也可按顺序传入 Console 可执行文件和截图输出目录。

另四张演练截图可用 Ego Lite 打开[用户指南中的 Mock 场景](../../../site/content/docs/quick-start/console.md)重拍。在「采样缺口」中拍摄[监控链路](../../../doc/pictures/console-monitor.png)，展开「Mock 演练」拍摄[场景选择器](../../../doc/pictures/console-walkthrough.png)。在「备份过期」中拍摄[备份归档](../../../doc/pictures/console-backup.png)。在「slot 迁移积压」中点击「生成结果核对单」后拍摄[变更记录](../../../doc/pictures/console-record.png)。

## 图表依赖

实时概览、历史监控、资源详情和容量分析通过 `ui.js` 的 `trendChart` 共享 SVG 渲染器。页面加载仓库内的 `echarts.common.min.js`，无需访问 CDN。缺测值保留断点，历史同期数据用虚线展示，橙色竖线标记事件。

只在核验或升级前端依赖时使用 npm。核验维护版使用 Node.js 20 及以上。将本目录的 `package.json` 和 `package-lock.json` 复制到空临时目录，在那里执行 `npm ci --ignore-scripts --no-audit --no-fund`。不要在源码目录直接执行，避免覆盖其他已跟踪的静态依赖。升级后替换整套静态目录并重启，不能只覆盖同名脚本。分发检查会拒绝残留的旧版 `node_modules/angular`。

从临时目录的 `node_modules/` 按原相对路径核对以下文件。更新依赖时还应检查上游新增的声明，更新锁文件、[第三方声明](../../../THIRD_PARTY_NOTICES.md)及 `CONSOLE_RUNTIME_ASSETS`，执行 `make kibikv-console` 和[浏览器回归](../../../scripts/validation/browser/README.md)。

- `@brickhouse-tech/angular-lts/angular.min.js`、`@brickhouse-tech/angular-lts/LICENSE`，另保留源码树中的 `package.json`。许可证仅去掉文件末尾多余空行。
- `echarts/dist/echarts.common.min.js`、`echarts/LICENSE`、`echarts/NOTICE`、`echarts/licenses/LICENSE-d3`
- `zrender/LICENSE`、`tslib/LICENSE.txt`、`tslib/CopyrightNotice.txt`
- `echarts`、`zrender`、`tslib` 的 `package.json` 只在源码树中保留，便于核对来源和版本

## 代码结构

- `console.js`：格式化、偏好、路由、真实 API 和集群状态。
- `shell.js`：顶部导航、可折叠侧栏与工作区。
- `ui.js`：指标卡、状态标签、筛选、表格、图表、抽屉、确认、Toast 和空状态。
- `css/main.css`：集中设计变量、组件外观、响应式和减少动效适配。
- `overview.js`、`resources.js`、`resource-detail.js`、`slots.js`、`acl.js`、`qps-limit.js`、`rdb-analysis.js`、`pitr.js`、`data-migration.js`：业务页面。
- `mock-api.js`：可替换的 Mock 数据层。
