# KibiKV Core 多集群高可用 · 外部资料归档

本目录归档 2026-12-24 至 2026-12-25 期间位于项目目录外的 Core 多集群高可用资料，共 30 项，均可随仓库检出后接续使用。原始本地索引 `KibiKV-Core-external-docs-index.md` 仅作为导入清单，未单独归档；其分类与映射已并入本页和 [`manifest.json`](manifest.json)。完整原件摘要、归档字节摘要与转换说明见 manifest。

本目录属工程归档，位于 `doc/` 下，不挂载到 `site/` 或任何公开内容。

## 阅读顺序与版本规则

1. **设计**：先读 v4.0 全文，再读 v4.1。两版重叠的条款以 v4.1 为准。v1–v3 是历史设计稿，仅供追溯，不代表现行实现。
2. **实现进度与未完成事项**：先读[第五阶段 67a224eb 核对](KibiKV-Core-v4.1-stage5-67a224eb.md)，再读[第四阶段前交付核对](KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md)。
3. **评审与术语**：两份 Code-Plus 评审原文反映当时对 v3、v4 的反馈；[术语审计](KibiKV-Core-Terminology-Audit.md)是统一前的静态核查，[47 组核对记录](KibiKV-terms-verified.md)是随后一轮的核对。现行术语与工程说明分别以 `doc/terminology_zh.md`、`doc/managed_core_zh.md` 为准。

## 30 项映射

下表的“原件标识”与 `manifest.json` 的 `source` 一致；“哈希”为原件 sha256 前缀。所有归档路径均为本目录下的 basename 文件。

### 设计稿（10 项：5 份 Markdown + 5 份衍生 HTML 映射）

| 版本 | 原件标识 | 归档文件 | 说明 |
| --- | --- | --- | --- |
| v4.0 | `KibiKV-Core-Multi-Cluster-HA-v4.md` | [KibiKV-Core-Multi-Cluster-HA-v4.md](KibiKV-Core-Multi-Cluster-HA-v4.md) | 冻结版完整方案；原件 sha256 `02e697b48e35…` |
| v4.0 网页 | `KibiKV-Core-Multi-Cluster-HA-v4.html` | 未复制；同版映射 [KibiKV-Core-Multi-Cluster-HA-v4.md](KibiKV-Core-Multi-Cluster-HA-v4.md)（原 HTML sha256 `1bd572d9b71c…`） | 衍生网页无脚本，未复制 |
| v4.1 | `KibiKV-Core-Multi-Cluster-HA-v4.1.md` | [KibiKV-Core-Multi-Cluster-HA-v4.1.md](KibiKV-Core-Multi-Cluster-HA-v4.1.md) | 评审修订、第一阶段契约、E46–E55；重叠以本稿为准；sha256 `87b4e1b71aab…` |
| v4.1 网页 | `KibiKV-Core-Multi-Cluster-HA-v4.1.html` | 未复制；同版映射 [KibiKV-Core-Multi-Cluster-HA-v4.1.md](KibiKV-Core-Multi-Cluster-HA-v4.1.md)（原 HTML sha256 `1b6e656e96b4…`） | 衍生网页无脚本，未复制 |
| v3.0 | `KibiKV-Core-Multi-Cluster-HA-v3.md` | [KibiKV-Core-Multi-Cluster-HA-v3.md](KibiKV-Core-Multi-Cluster-HA-v3.md) | 历史设计稿；sha256 `1273040e34d3…` |
| v3.0 网页 | `KibiKV-Core-Multi-Cluster-HA-v3.html` | 未复制；同版映射 [KibiKV-Core-Multi-Cluster-HA-v3.md](KibiKV-Core-Multi-Cluster-HA-v3.md)（原 HTML sha256 `61dff20c2344…`） | 衍生网页无脚本，未复制 |
| v2.0 | `KibiKV-Core-Multi-Cluster-HA-v2.md` | [KibiKV-Core-Multi-Cluster-HA-v2.md](KibiKV-Core-Multi-Cluster-HA-v2.md) | 历史设计稿；sha256 `9ee33c56c77e…` |
| v2.0 网页 | `KibiKV-Core-Multi-Cluster-HA-v2.html` | 未复制；同版映射 [KibiKV-Core-Multi-Cluster-HA-v2.md](KibiKV-Core-Multi-Cluster-HA-v2.md)（原 HTML sha256 `5dbcdd5c5e90…`） | 衍生网页无脚本，未复制 |
| v1.0 | `KibiKV-Core-HA.md` | [KibiKV-Core-HA.md](KibiKV-Core-HA.md) | 早期历史设计稿；sha256 `fbc5aca8c19b…` |
| v1.0 网页 | `KibiKV-Core-HA.html` | 未复制；同版映射 [KibiKV-Core-HA.md](KibiKV-Core-HA.md)（原 HTML sha256 `e3ed7af9bf0b…`） | 衍生网页无脚本，未复制 |

