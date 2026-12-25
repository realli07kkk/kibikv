"""独立探测与恢复复盘的离线边界。"""

from collections import Counter
from copy import deepcopy
import json
from pathlib import Path
import tempfile
import unittest

import dashboards
import rules
import timeline


class EvidenceTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.path = Path(folder.name) / "inventory.json"
        self.data = {"product": "demo", "hosts": ["::1"], "etcd": ["::1"],
                     "entries": ["[::1]:19000", "[::1]:19001"], "canaries": [{"group": 1}, {"group": 2}]}
        self.path.write_text(json.dumps(self.data))
        self.layout = rules.inventory(self.path)

    def test_rules_and_links(self):
        config = rules.rules(self.layout, node=True, etcd=True, otel=True, disk_percent=81)
        generated = config["groups"][0]["rules"]
        names = Counter(x["alert"] for x in generated)
        self.assertEqual(names["KibiKVProbeMissing"], 4)
        self.assertEqual(names["KibiKVGroupAllReadsFailed"], 2)
        self.assertEqual(names["KibiKVEtcdMajorityUnconfirmed"], 1)
        expr = {row["alert"]: row["expr"] for row in generated}
        self.assertIn("kibikv_core_cluster_online", expr["KibiKVCoreMetricsMissing"])
        self.assertIn("sum by (cluster_id)", expr["KibiKVCoreLeaderCount"])
        self.assertIn("kibikv_core_lease_remaining_seconds", expr["KibiKVCoreLeaseDeadline"])
        self.assertIn("increase(kibikv_core_leadership_losses_total", expr["KibiKVCoreLeaderFlapping"])
        self.assertIn("kibikv_core_handoff_pending", expr["KibiKVCoreHandoffPending"])
        self.assertIn("kibikv_core_capacity_exhausted", expr["KibiKVCoreCapacityExhausted"])
        self.assertIn("kibikv_core_recovery_blocked", expr["KibiKVCoreRecoveryBlocked"])
        self.assertIn("kibikv_core_failover_sample_stale", expr["KibiKVCoreFailoverStale"])
        self.assertIn("kibikv_core_failover_drain_pending", expr["KibiKVCoreFailoverDrain"])
        self.assertIn("kibikv_core_failover_fenced_pending", expr["KibiKVCoreFailoverFenced"])
        self.assertIn("kibikv_core_tasks_review", expr["KibiKVCoreTaskReview"])
        self.assertIn("kibikv_core_task_deliveries_pending", expr["KibiKVCoreDeliveryPending"])
        self.assertIn('result="capacity"', expr["KibiKVCoreTaskCapacity"])
        self.assertIn('result="review"', expr["KibiKVCoreSlotMoveReview"])
        self.assertIn("kibikv_core_slot_copy_cleanup_errors_total", expr["KibiKVCoreSlotCopyCleanup"])
        self.assertIn("kibikv_core_failover_legacy_rejected_total", expr["KibiKVCoreLegacyHA"])
        self.assertEqual(len(rules.rules(self.layout)["groups"][0]["rules"]), 10)
        for row in generated:
            ref = row["annotations"]
            self.assertIn(ref["dashboard_uid"].removeprefix("kibikv-"), dashboards.BOARDS)
            page = ref["runbook_path"].strip("/")
            self.assertTrue((dashboards.ROOT.parents[1] / "site/content" / (page + ".md")).exists())
            self.assertIn('product"="demo"' if "kibikv.product" in row["expr"] else 'product="demo"', row["expr"])
        lines = rules.yaml_text(config).splitlines()
        self.assertEqual([json.loads(x.split(": ", 1)[1]) for x in lines if x.startswith("        expr:")],
                         [x["expr"] for x in generated])

    def test_invalid_layout(self):
        for key, value in (("product", 'x" or 1'), ("entries", ["[::1]:19000"]*2),
                           ("entries", ["[::1]:01"]), ("entries", ["127.0.0.1:1"]), ("hosts", ["::1", "bad"]),
                           ("canaries", [{"group": True}]), ("canaries", [{"group": 0}])):
            self.path.write_text(json.dumps(dict(self.data, **{key: value})))
            with self.assertRaises(ValueError):
                rules.inventory(self.path)

    def sample(self, ms, status="ok"):
        samples = [{"entry": entry, "group": group, "started_ms": ms-1, "finished_ms": ms,
                    "duration_us": 1040, "status": "ok"}
                   for entry in self.layout[1] for group in self.layout[2]]
        samples[-1]["status"] = status
        return {"product": "demo", "samples": samples}

    def report(self, rows, evidence=None):
        return timeline.assess(self.layout, rows, "primary", 100, 20, 12, evidence or {}, 25, 5)

    def test_no_implicit_recovery_claim(self):
        rows = [self.sample(ms) for ms in (94, 102, 112, 122)]
        no_evidence = self.report(rows)
        self.assertEqual(no_evidence["confirmed_ms"], 122)
        self.assertIsNone(no_evidence["rto_ms"])
        self.assertIsNone(no_evidence["rpo_ms"])
        self.assertIsNone(no_evidence["first_problem_ms"])
        self.assertEqual(no_evidence["outcomes"]["ok"], 12)
        self.assertIn("missing_baseline", self.report(rows[1:])["gaps"])
        self.assertIn("incomplete_sampling", self.report([rows[0], *rows[2:]])["gaps"])
        self.assertIn("unstable", self.report(rows + [self.sample(132, "timeout")])["gaps"])
        with self.assertRaises(ValueError):
            self.report([rows[0]])
        with self.assertRaises(ValueError):
            self.report(rows + [rows[-1]])
        for edit in (lambda x: x["samples"].pop(), lambda x: x.update(product="other"),
                     lambda x: x["samples"][0].update(status="partial"),
                     lambda x: x["samples"][1].update(group=1)):
            broken = deepcopy(rows)
            edit(broken[1])
            with self.assertRaises(ValueError):
                self.report(broken)

    def test_separate_business_milestone_and_write_ledger(self):
        evidence = dict(primary_ms=106, routes_ms=109, business_ms=121,
                        verified_through_ms=90, unknown_writes=0, lost_acknowledged=1)
        rows = [self.sample(94), self.sample(101, "timeout")] + [self.sample(t) for t in (111, 121, 131)]
        r = self.report(rows, evidence)
        self.assertEqual((r["rto_ms"], r["rto_result"]), (21, "within"))
        self.assertEqual((r["rpo_ms"], r["rpo_result"]), (10, "exceeded"))
        self.assertEqual(r["outcomes"]["timeout"], 1)
        self.assertNotIn("::1", json.dumps(r))
        self.assertIsNone(self.report(rows, dict(evidence, unknown_writes=1))["rpo_ms"])
        self.assertIsNone(self.report(rows, dict(evidence, business_ms=107))["rto_ms"])
        with self.assertRaises(ValueError):
            self.report(rows, dict(evidence, verified_through_ms=100))
        rows.extend([self.sample(141, "unknown"), self.sample(151), self.sample(161), self.sample(171)])
        self.assertIsNone(self.report(rows, dict(evidence, business_ms=166))["rto_ms"])


if __name__ == "__main__":
    unittest.main()
