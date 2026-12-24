# KibiKV Console 浏览器验证

**首选 Ego Lite（`ego-browser`），Playwright 仅作备用。** 本目录的九份 spec 维护用例、数据准备、页面预期和清理要求。Linux 真机按[统一 SOP](../../../doc/validation/linux_validation_sop_zh.md#本地-runner-执行)操作和归档。用户明确指定某种工具时遵守指定范围。

## 首选 Ego Lite

- 本机使用 `ego-browser` 技能，先读 `ego-browser skill` 的当前指引。用专用任务空间打开[本地控制台](../../../cmd/console/assets/README.md#本地回归)或已确认的临时产品。按需查看页面快照、请求与错误提示。没有必要安装备用工具。
- 参照下方目录定位用例，逐项检查页面、业务前后状态和清理结果。离线拦截场景必须具备相应模拟数据和响应，打开 Mock 首页只能计为页面冒烟。`@serverOnly` 还要由集群机准备数据。见[七项实测边界](../../../doc/validation/env05_linux_regression_zh.md#控制台七项补验)。
- 现有 `*.spec.js` 是 Playwright 格式，Ego Lite 的操作接口遵循技能指引。按相同场景编号留存结果，不能把阅读脚本或运行接口检查记为浏览器通过。发生页面断言失败时先保留现场并排查，重试前确认写入结果。

## 备用 Playwright

Ego Lite 不可用、所需操作不受支持，或用户指定 Playwright 时，可按下方说明运行相应 spec。记录切换原因，单独保留失败证据，按场景去重。`run_suite.py --with-browser` 和 `--only browser` 均显式调用该备用工具，使用 Ego Lite 时无需传入。

备用套件使用 CommonJS 和 `@playwright/test`，无构建步骤。既有验证环境为 Playwright **1.65.1** 和 Chromium **159.0.8154.6**（build 1255）。

## 目录结构

```
scripts/validation/browser/
├── README.md
├── package.json          # private; @playwright/test pinned to 1.65.1
├── env.js                # 新旧环境变量兼容
├── playwright.config.js  # serial chromium project, list + json reporter
├── fixtures/
│   └── sample.rdb        # 5-key RDB saved by codis-server (REDIS0013, ~0.4 KB)
└── tests/
    ├── helpers.js          # context/env resolution, Console navigation, core API, page errors
    ├── console.spec.js     # 静态资源、Mock 与拦截请求的离线回归
    ├── console-smoke.spec.js    # Overview / Security / RDB Analysis / PITR / 数据迁移（5 个页面）
    ├── acl.spec.js         # add + delete an ACL user, API cross-check
    ├── cache-rules.spec.js # 从热键候选灰度启用、检查命中并撤销
    ├── diagnostics.spec.js # 延迟、热力图、双端采样、二进制键、脱敏与清空
    ├── qps-limit.spec.js   # proxy QPS limit 0 -> 3 -> 0
    ├── pitr.spec.js        # invalid ts, successful 9-step job, detail drawer, delete
    ├── migration.spec.js   # scan job from a throwaway standalone Redis, Console list check
    └── rdb-analysis.spec.js# upload analysis + remote-fetch analysis
```

## 前置条件

**Linux 真机的部署、访问控制、远端执行和报告统一见 [SOP 的远端浏览器章节](../../../doc/validation/linux_validation_sop_zh.md#远端浏览器)。** 本页只维护用例和开发机调试方法。

备用运行器使用本地 Node.js 20+、npm 和 Chromium。离线用例不需要服务进程。同机联调开发需要一套带 Console 的一次性集群和可执行的 `bin/valkey-cli`（或 `KIBIKV_REDIS_CLI`）。

## 安装备选依赖

```bash
cd scripts/validation/browser
npm ci
npx playwright install chromium
```

使用已提交的 `package-lock.json`。`node_modules/`、`test-results/` 和 `playwright-report/` 已忽略。

## 运行备用套件

先用离线套件核对 KibiKV 品牌、路由、Mock、资源和交互。无需 Core，也不会连接现有集群。默认读取源码资源，可改用构建后的目录。

```bash
npx playwright test tests/console.spec.js
KIBIKV_CONSOLE_ASSETS="$PWD/../../../bin/assets" npx playwright test tests/console.spec.js
```

[控制台截图脚本](../../../cmd/console/assets/README.md#控制台截图)另用本地临时 Console 核对登录、图标、帮助、窄屏和静态资源。以下联调用例会改动测试数据、管理配置和进程状态，仅限一次性验证集群。

备用套件可从本地一次性集群清单读取 Console URL、产品、Core 地址、xauth、RDB 文件和 PITR 主库。

```bash
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test
```

Linux 远端测试使用 [SOP](../../../doc/validation/linux_validation_sop_zh.md#远端浏览器) 中的专用输入文件，不改写主机原始清单。

Playwright 标准远端模式跳过 `@serverOnly`。另一次 [ENV-05 专项](../../../doc/validation/env05_linux_regression_zh.md#控制台七项补验)通过 ego-browser 操作控制台，由 ECS 提供本地命令、迁移源和 RDB 文件，7 项实测另计。

单独运行时，配置中的 `PLAYWRIGHT_JSON_OUTPUT_NAME` 默认指向 `test-results/results.json`。
通过 `run_suite.py --with-browser` 或 `--only browser` 运行时，套件为本轮指定独立的 `.runtime/realmachine/browser-<suite-run-id>.json`，并以本轮清单确定 Console、Core、产品、xauth 和 PITR 目标。实际清单以 `npx playwright test --list` 为准，当前分组数量和远端跳过项见 [Linux SOP](../../../doc/validation/linux_validation_sop_zh.md#本地-runner-执行)。

### `@serverOnly`

标题带 `@serverOnly` 的用例需要**集群机上的** `valkey-cli` 与
`127.0.0.1:<server port>` 直连，仅用备用 Playwright 从开发机直连 EIP 时缺少这些依赖。

* `cache-rules.spec.js` 在本地测试集群 DB 1 写入临时键，启动采样并验证单 Proxy 规则，结束后撤销并清理
* `diagnostics.spec.js` 在本地测试集群生成临时键，暂时调整后端 HOTKEYS 参数，结束时清除采样和键并还原参数
* `pitr.spec.js` — marker window（写 key、验证 `before` 存在 / `after` 消失）
* `rdb-analysis.spec.js` — upload（种子 key + `SAVE`）与 remote-fetch
* `migration.spec.js` — 在 Playwright 所在机起一次性 `kibikv-server` 作为迁移源，远端 core 不可达

远端模式由 `KIBIKV_REMOTE=1` 或清单顶层 `listen == "0.0.0.0"` 触发。新增用例如果必须访问集群机本地工具、文件或后端端口，应在标题标记 `@serverOnly` 并用 `test.skip(ctx.remote, SERVER_ONLY_SKIP)` 保留原因。远端可用用例应能由本地开发机直连 Console 和 Core 执行。

单个 spec（每个 spec 都可独立运行并自行复位状态）：

```bash
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/console-smoke.spec.js
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/acl.spec.js
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/qps-limit.spec.js
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/pitr.spec.js
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/migration.spec.js
KIBIKV_CLUSTER=/path/to/cluster.json npx playwright test tests/rdb-analysis.spec.js
```

npm 快捷命令：`npm test`、`npm run test:smoke`、`npm run test:acl`、
`npm run test:qps`、`npm run test:pitr`、`npm run test:rdb`。

JSON 报告写入 `test-results/results.json`；`list` reporter 把每个测试的
结果打印到终端。必须 `workers: 1`：所有 spec 共用同一个在线集群，并会改动
ACL/QPS/PITR/RDB 状态。

## 环境变量

`env.js` 优先读取非空的 `KIBIKV_*`。`CONSOLE_*` 和 `CORE_*` 先回退到 `KIBIKV_FE_*` 和 `KIBIKV_DASHBOARD_*`，再回退到 `CODIS_FE_*` 和 `CODIS_DASHBOARD_*`。其他变量回退到同后缀的 `CODIS_*`。`tests/helpers.js` 负责解析集群信息。

| 变量 | 用途 | 默认值 |
| --- | --- | --- |
| `KIBIKV_CONSOLE_ASSETS` | 离线测试使用的静态资源目录 | `cmd/console/assets` |
| `KIBIKV_CONSOLE_SNAPSHOTS` | 离线测试截图目录 | 默认不写入 |
| `KIBIKV_CLUSTER` | `setup_cluster.py` 生成的 `cluster.json` 路径。推荐使用：可推导下方全部取值。 | 未设置 |
| `KIBIKV_CONSOLE_URL` | Console 基础 URL，例如 `http://127.0.0.1:51563`。 | `cluster.console.url`，否则 `http://127.0.0.1:8080` |
| `KIBIKV_PRODUCT` | KibiKV product 名。 | `cluster.product`，否则 `kibikv-validation` |
| `KIBIKV_CORE_ADDR` | 直连 API 使用的 core `host:port`。 | `cluster.core.addr`，否则 `127.0.0.1:18080` |
| `KIBIKV_XAUTH` | Core xauth token。 | product 匹配时为 `cluster.xauth`，否则 `sha256("Codis-XAuth-[<product>]")` 前 32 位 hex |
| `KIBIKV_RDB_FILE` | upload 用例使用的本地 RDB 文件。相对路径按当前工作目录解析。 | 第一个 Group Master 的 `<dir>/<dbfilename>`；文件不存在时执行一次 `valkey-cli SAVE`；都拿不到时回退到仓库样本 `fixtures/sample.rdb` |
| `KIBIKV_PITR_MASTER` | PITR 的目标 `host:port`。 | `cluster.json` 中第一个 `aof: true` 的 Group Master |
| `KIBIKV_EXPECT_PITR` | 未提供功能清单时，设为 `0` 要求闪回页显示未启用且禁止新建。三机取值见 [Linux SOP](../../../doc/validation/linux_validation_sop_zh.md#本地-runner-执行)。 | 优先使用清单中的 `features.pitr`，否则默认检查任务摘要 |
| `KIBIKV_REDIS_CLI` | `valkey-cli` 二进制覆盖（本地默认不变）。 | `<repo>/bin/valkey-cli`（兼容旧的 `REDIS_CLI`） |
| `KIBIKV_REMOTE` | 显式置 `1` 强制远端模式（`@serverOnly` 用例 skip），本次 Chromium 进程直连，避免系统代理返回错误页。 | 清单顶层 `listen == "0.0.0.0"` 时也跳过服务器专用项，浏览器网络设置仍遵循系统 |

也接受 `KIBIKV_REPO` 作为仓库根覆盖；未设置时仓库取自 `cluster.json` 或
`helpers.js` 所在位置。`loadContext()` 还会暴露 `repo` 和 `rdbMaster`
（持有默认 `<dir>/<dbfilename>` RDB 文件的 Group Master），供 RDB spec 使用。

`KIBIKV_CONSOLE_URL` 是 `playwright.config.js` 中 `use.baseURL` 唯一使用的值。
helpers 始终用 `KIBIKV_CLUSTER`／上述变量拼绝对 URL，因此只给 cluster 也能
运行，无需改配置。

## Console 路由：`forward` 与 URL hash

已对照 `cmd/console/assets/console.js` 与 `shell.js` 核实：

* 选中的 product/页面编码在 hash 中：`#/<product>/<page>`
  （`#/kibikv-validation/security`、`#/kibikv-validation/analysis`、
  `#/kibikv-validation/recovery`）。`Router.parse()` 只读
  `window.location.hash`。
* `?forward=<product>` **不**写入 localStorage，也不用于在页面上选择
  product。它由 `Api` 服务附加到每个 core API 请求
  （`/api/topom/...?forward=<product>`），供 `kibikv-console` 反向代理选择
  core。
* 因此 `openConsole(page, hashPath)` 导航到
  `${baseURL}/?forward=<product>#/<product><hashPath>`。查询串对 SPA 无害，
  只是记录代理目标；真正选择集群/页面的是 hash。

Console 选择器使用稳定 id 和按钮文本（没有 `data-testid` 属性）：
`#security-tab-acl`、`#security-panel-acl`、`#acl-user-name`、
`#acl-user-password`、`#acl-user-rules`、`#acl-more-settings`、`#acl-user-db`、
`#security-tab-qps`、`#qps-limit-input`、`#qps-limit-hint`、`#qps-limit-error`、
`#rdb-source-tab-upload`、`#rdb-source-tab-remote`、`#rdb-upload-file`、
`#rdb-remote-options`、`#rdb-remote-server`、`#analysis-result-panel-summary`、
`#pitr-master-options`、`#pitr-server-addr`、`#pitr-truncate-ts`，以及
`kibikv-data-table` 内的行操作 `详情 / 取消 / 删除` 和确认对话框
`.confirm-dialog .confirm-accept`。

## 每个 spec 做什么

### `console-smoke.spec.js`

按顺序打开 5 个页面：Overview、Security & rate limit、RDB Analysis、PITR
和 数据迁移（`#/<product>/migration`，容器 `.migration-page`）。每个测试断言
预期 hash、页面容器和该页面的就绪标记，然后断言 `capturePageErrors()` 没有
看到 `console.error`、没有 `pageerror`，也没有状态码 `>= 400` 的 HTTP 响应
（favicon 响应忽略）。PITR 开启和关闭两种部署分别核对任务摘要和关闭提示，均不允许任务接口或静态资源返回错误。

### `acl.spec.js`

* `beforeAll` 通过 core API 删除可能残留的 `browser-test` 用户，并记录
  基线 ACL（`enabled`、用户名单）。
* 通过 Console 表单创建 `browser-test` / `Browser-Pass-1` / `+@read ~*`，展开
  `更多配置` 以证明 `#acl-user-db` 可达，保存，断言表格行，并通过 `consoleApi`
  （Console 反向代理）交叉核对 `GET /api/topom/acl/<xauth>`。期望
  `password_count = 1`、规则 `["+@read", "~*"]`。
* 通过 Console 确认对话框（`确认删除`）删除该行，断言表格和 API 都不再包含该
  用户，且 ACL 的 enabled 标志与其余用户不变。
* `afterAll` 再执行一次尽力而为的清理。全新集群上的最终状态是
  `enabled=false, users=[]`（协议上为 `null`）。

不需要"先启用 ACL"：Console 的 `saveUser()` 提交完整用户列表并保留当前
`enabled` 值（全新集群为 `false`），core 接受这种提交。

### `qps-limit.spec.js`

`beforeAll`/`afterAll` 强制 `limit=0`，保证 spec 可重复。测试步骤：

1. 打开 Security → `Proxy 限流`，断言当前限额指标为 `0`。
2. 打开 `编辑限流`，检查 `#qps-limit-hint`，输入 `3`，用 `保存并同步` 保存。
3. 轮询 `GET /api/topom/proxy/qps-limit/<xauth>` 直到
   `{limit: 3, enabled: true, sync_status: "ready"}`，并检查页面显示
   `已启用` / `已同步`。
4. 用 `0` 重复，断言 `{limit: 0, enabled: false}` 且页面显示
   `未启用`。即使断言失败，`afterAll` 也会复位为 `0`。

### `pitr.spec.js`

`test.setTimeout(240s)` 为 180s 的 job 轮询留出余量。spec 要求 AOF/PITR
（`cluster.features.pitr`）；否则带明确原因 skip。

* **非法时间戳**：选择 master，输入 `0`，点击 `创建闪回任务`，断言客户端
  错误包含 `大于 0`、没有发出 `PUT /api/topom/pitr/create/` 请求、也没有
  弹出确认对话框。
* **成功任务（`@serverOnly`）**：写入 `pitr:browser:before`，等 1.6s，写入
  `pitr:browser:marker`，记录 `truncate_ts = floor(now/1000)`，再等 1.6s，
  写入 `pitr:browser:after`，再等 1.6s。通过 Console 创建任务（选择 master、
  `确认 SHUTDOWN 并创建`），轮询 API 到终态，期望 `succeeded` 且恰好 9 个
  `done` 步骤，用 `valkey-cli` 检查 `before` 存在、`after` 已消失，打开
  `详情` 校验 9 行 done 步骤，然后用 `删除` → `确认删除任务` 删除任务，并
  断言列表与 API 都为空。
* **不存在的 server**：手工输入 `127.0.0.1:1`（Console 允许手填
  `server_addr`），确认，等待 `failed`，断言表格和详情抽屉里的错误都包含
  `doesn't exist`，然后删除。
* `afterAll` 取消/移除该 spec 创建的所有 job id，并删除测试 key。PITR 任务
  会向真实 master 发送 `SHUTDOWN NOSAVE`；只能对配置了
  `pitr_restart_command` 的一次性验证集群运行（`setup_cluster.py` 会生成
  该配置）。

### `rdb-analysis.spec.js`

`test.setTimeout(180s)`。两个独立测试，各自使用全新页面（避免 RDB
workspace 偏好跨用例泄漏）：

* **Upload（`@serverOnly`）**：打开 `新建分析`，把 `#rdb-upload-file` 设为 `ctx.rdbFile`，
  用 `开始分析` 保存，捕获 `POST /api/topom/rdb-analysis/upload/` 响应的
  id，轮询到 `status=done`，断言 `source` 以 `upload:` 开头、
  `objects_read` / `file_size` 均 `> 0`（API 与 Summary 表里的
  `objects_read` / `file_size` 行都要），然后用 `清除任务` → `确认清除`
  清除任务。
* **Remote fetch（`@serverOnly`）**：切到 `Remote Server` 标签页，等待集群 server 列表，
  在 `#rdb-remote-options` 选择第一个 master，断言 `#rdb-remote-server`
  已填充，启动分析，断言 `source` 以 `remote-http:` 开头，检查相同的
  Summary 正值，然后清除任务。若 `cluster.features.rdb_export` 为 false，
  带原因 skip；若 core 返回 `800` + `remote fetch is disabled`，也带
  core 的 `Cause` skip。
* `afterAll` 通过
  `PUT /api/topom/rdb-analysis/remove/<xauth>/<id>` 兜底移除所有跟踪中的
  job（也覆盖 running 状态）。
* 两个用例在 `清除任务` 成功后都**不刷新页面**，继续断言「新建分析」按钮在
  默认 `expect` 超时内恢复 enabled，并能再次打开「新建 RDB 分析」抽屉
  （回归 `actionPending` 未释放导致按钮卡 disabled 的缺陷）。

### `migration.spec.js`

`test.setTimeout(180s)`。这是唯一自己起 Redis 的 spec：`child_process.spawn`
在 `os.tmpdir()` 下用一个一次性 `bin/kibikv-server` 配置（`codis-enabled yes`、
`save ""`、`appendonly no`、`daemonize no`，端口由 `net` 取空闲值），等
`PING` 成功后写入 5 个 `mig-console:<ts>:i` key。整条用例带 `@serverOnly`
（迁移源在 Playwright 所在机，远端 core 访问不到）。

* 通过 core API `PUT /api/topom/data-migration/create/{xauth}` 创建
  `mode: "scan"` 任务：source `{kind: "standalone", address: <临时 server>}`、
  target `{kind: "codis", codis_scope: "current"}`、filter
  `{allow_key_prefix: ["mig-console:<ts>:"]}`。
* 轮询 `GET /api/topom/data-migration/get/{xauth}/{id}` 到 `state` ∈
  `succeeded/failed/stopped`，期望 `succeeded`，并通过 proxy 确认
  `mig-console:<ts>:0` 已经写进 KibiKV 侧。
* `openConsole(page, '/migration')`：断言 `.migration-page` 可见且含「数据迁移」，
  通过「更多列」展开源端和模式，再断言 `kibikv-data-table tbody tr` 中该任务名的行同时包含任务名、临时
  server 地址和终态 `succeeded`（状态列是 `<status-tag status="...">`，文本
  就是原始 state）。
* `PUT /api/topom/data-migration/remove/{xauth}/{id}` 清理任务并断言 `get`
  返回 800；`finally`/`afterAll` 会删除 KibiKV 侧 key、杀掉临时 server 并删除
  临时目录。若 `cluster.json` 的 `features.data_migration` 为 false（缺
  `bin/kibikv-shake`），带原因 skip。

## 与 Python 验证脚本的关系

浏览器套件是 API 级 Python 套件的 Console 层补充：

* `scripts/validation/env/setup_cluster.py` 创建集群和 `cluster.json`；
  把该路径作为 `KIBIKV_CLUSTER` 传给每条命令。
* `scripts/validation/env/teardown_cluster.py --cluster <cluster.json>`
  在浏览器运行结束后停止集群（包括 PITR 重启过的 server，其 pid 会从
  pidfile 重新读取）。
* `scripts/validation/{acl,qps,pitr,rdb,migration}/run_*.py` 驱动同一个
  core、改动同一份状态（ACL 用户、QPS 限额、PITR 任务、RDB 任务、
  数据迁移任务）。它们都会自行清理，但**不要**与浏览器套件并发运行：
  `workers: 1` 只在 Playwright 内部串行，管不到其他进程。在同一集群上按
  顺序跑 Python 套件与浏览器套件，或各给一套集群。
* `console-smoke.spec.js` 是只读的；ACL/QPS/PITR/RDB/数据迁移 spec 可重复执行，
  因为 `afterAll` 会复位 ACL（移除 `browser-test`）、QPS（`0`）、PITR 任务
  （移除）、RDB 任务（移除）和数据迁移任务（移除 + 删除 KibiKV 侧测试 key）。
* PITR spec 的成功用例会真实重启目标 Group Master（这是产品行为）。如果
  还排了 Python 的 `run_pitr.py` 或 `run_qps_limit.py`，顺序执行，并让每个
  套件先完成自己的复位阶段。

## 已知限制 / 产品观察

* **RDB 清除后同一页面里的「新建分析」保持可用（该缺陷已修复）。**
  `清除任务` 成功后 `runJobAction()` 的 `.finally` 曾用含 `activeJobId` 的
  `mutationIsCurrent()` 作守卫，而 remove 分支已先清空 `activeJobId`，
  `actionPending` 卡在 true，头部按钮一直 disabled 到刷新页面。现在
  `.finally` 只校验本次 mutation 仍是最新一次（`mutationOwnsSequence()`）；
  回归由 `rdb-analysis.spec.js` 覆盖：清除后不刷新页面，断言「新建分析」
  按钮恢复 enabled 并能再次打开抽屉。
* **PITR 天生具有破坏性。** 它发送 `SHUTDOWN NOSAVE`、截断 AOF，并依赖外部
  重启钩子。只能用于一次性集群。成功用例要求 `setup_cluster.py` 的默认
  配置（`--aof`、生成的 `pitr_restart_command`）。
* **RDB remote fetch 依赖 core 配置。** `setup_cluster.py` 默认开启
  （`--rdb-export`）；用 `--no-rdb-export` 启动的集群会让 remote 测试 skip。
* **RDB 文件生成与种子 key。** `setup_cluster.py` 写入 `save ""`，所以全新
  集群没有 RDB 快照也没有 key。`ctx.rdbFile` 是惰性解析的（只读 spec 不碰
  Redis）；第一个访问它的 RDB 测试会在默认 RDB 文件不存在时写入一次性
  `kibikv-browser-validation:rdb-seed` key 并执行 `valkey-cli SAVE`，然后
  删除在线 key。upload 测试还会用两个
  `kibikv-browser-validation:rdb-seed:*` key 刷新默认 RDB，使空集群上的
  `objects_read > 0` 断言有意义。remote 测试会让这些 key 保持在线直到
  `afterAll`（这样服务端 RDB 导出有对象），然后删除。把 `KIBIKV_RDB_FILE`
  指向带数据的 fixture，可让 upload 用例不依赖在线 master；remote-fetch
  用例仍然需要在线 key（因此自己种两个 key）。无可用 master RDB 时
  `ctx.rdbFile` 回退到仓库的离线样本 `fixtures/sample.rdb`，含 5 个 key
  （string / list / hash / set / zset，前缀 `codis-browser-validation:rdb-sample:`）。
  保留该样本用于旧文件格式兼容性检查。生成新样本请使用本仓库构建的 Valkey。
  远端模式下 upload 用例本身是 `@serverOnly`（要种在线 key + `SAVE`），会
  skip；样本留给本地（或 `KIBIKV_REMOTE=0`）直连 core 时使用。
* **ACL 状态。** 全新集群是 `enabled=false` 且没有用户。spec 会保持这个状态；
  如果对已有 ACL 用户的集群运行，它会保留这些用户的名称/规则，只移除
  `browser-test`。
* **QPS 状态。** QPS spec 会故意把集群级限额设为 `3` 几秒钟。不要在承载真实
  流量的集群上运行而不考虑这段临时限流。
* **数据迁移会真实写数据。** `migration.spec.js` 起一个临时 standalone
  `kibikv-server`（`os.tmpdir()`，退出时删除），再把 5 个 `mig-console:<ts>:i`
  key 迁进当前 KibiKV product，因此只能对一次性集群运行；`afterAll` 会在
  proxy 侧删除这些 key 并移除任务记录。desktop 上 spawn 的临时 server 不写入
  `cluster.json`，所以 teardown 不需要知道它。
* **选择器基于文本/id。** Console 没有 `data-testid`；测试匹配可见中文标签
  （`新增用户`、`保存用户`、`编辑限流`、`保存并同步`、`开始分析`、
  `清除任务`、`新建闪回任务`、`创建闪回任务`、`详情`、`删除` 等）。改 UI
  文案需要同步修改对应 spec。
* **超时划分。** 配置默认 90s；`pitr.spec.js` 和 `rdb-analysis.spec.js`
  在本地覆盖（`240s` / `180s`），因为它们文档化的 job 轮询预算可能超过
  90s。
* **错误状态 800。** KibiKV core 用 HTTP `800` + JSON `{"Cause": "..."}`
  表示应用错误。`helpers.api()` 把它作为 `{status: 800, data: {Cause}}`
  返回而不抛异常；spec 在要求成功处断言 `200`，在可选功能处检查 `Cause`。
* **不重试。** `retries: 0` 是有意的：重试会在同一集群上重新执行破坏性的
  PITR/RDB/ACL 步骤，而没有明确的清理边界。