### 评审原文与阶段核对（6 项）

| 阶段 | 原件标识 | 归档文件 | 关系与边界 |
| --- | --- | --- | --- |
| v3.0 评审 | `v3/已粘贴的文本.txt` | [review-v3.md](review-v3.md) | Code-Plus 评审原文（对应 v4.0 修订前反馈，基线 `2f98c8af`）；原本地文件协议链接改指 v3 Markdown |
| v4.0 评审 | `v4/已粘贴的文本.txt` | [review-v4.md](review-v4.md) | Code-Plus 复审原文（对应 v4.1 增补前反馈）；原绝对路径改指 v4 Markdown |
| 第四阶段提交前 | `KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md` | [KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md](KibiKV-Core-Multi-Cluster-HA-v4.1-gap-review.md) | 四项发现已在 `acaa027e` 修复并经后续复测通过；sha256 `8e23723f5b1a…` |
| 第四阶段复现包 | `KibiKV-Core-Multi-Cluster-HA-v4.1-gap-repro.zip` | [KibiKV-Core-Multi-Cluster-HA-v4.1-gap-repro.zip](KibiKV-Core-Multi-Cluster-HA-v4.1-gap-repro.zip) | 原样归档，仅隔离复核静态证据，勿在仓库内执行 |
| 第五阶段提交后 | `KibiKV-Core-v4.1-stage5-67a224eb.md` | [KibiKV-Core-v4.1-stage5-67a224eb.md](KibiKV-Core-v4.1-stage5-67a224eb.md) | 对应 `67a224eb` 的 E01–E55 逐项核对；列三个未修复问题；sha256 `92d5bd9b4440…` |
| 第五阶段复现包 | `KibiKV-Core-v4.1-stage5-67a224eb-repro.zip` | [KibiKV-Core-v4.1-stage5-67a224eb-repro.zip](KibiKV-Core-v4.1-stage5-67a224eb-repro.zip) | 原样归档，仅隔离复核静态证据，勿在仓库内执行 |

### 术语统一（2 项）

| 原件标识 | 归档文件 | 说明 |
| --- | --- | --- |
| `KibiKV-Core-Terminology-Audit.html` | [KibiKV-Core-Terminology-Audit.md](KibiKV-Core-Terminology-Audit.md) | 无等价稿；从 HTML 静态提取 47 组核查建议、检查范围与候选词索引（136 词、1,935 条）；未复制网页、未执行脚本；原 HTML sha256 `080d5a9c9e4a…` |
| `KibiKV-terms-verified.md` | [KibiKV-terms-verified.md](KibiKV-terms-verified.md) | 47 组共 133 项核对与 5 张截图引用；sha256 `d441c04d7093…` |

### 本机验证截图（12 项）

