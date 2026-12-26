"""读取独立旧版快照。此测试没有更新历史的选项。"""
from dataclasses import replace
import hashlib
import json
import re
import unittest

import dashboards as g

BASE = g.ROOT / "testdata/0f363650.json"
ROOT = g.ROOT.parents[1]
# 新增固定名称须逐个声明允许的额外维度和单实例序列预算。
# 预算按实例或已登记集群计算，不允许把任意业务身份塞入 cluster_id。
CLUSTER = ["registered_cluster"]
CONTRACT = json.loads((g.ROOT / "testdata/additions.json").read_text())
ADDITIONS = {k: (v["labels"], v["budget"]) for k, v in CONTRACT.items()}


def fingerprint(value):
    if not isinstance(value, str):
        value = json.dumps(value, ensure_ascii=False, separators=(",", ":"), sort_keys=True)
    return hashlib.sha256(value.encode()).hexdigest()[:24]


def expressions(m):
    return [q["expr"] for service in m.services() for q in g.queries(m, service, "trend")]


def verify(old, catalog, additions):
    if old["revision"] != "0f3636507a6b1b3737bb3674dffb739651a4cd9d" or not old["metrics"]:
        raise ValueError("历史版本不符或样本缺失")
    issues = []
    for ident, row in old["metrics"].items():
        detail = f"{ident} {row[0]} kibikv-{row[6]}"
        if ident not in catalog:
            issues.append(f"{detail} 已删除")
            continue
        m = catalog[ident]
        current = [m.name, m.kind, m.unit, m.source, m.scope, list(m.labels), m.board(),
                   fingerprint(m.desc), fingerprint(expressions(m))]
        if len(row) != len(current) or len(row) != len(old["columns"]):
            raise ValueError(f"{ident} 样本不完整")
        for name, a, b in zip(old["columns"], row, current):
            if a != b:
                issues.append(f"{detail} {name} {a!r} -> {b!r}")
        if ident in old["queries"] and expressions(m) != old["queries"][ident]:
            issues.append(f"{detail} 旧查询不符")
    added = catalog.keys() - old["metrics"].keys()
    if added != additions.keys():
        issues.append(f"序列预算未登记或过期 {sorted(added ^ additions.keys())}")
    for ident in sorted(added & additions.keys()):
        fields, budget = additions[ident]
        m = catalog[ident]
        if ident in CONTRACT and (m.kind, m.unit) != (CONTRACT[ident]["kind"], CONTRACT[ident]["unit"]):
            issues.append(f"{ident} 类型或单位漂移")
        if set(m.labels) != set(fields) or set(m.labels) & set(old["resource"]):
            issues.append(f"{ident} 标签与资源边界不符")
        cost = 1
        if m.kind == "Histogram":
            cost = (15 if m.unit == "1" else len(old["buckets"])) + 3
            if m.unit not in {"1", "s"} or (m.unit == "s") != m.name.endswith("_seconds"):
                issues.append(f"{ident} 分布单位错误")
        for key, values in fields.items():
            if key == "cluster_id" and (values != CLUSTER or m.source != "Core" or m.board() != "control"):
                issues.append(f"{ident} 集群身份范围错误")
            if key in {"user", "address", "operation_id", "error", "key"} or not values or len(set(values)) != len(values):
                issues.append(f"{ident} 维度不受限 {key}")
            cost *= len(values)
        if not 0 < cost <= budget:
            issues.append(f"{ident} 预计 {cost} 条，预算 {budget}")
    if issues:
        raise ValueError("\n".join(issues))


class HistoricalMetrics(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.old = json.loads(BASE.read_text())
        cls.current = g.read_catalog()

    def test_protected_contract(self):
        self.assertEqual(len(self.old["metrics"]), 446)
        self.assertEqual(len({r[0] for r in self.old["metrics"].values()}), 373)
        verify(self.old, self.current, ADDITIONS)
        # 旧版告警跳转保持 UID、作用域和查询。面板编号由现行生成器解析。
        panels = json.loads((g.ALERT / "panels_gen.json").read_text())
        guides = json.loads((g.ALERT / "guides.json").read_text())
        for key, uid in self.old["panels"].items():
            self.assertEqual(panels[key]["uid"], uid, key)
            self.assertEqual(panels[key]["unit"], self.current[key].unit, key)
        for key, digest in self.old["guides"].items():
            self.assertEqual(fingerprint(guides[key]), digest, key)
        provider = (ROOT / "pkg/telemetry/provider.go").read_text().split("res := resource.")[0]
        self.assertEqual(sorted(self.old["resource"]), sorted(re.findall(r'attribute.String\("([^"]+)"', provider)))

    def test_joint_drift_is_rejected(self):
        for key in ("proxy_requests_total", "proxy.online", "core_leader_ready"):
            m = self.current[key]
            for bad in (None, replace(m, kind="Histogram"), replace(m, unit="By"),
                        replace(m, labels=("service.name",)), replace(m, desc="换统计时点。")):
                updated = dict(self.current)
                if bad is None:
                    updated.pop(key)
                else:
                    updated[key] = bad
                with self.assertRaisesRegex(ValueError, f"{key} .*kibikv-{m.board()}"):
                    verify(self.old, updated, ADDITIONS)

    def test_label_evolution(self):
        for name, values, budget, ok in (
            ("result", ("ok", "busy"), 2, True), ("result", ("ok", "busy"), 1, False),
            ("address", (), 1, False), ("service.name", ("service",), 1, False),
            ("operation_id", ("id",), 1, False), ("result", (), 10, False),
        ):
            metric = replace(self.current["proxy_requests_total"], name="kibikv_proxy_new_total", labels=(name,))
            updated = self.current | {metric.ident: metric}
            additions = ADDITIONS | {metric.ident: ({name: values}, budget)}
            if ok:
                verify(self.old, updated, additions)
            else:
                with self.assertRaisesRegex(ValueError, metric.ident):
                    verify(self.old, updated, additions)
        missing = self.current | {"core_leader_ready": replace(self.current["core_leader_ready"], labels=())}
        with self.assertRaisesRegex(ValueError, "labels"):
            verify(self.old, missing, ADDITIONS)
