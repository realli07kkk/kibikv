import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_suite as suite
from run_suite import vlib


class EvidenceTest(unittest.TestCase):
    def test_duration_is_per_case_and_interrupt_is_not_success(self):
        ev = vlib.Evidence("test", "test", "test")
        with patch.object(vlib.time, "monotonic", return_value=10) as clock:
            with ev.case("a", "a"):
                clock.return_value = 12
            clock.return_value = 30
            self.assertEqual(ev.to_dict()["cases"][0]["duration_sec"], 2)
        with self.assertRaises(KeyboardInterrupt), ev.case("b", "b"):
            raise KeyboardInterrupt
        self.assertEqual(ev.cases[-1].status, "failed")

    def test_empty_case_list_or_cleanup_error_cannot_pass(self):
        ev = vlib.Evidence("test", "test", "test")
        self.assertNotEqual(ev.exit_code(), 0)
        with ev.case("test", "test") as case:
            case.skip("unavailable")
            raise RuntimeError("cleanup failed")
        self.assertEqual(ev.exit_code(), 1)


class SuiteTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name).resolve()
        self.cluster_path = self.repo / "cluster.json"
        vlib.save_cluster({"status": "ready", "console": {"url": "http://localhost"}}, self.cluster_path)

    def new(self, *args):
        with patch.object(vlib, "git_head", return_value={}):
            return suite.Suite(suite.build_parser().parse_args(list(args)), self.repo)

    def test_selection_is_shared_by_plan_and_execution(self):
        for step in ("browser", "benchmark"):
            runner = self.new("--only", step)
            self.assertEqual(runner.plan_status(suite.spec_for(step)), "run")
        runner = self.new("--only", "gate")
        self.assertNotIn("--skip-build", runner.command_for("gate"))
        with patch.object(vlib, "run", return_value={"returncode": 1}) as run:
            runner.execute()
        self.assertEqual(run.call_count, 1)
        self.assertEqual(runner.plan_status(suite.spec_for("setup")).split()[0], "skip")

    def test_stop_after_setup_and_browser_failure(self):
        for first, next_step in (("setup", "cluster"), ("browser", "ha")):
            args = ["--only", next_step, "--stop-on-failure"]
            if first == "browser":
                args.extend(["--cluster", str(self.cluster_path), "--only", first, "--with-browser"])
            runner = self.new(*args)
            runner.prepare()
            def fail_step(spec):
                runner.mark(runner.new_step(spec), "failed", error="test")
            with patch.object(runner, "run_" + first, side_effect=fail_step), \
                    patch.object(runner, "run_script") as script:
                runner.execute()
            script.assert_not_called()
            self.assertEqual(next(s["status"] for s in runner.steps if s["id"] == next_step), "skipped")

    def test_exit_zero_requires_current_consistent_evidence(self):
        case = {"id": "a", "status": "passed"}
        docs = (None, {}, {"status": "passed", "cases": []},
                {"status": "passed", "cases": [None]}, {"status": "passed", "cases": [case, case]},
                {"status": "failed", "cases": [case]}, {"status": "passed", "cases": [dict(case, status="running")]},
                {"status": "passed", "cases": [dict(case, status="failed")]},
                {"script": "wrong", "status": "passed", "cases": [case]})
        for index, doc in enumerate(docs):
            with self.subTest(doc=doc):
                runner = self.new("--only", "build")
                runner.run_id = str(index)
                def run(*args, **kwargs):
                    if doc is not None:
                        doc.setdefault("script", "scripts/validation/build/run_build_contract.py")
                        vlib.save_cluster(doc, runner.evidence_path("build"))
                    return dict(returncode=0)
                with patch.object(vlib, "run", side_effect=run) as call:
                    result = runner.run_script(suite.spec_for("build"))
                call.assert_called_once()
                self.assertEqual(result["status"], "failed")
        valid = dict(script="scripts/validation/build/run_build_contract.py", status="passed", cases=[case])
        self.assertEqual(suite.verify_evidence(dict(suite.spec_for("build"), exit_code=0), valid), "passed")

    def test_pitr_truncate_cancel_must_run(self):
        step = dict(suite.spec_for("pitr"), exit_code=2)
        cases = [dict(id="happy", status="passed"), dict(id="pitr-cancel-in-truncate", status="skipped")]
        doc = dict(script="scripts/validation/pitr/run_pitr.py", status="skipped", cases=cases)
        self.assertEqual(suite.verify_evidence(step, doc), "blocked")
        cases.append(dict(id="pitr-cancel-before", status="skipped"))
        self.assertEqual(suite.verify_evidence(step, doc), "blocked")

    def test_timeout_gives_isolated_steps_a_chance_to_clean_up(self):
        runner = self.new("--only", "operations")
        entry = self.repo / "scripts/validation/operations/run_operations.py"
        entry.parent.mkdir(parents=True)
        entry.write_text("""from pathlib import Path
import time
try:
    Path("started").touch()
    time.sleep(30)
except KeyboardInterrupt:
    Path("released").touch()
""")
        with patch.dict(suite.TIMEOUTS, operations=1):
            result = runner.run_script(suite.spec_for("operations"))
        self.assertEqual(result["status"], "failed")
        self.assertTrue((self.repo / "started").exists())
        self.assertTrue((self.repo / "released").exists())
        self.assertIn("timeout", result["error"])

    def test_interrupted_setup_is_owned_and_teardown_requires_a_report(self):
        runner = self.new("--only", "proxy", "--keep-cluster")
        def interrupt(argv, **kwargs):
            workdir = Path(argv[argv.index("--workdir") + 1])
            workdir.mkdir(parents=True)
            (workdir / vlib.WORKDIR_MARKER).write_text("abc")
            vlib.save_cluster(dict(status="starting", workdir_id="abc", workdir=str(workdir),
                                   product=runner.args.product), runner.evidence_path("setup"))
            raise KeyboardInterrupt
        with patch.object(vlib, "run", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            runner.run_setup(suite.spec_for("setup"))
        self.assertTrue(runner.owned_cluster)
        with patch.object(vlib, "run", return_value={"returncode": 0}) as run:
            runner.run_teardown()
            run.assert_called_once()
        self.assertEqual(runner.steps[-1]["status"], "failed")
        self.assertIn("teardown evidence", runner.steps[-1]["error"])

    def test_browser_will_not_reuse_old_report_or_target_another_product(self):
        runner = self.new("--only", "browser", "--cluster", str(self.cluster_path))
        runner.prepare()
        binary = self.repo / "scripts/validation/browser/node_modules/.bin/playwright"
        binary.parent.mkdir(parents=True)
        binary.touch()
        path = runner.evidence_path("browser")
        vlib.save_cluster({"stats": dict(expected=10, flaky=0, skipped=0, unexpected=0)}, path)
        with patch.object(vlib, "run") as call:
            self.assertEqual(runner.run_browser(suite.spec_for("browser"))["status"], "failed")
            call.assert_not_called()
        runner.run_id = "new"
        with patch.object(vlib, "run", return_value={"returncode": 0}) as call:
            self.assertEqual(runner.run_browser(suite.spec_for("browser"))["status"], "failed")
            env = call.call_args.kwargs["env"]
            self.assertEqual(env["KIBIKV_CONSOLE_URL"], "http://localhost")
            self.assertEqual(env["CODIS_DASHBOARD_ADDR"], "")
            self.assertEqual(env["KIBIKV_PRODUCT"], "")
            self.assertEqual(env["PLAYWRIGHT_JSON_OUTPUT_NAME"], str(runner.evidence_path("browser")))

    def test_requested_browser_without_dependencies_is_blocked(self):
        runner = self.new("--with-browser")
        runner.cluster_doc = {"console": {"url": "http://localhost"}}
        runner.run_browser(suite.spec_for("browser"))
        self.assertEqual(runner.exit_code(), 2)

    def test_report_error_is_fatal(self):
        runner = self.new("--only", "build")
        with patch.object(runner, "execute"), patch.object(runner, "write", side_effect=OSError("disk full")):
            self.assertEqual(runner.run(), 1)
        self.assertIn("disk full", runner.error)

    def test_reject_nonready_external_cluster_before_command(self):
        vlib.save_cluster({"status": "failed"}, self.cluster_path)
        runner = self.new("--cluster", str(self.cluster_path), "--only", "ha")
        runner.prepare()
        self.assertTrue(runner.prepare_error)


if __name__ == "__main__":
    unittest.main()
