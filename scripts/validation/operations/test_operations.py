import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib
from operations import run_operations as operations
from operations import transfer
from operations.lab import Lab
from suite import run_suite as suite


class ProfileTest(unittest.TestCase):
    def test_coverage_matrix_matches_operations_and_registered_cases(self):
        docs = Path(__file__).resolve().parents[3] / "doc"
        checklist = (docs / "operations_coverage_zh.md").read_text(encoding="utf-8")
        matrix = (docs / "validation" / "script_coverage_zh.md").read_text(encoding="utf-8")
        tasks = [line.split("|")[1].strip() for line in checklist.splitlines()
                 if line.startswith("| ") and not line.startswith(("| 控制台或部署任务 |", "| ---"))]
        rows = [line.split("|")[1:4] for line in matrix.splitlines() if line.startswith("| ")
                and line.count("|") == 4 and not line.startswith(("| 运维任务 |", "| ---"))]
        self.assertEqual([title.strip() for title, _, _ in rows], tasks)
        self.assertTrue(all(evidence.strip() not in ("", "—") for _, evidence, _ in rows))
        ids = [key for _, evidence, _ in rows for key in re.findall(r"`((?:ops|tls)-[a-z-]+)`", evidence)]
        self.assertCountEqual(ids, [key for key, _ in operations.CASES])

    def test_profiles_complete_and_single_case_selection_unambiguous(self):
        names = [name for name, _ in operations.CASES]
        self.assertEqual(len(names), 30)
        self.assertEqual(len(set(names)), 30)
        parser = operations.build_parser()
        for name in names:
            args = parser.parse_args(["--only", name])
            self.assertEqual([key for _, rows in operations.selected(args) for key, _ in rows], [name])
        for profile, count in (("operations", 27), ("tls", 3)):
            args = parser.parse_args(["--profile", profile])
            self.assertEqual(sum(len(rows) for _, rows in operations.selected(args)), count)

    def test_suite_isolates_external_addresses_and_credentials(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(vlib, "git_head", return_value={}):
            args = suite.build_parser().parse_args(["--only", "operations", "--only", "tls",
                                                    "--cluster", "existing.json", "--etcd-config", "external.toml",
                                                    "--etcd-endpoints", "https://example.invalid:2379",
                                                    "--etcd-bin", "local-etcd", "--tls-server", "tls-kernel"])
            runner = suite.Suite(args, Path(directory))
            self.assertFalse(runner.needs_cluster)
            for key in ("operations", "tls"):
                self.assertIsNone(runner.skip_reason(suite.spec_for(key)))
                cmd = runner.command_for(key)
                self.assertEqual(cmd[cmd.index("--profile") + 1], key)
                self.assertIn("local-etcd", cmd)
                self.assertEqual("tls-kernel" in cmd, key == "tls")
                for value in ("--cluster", "--etcd-config", "--etcd-endpoints", "external.toml", "existing.json"):
                    self.assertNotIn(value, cmd)
            args = suite.build_parser().parse_args([])
            runner = suite.Suite(args, Path(directory))
            self.assertIsNone(runner.skip_reason(suite.spec_for("operations")))
            self.assertIsNotNone(runner.skip_reason(suite.spec_for("tls")))

    def test_evidence_must_include_exact_profile(self):
        step = dict(suite.spec_for("tls"), exit_code=0)
        rows = [dict(id=name, status="passed") for name, _ in operations.PROFILES["tls"][0].CASES]
        child = dict(script=operations.SCRIPT, feature="tls", status="passed", cases=rows)
        self.assertEqual(suite.verify_evidence(step, child), "passed")
        for bad in (dict(child, feature="operations"), dict(child, cases=rows[:-1]),
                    dict(child, cases=rows + [rows[0]]), dict(child, cases=[*rows, dict(id="extra", status="passed")])):
            with self.assertRaises(vlib.ValidationError):
                suite.verify_evidence(step, bad)

    def test_runner_ignores_host_credentials_and_etcd_config_only_in_its_own_scope(self):
        unrelated = {"KIBIKV_CORE_KEY_FILE", "KIBIKV_DASHBOARD_KEY_FILE", "CODIS_DASHBOARD_TLS_CA_FILE", "KIBIKV_PROXY_ADMIN_TLS_KEY_FILE",
                     "CODIS_ETCDCTL_USER", "KIBIKV_ETCDCTL_USER", "ETCDCTL_USER", "ETCD_CONFIG_FILE", "ETCD_DATA_DIR"}
        env = dict.fromkeys(unrelated, "foreign")
        env.update(ETCD_BIN="local-etcd", KIBIKV_TEST_TLS_SERVER="local-tls", no_proxy="original")
        captured = {}

        def inspect(args, repo, evidence):
            captured.update(os.environ)
            with evidence.case("ops-console", "environment"):
                pass

        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ, env), \
                patch.object(operations, "execute", inspect), patch.object(vlib, "git_head", return_value={}):
            self.assertEqual(operations.main(["--only", "ops-console", "--output", directory + "/out.json"]), 0)
            self.assertEqual({k: os.environ.get(k) for k in env}, env)
        self.assertFalse(unrelated.intersection(captured))
        self.assertEqual(captured["ETCD_BIN"], "local-etcd")
        self.assertEqual(captured["KIBIKV_TEST_TLS_SERVER"], "local-tls")
        for key in ("no_proxy", "NO_PROXY"):
            self.assertIn("127.0.0.1", captured[key].split(","))

    def test_missing_kernel_is_blocked_without_starting_processes(self):
        for kernel in (None, "/nonexistent/valkey-server"):
            args = operations.build_parser().parse_args(["--profile", "tls"])
            args.tls_server = kernel
            ev = vlib.Evidence(operations.SCRIPT, "tls", "")
            with patch.object(vlib, "find_etcd_binary", return_value="etcd"), patch.object(operations, "Lab") as lab:
                operations.execute(args, Path.cwd(), ev)
                lab.assert_not_called()
            self.assertEqual(ev.exit_code(), 2)
            self.assertEqual([c.status for c in ev.cases], ["blocked"] * 3)

    def test_teardown_failure_marks_case_failed(self):
        args = operations.build_parser().parse_args(["--only", "ops-parameters"])
        ev = vlib.Evidence(operations.SCRIPT, "operations", "")
        with patch.object(vlib, "find_etcd_binary", return_value="etcd"), patch.object(operations, "Lab") as lab, \
                patch.object(operations.parameters, "prepare"), \
                patch.object(operations.parameters, "CASES", [("ops-parameters", lambda *a: None)]):
            lab.return_value.__exit__.side_effect = RuntimeError("open port")
            operations.execute(args, Path.cwd(), ev)
        self.assertEqual(ev.exit_code(), 1)
        self.assertIn("open port", ev.cases[0].error)


