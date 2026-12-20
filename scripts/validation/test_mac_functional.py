"""用合成日志检查计算口径和失败条件，不启动外部服务。"""

import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import mac_functional as check


class MacFunctionalTest(unittest.TestCase):
    def test_fixed_scope(self):
        keys = [key for *_, expected in check.CASES for key in expected]
        self.assertEqual(len(keys), len(set(keys)))
        row = {"elapsed_ns": 1}
        groups = check.summarize({k: {"base": row, "current": row} for k in keys})
        self.assertEqual({k: v["cases"] for k, v in groups.items()},
                         {"all": 17, "client": 9, "shared": 2})

    def test_sum_and_threshold(self):
        def sample(a, b):
            return {"base": {"elapsed_ns": a}, "current": {"elapsed_ns": b}}

        rows = {"order/shared": sample(101, 1), "shipment/shared": sample(99, 19),
                "order_scan": sample(1, 1), "decode": {"base": {}, "current": {}}}
        groups = check.summarize(rows)
        self.assertEqual(groups["shared"]["ratio"], 10)
        self.assertTrue(groups["shared"]["at_least_10x"])
        self.assertEqual(groups["all"], groups["shared"])
        rows["order_scan"] = sample(1000000000, 1)
        self.assertEqual(check.summarize(rows), groups)
        # 临界值要按原始纳秒判断，不能先四舍五入再判定通过。
        groups = check.summarize({"order/shared": sample(99999, 10000)})
        self.assertEqual(groups["all"]["ratio"], 10)
        self.assertFalse(groups["all"]["at_least_10x"])

    def test_shared_and_regressions_are_independent(self):
        def sample(a, b):
            return {"base": {"elapsed_ns": a}, "current": {"elapsed_ns": b}}

        rows = {"order/shared": sample(500, 10), "shipment/shared": sample(10, 11),
                "route": sample(20, 21), "lcs/text": sample(10000, 1), "order_scan": sample(1, 1000000)}
        def verdict():
            return check.acceptance(rows, check.summarize(rows))
        self.assertFalse(verdict()["passed"])
        self.assertTrue(verdict()["gates"]["overall_10x"])
        self.assertTrue(verdict()["gates"]["shared_10x"])
        self.assertEqual(verdict()["slower"], ["shipment/shared", "route"])
        self.assertEqual(verdict()["faster_count"], 2)
        self.assertEqual(verdict()["at_least_10x_count"], 2)
        rows["shipment/shared"], rows["route"] = sample(10, 10), sample(20, 19)
        self.assertTrue(verdict()["passed"])
        rows["order/shared"] = sample(11, 10)
        self.assertFalse(verdict()["passed"])
        self.assertFalse(verdict()["gates"]["shared_10x"])

    def test_shared_diagnostic_is_separate(self):
        lines = [f"    transport_flow_test.go:2: pair mode={mode} base_ns=10 current_ns=4\n"
                 for mode in ("ordinary", "shipment", "untagged")]
        text = "".join(lines) + "--- PASS: TestMacSharedPair (0.01s)"
        tests = {("current", "topom"): ("current-topom.test", ".")}
        with patch.dict(check.os.environ, {"KIBIKV_MAC_PAIR_PEERS": "ignore"}), \
                patch.object(check, "run", return_value=text) as call:
            result = check.paired_shared(tests)
            self.assertEqual(len(result), 3)
            self.assertEqual(result["pair/untagged"]["ratio"], 2.5)
            self.assertEqual(check.timed_cases(result), [])
            env = call.call_args.kwargs["env"]
            self.assertNotIn("KIBIKV_MAC_PAIR_PEERS", env)
            self.assertEqual(env["KIBIKV_MAC_FUNCTIONAL_PAIR"], "1")
        for broken in (text.replace(lines[0], ""), text.replace("base_ns=10", "base_ns=0"),
                       text.replace("current_ns=4", "current_ns=0")):
            with patch.object(check, "run", return_value=broken), self.assertRaises(RuntimeError):
                check.paired_shared(tests)

    def test_reject_incomplete_results(self):
        line = "    proxy_order_flow_test.go:2: order mode=shared elapsed_ns=10\n"
        passed = "--- PASS: TestOrderFlowValkey (0.02s)"
        for text in (passed, line, line * 2 + passed, line + "--- SKIP: subtest\n" + passed,
                     line.replace(" elapsed_ns=10", "") + passed, line.replace("10", "10 elapsed_ns=11") + passed,
                     line.replace("10", "NaN") + passed, line.replace("shared", "tracking") + passed):
            with self.subTest(text=text), patch.object(check, "run", return_value=text), self.assertRaises(RuntimeError):
                check.read_case("go.test", ".", "TestOrderFlowValkey", ("order/shared",), False)

    def test_only_base_omits_cost_assertion(self):
        text = "    multikey_flow_test.go:2: aggregate cmd=MSET keys=100 subrequests=2\n--- PASS: TestA (0.01s)"
        for base in (False, True):
            with patch.object(check, "run", return_value=text) as run:
                row = check.read_case("go.test", ".", "TestA", ("aggregate/MSET",), base)
                self.assertEqual(row["aggregate/MSET"]["subrequests"], 2)
                self.assertEqual("-test.skip=^TestA$/^candidateCost" in run.call_args.args[0], base)

    def test_reject_result_mismatch(self):
        key = "expansion/qps"
        tests = {(side, "balance"): ("go.test", ".") for side in ("base", "current")}
        pair = [{key: {"elapsed_ns": 10, "digest": v * 64}} for v in ("a", "b")]
        with patch.object(check, "CASES", (("balance", "plan", "TestExpansionPlan", (key,)),)), \
                patch.object(check, "read_case", side_effect=pair), self.assertRaisesRegex(RuntimeError, "digest"):
            check.compare(tests)


if __name__ == "__main__":
    unittest.main()
