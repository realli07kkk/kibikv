import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_functional_gate as gate
import run_valkey_engine as engine
from run_functional_gate import vlib


class GateTest(unittest.TestCase):
    def test_standalone_does_not_use_a_supplied_cluster(self):
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / "report.json"
            with (patch.object(engine, "redis"), patch.object(vlib, "require_binaries"),
                  patch.object(vlib, "load_cluster") as load):
                rc = engine.main(["--standalone-only", "--cluster", "irrelevant.json",
                                  "--only", "a7", "--output", str(out)])
                load.assert_not_called()
            self.assertEqual(rc, 2)
            self.assertEqual(vlib.load_cluster(out)["cases"][0]["status"], "skipped")

    def test_skip_count_does_not_double_count_packages_or_subtests(self):
        events = [dict(Action=action, Package="p", Test=name) for action, name in
                  [("pass", "TestA"), ("pass", "TestA/child"), ("skip", "TestB"),
                   ("pass", ""), ("fail", "TestC"), ("output", "TestC")]]
        output = "go test\n" + "\n".join(map(json.dumps, events))
        self.assertEqual(gate.go_test_results(output), dict(passed=1, failed=["p.TestC"], skipped=["p.TestB"]))

    def test_both_migration_methods_are_required(self):
        with tempfile.TemporaryDirectory() as d:
            work = Path(d)
            result = dict(returncode=0, command=["test"], cwd=d, duration_sec=1)
            methods = ["sync", "semi-async"]
            def evidence(modes, cleaned):
                return dict(status="passed", temporary_root_removed=cleaned, e2e=[
                    dict(status="passed", migration_method=m, workdir_removed=cleaned) for m in modes])

            # 模拟显式复用工作目录，上轮成功的证据不能掩盖本轮遗漏。
            vlib.save_cluster(evidence(methods, True), work / "e2e-local-evidence.json")
            def run(argv, **kwargs):
                if modes is not None:
                    vlib.save_cluster(evidence(modes, cleaned), argv[argv.index("--output") + 1])
                return result

            with patch.object(vlib, "run", side_effect=run):
                for modes, cleaned, status in ((None, True, "failed"), ([], True, "failed"),
                        (["sync", "sync"], True, "failed"), (methods, False, "failed"), (methods, True, "passed")):
                    ev = vlib.Evidence("test", "test", "test")
                    gate.run_e2e(ev, vlib.find_repo(), work, False)
                    self.assertEqual(ev.status, status)
