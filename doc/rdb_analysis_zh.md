# KibiKV RDB Analysis

KibiKV Dashboard 支持在浏览器中启动 RDB 文件分析任务，用于查看 RDB 中的内存占用概览、DB/类型分布、big keys、hot keys 和 prefix 聚合结果。

需要保存文件、定时归档或上传到 S3 时，参见[备份归档](backup_zh.md)。

## 使用方式

1. 启动 `kibikv-dashboard` 和 `kibikv-fe`。
2. 在 FE 页面左侧选择 KibiKV product。
3. 在 `RDB Analysis` 区域选择一种输入：
   - `Upload`：从浏览器上传一个 RDB 文件。
   - `Workspace`：填写 dashboard 主机上 `rdb_analysis_workspace` 目录内的相对路径。
   - `Remote Server`：从当前 product 内某个 KibiKV Server（Valkey 9.2.2）拉取该 server 本机已有的 RDB（见下文“远程拉取”）。
4. 设置 `TopN`、`Depth`、`Sep`、`Regex` 和是否包含已过期 key。
5. 启动任务后，页面会轮询 dashboard API 并展示进度和分析结果。

## Dashboard 配置

配置项在 `dashboard.toml`：

```toml
rdb_analysis_workspace = "/tmp/codis-rdb-analysis"
rdb_analysis_max_upload_size = "1gb"
rdb_analysis_max_concurrent_jobs = 1
rdb_analysis_max_jobs_retained = 16
rdb_analysis_max_top_n = 100
rdb_analysis_compare_max_size = "2gb"
```

`Workspace` 输入只能读取 `rdb_analysis_workspace` 下的文件。API 返回中只展示安全摘要，不暴露 dashboard 主机上的绝对路径。

## 远程拉取

`Remote Server` 通过 [KibiKV Server 的 RDB HTTP 导出接口](valkey_kibikv_server_zh.md)拉取快照。dashboard 向当前 product 内目标节点的服务端口发送 `GET /codis/rdb/latest`，将响应体直接交给后台解析任务。

```toml
rdb_analysis_remote_fetch_enabled = false
rdb_analysis_remote_fetch_auth = ""
rdb_analysis_remote_fetch_timeout = "30m"
rdb_analysis_remote_fetch_max_concurrent = 1
```

- `rdb_analysis_remote_fetch_enabled`：默认关闭。FE 仍显示 `Remote Server` 选项，dashboard 会拒绝远程拉取请求；`Upload` 和 `Workspace` 可继续使用。
- `rdb_analysis_remote_fetch_auth`：dashboard 持久化的导出密钥，用于生成发往 KibiKV Server 的 `X-Codis-RDB-Auth` header。开启远程拉取时必须非空，否则 dashboard 配置校验失败；该字段不出现在 dashboard 配置的 JSON 输出中。
- `rdb_analysis_remote_fetch_timeout`：整个 HTTP 请求的超时，包含建连、等待响应和读取响应 body。
- `rdb_analysis_remote_fetch_max_concurrent`：并发拉取上限，与 `rdb_analysis_max_concurrent_jobs` 控制的解析并发相互独立。
- 文件大小上限复用 `rdb_analysis_max_upload_size`。

远程拉取的边界：

