"""doc/portal/portal.py 的临时夹具构建与隔离测试。"""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import portal

REAL_ROOT = Path(__file__).resolve().parents[2]
SECRET_TOKENS = (
    "SECRET_DEEP_SPEC_7f3a",
    "SECRET_UNSELECTED_ARCH_9c2b",
    "SECRET_HISTORY_41d0",
    "SECRET_CONFIG_12ab",
    "SECRET_SHARED_5e1c",
    "SECRET_VALIDATION_DEEP_5e1c",
    "SECRET_NESTED_ISSUE_22aa",
    "SECRET_SITE_README_77ee",
    "SECRET_IMAGE_66cc",
)
ISSUES = (
    ("0001", "阅读站隔离核对", "Validating", "内部样例甲"),
    ("0002", "机读输出核对", "Implementing", "内部样例乙"),
    ("0003", "已完成样例", "Done", "内部样例丙"),
    ("0004", "已拒绝样例", "Rejected", "内部样例丁"),
    ("0005", "已替代样例", "Superseded", "内部样例戊"),
    ("0006", "延后样例", "Deferred", "内部样例己"),
)


def write_text(root, rel, content):
    path = root / rel
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content.strip("\n") + "\n", encoding="utf-8")


def snapshot(root):
    return {
        p.relative_to(root).as_posix(): ("link", os.readlink(p))
        if p.is_symlink()
        else ("file", hashlib.sha256(p.read_bytes()).hexdigest())
        if p.is_file()
        else ("dir", "")
        for p in sorted(root.rglob("*"))
    }


def text_files(out):
    for path in sorted(out.rglob("*")):
        if path.is_file() and path.suffix in {".html", ".md", ".json", ".txt", ".css", ".js", ".svg"}:
            yield path.relative_to(out).as_posix(), path.read_text(encoding="utf-8")


