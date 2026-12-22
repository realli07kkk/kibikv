"""离线核对原生指标、字典、展开和折叠面板、预置与演示数据。"""

from collections import Counter
import json
from pathlib import Path
import re
import tempfile
import unittest
from unittest.mock import patch

import dashboards as g
import demo
import stack


def panels(items):
    for item in items:
        yield item
        yield from panels(item.get("panels", []))


class DashboardTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.catalog = g.read_catalog()
        cls.boards = {path.stem: json.loads(path.read_text(encoding="utf-8"))
                      for path in g.OUTPUT.glob("*.json")}

    def test_dictionary_matches_instruments(self):
        root = g.ROOT.parents[1]
        # 直接检查埋点，防止仅凭文档和同源生成的面板相互校验。
        code = "\n".join(p.read_text(encoding="utf-8") for path in ("cmd", "pkg")
                         for p in (root / path).rglob("*.go") if not p.name.endswith("_test.go"))
        names = set(re.findall(r'"(kibikv_[a-z0-9_]+)"', code)) - {"kibikv_monitor_"}
        fixed = {m.name: m.kind for m in self.catalog.values() if not m.scope}
        self.assertEqual(names, fixed.keys())
        for call, name in re.findall(r'\.(Gauge|Counter|Durations?)\("(kibikv_[a-z0-9_]+)"', code):
            if name != "kibikv_monitor_":
                self.assertEqual(fixed[name], {"Gauge": "Gauge", "Counter": "Sum"}.get(call, "Histogram"), name)
        kinds = {m.name: m.kind for m in self.catalog.values()}
        self.assertEqual(Counter(kinds.values()), {"Sum": 79, "Gauge": 231, "Histogram": 15})
        self.assertEqual(len(fixed), 123)
        summary = g.DICTIONARY.read_text(encoding="utf-8")
        self.assertIn(f"覆盖 {len(kinds)} 个 OTLP 指标名", summary)
        self.assertIn(f"{len(fixed)} 个由 Go 组件直接上报", summary)
        for kind, count in Counter(kinds.values()).items():
            self.assertIn(f"**{kind}**（{count} 个）", summary)
        self.assertEqual(Counter(m.scope for m in self.catalog.values() if m.scope),
                         {"cluster": 68, "proxy": 63, "server": 92, "group": 22, "slot": 4,
                          "migration": 10, "command": 6, "rule": 9, "error": 1})
        for m in self.catalog.values():
            if m.scope:
                self.assertIn('"' + m.key + '"', code)
            self.assertIn(m.unit, g.UNITS)
            self.assertTrue(m.desc.endswith("。"), m.name)

    def test_templates_and_selectors(self):
        self.assertEqual(set(self.boards), {"kibikv-" + slug for slug in g.BOARDS})
        actual = set()
        for uid, b in self.boards.items():
            self.assertEqual(b, g.make_board(uid.removeprefix("kibikv-"), self.catalog), uid)
            for link in b["links"]:
                if link["type"] == "link":
                    self.assertIn(link["url"].removeprefix("/d/"), self.boards)
            variables = {v["name"] for v in b["templating"]["list"]}
            ids = set()
            for p in panels(b["panels"]):
                self.assertNotIn(p["id"], ids)
                ids.add(p["id"])
                self.assertLessEqual(p["gridPos"]["x"] + p["gridPos"]["w"], 24)
                if p["type"] == "row":
                    self.assertEqual(bool(p["panels"]), p["collapsed"])
                    continue
                self.assertTrue(p["targets"] and p["description"])
                for q in p["targets"]:
                    self.assertEqual(q["datasource"], g.DS)
                    expr = q["expr"]
                    self.assertLessEqual(set(re.findall(r'\$([a-z_]+)', expr)), variables | {"__rate_interval"})
                    if uid == "kibikv-overview":
                        continue
                    scope = re.search(r'scope="(\w+)"', expr)
                    for name in re.findall(r'\b(kibikv_[a-z0-9_]+)\{', expr):
                        actual.add((name, scope[1] if scope else ""))
        expected = {(m.name + suffix, m.scope) for m in self.catalog.values()
                    for suffix in (("_bucket", "_sum", "_count") if m.kind == "Histogram" else ("",))}
        self.assertEqual(actual, expected)

    def test_demo_has_all_series_and_separate_storage(self):
        actual = {(r["metric"]["__name__"], r["metric"].get("scope", "")) for r in demo.rows(1800000000)}
        for m in self.catalog.values():
            for suffix in (("_bucket", "_sum", "_count") if m.kind == "Histogram" else ("",)):
                self.assertIn((m.name + suffix, m.scope), actual)
        with patch.dict(stack.SERVICES), tempfile.TemporaryDirectory() as d, \
                patch.object(stack, "RUNTIME", Path(d)), patch.object(stack, "PASSWORD", Path(d) / "password"):
            real = stack.command("metrics")
            self.assertNotIn("demo", stack.SERVICES)
            stack.enable_demo()
            self.assertEqual(real, stack.command("metrics"))
            self.assertIn(f"-httpListenAddr=127.0.0.1:{demo.PORT}", stack.command("demo"))
            self.assertIn("-storageDataPath=" + str(Path(d) / "data/demo"), stack.command("demo"))
            env = stack.environment("grafana")
            self.assertEqual(env["KIBIKV_DASHBOARDS"], str(g.OUTPUT))
            config = Path(env["GF_PATHS_PROVISIONING"])
            self.assertTrue((config / "dashboards/kibikv.yaml").exists())
            self.assertEqual(json.loads((config / "datasources/kibikv-demo.yaml").read_text()), demo.datasource())


if __name__ == "__main__":
    unittest.main()
