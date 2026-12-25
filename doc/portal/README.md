# KibiKV 内部研发 OINK 阅读站

仅供 KibiKV 内部研发阅读路线图、在研 Issue、ADR、规格、模板、验收与历史资料。它不是公开站点，不发布到任何目录，不修改 `site/`、根 Go 模块、CI、部署或服务配置。

## 命令

在仓库根目录执行：

```sh
python3 doc/portal/portal.py check
python3 doc/portal/portal.py serve --port 1414
python3 -B -m unittest discover -s doc/portal
```

- `check`：在系统临时目录生成最小站点并调用本机 Hugo 构建，用 `site/go.mod`、`site/go.sum` 中固定的 OINK v1.9.1，检查 HTML、中文搜索、`llms.txt`、`navigation.json`、`docs/llms-full.txt`、单页 Markdown、站内链接与发布范围。不写仓库。Hugo 构建超时为 120 秒，超时或失败会给出输出摘要并清理临时目录。
- `serve --port 1414`：先构建并做同样的检查，然后只在 `127.0.0.1` 提供静态预览，打开 `http://127.0.0.1:1414/`。前台运行，Ctrl+C 结束，不使用守护进程，退出后临时目录自动清理。`--port` 范围为 1..65535。
- 单元测试在临时目录构造最小夹具构建，不依赖仓库现有正式文档，也不改写它们；覆盖构建检查、输出隔离、符号链接/原始 HTML/短代码/front matter/Issue 字段拒绝、重复 Issue 编号拒绝、在办事项关闭状态排除、文本产物泄漏扫描、Hugo 超时报错和回环地址默认值。

前置条件：本机 `hugo` 可用，OINK v1.9.1 已在 Hugo/Go 模块缓存中。首次构建可能需要模块缓存或代理；不新增任何依赖。

## 源稿白名单

原稿只在 `doc/` 维护一次，portal 在构建时复制到临时目录并转换，不直接挂载仓库：

| 来源 | 页面 |
| --- | --- |
| `doc/roadmap_zh.md` | 路线图（必需） |
| `doc/workflow_zh.md` | 工作流程（必需） |
| `doc/issues/` | Issue 栏目；本层 `README.md` 为栏目页，直接 `*.md` 为 Issue |
| `doc/adr/` | ADR 栏目；本层 `README.md` 与直接 `*.md` |
| `doc/specs/` | 规格栏目；本层 `README.md` 与直接 `*.md` |
| `doc/templates/` | 模板栏目；本层 `README.md` 与直接 `*.md` |
| `doc/managed_core_zh.md` | 共享 Core 工程专题（存在时收录） |
| `doc/validation/README.md` | 验证概览（存在时收录） |

以下内容绝不进入站点：其他 `doc/` 文件，`doc/specs/core-ha/` 等深层原始材料，压缩包、截图、附件，历史核对报告，配置、密钥、敏感材料，以及任何符号链接。四个目录只读取本层文件，不递归子目录。

源稿约定：

- 所有文档以唯一的中文 `# ` 标题开始，无 YAML/TOML front matter；标题后保留正文。
- Issue 标题形如 `# KIBI-0001 标题`，标题下（一级小标题前）按顺序各有独立一行 `- 状态：…`、`- 实现：…`、`- 评审：…`、`- 验证：…`。Issue 编号必须唯一，重复时直接报错，不自动给路由加后缀。portal 据此生成 `/docs/in-progress/`（在办事项）导航；状态为 `Done`、`Rejected`、`Superseded` 的事项不列入，其他状态（含 `Validating`、`Deferred`）均在办；格式不符会报错。
- Markdown 只支持约定写法：中文 `# ` 标题与 `##` 小标题、段落/列表/引用/表格、围栏代码块与行内代码、行内链接与图片（`[文本](路径)`、`![说明](路径)`）、引用式链接（`[名]: 路径` 与 `[文本][名]`）、`http(s)`/`mailto`/`tel` 自动链接；不解释原始 HTML、Hugo 短代码或 front matter，也不支持嵌套链接与自定义锚点语法。
- 模板等需要展示代码块时，代码块内的 `#` 标题不会被当作文档标题。

## 链接与安全

- 指向被选中源稿（或栏目目录、栏目 `README.md`）的相对链接转换为真实站内链接，如 `/docs/roadmap/`，锚点保留并在检查时核对目标页 `id`。
- 指向其他仓库文件（包括未收录的 `doc/`、`site/`、`doc/specs/core-ha/`、图片等）转换为可读的仓库相对路径行内代码提示，例如 `` `doc/architecture_zh.md` ``，不生成链接。
- 外部 `http(s)`、`mailto`、`tel` 链接保持原样；构建不发网络请求。`file:`、`javascript:`、`data:`、本机 `localhost`/`127.0.0.1`、绝对本机路径等会被拒绝。
- 图片不加载外部或本地附件，统一转为路径提示。
- Goldmark 关闭原始 HTML 渲染（`unsafe: false`）；拒绝 Hugo 短代码与受限原始 HTML 标签。拒绝符号链接、越出仓库的路径、未登记的绝对路径。输出不含仓库内构建产物，也不含 `.toml`/`.yaml`/附件类文件。泄漏检查扫描 HTML、Markdown、JSON、txt、JS、CSS、SVG 等文本产物，拒绝仓库路径、临时构建目录和当前用户主目录等本机信息。

## 生成内容

临时站点只挂载生成的 `content/` 和首页 landing 数据，使用 `doc/portal/hugo.yaml` 最小配置。首页提供简洁中文简介、路线图、在办事项、工作流程、架构决策与规格的快捷入口和栏目导航，保留“内部研发资料”“内部资料”内用标识；内用提示只由站点公告统一给出，不在首页正文重复。每个栏目、页面都有中文标题。站点提供：

- `/llms.txt`：页面摘要、机器导航与全文入口
- `/navigation.json`：层级导航、页面 URL 与 Markdown 地址
- `/docs/llms-full.txt`：全部收录页面的全文
- `/docs/<路径>/index.md`：每页 Markdown
- `offline-search-index.zh.*.json`：中文全文搜索索引（页面 `/` 可搜索）

`check` 直接读取仓库白名单源稿；本目录的单元测试只使用临时夹具，不依赖或改写仓库现有文档。
