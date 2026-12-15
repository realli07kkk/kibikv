import json
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_dependency_audit as audit


class AuditTest(unittest.TestCase):
    def run_case(self, fn, output, rc=1, stderr=""):
        repo = audit.vlib.find_repo()
        ev = audit.vlib.Evidence("test", "test", "test")
        result = dict(command=["test"], cwd=str(repo), returncode=rc, stderr=stderr, stdout=output,
                      timed_out=False, duration_sec=1)
        with patch.object(audit.vlib, "run", return_value=result), patch.object(audit.shutil, "which", return_value="test"):
            if fn == audit.case_npm_audit:
                fn(ev, repo, repo, False)
            else:
                fn(ev, repo, repo)
        return ev.status

    def test_invalid_reports_do_not_pass(self):
        self.assertEqual(self.run_case(audit.case_govulncheck, "No vulnerabilities found"), "failed")
        for report in ("{}", "null", '{"metadata":{"vulnerabilities":{"high":0}}}'):
            self.assertEqual(self.run_case(audit.case_npm_audit, report), "failed")
        self.assertEqual(self.run_case(audit.case_npm_audit, "", stderr="npm error ENOTFOUND"), "blocked")
        counts = dict(info=0, low=0, moderate=0, high=0, critical=0, total=0)
        mismatch = dict(metadata=dict(vulnerabilities=counts), vulnerabilities={"other": dict(severity="high")})
        self.assertEqual(self.run_case(audit.case_npm_audit, json.dumps(mismatch), rc=0), "failed")

    def test_unavailable_database_is_not_a_clean_scan(self):
        self.assertEqual(self.run_case(audit.case_govulncheck, "", rc=1,
                                       stderr="govulncheck: fetching vulnerabilities: TLS handshake timeout"),
                         "blocked")
        self.assertEqual(self.run_case(audit.case_govulncheck, "No vulnerabilities found.", rc=0), "passed")

    def test_go_test_failures_come_from_stdout(self):
        repo = audit.vlib.find_repo()
        ev = audit.vlib.Evidence("test", "test", "test")
        result = dict(command=["go", "test"], cwd=str(repo), returncode=1, stderr="", duration_sec=1,
                      stdout="logs\n" * 1200 + "--- FAIL: TestLateRelease (0.1s)\nFAIL\n")
        with patch.object(audit.vlib, "run", return_value=result), patch.object(audit.shutil, "which", return_value="go"):
            audit.case_go_test(ev, repo, repo, False)
        self.assertEqual(ev.status, "failed")
        self.assertIn("TestLateRelease", ev.cases[0].error)

    def test_only_known_package_can_be_exempted(self):
        counts = dict(info=0, low=0, moderate=0, high=1, critical=0, total=1)
        for package, status in (("angular", "passed"), ("another", "failed")):
            report = dict(metadata=dict(vulnerabilities=counts),
                          vulnerabilities={package: dict(severity="high", isDirect=True)})
            self.assertEqual(self.run_case(audit.case_npm_audit, json.dumps(report)), status)


if __name__ == "__main__":
    unittest.main()