| 分组 | 原件标识 | 归档文件 | 画面 |
| --- | --- | --- | --- |
| 第五阶段 | `KibiKV-Core-HA-stage5.png` | [KibiKV-Core-HA-stage5.png](KibiKV-Core-HA-stage5.png) | Core 高可用页（core-c Master） |
| 第五阶段 | `KibiKV-Core-HA-stage5-switch.png` | [KibiKV-Core-HA-stage5-switch.png](KibiKV-Core-HA-stage5-switch.png) | 切换 Master 后（core-b Master） |
| 第五阶段 | `KibiKV-Core-HA-stage5-verified.png` | [KibiKV-Core-HA-stage5-verified.png](KibiKV-Core-HA-stage5-verified.png) | 状态复核（core-b Master） |
| 第五阶段 | `KibiKV-Core-HA-stage5-tasks.png` | [KibiKV-Core-HA-stage5-tasks.png](KibiKV-Core-HA-stage5-tasks.png) | 共享任务中心与执行窗口 |
| 术语统一 | `KibiKV-terms-leadership.png` | [KibiKV-terms-leadership.png](KibiKV-terms-leadership.png) | Master 视图与空分组增删 |
| 术语统一 | `KibiKV-terms-archive.png` | [KibiKV-terms-archive.png](KibiKV-terms-archive.png) | 接管后待核对事项归档确认 |
| 术语统一 | `KibiKV-terms-tasks.png` | [KibiKV-terms-tasks.png](KibiKV-terms-tasks.png) | 任务执行记录与归档确认 |
| 术语统一 | `KibiKV-terms-pitr.png` | [KibiKV-terms-pitr.png](KibiKV-terms-pitr.png) | PITR 目标确认框 |
| 术语统一 | `KibiKV-terms-group.png` | [KibiKV-terms-group.png](KibiKV-terms-group.png) | 分组与主库概览 |
| Sentinel 补查 | `KibiKV-terms-sentinel-columns.png` | [KibiKV-terms-sentinel-columns.png](KibiKV-terms-sentinel-columns.png) | Sentinel 列表统计列 |
| Sentinel 补查 | `KibiKV-terms-sentinel-sidebar.png` | [KibiKV-terms-sentinel-sidebar.png](KibiKV-terms-sentinel-sidebar.png) | Sentinel 快速详情侧栏 |
| Sentinel 补查 | `KibiKV-terms-sentinel-detail.png` | [KibiKV-terms-sentinel-detail.png](KibiKV-terms-sentinel-detail.png) | Sentinel 详情页 |

## 证据边界

- **`67a224eb` 是核对快照，不是生产验收。** 该提交仍处于受控试点建议阶段：生产自动切换主库保持 `off/observe`，在线 slot 迁移、持久停服证明、按资源限制接管、三机多机验收与容量试验均未签收。没有部署到 Linux 或生产，未做物理隔离、长稳和压测；Console 页面演练以工程专题记录为准。
- **阶段核对只代表对应基线。** 第四阶段核对基于第四阶段未提交工作区（`93af0fad` 加未提交实现），其四个问题已在 `acaa027e` 修复并在 `67a224eb` 复测通过；第五阶段核对对应 `67a224eb`，列出目录同步延迟、纯动态清单部署和短超时换址三个未修复问题。两者均为本机 macOS arm64、临时 etcd 3.7.4 与仓内 KibiKV Server 9.2.2 的静态/本机证据，不替代 Linux 真机验证。
- **评审原文是静态架构评审。** 两份 Code-Plus 评审基于 `2f98c8af`，未修改代码、未执行真实故障演练，所述故障时序是风险推演，不是实测结果。
- **术语材料有明确时间点。** 术语审计按 `acaa027e` 加未提交内容核查（源快照 `6b3c53863df0af`，4,713 个文本文件），是统一前的核查结果；47 组核对记录含本机 Ego Lite Mock 检查，未做 Linux 真机和生产验证。两页中的旧称、建议写法不得直接替代现行[术语规范](../../terminology_zh.md)。
- **截图仅为本机演练/Mock。** 12 张 PNG 均使用 `orders` 或 `kibikv-demo` 演练集群、`127.0.0.1` / `10.20.x.x` 示例地址、模拟 UUID 和演练账号（`admin`、`KibiKV Operator`）。这些本机假数据不算凭据，但也不能作为生产或 Linux 实测证据。
- **复现包仅作静态证据。** 两个 zip 均已只在内存中检查内容，没有解压到仓库、没有执行其中 Go 用例或 `run.py`；包内说明要求解压到仓库之外并以 `go test -overlay` 方式运行。仓库无 zip 忽略规则，因此保持 `.zip` 原名归档；如需复核，请在隔离目录按包内 README 自行操作，不要在仓库内运行或提交运行产物。
- **脱敏边界。** 原件中未发现凭据、密钥、个人邮箱或生产地址；发现的本机绝对路径已全部改写（见下节）。若后续补充材料发现不能入仓的敏感内容，应只保留安全摘要与映射，不复制原内容。

