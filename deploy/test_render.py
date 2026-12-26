"""只在临时目录渲染两套示例，不运行生成的服务和管理脚本。"""

import json
from pathlib import Path
import secrets
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest


DEPLOY = Path(__file__).resolve().parent


class TestDeploymentRender(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.work = Path(tmp.name)
        shutil.copy2(DEPLOY / "render.py", self.work)
        shutil.copytree(DEPLOY / "templates", self.work / "templates")
        self.root = self.work / "root" / "opt" / "kibikv" / "etc"

    def render(self, product="alpha", changes=None, ok=True, legacy=False):
        fixture = self.work / "products" / product
        fixture.mkdir(parents=True, exist_ok=True)
        source = DEPLOY / "products" / product
        config = json.loads((source / "config.json").read_text())
        config.update(changes or {})
        if legacy:
            config["dashboard"] = config.pop("core")
        (fixture / "config.json").write_text(json.dumps(config))
        for script in ["gen.py", "render.py"]:
            shutil.copy2(source / script, fixture)
            result = subprocess.run([sys.executable, "-B", script], cwd=fixture,
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode == 0, ok or script == "gen.py", result.stderr)
            self.assertNotIn("secret-marker", result.stdout + result.stderr)

    def test_shared_core(self):
        node = self.work / "node.json"
        m = {"core_node_id": "a", "core_nodes": {"a": "127.0.0.1:18080"},
             "admin_addr": "127.0.0.1:18080", "clusters": [
                 {"name": name, "mode": "ManagedLease", "core_ha": {"failover_mode": "observe"}}
                 for name in ("orders", "users")]}
        def run():
            node.write_text(json.dumps(m))
            return subprocess.run([sys.executable, "-B", self.work / "render.py",
                                   "--managed-core", node, "--output-dir", self.root], capture_output=True)

        self.assertEqual(run().returncode, 0)
        unit, = self.root.iterdir()
        self.assertEqual(unit.name, "kibikv_core_a.service")
        self.assertEqual(stat.S_IMODE(unit.stat().st_mode) & 0o022, 0)
        text = unit.read_text()
        self.assertEqual(text.count("ExecStart="), 1)
        self.assertNotIn("kibikv-ha", text)
        self.assertIn("--clusters=/opt/kibikv/etc/a/clusters.json", text)
        self.assertIn("--etcd-config=/opt/kibikv/etc/a/etcd.toml", text)
        m["clusters"][1]["core_ha"]["failover_mode"] = "auto"
        self.assertNotEqual(run().returncode, 0)
        m["core_node_id"] = "../a"
        self.assertNotEqual(run().returncode, 0)

    def test_managed_directory(self):
        node = self.work / "node.json"
        one = {"name": "orders", "mode": "ManagedLease", "core_ha": {}}
        base = {"core_node_id": "a", "core_nodes": {"a": "a:1", "b": "b:1"},
                "admin_addr": "a:1", "cluster_directory": "/etc/kibikv/clusters.d"}
        cases = [({}, True), ({"clusters": []}, True), ({"clusters": [one]}, True),
                 ({"rebalance_masters": True}, True), ({"rebalance_masters": False}, True),
                 ({"rebalance_masters": "false"}, False), ({"rebalance_masters": 1}, False),
                 ({"cluster_directory": ""}, False), ({"cluster_directory": "/etc/../etc"}, False),
                 ({"cluster_directory": "relative"}, False), ({"clusters": {}}, False),
                 ({"core_node_id": "z"}, False), ({"core_nodes": {"a": "a:1"}}, False),
                 ({"clusters": [dict(one, core_ha={"online_slot_moves": True, "metadata_writes": True})]}, True),
                 ({"clusters": [dict(one, core_ha={"online_slot_moves": True})]}, False),
                 ({"clusters": [dict(one, core_ha={"online_slot_moves": "false"})]}, False),
                 ({"clusters": [dict(one, core_ha={"failover_mode": "auto"})]}, False)]
        for changes, ok in cases:
            with self.subTest(changes=changes):
                node.write_text(json.dumps(dict(base, **changes)))
                p = subprocess.run([sys.executable, "-B", self.work / "render.py",
                                    "--managed-core", node, "--output-dir", self.root], capture_output=True)
                self.assertEqual(p.returncode == 0, ok, p.stderr)

    def test_managed_raw_manifest(self):
        node = self.work / "manifest.json"
        for name, raw, ok in json.loads((DEPLOY / "testdata/managed-manifest.json").read_text()):
            with self.subTest(name=name):
                node.write_text(raw)
                result = subprocess.run([sys.executable, "-B", self.work / "render.py", "--managed-core",
                                         node, "--output-dir", self.root / name], capture_output=True)
                self.assertEqual(result.returncode == 0, ok, result.stderr)
                self.assertEqual((self.root / name).exists(), ok)

    def test_managed_features(self):
        values = json.loads((DEPLOY / "testdata/managed-features.json").read_text())
        node = self.work / "manifest.json"
        for name, level, features, ok in values:
            with self.subTest(name=name):
                content = dict(core_node_id="a", core_nodes={"a":"a:1","b":"b:1"}, admin_addr="a:1",
                               clusters=[dict(name="orders", mode="ManagedLease", core_ha=features)], **level)
                node.write_text(json.dumps(content))
                result = subprocess.run([sys.executable, "-B", self.work / "render.py", "--managed-core",
                                         node, "--output-dir", self.root / name], capture_output=True)
                self.assertEqual(result.returncode == 0, ok, result.stderr)
                self.assertEqual((self.root / name).exists(), ok)

    def test_development(self):
        for product in ("alpha", "beta"):
            self.render(product)
        for role in ("core", "proxy"):
            files = [p for p in self.root.glob(f"*/{role}.toml") if not p.parent.is_symlink()]
            self.assertGreaterEqual(len(files), 2)
            for config in files:
                self.assertEqual(stat.S_IMODE(config.stat().st_mode), 0o600)
                unit, = config.parent.glob(f"kibikv_{role}_*.service")
                self.assertNotIn("ExecStartPre", unit.read_text())
                self.assertIn(f"/{role}.toml ", unit.read_text())
        self.assertTrue((self.root / "demo-alpha").is_symlink())
        self.assertTrue((self.root / "demo-beta").is_symlink())

    def test_legacy_product(self):
        self.render(changes={"dashboard": {"admin_addr": "127.0.0.1:12"}}, ok=False)
        self.render(legacy=True)
        unit = self.root / "demo-alpha/kibikv_core_18080.service"
        self.assertIn("Alias=kibikv_dashboard_18080.service codis_dashboard_18080.service", unit.read_text())
        self.assertIn("--core=", (unit.parent / "core_admin").read_text())

    def test_same_inputs_for_check_and_start(self):
        for profile, online in [("staging", False), ("production", True)]:
            self.render(changes=dict(deployment_profile=profile, proxy={"etcd_register_online": online}))
            self.assertFalse(list(self.root.glob("*/*.toml")))
            units = [p for p in self.root.glob("*/*.service") if not p.parent.is_symlink()]
            self.assertEqual(len(units), 4)
            for unit in units:
                role = unit.name.split("_")[1]
                instance = "/opt/kibikv/etc/" + unit.parent.name
                text = unit.read_text().replace("\\\n", " ")
                fields = dict(s.split("=", 1) for s in text.splitlines() if "=" in s)
                self.assertEqual(fields["EnvironmentFile"], f"{instance}/{role}.env")
                check = shlex.split(fields["ExecStartPre"])
                start = shlex.split(fields["ExecStart"])
                self.assertEqual(check[0], "/opt/kibikv/bin/kibikv-admin")
                self.assertIn("--deployment-preflight=" + profile, check)
                self.assertIn("--product=demo-alpha", check)
                path = f"{instance}/{role}.protected.toml"
                self.assertIn(f"--{role}-config={path}", check)
                self.assertIn("--config=" + path, start)
                for args in (check, start):
                    self.assertIn(f"--etcd-config={instance}/etcd.toml", args)

    def test_proxy_registration_uses_protected_config(self):
        # 在临时目录执行实际 ExecStartPre。只构建 Admin，不启动任何服务。
        admin = self.work / "kibikv-admin"
        subprocess.run(["go", "build", "-mod=readonly", "-o", admin, "./cmd/admin"],
                       cwd=DEPLOY.parent, check=True)
        key, cert = self.work / "key.pem", self.work / "cert.pem"
        subprocess.run(["openssl", "req", "-newkey", "rsa:2048", "-x509", "-nodes",
                        "-days", "1", "-subj", "/CN=localhost", "-keyout", key, "-out", cert],
                       check=True, capture_output=True)
        key.chmod(0o600)
        child = self.work / "proxy.key"
        child.write_text(secrets.token_hex(32))
        child.chmod(0o600)
        env = dict(KIBIKV_CORE_KEY_FILE=str(child), KIBIKV_CORE_TLS_CA_FILE=str(cert))
        for manifest in (False, True):
            self.render(changes=dict(deployment_profile="production", proxy={"etcd_register_online": manifest}))
            unit, = self.root.glob("*/kibikv_proxy_19000.service")
            line = next(x for x in unit.read_text().splitlines() if x.startswith("ExecStartPre="))
            args = [admin] + [x.replace("/opt/kibikv/etc/", str(self.root) + "/")
                              for x in shlex.split(line.split("=", 1)[1])[1:]]
            protected = unit.parent / "proxy.protected.toml"
            connection = unit.parent / "etcd.toml"

            def check(passed, extra=()):
                p = subprocess.run([*args, *extra], env=env, capture_output=True, text=True, timeout=10)
                report = json.loads(p.stdout)
                self.assertEqual(p.returncode, 0 if passed else 1, report)
                self.assertEqual(report["passed"], passed, report)
                if not passed:
                    self.assertIn("etcd.config", {f["check"] for f in report["findings"]})

            for online in (False, True):
                with self.subTest(manifest=manifest, online=online):
                    protected.write_text(f'''product_name = "demo-alpha"
product_auth = "private-product"
session_auth = "private-client"
admin_addr = "127.0.0.1:11080"
tls_key_file = "{key}"
tls_cert_file = "{cert}"
backend_tls_ca_file = "{cert}"
admin_tls_key_file = "{key}"
admin_tls_cert_file = "{cert}"
admin_tls_client_ca_file = "{cert}"
etcd_register_online = {json.dumps(online)}
''')
                    protected.chmod(0o600)
                    connection.unlink(missing_ok=True)
                    check(not online)
                    check(False, ["--etcd=https://etcd.invalid:2379"])
                    connection.write_text('endpoints=["https://etcd.invalid:2379"]\n'
                                          f'ca_file="{cert}"\ncert_file="{cert}"\nkey_file="{key}"\n')
                    connection.chmod(0o600)
                    check(True)

    def test_invalid_profile_and_cleartext_input(self):
        self.render(changes={"deployment_profile": "prod"}, ok=False)
        self.render(changes={"deployment_profile": "production",
                             "product_auth": "secret-marker"}, ok=False)
        self.assertFalse(self.root.exists())


if __name__ == "__main__":
    unittest.main()