- `server_addr` 必须精确匹配当前 product 拓扑中的 server 地址，不接受任意 URL、scheme、path 或跨 product 目标。
- 目标 server 必须已开启 RDB HTTP 导出并配置了同样的密钥；导出返回 `403` 表示密钥不匹配或缺失，`404` 表示导出未开启或没有有效的 `dbfilename` 文件。
- dashboard 不跟随 redirect，避免把 `X-Codis-RDB-Auth` 发给其他 host；失败、取消或删除时关闭输入流并释放拉取名额。
- 不执行 `SAVE`、`BGSAVE`，也不使用 `scp`、`rsync`、tus 或断点续传；需要新快照时先在 KibiKV Server 侧完成备份流程。
- 任务 `source` 记为 `remote-http:<server>/<filename>` 形式的安全摘要。启用[后端 TLS](tls_zh.md#后端连接)后通过 HTTPS 拉取且前缀改为 `remote-https:`。请求不跟随跳转，摘要不包含密钥和 dashboard 本地路径。
- `kibikv-admin --dashboard=ADDR --rdb-analysis-remote-fetch --server=ADDR` 是同一 dashboard API 的命令行入口，密钥同样只来自 dashboard 配置。

## RDB 解析器

分析任务使用 `third_party/rdb`：这是 `github.com/hdt3213/rdb v1.3.2` 的最小 fork，由根 `go.mod` 的 `replace` 指向本地目录，包路径保持 `github.com/hdt3213/rdb/parser` 和 `github.com/hdt3213/rdb/model`。

本地 fork 支持当前引擎生成的 `VALKEY081` 和历史 `REDIS0013` 文件。主要扩展如下。

- 识别 Valkey 的 `VALKEY` 文件头、v81 格式、带字段过期的 Hash 和 Path Hash，也接受 Redis RDB v13。
- 解码 `RDB_TYPE_STREAM_LISTPACKS_4`（类型 26）并消费 Redis 8.6 追加的 IDMP 元数据；
- 跳过 Redis 8 的 `RDB_OPCODE_KEY_META`（243）和 `RDB_OPCODE_SLOT_INFO`（244）；
- 为 stream 补齐 `GetElemCount()`，big key 表中的 stream 元素数不再显示为 0。

升级上游时需保留这些解析能力，并用两种格式的样本回归。`Upload` 和 `Workspace` 仍可分析旧文件。当前内嵌引擎的远程导出只提供 `VALKEY081`。

解析器检查 AUX、RESIZEDB 和文件尾完整性。Redis RDB 5 及以上和 Valkey 文件必须带 8 字节校验字段。非零时校验 CRC64，全零表示生成端关闭校验。任务为 `error` 时结果可能只包含出错前的对象。

## 边界

- 解析并发检查和任务登记同时完成。取消会关闭流式输入，删除运行中任务会等解析退出再归还名额。Workspace 只接受普通文件。
- 每任务最多保留 16,384 个前缀和 4 MiB 前缀名称。火焰图含根节点最多 1,024 个节点，分支名称最多 256 KiB。超出预算后继续累计已有分组，省略的分支计入父节点 `other_size`。前缀排名只覆盖已保留分组。超过 1,024 字节的键名只在大键或热键列表显示截断名称，不参与按名称分组。发生上述省略时返回 `truncated=true`，总对象数和总大小仍按所有匹配对象统计。这些上限只约束聚合明细，解码单个大对象仍需额外内存。

- 该能力只分析已有 RDB 文件，不会自动对后端 Redis 执行 `BGSAVE`；`Remote Server` 入口同样只下载本机已存在的 `dbfilename`，不生成新快照。
- 分析任务状态保存在当前 dashboard 进程内，不写入 coordinator；dashboard 重启后任务消失。
- 分析结果可能包含 key 名，因此 RDB analysis API 都要求 `xauth`。
- 首版不导出完整 JSON/AOF，也不把完整 key 列表返回给浏览器。

## 真机验证脚本

- [API 级脚本](../scripts/validation/rdb/run_rdb_analysis.py)共 8 项，覆盖导出端 200 和 403、远端拉取、上传、工作区、双组历史对比、拒绝和清理。
- `rdb-group-history` 需要两个组及可用的比较索引。对前两个主库分别生成两期文件，校验来源、组覆盖、两期对象数相同但新增、消失和增长各 1 个键的结果。另用缺一组的第二期请求验证拒绝。脚本仅在一次性集群直接写入探针并执行 SAVE，最后清除本轮探针、任务和临时副本。
- 浏览器：[`../scripts/validation/browser/tests/rdb-analysis.spec.js`](../scripts/validation/browser/tests/rdb-analysis.spec.js)，覆盖 upload 与 remote fetch 两条 FE 入口。
- 证据：`run_rdb_analysis-<run-id>.json`（默认 `.runtime/realmachine/`），退出码 0 = passed、1 = failed、2 = 仅 blocked / skipped。
- 实测差异：非法 regex 不是 create 阶段 800，而是 job `status=error`、`error="illegal regex expression: ..."`；导出端在首次 `SAVE` 之前返回 404。
- 历史记录（改名前的版本）：2026-12-04 ENV-03 Linux 真机通过（`rdb/run_rdb_analysis.py` 7/7，`VALKEY081` 导出与 dashboard 远程拉取，Valkey 9.2.1）；2026-11-28 macOS 冒烟只作预检。记录见 [validation/functional_regression_zh.md](validation/functional_regression_zh.md) §6.7。
- 脚本总索引见 [`../scripts/validation/README.md`](../scripts/validation/README.md)。

## 生成时间与槽容量

远端分析保留来源组编号。读取 AUX 时提取 ctime 到 `snapshot_at`，缺失时保留未知，`created_at` 仍为分析任务创建时间。额外统计按原始键哈希的每槽对象估计，特殊元数据不计为业务键。用于执行的条件见[智能均衡](smart_balance_zh.md)。

## 多 Group 联合分析

在「RDB 数据分析 → 多 Group 联合分析」选择已成功的任务。默认选取各组最近一次分析的当前主节点，允许手工选用从库、历史拓扑、上传或工作区文件。远端文件按原始来源限定所属组。手工归属不会获得主库认证。「补充组号」仅在页面增加一行，支持分析历史或离线文件。

开启已有远端导出并配置拉取后，可确认逐组读取当前主节点。浏览器按顺序启动、轮询，每个任务都遵守原有并发和大小限制。停止或离开页面会停止后续拉取，当前任务允许完成。失败时只选中本轮已完成的组。保留数应覆盖全部目标组及希望保留的旧任务，其他操作同时创建任务可能导致旧任务被淘汰。

- `GET /api/topom/rdb-analysis/catalog/{xauth}` 列出当前进程任务摘要、拓扑组及主节点。管理分权开启时仅 DBA 和管理员可用。
- `POST /api/topom/rdb-analysis/aggregate/{xauth}` 例 `{"jobs":[{"group":1,"job":"任务一 ID"},{"group":2,"job":"任务二 ID"}]}`。组和任务都不能重复。正则、是否包含过期键、前缀分隔符和深度必须一致。结果可从浏览器导出为 JSON，包含键名和来源，须按敏感数据保护。
- 报告列出每组文件生成、开始分析时间和缺失组。任一文件生成时间未知或明显在未来时，时间差为未知。`all_primaries` 仅标识本次所选远端任务的来源和拓扑覆盖。各文件独立生成，可能存在迁移中的重复键或遗漏，不能据此推断全局一致。
- 集群大键和前缀内存排名取所选组最小的 TopN，最多 100 条。汇总前保留每份文件预算内的前缀统计。联合计算最多累计 65,536 个前缀、16 MiB 名称，同时只允许一个报告计算。遇到省略显示截断提示。同一键可归入多层前缀。
- TTL 按每份文件开始解析时的剩余时长分桶，依次为永不过期、已过期、1 小时内、至 1 天、至 7 天、至 30 天及更长。每个区间含右端点。默认排除过期键。每组另列永久键数。
- 每种类型列出最长子元素字节数和所属键。String 按值，List、Set、ZSet 按成员，Hash、Path Hash、Stream 对路径、字段名和字段值分别计长，跳过已删除的 Stream 消息。报告不包含具体字段内容。

## 历史快照对比

在新建分析或逐组拉取时勾选建立对比索引，也可传 `options.compare=true`。在「多 Group 联合分析」中选定一期文件，点击「加入当前选择」，更换任务后再次加入。选择 2 到 16 期后点击「对比历史快照」。各期必须包含相同的组且筛选设置一致。Dashboard 重启、清除或淘汰任务后，需重新分析原文件。

`POST /api/topom/rdb-analysis/compare/{xauth}` 使用与联合报告相同的鉴权。请求示例如下。

```json
{
  "series": [
    [{"group": 1, "job": "第一期任务 ID"}],
    [{"group": 1, "job": "第二期任务 ID"}]
  ],
  "limit": 20
}
```

- 各期统计匹配的对象总数与估算内存，并与上期比较。只在相邻两期生成时间均已知且前一期最晚时间早于本期最早时间时，以两期最晚时间的间隔换算日增长。逆序或重叠时按传入顺序展示差异并提示。默认按解析时刻排除过期键，核对文件原貌时请在每次分析中都选中包含已过期键。
- 逐键比较首尾两期，按 DB 与原始键匹配，统计新增、消失、增长、缩小、跨组移动和类型变化。各分类按估算字节变化绝对值取前 1–100 条，默认 20。增加或消失的键不参与增长和缩小排名。跨组移动和类型变化可能重叠。在同一期重复出现的键单独计入 `ambiguous`，从逐键差异中剔除。该对比不检查值内容。
- 默认不开启索引。启用后按每段最多 32,768 条或约 4 MiB 编码记录分段排序，比较时流式归并，最多合并 8,192 段，逐段校验 CRC32。索引保留 DB、键名、类型和大小，无键值。超过 1,024 字节的键用前 128 字节和完整键的 SHA-256 摘要标识，显示 `long=true`。非 UTF-8 的显示名使用 Base64，标记 `base64=true`。导出文件请按敏感数据管理。
- `rdb_analysis_compare_max_size` 限制同一 Dashboard 所有分析任务的索引记录总字节数，0 禁用。临时文件在工作区内创建并在写数据前解除目录链接。清除或淘汰任务后，最后一个读者退出时释放空间。进程退出后无需清理。工作区不可写、不支持解除链接、禁用或超额时，任务仍可完成常规分析，`index_status` 会提示状态。首尾任一组缺少完整索引时，只提供汇总趋势并返回 `reason=index_required`。