class LabTest(unittest.TestCase):
    def test_rejection_requires_both_core_status_and_expected_cause(self):
        with tempfile.TemporaryDirectory() as directory, Lab(directory, "etcd") as lab:
            lab.cluster = {}
            expected = {"Cause": "policy changed: refresh before saving"}
            with patch.object(vlib, "topom_json", return_value=(800, expected)):
                lab.api("parameters", {}, expected_error="policy changed")
            for reply in ((200, expected), (403, expected), (800, {"Cause": "permission denied"})):
                with self.subTest(reply=reply), patch.object(vlib, "topom_json", return_value=reply), \
                        self.assertRaises(vlib.ValidationError):
                    lab.api("parameters", {}, expected_error="policy changed")

    def test_omitted_or_inconsistent_cleanup_is_not_accepted(self):
        for override in (None, {"errors": ["unexpected PID"]}, {"ports_released": False},
                         {"workdir_removed": False}, {"cluster": "wrong-manifest"}):
            with tempfile.TemporaryDirectory() as directory:
                lab = Lab(directory, "etcd")
                lab.path.parent.mkdir()
                lab.path.write_text("{}")
                def teardown(name, args):
                    lab.path.unlink()
                    lab.path.parent.rmdir()
                    if override is not None:
                        report = dict(cluster=str(lab.path), errors=[], ports_released=True, workdir_removed=True)
                        report.update(override)
                        vlib.save_cluster(report, lab.root / "cluster.cleanup.json")
                with patch.object(lab, "_env_script", side_effect=teardown):
                    with self.assertRaises((vlib.ValidationError, OSError)):
                        lab._teardown()
                    self.assertFalse(lab.clean)
                lab.close()
                self.assertTrue(lab.root.exists())


class TransferTest(unittest.TestCase):
    def test_time_includes_first_flush_but_rejects_unpaced_writes_and_slow_seed(self):
        count, limit = 60, 20
        for submitted, delivered, error in ((0.01, 2.96, None), (0.01, 0.75, "expected at least"),
                                             (1.0, 3.2, "source too slow")):
            with self.subTest(delivered=delivered):
                src, dest = MagicMock(), MagicMock()
                src.__enter__.return_value.read_reply.return_value = "OK"
                dest.__enter__.return_value.cmd.side_effect = [
                    [str(i) for i in range(count)], [f"updated-{i}" for i in range(count)]]
                with patch.object(transfer, "connect", side_effect=[src, dest]), \
                        patch.object(transfer, "time") as timer:
                    timer.monotonic.side_effect = [0, submitted, delivered]
                    if error:
                        with self.assertRaisesRegex(vlib.ValidationError, error):
                            transfer.measured_writes({}, {}, count, limit)
                    else:
                        self.assertEqual(transfer.measured_writes({}, {}, count, limit), delivered)
                    self.assertEqual(src.__enter__.return_value.send.call_count, count)


if __name__ == "__main__":
    unittest.main()
