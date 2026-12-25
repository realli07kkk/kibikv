# KibiKV 研发维护流程

面向维护者和开发 Agent。按改动大小选择流程，不为小修硬造文档，也不做定期无意义更新。先读 [AGENTS.md](../AGENTS.md)、[文档索引](README.md)与[术语规范](terminology_zh.md)；阅读入口见[内部阅读站](portal/README.md)，模板见[模板索引](templates/README.md)。

## 按改动大小选择

| 改动 | 流程 | 记录 |
| --- | --- | --- |
| 小修：局部、可逆、无行为或契约变化（错字、注释、等价整理） | 直接修改并验证，可不立项 | 提交说明写清原因与检查 |
| 新功能、疑难缺陷、跨模块、兼容或安全变更 | 先立项，界定规格、非目标与验收，再实施、评审、验证 | Issue 必建；需要冻结口径时写 SPEC；重大取舍写 ADR |
| 仅文档或术语修正 | 按[文档索引](README.md)直接修正并跑检查 | 除非改变流程或验收口径，否则不新建记录 |

- 立项（Issue）：写清背景、范围、非目标、验收标准与证据，见 [issue.md](templates/issue.md)。
- 规格（SPEC）：把需求与设计落成可验收、可判定冲突覆盖的条款，并写非目标与未签收边界，见 [spec.md](templates/spec.md)。
- 决策（ADR）：重大、难以回退或影响多模块的决策，先记录采用的方案、被否方案与代价，见 [adr.md](templates/adr.md)。
- 小修可直接改；一旦发现行为、兼容、安全或验收口径变化，升级为 Issue，不借小修绕过评审。

## 记录与状态

固定命名 `doc/{issues,adr,specs}/NNNN-英文短名.md`。三类各自四位递增编号，不复用；标题分别形如 `# KIBI-0001 中文标题`、`# ADR-0001 中文标题`、`# SPEC-0001 中文标题`。记录只用一个中文一级标题，不用 YAML/TOML front matter，不写原始 HTML，互链使用相对链接。

- Issue：`#` 后空一行，随后四行严格为 `- 状态：Proposed`、`- 实现：未开始`、`- 评审：待评审`、`- 验证：待验证`。
  - 状态：`Idea`、`Proposed`、`Accepted`、`Implementing`、`Reviewing`、`Validating`、`Done`、`Blocked`、`Deferred`、`Rejected`、`Superseded`。`Done`、`Rejected`、`Superseded` 归档，其余在办。
  - 实现：`未开始`、`进行中`、`部分完成`、`已完成`、`不适用`。
  - 评审：`待评审`、`有遗留`、`已通过`、`不适用`。
  - 验证：`待验证`、`部分通过`、`未通过`、`已通过`、`不适用`。
  - `Done` 须实现为`已完成`，评审与验证均为`已通过`（评审或验证判定`不适用`时写清依据），并附签收证据链接。
- 每份 Issue 都包含 `## 验收标准`、`## 证据`、`## 下一步`；没有遗留时在下一步写“无”。
- ADR 和 SPEC 在标题下标注 `- 状态：…`，并在正文关联对应 Issue。ADR 状态取 `提议`、`已采纳`、`已否决`、`已替代`；SPEC 取 `草案`、`冻结`、`已替代`。

## 评审与关闭

- 评审由非实现者独立进行，先质疑结论、范围与未验证假设，不直接采信作者自述；按 [review.md](templates/review.md) 记录。
- 核对验证边界（本机、Linux 真机、生产分开）、当前进度、工作区可复现性（基线提交、未提交改动、命令与结果）、遗留与下一步。
- 只有满足 `Done` 条件且附签收证据才可关闭。关闭后新证据按追加方式记录，不覆盖历史证据；证据失效或出现新问题时重开，说明原因并保留原记录。
- 报告、截图与日志先脱敏，不写入密钥、凭据、内部地址或客户数据；内部资料不外传。
- 用户可见改动同时核对工程与用户两套文档（见[文档索引](README.md)的维护机制与[用户站点](../site/README.md)），只改一侧时说明原因；每个功能、行为或缺陷修复都要按[指标检查清单](opentelemetry_zh.md#变更时的指标检查)核对[指标字典](shared/otel_metrics_zh.md)及受影响的看板与测试。
- Linux 真机验证只按[Linux 功能验证 SOP](validation/linux_validation_sop_zh.md)执行并登记到[验证索引](validation/README.md)，本流程不复述执行步骤。

## 索引与检查

- [事项索引](issues/README.md)手工登记「在办」「归档」分组、相对链接和一句摘要，不复制四行状态；在办列表由[内部阅读站](portal/README.md)按 Issue 头部四行自动汇总。
- 新增或变更 ADR、SPEC 时同步 [ADR 索引](adr/README.md)、[规格索引](specs/README.md)；路线图只在[研发路线图](roadmap_zh.md)维护。
- `doc/specs/core-ha/` 等归档的 Core 设计稿与评审只读保留；需要修订时另建记录并写明覆盖关系，不改写原文。v4.0 与 v4.1 同题以 v4.1 为准，详见 [SPEC-0001](specs/0001-core-ha.md)与 [Core HA 归档索引](specs/core-ha/README.md)。
- 交付前在仓库根目录执行并记录：`python3 doc/check.py`、`python3 doc/portal/portal.py check`、`python3 site/check.py`；阅读入口为[内部阅读站](portal/README.md)。
- 只在事实、决策或证据变化时更新记录与索引，不做定期无意义更新。

## 阻塞与停止

缺少关键输入、要求冲突或需要额外授权时，标记 `Blocked`，写明阻塞原因、解除条件和恢复工作的位置。不要用猜测替代审批或验收。
