"""doc/check.py 的反例与回归测试。"""

import hashlib
import json
import tempfile
import unittest
from pathlib import Path

import check


def issue(
    status="Validating",
    impl="部分完成",
    review="有遗留",
    valid="部分通过",
    evidence="- 签收：[记录](0001-core-ha.md)\n",
    sections=True,
):
    text = f"# KIBI-0001 测试事项\n\n- 状态：{status}\n- 实现：{impl}\n- 评审：{review}\n- 验证：{valid}\n"
    if sections:
        text += "\n## 验收标准\n\n- 标准。\n\n## 证据\n\n" + evidence + "\n## 下一步\n\n- 继续。\n"
    return text


def adr(status="已采纳"):
    return f"# ADR-0001 测试决策\n\n- 状态：{status}\n\n## 决策\n\n- 采用。\n"


def spec(status="冻结"):
    return f"# SPEC-0001 测试规格\n\n- 状态：{status}\n\n## 规格\n\n- 冻结。\n"


def issue_index(*entries):
    active = "".join(f"- [{label}]({target})\n" for group, label, target in entries if group == "在办")
    archived = "".join(f"- [{label}]({target})\n" for group, label, target in entries if group == "归档")
    return f"# 事项\n\n## 在办\n\n{active}\n## 归档\n\n{archived}"


class DocCheckTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name) / "repo"
        self.root.mkdir()

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        return path

    def topics(self, issue_text=None, group="在办"):
        self.write("doc/issues/README.md", issue_index((group, "KIBI-0001", "0001-core-ha.md")))
        self.write("doc/issues/0001-core-ha.md", issue_text if issue_text is not None else issue())
        self.write("doc/adr/README.md", "# ADR\n\n- [ADR-0001](0001-core-ha.md)\n")
        self.write("doc/adr/0001-core-ha.md", adr())
        self.write("doc/specs/README.md", "# SPEC\n\n- [SPEC-0001](0001-core-ha.md)\n")
        self.write("doc/specs/0001-core-ha.md", spec())

    def assert_error(self, errors, *parts):
        self.assertTrue(
            any(all(part in error for part in parts) for error in errors),
            f"未找到包含 {parts} 的错误：{errors}",
        )

    def test_chinese_anchors_duplicates_and_punctuation(self):
        self.write(
            "doc/guide.md",
            "# 指南\n\n[自链接](#指南)\n\n## 两套文档的维护机制\n\n"
            "## 1. 版本与原文\n\n## 使用 `kibikv-admin` 工具\n\n## 重复标题\n\n## 重复标题\n",
        )
        readme = self.write(
            "README.md",
            "[索引](doc/guide.md#两套文档的维护机制) "
            "[版本](doc/guide.md#1-版本与原文) "
            "[工具](doc/guide.md#使用-kibikv-admin-工具) "
            "[重复](doc/guide.md#重复标题-1)\n",
        )
        self.assertEqual(check.check_links(self.root), [])
        readme.write_text("[坏链](doc/guide.md#不存在的锚点)\n", encoding="utf-8")
        errors = check.check_links(self.root)
        self.assertEqual(len(errors), 1)
        self.assert_error(errors, "README.md:1", "标题锚点不存在", "doc/guide.md#不存在的锚点")

    def test_code_fences_and_inline_code_are_ignored(self):
        self.write(
            "doc/guide.md",
            "# 指南\n\n````md\n```md\n## 围栏标题\n[假](missing.md)\n```\n````\n\n"
            "`[行内](missing.md)`\n\n``[双反引](missing.md)``\n\n## 真实标题\n",
        )
        readme = self.write("README.md", "[真](doc/guide.md#真实标题)\n")
        self.assertEqual(check.check_links(self.root), [])
        readme.write_text("[围栏](doc/guide.md#围栏标题)\n", encoding="utf-8")
        errors = check.check_links(self.root)
        self.assertEqual(len(errors), 1)
        self.assert_error(errors, "标题锚点不存在", "doc/guide.md#围栏标题")

    def test_line_numbers_images_and_site_hugo_urls(self):
        self.write("doc/a.go", "package a\n")
        self.write("doc/README.md", "[站点](../site/README.md)\n")
        site = self.write(
            "site/README.md", "[源码](../doc/a.go#L120) [图片](pic.png) [快速](/docs/quick-start/)\n"
        )
        self.write("site/pic.png", "png")
        self.write("site/content/docs/quick-start/_index.md", "# 快速开始\n")
        self.assertEqual(check.check_links(self.root), [])
        site.write_text("[坏 Hugo 地址](/docs/missing/)\n", encoding="utf-8")
        errors = check.check_links(self.root)
        self.assert_error(errors, "site/README.md:1", "链接目标不存在", "/docs/missing/")

    def test_other_readmes_linked_from_index(self):
        self.write("doc/README.md", "[工具](../tools/x/README.md)\n")
        self.write("tools/x/README.md", "![图](../missing.png)\n")
        errors = check.check_links(self.root)
        self.assert_error(errors, "tools/x/README.md:1", "链接目标不存在", "../missing.png")

    def test_links_reject_local_absolute_and_repo_escape(self):
        guide = self.write("doc/guide.md", "# 指南\n\n[好](guide.md)\n")
        self.write("../outside.md", "# 外部\n")
        self.assertEqual(check.check_links(self.root), [])
        guide.write_text(f"# 指南\n\n[本地](file://{guide})\n", encoding="utf-8")
        self.assert_error(check.check_links(self.root), "doc/guide.md:3", "本地文件协议", f"file://{guide}")
        guide.write_text(f"# 指南\n\n[绝对]({guide})\n", encoding="utf-8")
        self.assert_error(check.check_links(self.root), "doc/guide.md:3", "绝对路径", str(guide))
        guide.write_text("# 指南\n\n[用户](/Users/example/doc.md)\n", encoding="utf-8")
        self.assert_error(check.check_links(self.root), "doc/guide.md:3", "绝对路径", "/Users/example/doc.md")
        guide.write_text("# 指南\n\n[越界](../../outside.md)\n", encoding="utf-8")
        self.assert_error(check.check_links(self.root), "doc/guide.md:3", "越出仓库", "../../outside.md")

    def test_issue_index_groups_labels_and_uniqueness(self):
        self.topics(issue(status="Validating"), group="归档")
        self.assert_error(
            check.check_topics(self.root),
            "doc/issues/0001-core-ha.md",
            "状态 Validating 应登记在 doc/issues/README.md 的 ## 在办 分组",
        )
        for status in ("Done", "Rejected", "Superseded"):
            with self.subTest(status=status):
                kwargs = {"status": status}
                if status == "Done":
                    kwargs.update(impl="已完成", review="已通过", valid="已通过")
                self.topics(issue(**kwargs), group="在办")
                self.assert_error(
                    check.check_topics(self.root),
                    f"状态 {status} 应登记在 doc/issues/README.md 的 ## 归档 分组",
                )
        self.topics(issue(status="Validating"))
        self.write(
            "doc/issues/README.md",
            issue_index(("在办", "KIBI-0001", "0001-core-ha.md"), ("归档", "KIBI-0001", "0001-core-ha.md")),
        )
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md 在 doc/issues/README.md 中重复登记"
        )
        self.write("doc/issues/README.md", issue_index())
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md 未在 doc/issues/README.md 中登记链接"
        )
        self.write("doc/issues/README.md", issue_index(("在办", "KIBI-0002", "0001-core-ha.md")))
        self.assert_error(check.check_topics(self.root), "标注 KIBI-0002 与编号 0001 不一致")
        self.write("doc/issues/README.md", issue_index(("在办", "事项", "0001-core-ha.md")))
        self.assert_error(check.check_topics(self.root), "链接标注应为 KIBI-xxxx")
        self.write("doc/issues/README.md", issue_index(("在办", "KIBI-0001", "https://example.com/issue")))
        self.assert_error(check.check_topics(self.root), "链接应指向本目录 Issue")
        self.write("doc/issues/0002-directory.md", issue().replace("KIBI-0001", "KIBI-0002"))
        self.write(
            "doc/issues/README.md",
            issue_index(("在办", "KIBI-0001", "0001-core-ha.md"), ("在办", "KIBI-0001", "0002-directory.md")),
        )
        self.assert_error(check.check_topics(self.root), "标注 KIBI-0001 指向多个 Issue")

    def test_hidden_files_are_ignored_in_topics(self):
        self.topics()
        self.write("doc/issues/.DS_Store", "junk")
        self.write("doc/adr/.DS_Store", "junk")
        self.write("doc/specs/.DS_Store", "junk")
        self.assertEqual(check.check_topics(self.root), [])

    def test_issue_metadata_lines_and_enums(self):
        self.topics(issue(status="Approved"))
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md:3", "状态取值无效：Approved"
        )
        self.topics(issue(impl="已搞定"))
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md:4", "实现取值无效：已搞定"
        )
        self.topics(issue(review="通过"))
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md:5", "评审取值无效：通过")
        self.topics(issue(valid="失败"))
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md:6", "验证取值无效：失败")
        self.topics(
            issue().replace("- 状态：Validating\n- 实现：部分完成", "- 状态：Validating · 实现：部分完成")
        )
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md:3", "应独立为")
        self.topics(issue().replace("# KIBI-0001 测试事项\n\n", "# KIBI-0001 测试事项\n"))
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md:2", "标题后应空一行")

    def test_issue_sections_required_and_non_empty(self):
        self.topics(issue(sections=False))
        errors = check.check_topics(self.root)
        for name in ("验收标准", "证据", "下一步"):
            self.assert_error(errors, f"## {name} 缺少或为空")
        self.topics(
            issue(sections=False)
            + "\n## 验收标准\n\n- 标准\n\n## 证据\n\n- [记录](0001-core-ha.md)\n\n## 下一步\n\n\n"
        )
        self.assert_error(check.check_topics(self.root), "## 下一步 缺少或为空")

    def test_issue_duplicate_status_lines_and_invalid_headings(self):
        self.topics(issue() + "\n- 状态：Done\n")
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md:", "状态行重复：状态", "首次在第 3 行"
        )
        self.topics(issue() + "\n# 额外标题\n")
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md", "只有一个一级标题")
        self.topics(issue().replace("# KIBI-0001 测试事项", "## KIBI-0001 测试事项"))
        self.assert_error(check.check_topics(self.root), "只有一个一级标题")

    def test_done_evidence_inside_fence_does_not_close(self):
        fenced = "```md\n- 签收：[假](0001-core-ha.md)\n```\n"
        self.topics(
            issue(status="Done", impl="已完成", review="已通过", valid="已通过", evidence=fenced),
            group="归档",
        )
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md", "缺少签收链接")
        fake_sections = (
            issue(sections=False) + "\n```md\n## 验收标准\n\n- 假\n\n"
            "## 证据\n\n- [假](0001-core-ha.md)\n\n## 下一步\n\n- 假\n```\n"
        )
        self.topics(fake_sections)
        errors = check.check_topics(self.root)
        for name in ("验收标准", "证据", "下一步"):
            self.assert_error(errors, f"## {name} 缺少或为空")

    def test_done_requires_complete_signoff_and_evidence_link(self):
        cases = [
            ({"status": "Done", "impl": "部分完成", "review": "已通过", "valid": "已通过"}, "标为 Done"),
            ({"status": "Done", "impl": "不适用", "review": "已通过", "valid": "已通过"}, "标为 Done"),
            ({"status": "Done", "impl": "已完成", "review": "有遗留", "valid": "已通过"}, "标为 Done"),
            ({"status": "Done", "impl": "已完成", "review": "已通过", "valid": "部分通过"}, "标为 Done"),
            (
                {
                    "status": "Done",
                    "impl": "已完成",
                    "review": "已通过",
                    "valid": "已通过",
                    "evidence": "- 只有文字\n",
                },
                "缺少签收链接",
            ),
        ]
        for kwargs, reason in cases:
            with self.subTest(kwargs=kwargs):
                self.topics(issue(**kwargs), group="归档")
                self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md", reason)
        self.topics(issue(status="Done", impl="已完成", review="不适用", valid="已通过"), group="归档")
        self.assertEqual(check.check_topics(self.root), [])
        self.topics(issue(status="Done", impl="已完成", review="不适用", valid="不适用"), group="归档")
        self.assertEqual(check.check_topics(self.root), [])

    def test_adr_and_spec_status_enums(self):
        self.topics()
        self.assertEqual(check.check_topics(self.root), [])
        self.write("doc/adr/0001-core-ha.md", adr("已通过"))
        self.write("doc/specs/0001-core-ha.md", spec("已通过"))
        errors = check.check_topics(self.root)
        self.assert_error(errors, "doc/adr/0001-core-ha.md 状态取值无效：已通过")
        self.assert_error(errors, "doc/specs/0001-core-ha.md 状态取值无效：已通过")
        self.write("doc/adr/0001-core-ha.md", "# ADR-0001 测试决策\n\n## 决策\n")
        self.assert_error(check.check_topics(self.root), "doc/adr/0001-core-ha.md 应有一行「- 状态：<值>」")

    def test_topic_filename_number_title_and_index_link(self):
        self.topics()
        self.write("doc/issues/01-bad.md", issue())
        self.assert_error(check.check_topics(self.root), "doc/issues/01-bad.md 文件名应为 NNNN-slug.md")
        (self.root / "doc/issues/01-bad.md").unlink()
        self.write("doc/issues/0001-other.md", issue())
        errors = check.check_topics(self.root)
        self.assert_error(errors, "doc/issues/0001-other.md 编号 0001 与 0001-core-ha.md 重复")
        self.assert_error(errors, "doc/issues/0001-other.md 未在 doc/issues/README.md 中登记链接")
        (self.root / "doc/issues/0001-other.md").unlink()
        self.write("doc/issues/0001-core-ha.md", issue().replace("# KIBI-0001", "# KIBI-0002"))
        self.assert_error(check.check_topics(self.root), "标题 KIBI-0002 与文件名 KIBI-0001 不一致")
        self.write("doc/adr/0001-core-ha.md", adr().replace("# ADR-0001", "# SPEC-0001"))
        self.assert_error(check.check_topics(self.root), "标题 SPEC-0001 与文件名 ADR-0001 不一致")
        self.write("doc/issues/0001-core-ha.md", issue().replace("测试事项", "English Only"))
        self.assert_error(check.check_topics(self.root), "doc/issues/0001-core-ha.md:1 标题缺少中文标题")
        self.write("doc/issues/0001-core-ha.md", issue())
        self.write("doc/adr/0001-core-ha.md", adr())
        self.write("doc/issues/README.md", "# 事项\n")
        self.assert_error(
            check.check_topics(self.root), "doc/issues/0001-core-ha.md 未在 doc/issues/README.md 中登记链接"
        )

    def test_index_summary_lines_are_not_checked(self):
        self.topics()
        self.write(
            "doc/issues/README.md",
            "# 事项\n\n## 在办\n\n- [KIBI-0001](0001-core-ha.md) — `Wrong` · 实现 `乱写` · 评审 `乱写` · 验证 `乱写`\n\n"
            "## 归档\n",
        )
        self.assertEqual(check.check_topics(self.root), [])

    def test_templates_registration(self):
        self.assertEqual(check.check_templates(self.root), [])
        self.write("doc/templates/README.md", "# 模板\n\n- [事项](issue.md)\n")
        self.write("doc/templates/issue.md", "# 模板\n")
        self.assertEqual(check.check_templates(self.root), [])
        self.write("doc/templates/other.md", "# 其他\n")
        errors = check.check_templates(self.root)
        self.assertEqual(errors, ["doc/templates/other.md 未在 doc/templates/README.md 中登记"])
        (self.root / "doc/templates/README.md").unlink()
        self.assertEqual(check.check_templates(self.root), ["doc/templates/README.md 缺少模板目录索引"])

    def make_archive(self):
        folder = self.root / "doc/specs/core-ha"
        folder.mkdir(parents=True, exist_ok=True)
        stage = "".join(f"| E{i:02d} | 本机 | 行 |\n" for i in range(1, 56))
        (folder / check.STAGE5).write_text(stage, encoding="utf-8")
        stage_digest = hashlib.sha256(stage.encode("utf-8")).hexdigest()
        items, digests = [], {}
        for i in range(1, 25):
            name = f"material-{i:02d}.md"
            content = f"归档内容 {i:02d}\n"
            (folder / name).write_text(content, encoding="utf-8")
            digest = hashlib.sha256(content.encode("utf-8")).hexdigest()
            digests[name] = digest
            items.append(
                {"source": f"orig-{i:02d}.md", "sha256": digest, "path": name, "archived_sha256": digest}
            )
        for i in range(1, 6):
            name = f"material-{i:02d}.md"
            items.append(
                {
                    "source": f"orig-{i:02d}.html",
                    "sha256": hashlib.sha256(f"html-{i}".encode()).hexdigest(),
                    "path": name,
                    "archived_sha256": digests[name],
                }
            )
        items.append(
            {
                "source": "stage.md",
                "sha256": stage_digest,
                "path": check.STAGE5,
                "archived_sha256": stage_digest,
            }
        )
        (folder / "manifest.json").write_text(json.dumps(items, ensure_ascii=False), encoding="utf-8")
        return folder, items, stage

    def test_manifest_valid_and_archive_digest_tamper(self):
        folder, _, _ = self.make_archive()
        self.assertEqual(check.check_manifest(self.root), [])
        (folder / "material-01.md").write_text("归档内容被改动\n", encoding="utf-8")
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "doc/specs/core-ha/manifest.json[1] 归档哈希不一致：material-01.md")
        self.assertEqual(len([e for e in errors if "归档哈希不一致" in e]), 2)

    def test_manifest_maps_30_sources_to_25_material_files(self):
        folder, items, _ = self.make_archive()

        def rewrite(changed):
            (folder / "manifest.json").write_text(json.dumps(changed, ensure_ascii=False), encoding="utf-8")

        changed = [dict(item) for item in items]
        changed[5]["path"] = changed[0]["path"]
        changed[5]["archived_sha256"] = changed[0]["archived_sha256"]
        rewrite(changed)
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "应映射到 25 个唯一归档文件，实际 24")
        self.assert_error(errors, "doc/specs/core-ha/material-06.md 未登记在 manifest.json")
        content = "归档内容 25\n"
        (folder / "material-25.md").write_text(content, encoding="utf-8")
        changed = [dict(item) for item in items]
        changed[24]["path"] = "material-25.md"
        changed[24]["archived_sha256"] = hashlib.sha256(content.encode("utf-8")).hexdigest()
        rewrite(changed)
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "应映射到 25 个唯一归档文件，实际 26")

    def test_manifest_rejects_symlink_archive_entries(self):
        folder, _, _ = self.make_archive()
        target = folder / "material-01.md"
        target.unlink()
        target.symlink_to(folder / "material-02.md")
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "manifest.json[1] 归档路径不应为符号链接：material-01.md")
        self.assert_error(errors, "manifest.json[25] 归档路径不应为符号链接：material-01.md")

    def test_manifest_rejects_symlink_stage_file(self):
        folder, _, _ = self.make_archive()
        stage = folder / check.STAGE5
        stage.unlink()
        stage.symlink_to(folder / "material-01.md")
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "manifest.json[30] 归档路径不应为符号链接")
        self.assert_error(errors, "doc/specs/core-ha/KibiKV-Core-v4.1-stage5-67a224eb.md 不应为符号链接")

    def test_manifest_duplicate_unsafe_missing_and_schema(self):
        folder, items, _ = self.make_archive()

        def rewrite(changed):
            (folder / "manifest.json").write_text(json.dumps(changed, ensure_ascii=False), encoding="utf-8")

        duplicate = [dict(item) for item in items]
        duplicate[1]["source"] = duplicate[0]["source"]
        rewrite(duplicate)
        errors = check.check_manifest(self.root)
        self.assert_error(errors, "manifest.json[2] source 重复", "首次在第 1 项")
        duplicate = [dict(item) for item in items]
        duplicate[0]["source"] = "/abs/orig.md"
        rewrite(duplicate)
        self.assert_error(check.check_manifest(self.root), "manifest.json[1] source 不安全：/abs/orig.md")
        for bad_path in ("../a.md", "sub/a.md", "/tmp/a.md", "a\\b.md"):
            with self.subTest(path=bad_path):
                unsafe = [dict(item) for item in items]
                unsafe[0]["path"] = bad_path
                rewrite(unsafe)
                self.assert_error(
                    check.check_manifest(self.root), "manifest.json[1] 归档路径不安全：", bad_path
                )
        missing = [dict(item) for item in items]
        missing[0]["path"] = "missing.md"
        rewrite(missing)
        self.assert_error(check.check_manifest(self.root), "manifest.json[1] 归档文件不存在：missing.md")
        bad_hash = [dict(item) for item in items]
        bad_hash[0]["sha256"] = "xyz"
        rewrite(bad_hash)
        self.assert_error(check.check_manifest(self.root), "manifest.json[1] sha256 不是 64 位 sha256")
        rewrite(items[:29])
        self.assert_error(check.check_manifest(self.root), "应为 30 项，实际 29")
        rewrite(items)
        (folder / "extra.txt").write_text("x", encoding="utf-8")
        self.assert_error(
            check.check_manifest(self.root), "doc/specs/core-ha/extra.txt 未登记在 manifest.json"
        )

    def test_stage5_e_rows_unique_complete(self):
        folder, items, original = self.make_archive()

        def rewrite_stage(text):
            (folder / check.STAGE5).write_text(text, encoding="utf-8")
            digest = hashlib.sha256(text.encode("utf-8")).hexdigest()
            items[-1].update(sha256=digest, archived_sha256=digest)
            (folder / "manifest.json").write_text(json.dumps(items, ensure_ascii=False), encoding="utf-8")

        self.assertEqual(check.check_manifest(self.root), [])
        rewrite_stage(original + "| E01 | 本机 | 重复行 |\n")
        self.assert_error(check.check_manifest(self.root), "KibiKV-Core-v4.1-stage5-67a224eb.md:", "E01 重复")
        lines = original.splitlines()
        rewrite_stage("\n".join(lines[:-1]) + "\n")
        self.assert_error(check.check_manifest(self.root), "缺少 E55")
        rewrite_stage(original + "| E56 | 本机 | 多余 |\n")
        self.assert_error(check.check_manifest(self.root), "多余编号 E56")

    def test_anchor_slug_ignores_code_fence(self):
        text = "# 标题目录\n\n## 1. 版本与原文\n\n## 重复\n\n## 重复\n\n```\n## 围栏\n```\n"
        self.assertIn("标题目录", check.anchors(text))
        self.assertIn("1-版本与原文", check.anchors(text))
        self.assertIn("重复-1", check.anchors(text))
        self.assertNotIn("围栏", check.anchors(text))

    def test_run_full_fixture(self):
        self.write("AGENTS.md", "# 指南\n\n见[索引](doc/README.md#两套文档的维护机制)。\n")
        self.write("README.md", "# Root\n\n[文档](doc/README.md)\n")
        self.write("README_zh.md", "# 根\n\n[文档](doc/README.md)\n")
        self.write("doc/README.md", "# 文档索引\n\n## 两套文档的维护机制\n\n- [事项](issues/README.md)\n")
        self.topics()
        self.make_archive()
        self.write("doc/specs/core-ha/README.md", "# 归档\n\n- [归档文件](material-01.md)\n")
        self.write("doc/templates/README.md", "# 模板\n\n- [模板](issue.md)\n")
        self.write("doc/templates/issue.md", "# 模板\n")
        self.assertEqual(check.run(self.root), [])


if __name__ == "__main__":
    unittest.main()
