"""专项检查器的失败样本。只合成测试事件，不重复运行产品测试。"""

from contextlib import redirect_stdout, redirect_stderr
import io
import json
import tempfile
from unittest.mock import patch, MagicMock
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import managed_ha as ha


class TestManagedHA(unittest.TestCase):
    def setUp(self):
        self.data = json.loads(ha.MANIFEST.read_text())
        self.found = {ha.top(c) for c in ha.validate(self.data)}
        self.selected = ha.select(self.data, self.found)
        self.required = "pkg/models/etcd:TestManagedPersistentE46AndHandoff"
        self.sub = "cmd/core:TestManagedMigrationAllEntries/semi-async"

    def result_for(self, actions=None, reverse=False, cached=False):
        events = ha.Events()
        for key in sorted(ha.validate(self.data) | self.selected | set(self.data["packages"]), reverse=reverse):
            for action in (actions or {}).get(key, ["run", "pass"]):
                events.accept(key, action)
        if cached:
            events.go_event({"Action": "output", "Package": ha.MODULE + "cmd/core", "Output": "ok  (cached)"})
        return events.summary(self.data, self.selected)

    def test_extra_required(self):
        features = json.loads((ha.ROOT / "deploy/testdata/managed-features.json").read_text())
        prefix = "cmd/core:TestManagedFeatureMatrix/"
        names = {prefix + row[0] for row in features}
        self.assertEqual(names, {s for s in self.data["extra_required"] if s.startswith(prefix)})
        for case in [sorted(names)[0], "cmd/core:TestManagedMigrationLive/0/commit",
                     "cmd/core:TestSharedCurrentReadBarrier/deadline", "pkg/coreclient:TestRevisionDirectWriteProof/raw"]:
            self.assertFalse(self.result_for({case: []})["passed"])
        self.selected.remove(ha.top(sorted(names)[0]))
        report = self.result_for()
        self.assertFalse(report["passed"])
        self.assertEqual(report["extra_required"][sorted(names)[0]], "unselected")

    def test_scope(self):
        six = {"pkg/models/etcd:TestManaged" + name for name in
               ("PersistentE46AndHandoff", "AtomicOwnershipAndRelease", "ImportAndBootRefresh", "LeaseNeverDowngrades")}
        six.update(("cmd/core:TestManagedNodeEndToEnd", "cmd/core:TestManagedNodeCrash"))
        self.assertTrue(six <= self.selected)
        old = self.found | {"pkg/proxy:TestSharedWorkerReferenceCount", "cmd/core:TestUnrelated"}
        current = ha.select(self.data, old)
        self.assertIn("pkg/proxy:TestSharedWorkerReferenceCount", current)
        self.assertNotIn("cmd/core:TestUnrelated", current)
        good = self.result_for()
        self.assertTrue(good["passed"])
        self.assertEqual(good, self.result_for(reverse=True))
        self.assertNotIn("E41", good["checks"])
        self.assertIn("E41", self.data["pending"])
        self.assertEqual(good["environments"]["linux"], "pending")
        bad = self.result_for({self.required + "/orphan": []})
        self.assertEqual(bad["checks"]["E46"][self.required + "/orphan"], "missing")
        self.assertFalse(bad["passed"])

    def test_renamed_removed_or_in_wrong_package(self):
        for replacement in (set(), {self.required + "Two"}, {self.required.replace("pkg/models/etcd", "cmd/core")}):
            with self.assertRaisesRegex(ValueError, "E46 pkg/models/etcd:TestManagedPersistent"):
                ha.select(self.data, self.found - {self.required} | replacement)
        self.selected.remove(self.required)
        self.assertFalse(self.result_for()["passed"])

    def test_invalid_manifest(self):
        row = self.data["checks"][0]
        self.data["checks"].append(row)
        with self.assertRaises(ValueError):
            ha.validate(self.data)
        self.data["checks"].pop()
        for cases in ([], ["E02"], ["pkg/wrong:TestAbsent"], ["deploy:TestX.test_a"] * 2):
            row[2] = cases
            with self.assertRaises(ValueError):
                ha.validate(self.data)

    def test_zero_skip_failure_truncation_stale_and_duplicate(self):
        for key in (self.required, self.sub, "cmd/core", "deploy:TestDeploymentRender.test_managed_directory"):
            for stream in ([], ["run"], ["run", "skip"], ["fail"], ["run", "fail"],
                           ["pass"], ["run", "pass", "pass"], ["run", "pass"] * 2):
                with self.subTest(key=key, stream=stream):
                    self.assertFalse(self.result_for({key: stream})["passed"])
        self.assertFalse(self.result_for(cached=True)["passed"])
        self.assertFalse(ha.Events().summary(self.data, self.selected)["passed"])

    def test_only_structured_events_are_reported(self):
        events = ha.Events()
        for action in ("run", "output", "skip"):
            events.go_event({"Package": ha.MODULE + "cmd/core", "Test": "TestChild/sub",
                             "Action": action, "Output": "untrusted-secret-marker"})
        report = events.summary(self.data, self.selected)
        self.assertIn("skip", report["exceptions"].values())
        self.assertNotIn("TestChild/sub", json.dumps(report))
        self.assertNotIn("untrusted-secret-marker", json.dumps(report))

    def test_same_name_is_visible_and_never_substituted(self):
        other = self.required.replace("pkg/models/etcd", "cmd/core")
        self.assertIn(other, ha.select(self.data, self.found | {other}))
        with self.assertRaisesRegex(ValueError, "E46"):
            ha.select(self.data, (self.found - {self.required}) | {other})

    def test_command_error_and_truncated_event_stream(self):
        proc = MagicMock()
        proc.__enter__.return_value = proc
        with patch.object(ha.subprocess, "Popen", return_value=proc), redirect_stderr(io.StringIO()):
            proc.stdout = []
            proc.wait.return_value = 1
            with patch.object(ha.Events, "summary", return_value={"passed": True}):
                report = ha.run_suite(self.data, self.selected, unittest.TestSuite())
            self.assertFalse(report["passed"])
            proc.stdout = [json.dumps({"Package": ha.MODULE + "cmd/core", "Action": "start"})]
            proc.wait.return_value = 0
            self.assertFalse(ha.run_suite(self.data, self.selected, unittest.TestSuite())["passed"])
            proc.stdout = ["{"]
            with self.assertRaises(json.JSONDecodeError):
                ha.run_suite(self.data, self.selected, unittest.TestSuite())

    def test_report_on_blocked_and_interrupted_runs(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stderr(io.StringIO()), redirect_stdout(io.StringIO()):
            for phase, outcome in (("preflight", "blocked"), ("discovery", "blocked"), ("run", "incomplete")):
                def fail(report):
                    report["stage"] = phase
                    raise ValueError("private-marker")
                dest = Path(tmp) / phase
                with patch.object(ha, "execute", side_effect=fail) as execute:
                    self.assertEqual(ha.recorded(dest, "only-this-run"), 1)
                    self.assertNotIn("private-marker", dest.read_text())
                    self.assertEqual(json.loads(dest.read_text())["outcome"], outcome)
                    with self.assertRaises(FileExistsError):
                        ha.recorded(dest, "another-run")
                    self.assertEqual(execute.call_count, 1)

    def test_same_obligation_never_accepts_linux_from_local(self):
        # 同一个 E 编号的分支仍按环境取证。不能在变更输入或事件顺序后挪用本机结果。
        report = self.result_for()
        paths = report["checks"]["E46"]
        self.assertGreater(len(paths), 1)
        self.assertTrue(all(value == "pass" for value in paths.values()))
        self.data["checks"].reverse()
        self.data["extra_required"].reverse()
        self.data["packages"].reverse()
        self.selected = ha.select(self.data, self.found)
        self.assertEqual(report, self.result_for(reverse=True))
        self.assertEqual(report["environments"]["linux"], "pending")
        for path in paths:
            incomplete = self.result_for({path: []}, reverse=True)
            self.assertFalse(incomplete["passed"])
            self.assertEqual(incomplete["checks"]["E46"][path], "missing")
            self.assertEqual(incomplete["environments"]["linux"], "pending")

    def test_diagnostics_stay_on_terminal_when_checker_fails(self):
        marker = "/private/tmp/nonpublic-sample"
        case = "TestSharedControlRestartReceipt"
        proc = MagicMock()
        proc.__enter__.return_value = proc
        proc.stdout = [json.dumps({"Package": ha.MODULE + "pkg/proxy", "Test": case, "Action": action,
                                  "Output": marker}) for action in ("run", "output", "fail")] + ["{"]
        terminal = io.StringIO()

        def interrupted(report):
            report["stage"] = "run"
            ha.run_suite(self.data, self.selected, unittest.TestSuite())

        with tempfile.TemporaryDirectory() as tmp, patch.object(ha, "execute", side_effect=interrupted), \
                patch.object(ha.subprocess, "Popen", return_value=proc), redirect_stderr(terminal), redirect_stdout(io.StringIO()):
            dest = Path(tmp) / "sample.json"
            self.assertEqual(ha.recorded(dest, "isolated"), 1)
            self.assertIn(marker, terminal.getvalue())
            self.assertIn(case, terminal.getvalue())
            self.assertNotIn(marker, dest.read_text())
            self.assertEqual(json.loads(dest.read_text())["outcome"], "incomplete")

    def test_profile_is_not_interchangeable(self):
        self.data["profile"] = "linux"
        with self.assertRaises(ValueError):
            ha.validate(self.data)