## 脱敏、链接与转换规则

- 保留全部原始设计 Markdown 与核对 Markdown 的文件名；正文除脱敏、修正路径和消除行尾无用空格（本批原件无行尾空白）外未改写，个别文件补齐了文末换行。
- 所有本机用户主目录绝对路径和本地文件协议链接已消除。`review-v3.md` 原先以本地文件协议指向 v3 HTML 的链接改为同目录 v3 Markdown（HTML 未复制）；`review-v4.md`、`KibiKV-Core-v4.1-stage5-67a224eb.md`、`KibiKV-terms-verified.md` 中指向仓内源码或工程文档的链接改为 `../../../<仓内路径>#Lnn`，保留原有号段、行号与历史语义；`KibiKV-terms-verified.md` 的 5 张截图改为同目录 basename。
- 5 份衍生评审 HTML 只记录原件 sha256 并映射到同版 Markdown，不复制网页字节；`manifest.json` 中这 5 条的 `path` 指向对应 Markdown，`archived_sha256` 为对应 Markdown 的归档字节摘要。
- 术语审计 HTML 无等价 Markdown 稿，已静态提取为[无脚本 Markdown](KibiKV-Core-Terminology-Audit.md)；索引表内路径为原页面记录的仓库相对路径（纯文本，非链接）。
- 验收条件：`manifest.json` 恰为 30 个对象，`source` 唯一且不含绝对路径，`path` 均为本目录 basename，`sha256` 为原件摘要，`archived_sha256` 等于归档文件字节摘要。

## 校验

```sh
python3 -B -c 'import json,hashlib,pathlib; p=pathlib.Path("doc/specs/core-ha"); a=json.loads((p/"manifest.json").read_text()); assert len(a)==len({r["source"] for r in a})==30 and all(hashlib.sha256((p/r["path"]).read_bytes()).hexdigest()==r["archived_sha256"] for r in a)'
git status --short --untracked-files=all -- doc/specs/core-ha
```

归档时已逐一核对：正文无本机用户主目录绝对路径或本地文件协议链接残留；Markdown 链接均指向仓内存在文件或同目录归档文件；归档文件均未被 `.gitignore` 忽略。

## 交接与现行入口

- 交接记录：[../0001-core-ha.md](../0001-core-ha.md)、[../../issues/0001-core-ha.md](../../issues/0001-core-ha.md)。这两份由其他变更创建，本轮不要求存在。
- 现行工程说明：[managed_core_zh.md](../../managed_core_zh.md)、[terminology_zh.md](../../terminology_zh.md)、[runtime_and_recovery_zh.md](../../runtime_and_recovery_zh.md)、[Linux 真机验证 SOP](../../validation/linux_validation_sop_zh.md)。设计稿与历史核对不覆盖这些现行文档；查现行行为以它们与代码为准。
- 本轮只在 `doc/specs/core-ha/` 下新增文件，未修改 `doc/README.md`、其他文档、CI、业务代码或 `.gitignore`。
