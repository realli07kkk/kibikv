"""运行 python3 -B -m unittest discover -s site。"""

import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import check


class TerminologyTests(unittest.TestCase):
    def test_current_topics_and_history(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "doc").mkdir()
            (root / "doc/README.md").write_text(
                "[当前](current.md#用法)\n## 历史背景\n[冻结](archive.md)\n", encoding="utf-8")
            (root / "doc/current.md").write_text("从节点", encoding="utf-8")
            (root / "doc/archive.md").write_text("旧设计中的从节点", encoding="utf-8")
            for folder in ("tools/demo", "cmd/example", "third_party", "extern", "vendor"):
                (root / folder).mkdir(parents=True)
                (root / folder / "demo_test.go").write_text("// 从库", encoding="utf-8")
            with patch.object(check, "SITE", root / "site"):
                sources = set(check.terminology_sources([]))
            self.assertIn(root / "doc/current.md", sources)
            self.assertNotIn(root / "doc/archive.md", sources)
            self.assertEqual({p for p in sources if p.name == "demo_test.go"},
                             {root / "tools/demo/demo_test.go", root / "cmd/example/demo_test.go"})

    def test_history_sections(self):
        for path, title in [("doc/README.md", "历史背景"),
                            ("doc/documentation_review_zh.md", "Review 记录"),
                            ("doc/validation/README.md", "真机环境记录")]:
            with self.subTest(path=path):
                text = f"从库\n## {title}\n### 旧记录\n主从\n## 维护流程\n从节点"
                self.assertEqual(list(check.terminology_issues(path, text)), [(1, "从库"), (6, "从节点")])

    def test_go_comments(self):
        source = r'''package demo
const url = "https://example.invalid/从库"
const raw = `// 主从
/* 同址 */`
const quoted = "text \" // 异址"
var x = '/' // 启动身份
/* 注释
同代异址 */ var y = "主节点" /* 复探 */
'''
        self.assertEqual(list(check.terminology_issues("pkg/demo_test.go", source)),
                         [(6, "启动身份"), (8, "同代异址"), (8, "复探")])

    def test_scope_and_exceptions(self):
        cases = [
            ("doc/runtime_and_recovery_zh.md", "凭据部署版本号"),
            ("doc/runtime_and_recovery_zh.md", "显式提升只在已核对物理角色后推进部署版本号"),
            ("doc/shared/otel_metrics_zh.md", "下发的选主版本已过期"),
            ("doc/capability_boundaries_zh.md", "同一选主版本内重报"),
            ("doc/shared/otel_metrics_zh.md", "主库提升部署版本号"),
            ("cmd/console/assets/resources.js", "label: 'avg slaves'"),
            ("cmd/console/assets/resource-detail.js", "title: 'Avg Sentinels'"),
            ("pkg/topom/health_report.go", 'return "主节点"'),
        ]
        for path, text in cases:
            with self.subTest(path=path, text=text):
                self.assertTrue(list(check.terminology_issues(path, text)))
        self.assertEqual(list(check.terminology_issues(
            "doc/FAQ_zh.md", "主从异步复制下，切换主库。\n从节点")), [(2, "从节点")])
        self.assertFalse(list(check.terminology_issues(
            "pkg/proxy/control.go", "// 同一选主版本下的配置意图。同代升级。恢复探测。")))
        self.assertFalse(list(check.terminology_issues(
            "cmd/console/assets/resources.js", "key: 'slaves', label: '平均副本数'")))
