# 研发记录模板

按改动大小选用模板，复制各模板内的 fenced markdown 正文并替换占位内容；流程、状态枚举、`Done` 条件和检查见 [workflow_zh.md](../workflow_zh.md)。

## 模板列表

- [issue.md](issue.md)：新功能、疑难缺陷及跨模块、兼容或安全变更的事项记录。复制到 `doc/issues/NNNN-英文短名.md`，标题改为 `# KIBI-NNNN 中文标题`，并保留头部四行状态。
- [adr.md](adr.md)：重大决策记录。复制到 `doc/adr/NNNN-英文短名.md`，标题使用 `# ADR-NNNN 中文标题`，写清被否方案与代价。
- [spec.md](spec.md)：规格与验收条款。复制到 `doc/specs/NNNN-英文短名.md`，标题使用 `# SPEC-NNNN 中文标题`，写清非目标、冲突覆盖与验收引用。
- [review.md](review.md)：独立评审记录。可贴入 Issue 或 PR 评论，或作为证据链接；不占用编号。

## 使用规则

- issues、adr、specs 各自四位递增编号，不复用；文件名统一为 `NNNN-英文短名.md`。
- 每份记录只保留一个中文 `#` 标题，不用 YAML/TOML front matter，不写原始 HTML；所有相对链接按记录所在目录填写。
- 新增、归档或变更后同步[事项索引](../issues/README.md)、[ADR 索引](../adr/README.md)、[规格索引](../specs/README.md)；路线图只在[研发路线图](../roadmap_zh.md)维护。
- 在办列表由[内部阅读站](../portal/README.md)按 Issue 头部四行自动汇总，索引只登记分组、链接与一句摘要。

## 相关入口

- [流程](../workflow_zh.md) · [内部阅读站](../portal/README.md) · [研发路线图](../roadmap_zh.md) · [事项索引](../issues/README.md) · [ADR 索引](../adr/README.md) · [规格索引](../specs/README.md)