def make_fixture_repo(root):
    for folder, names in (("site", ("go.mod", "go.sum")), ("doc/portal", ("portal.py", "hugo.yaml"))):
        (root / folder).mkdir(parents=True, exist_ok=True)
        for name in names:
            shutil.copy2(REAL_ROOT / folder / name, root / folder / name)
    write_text(root, "site/README.md", "# 站点说明\n\nSECRET_SITE_README_77ee")
    write_text(
        root,
        "doc/roadmap_zh.md",
        """# KibiKV 内部路线图
本页是路线图摘要，包含路线图专用中文词。详见[工作流程](workflow_zh.md)、[阶段标题](workflow_zh.md#流程步骤)与[Issue 例](issues/KIBI-0001.md)。
![架构图](pictures/architecture.png)
## 阶段一
- 参考：[架构说明](architecture_zh.md#代码地图)、[原始规格](specs/core-ha/raw_plan.md)、[验证目录](validation/)、[共享 Core](managed_core_zh.md)、[站点说明](../site/README.md)、[外部](https://example.invalid/oink)
""",
    )
    write_text(
        root,
        "doc/workflow_zh.md",
        """# 工作流程
流程说明包含流程专用中文词，并回到[路线图](roadmap_zh.md#阶段一)。
流程参考[引用路线图][roadmap]与[历史引用][hist]。
[roadmap]: roadmap_zh.md
[hist]: history_zh.md#旧方案
## 流程步骤
1. [ADR 索引](adr/README.md)、[规格目录](specs/)、[模板](templates/README.md)、[共享 Core](managed_core_zh.md)、[验证概览](validation/README.md)。
2. 外部参考保持原样：[上游说明](https://example.invalid/upstream)。
""",
    )
    write_text(
        root,
        "doc/issues/README.md",
        "# 在研 Issue 索引\n在研 Issue 列表，返回[路线图](../roadmap_zh.md)与[工作流程](../workflow_zh.md)。",
    )
    for number, title, status, marker in ISSUES:
        write_text(
            root,
            f"doc/issues/KIBI-{number}.md",
            f"""# KIBI-{number} {title}
- 状态：{status}
- 实现：部分完成
- 评审：有遗留
- 验证：部分通过
正文包含中文关键词「{marker}」，关联[工作流程](../workflow_zh.md)与[路线图](../roadmap_zh.md)。
""",
        )
    write_text(
        root, "doc/adr/README.md", "# 架构决策记录\nADR 索引，阅读[决策 0001](0001-internal-portal.md)。"
    )
    write_text(
        root,
        "doc/adr/0001-internal-portal.md",
        "# ADR-0001 内部阅读站隔离决策\n- 状态：已接受\n本决策与[路线图](../roadmap_zh.md)一致，参考[原始规格](../specs/core-ha/raw_plan.md)。",
    )
    write_text(
        root,
        "doc/specs/README.md",
        "# 内部规格\n规格索引，阅读[范围规格](portal-scope.md)，深层[原始材料](core-ha/raw_plan.md)不得发布。",
    )
    write_text(
        root,
        "doc/specs/portal-scope.md",
        "# 内部阅读站范围规格\n规格正文包含规格专用中文词。\n## 白名单\n仅发布白名单文档。",
    )
    write_text(root, "doc/templates/README.md", "# 文档模板\n模板索引，阅读[Issue 模板](issue_template.md)。")
    write_text(
        root,
        "doc/templates/issue_template.md",
        """# Issue 模板
模板说明包含模板专用中文词。
```markdown
# KIBI-0000 标题
- 状态：待填写
- 实现：待填写
- 评审：待填写
- 验证：待填写
```
""",
    )
    write_text(
        root,
        "doc/managed_core_zh.md",
        "# 共享 Core 工程专题\n共享 Core 包含工程专题专用中文词，参见[工作流程](workflow_zh.md)。",
    )
    write_text(
        root,
        "doc/validation/README.md",
        "# 内部验证概览\n验证概览包含验证概览专用中文词，参见[路线图](roadmap_zh.md)与[历史报告](functional_regression_zh.md#旧结论)。",
    )
    write_text(
        root, "doc/validation/functional_regression_zh.md", "# 历史验证报告\n\nSECRET_VALIDATION_DEEP_5e1c"
    )
    write_text(root, "doc/specs/core-ha/raw_plan.md", "# 原始规格\n\nSECRET_DEEP_SPEC_7f3a")
    write_text(root, "doc/issues/nested/hidden.md", "# 嵌套 Issue\n\nSECRET_NESTED_ISSUE_22aa")
    write_text(root, "doc/architecture_zh.md", "# 架构说明\n\nSECRET_UNSELECTED_ARCH_9c2b")
    write_text(root, "doc/history_zh.md", "# 历史草案\n\nSECRET_HISTORY_41d0")
    write_text(root, "doc/shared/secret.md", "# 共享秘密\n\nSECRET_SHARED_5e1c")
    write_text(root, "doc/config.toml", 'secret = "SECRET_CONFIG_12ab"')
    write_text(root, "config/core.toml", 'secret = "SECRET_CONFIG_12ab"')
    (root / "doc/pictures").mkdir(parents=True)
    (root / "doc/pictures/architecture.png").write_text("SECRET_IMAGE_66cc\n", encoding="utf-8")


class PortalTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temp.cleanup)
        cls.fixture_root = Path(cls.temp.name) / "repo"
        make_fixture_repo(cls.fixture_root)
        cls.site = portal.build_site(cls.fixture_root)
        cls.addClassCleanup(cls.site.cleanup)
        portal.check_output(cls.site)

    def _mutated_fixture(self, mutate):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        repo = Path(temp.name) / "repo"
        shutil.copytree(self.fixture_root, repo)
        mutate(repo)
        return repo

    def test_check_command_builds_without_repo_artifacts(self):
        before = snapshot(self.fixture_root)
        process = subprocess.run(
            [sys.executable, "-B", str(self.fixture_root / "doc/portal/portal.py"), "check"],
            cwd=self.fixture_root,
            text=True,
            capture_output=True,
            timeout=180,
            check=False,
        )
        self.assertEqual(process.returncode, 0, process.stdout + "\n" + process.stderr)
        self.assertIn("检查通过", process.stdout)
        self.assertEqual(snapshot(self.fixture_root), before, "check 不应在仓库或夹具中生成构建产物")

    def test_output_scope_and_links(self):
        out = self.site.out_dir
        texts = dict(text_files(out))
        joined = "\n".join(texts.values())
        for token in SECRET_TOKENS:
            self.assertNotIn(token, joined, f"未收录材料 {token} 泄漏到输出")
        self.assertFalse((out / "doc").exists() or (out / "_print").exists())
        self.assertFalse(any(path.is_symlink() for path in out.rglob("*")))
        self.assertEqual([p.suffix for p in out.rglob("*") if p.suffix in (".toml", ".yaml", ".yml")], [])
        self.assertFalse(any("core-ha" in path.relative_to(out).as_posix() for path in out.rglob("*")))
        json_files = {path.relative_to(out).as_posix() for path in out.rglob("*.json")}
        search_files = [name for name in json_files if name.startswith("offline-search-index.zh.")]
        self.assertEqual(len(search_files), 1)
        self.assertEqual(json_files, {"navigation.json", search_files[0]})
        roadmap_md = texts["docs/roadmap/index.md"]
        for expected in (
            "/docs/workflow/",
            "/docs/workflow/#流程步骤",
            "/docs/issues/kibi-0001/",
            "/docs/validation/",
            "/docs/managed-core/",
            "doc/architecture_zh.md#代码地图",
            "doc/specs/core-ha/raw_plan.md",
            "doc/pictures/architecture.png",
            "site/README.md",
            "https://example.invalid/oink",
        ):
            self.assertIn(expected, roadmap_md)
        for forbidden in ("](workflow_zh.md", "](architecture_zh.md", "](specs/core-ha", "](pictures/"):
            self.assertNotIn(forbidden, roadmap_md)
        roadmap_html = texts["docs/roadmap/index.html"]
        self.assertIn("doc/architecture_zh.md#代码地图", roadmap_html)
        self.assertNotIn('href="architecture_zh.md', roadmap_html)
        self.assertNotIn('href="specs/core-ha', roadmap_html)
        workflow_md = texts["docs/workflow/index.md"]
        for expected in (
            "/docs/roadmap/#阶段一",
            "/docs/roadmap/",
            "/docs/adr/",
            "/docs/specs/",
            "/docs/templates/",
            "/docs/validation/",
            "doc/history_zh.md#旧方案",
        ):
            self.assertIn(expected, workflow_md)
        home_html, home_md = texts["index.html"], texts["index.md"]
        self.assertIn("内部研发资料", home_html)
        self.assertIn("内部资料", home_html)
        self.assertIn("内部资料", home_md)
        home_data = json.loads((self.site.workspace / "site/data/home.json").read_text(encoding="utf-8"))
        actions = {action["url"]: action["label"] for action in home_data["hero"]["actions"]}
        for route, label in (
            ("docs/roadmap/", "路线图"),
            ("docs/in-progress/", "在办事项"),
            ("docs/workflow/", "工作流程"),
            ("docs/adr/", "决策记录"),
            ("docs/specs/", "规格"),
        ):
            self.assertEqual(actions.get(route), label)
        self.assertNotIn("请勿外传", home_data["hero"]["lead"])
        self.assertNotIn("请勿外传", home_data["markdown"]["body"])
        links = (
            "/docs/roadmap/",
            "/docs/in-progress/",
            "/docs/workflow/",
            "/docs/adr/",
            "/docs/specs/",
            "/docs/issues/",
            "/llms.txt",
            "/navigation.json",
            "/docs/llms-full.txt",
        )
        for link in links:
            self.assertIn(link, home_html)
            self.assertIn(link, home_md)
        search = json.loads(texts[search_files[0]])
        search_text = json.dumps(search, ensure_ascii=False)
        for marker in (
            "路线图专用中文词",
            "流程专用中文词",
            "工程专题专用中文词",
            "验证概览专用中文词",
            "规格专用中文词",
            "模板专用中文词",
            "内部样例甲",
            "内部样例乙",
            "内部样例己",
        ):
            self.assertIn(marker, search_text)
        self.assertEqual(
            {row["ref"] for row in search},
            {
                "/docs/",
                "/docs/roadmap/",
                "/docs/workflow/",
                "/docs/in-progress/",
                "/docs/issues/",
                "/docs/adr/",
                "/docs/adr/0001-internal-portal/",
                "/docs/specs/",
                "/docs/specs/portal-scope/",
                "/docs/templates/",
                "/docs/templates/issue-template/",
                "/docs/managed-core/",
                "/docs/validation/",
                *{f"/docs/issues/kibi-{number}/" for number, *_ in ISSUES},
            },
        )
        for token in ("file://", "localhost", "127.0.0.1", "/Users/", "SECRET_"):
            self.assertNotIn(token, joined)

    def test_in_progress_excludes_closed_statuses(self):
        md = (self.site.out_dir / "docs/in-progress/index.md").read_text(encoding="utf-8")
        html = (self.site.out_dir / "docs/in-progress/index.html").read_text(encoding="utf-8")
        for number in ("0001", "0002", "0006"):
            self.assertIn(f"/docs/issues/kibi-{number}/", md)
            self.assertIn(f"/docs/issues/kibi-{number}/", html)
        for number in ("0003", "0004", "0005"):
            self.assertNotIn(f"/docs/issues/kibi-{number}/", md)
        for status in ("Validating", "Implementing", "Deferred"):
            self.assertIn(status, md)
            self.assertIn(status, html)

    def test_rejects_unsafe_sources(self):
        def symlink(repo):
            (repo / "doc/issues/evil.md").symlink_to(repo / "doc/architecture_zh.md")

        with self.assertRaises(portal.PortalError) as ctx:
            portal._discover_raw(self._mutated_fixture(symlink))
        self.assertIn("符号链接", str(ctx.exception))
        for name, mutate_text, needle in (
            ("front matter", lambda t: "---\ntitle: x\n---\n\n" + t, "front matter"),
            ("script", lambda t: t + "\n<script>alert(1)</script>\n", "HTML"),
            ("shortcode", lambda t: t + '\n{{< include file="x" >}}\n', "短代码"),
        ):
            with self.subTest(name=name):

                def mutate(repo, fn=mutate_text):
                    path = repo / "doc/roadmap_zh.md"
                    write_text(repo, "doc/roadmap_zh.md", fn(path.read_text(encoding="utf-8")))

                with self.assertRaises(portal.PortalError) as ctx:
                    portal._discover_raw(self._mutated_fixture(mutate))
                self.assertIn(needle, str(ctx.exception))

    def test_rejects_local_links_and_invalid_headings(self):
        for name, link in (
            ("file", "[本机](file:///Users/example/secret.md)"),
            ("loopback", "[本机](http://127.0.0.1:9999/secret)"),
            ("absolute", "[本机](/Users/example/secret.md)"),
            ("escape", "[越界](../../../etc/passwd)"),
        ):
            with self.subTest(name=name):

                def mutate(repo, link=link):
                    path = repo / "doc/roadmap_zh.md"
                    write_text(repo, "doc/roadmap_zh.md", path.read_text(encoding="utf-8") + "\n" + link)

                with self.assertRaises(portal.PortalError):
                    portal._make_pages(portal._discover_raw(self._mutated_fixture(mutate)))

        def bad_title(repo):
            write_text(
                repo,
                "doc/workflow_zh.md",
                (repo / "doc/workflow_zh.md")
                .read_text(encoding="utf-8")
                .replace("# 工作流程", "# Workflow", 1),
            )

        def missing_field(repo):
            write_text(
                repo,
                "doc/issues/KIBI-0001.md",
                (repo / "doc/issues/KIBI-0001.md")
                .read_text(encoding="utf-8")
                .replace("- 验证：部分通过\n", "", 1),
            )

        for name, mutate, needle in (
            ("non-chinese-title", bad_title, "中文"),
            ("missing-issue-field", missing_field, "验证"),
        ):
            with self.subTest(name=name):
                with self.assertRaises(portal.PortalError) as ctx:
                    portal._discover_raw(self._mutated_fixture(mutate))
                self.assertIn(needle, str(ctx.exception))

    def test_serve_defaults_to_loopback(self):
        args = portal.parse_args(["serve", "--port", "1414"])
        self.assertEqual((args.command, args.port), ("serve", 1414))
        self.assertEqual(portal.SERVE_HOST, "127.0.0.1")
        self.assertEqual(portal.preview_url(1414), "http://127.0.0.1:1414/")
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            portal.parse_args(["serve", "--port", "0"])
        with self.assertRaises(portal.PortalError):
            portal.preview_url(70000)

    def test_preview_base_url_builds_and_checks(self):
        site = portal.build_site(self.fixture_root, base_url="http://127.0.0.1:1414/")
        self.addCleanup(site.cleanup)
        portal.check_output(site)
        self.assertIn("127.0.0.1:1414", (site.out_dir / "navigation.json").read_text(encoding="utf-8"))

    def test_rejects_duplicate_issue_ids(self):
        duplicate = """# KIBI-0001 重复编号
- 状态：Deferred
- 实现：部分完成
- 评审：有遗留
- 验证：部分通过
正文包含中文说明。
"""

        def mutate(repo):
            write_text(repo, "doc/issues/KIBI-0001-copy.md", duplicate)

        with self.assertRaises(portal.PortalError) as ctx:
            portal._discover_raw(self._mutated_fixture(mutate))
        self.assertIn("重复", str(ctx.exception))
        self.assertIn("KIBI-0001", str(ctx.exception))

    def test_check_page_content_rejects_closed_issue_in_in_progress_markdown(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        out = Path(temp.name) / "out"
        shutil.copytree(self.site.out_dir, out)
        index = out / "docs/in-progress/index.md"
        index.write_text(
            index.read_text(encoding="utf-8") + "\n- [KIBI-0003 已完成样例](/docs/issues/kibi-0003/)\n",
            encoding="utf-8",
        )
        site = portal.BuiltSite(
            Path(temp.name), out, self.site.base_url, self.site.pages, self.site.repo_root
        )
        with self.assertRaises(portal.PortalError) as ctx:
            portal._check_page_content(site)
        self.assertIn("已关闭", str(ctx.exception))

    def test_check_leaks_scans_text_assets(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        out = root / "out"
        out.mkdir()
        for suffix in (".js", ".css", ".svg"):
            (out / f"leak{suffix}").write_text(str(self.site.repo_root), encoding="utf-8")
        site = portal.BuiltSite(
            root / "workspace", out, self.site.base_url, self.site.pages, self.site.repo_root
        )
        with self.assertRaises(portal.PortalError) as ctx:
            portal._check_leaks(site)
        for suffix in (".js", ".css", ".svg"):
            self.assertIn(f"leak{suffix}", str(ctx.exception))

    def test_hugo_timeout_reports_informative_error(self):
        timeout = subprocess.TimeoutExpired(
            ["hugo"], portal.HUGO_TIMEOUT_SECONDS, output="partial", stderr="stuck"
        )
        patcher = mock.patch.object(portal.subprocess, "run", side_effect=timeout)
        patcher.start()
        self.addCleanup(patcher.stop)
        with self.assertRaises(portal.PortalError) as ctx:
            portal.build_site(self.fixture_root)
        message = str(ctx.exception)
        self.assertIn("超时", message)
        self.assertIn(str(portal.HUGO_TIMEOUT_SECONDS), message)
        self.assertIn("partial", message)
        self.assertIn("stuck", message)


if __name__ == "__main__":
    unittest.main()
