"""使用 Ansible 环境已有的 Jinja2，仅在临时目录运行渲染后的脚本和替身程序。"""

import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import time
import unittest

from jinja2 import Environment, StrictUndefined


ROLES = Path(__file__).resolve().parent / "roles"


class TestRolePreflight(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        for folder in ("admin", "bin", "config", "log"):
            (self.root / folder).mkdir()
        self.calls = self.root / "calls"
        self.etcd = str(self.root / "client files" / "etcd.toml")
        self.key = str(self.root / "client files" / "key-$USER")
        self.env = Environment(undefined=StrictUndefined, trim_blocks=True)
        self.env.filters["quote"] = shlex.quote
        for name in ["kibikv-admin", "kibikv-proxy", "kibikv-dashboard"]:
            exe = self.root / "bin" / name
            exe.write_text("""#!/usr/bin/env bash
printf '%s\\n' "${0##*/}" "$@" "identity=${KIBIKV_DASHBOARD_KEY_FILE:-$KIBIKV_PROXY_ADMIN_TLS_KEY_FILE}" "cwd=$PWD" >> "$CALLS"
if [[ ${0##*/} == kibikv-admin ]]; then exit "$CHECK_RESULT"; fi
""")
            exe.chmod(0o700)

    def run_role(self, role, *args, profile="production", result=0):
        template = ROLES / ("kibikv-" + role) / "templates" / ("kibikv-" + role + "-admin.sh")
        script = self.root / "admin" / template.name
        prefix = f"kibikv_{role}_"
        key = "KIBIKV_DASHBOARD_KEY_FILE" if role == "proxy" else "KIBIKV_PROXY_ADMIN_TLS_KEY_FILE"
        script.write_text(self.env.from_string(template.read_text()).render({
            prefix + "profile": profile,
            prefix + "etcd_config": self.etcd if profile != "development" else "",
            prefix + "environment": {key: self.key},
            "dashboard_addr": "127.0.0.1:18080", "product_name": "orders",
            "etcd_endpoints": "http://127.0.0.1:2379",
        }))
        script.chmod(0o700)
        self.calls.write_text("")
        p = subprocess.run(["../admin/" + script.name, *args], cwd=self.root / "log",
                           capture_output=True, text=True, timeout=5,
                           env=dict(PATH=os.defpath, CALLS=str(self.calls), CHECK_RESULT=str(result)))
        self.assertEqual(p.returncode, result, p.stderr)
        if args[0] == "restart" and result == 0:
            # nohup 启动的替身可能晚于脚本返回，读到本次调用后再复用记录文件。
            deadline = time.monotonic() + 3
            while "kibikv-" + role not in self.calls.read_text().splitlines():
                if time.monotonic() >= deadline:
                    self.fail(p.stdout + p.stderr)
                time.sleep(0.01)
        return p.stdout, self.calls.read_text().splitlines()

    def test_rejection_precedes_stop(self):
        for role in ("dashboard", "proxy"):
            stdout, calls = self.run_role(role, "restart", result=1)
            self.assertNotIn("stopping", stdout)
            self.assertEqual(calls[0], "kibikv-admin")
            self.assertNotIn("kibikv-" + role, calls)
            self.assertIn("--deployment-preflight=production", calls)
            self.assertIn("identity=" + self.key, calls)
            _, calls = self.run_role(role, "preflight", "/tmp/candidate file")
            self.assertIn(f"--{role}-config=/tmp/candidate file", calls)

    def test_check_and_service_share_inputs(self):
        for role in ("dashboard", "proxy"):
            _, calls = self.run_role(role, "start-foreground", profile="staging")
            start = calls.index("kibikv-" + role)
            self.assertIn("--deployment-preflight=staging", calls[:start])
            self.assertEqual(calls.count("--etcd-config=" + self.etcd), 2)
            self.assertEqual(calls.count("identity=" + self.key), 2)
            config = next(a.split("=", 1)[1] for a in calls if a.startswith(f"--{role}-config="))
            self.assertIn("--config=" + config, calls[start:])
            _, calls = self.run_role(role, "start-foreground", profile="development")
            self.assertEqual(calls[0], "kibikv-" + role)
            self.assertNotIn("kibikv-admin", calls)

    def test_missing_endpoints_block_manual_unlock(self):
        _, calls = self.run_role("dashboard", "remove-lock", "42", result=1)
        self.assertIn("--etcd-preflight", calls)
        self.assertIn("--etcd-config=" + self.etcd, calls)
        self.assertNotIn("--remove-lock", calls)

    def test_working_directory(self):
        for role in ("dashboard", "proxy"):
            for profile in ("staging", "production"):
                _, calls = self.run_role(role, "start-foreground", profile=profile)
                self.assertEqual(calls.count("cwd=" + str(self.root.resolve())), 2)
                _, calls = self.run_role(role, "preflight", "config/candidate.toml", profile=profile)
                self.assertIn("cwd=" + str(self.root.resolve()), calls)
                self.assertIn(f"--{role}-config=config/candidate.toml", calls)
            _, calls = self.run_role(role, "start-foreground", profile="development")
            self.assertIn("cwd=" + str(self.root.resolve() / "log"), calls)
            stdout, calls = self.run_role(role, "restart")
            self.assertIn("stopping kibikv-" + role, stdout)
            self.assertEqual(calls.count("--deployment-preflight=production"), 2)
            self.assertEqual(calls.count("cwd=" + str(self.root.resolve())), 3)


if __name__ == "__main__":
    unittest.main()
