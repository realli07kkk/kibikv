import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import setup_cluster
import teardown_cluster
from setup_cluster import vlib


class LifecycleTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.work = self.root / "cluster"
        self.work.mkdir()
        self.cluster = self.root / "setup.json"
        self.report = self.root / "cleanup.json"

    def test_previous_component_names(self):
        vlib.save_cluster({"dashboard": {"pid": 3}, "fe": {"pid": 4}}, self.cluster)
        doc = vlib.load_cluster(self.cluster)
        for component, old, pid in [("core", "dashboard", 3), ("console", "fe", 4)]:
            self.assertEqual(doc[component]["pid"], pid)
            guards = vlib.component_guards(component, "-c abc")
            for name in ("kibikv-" + component, "kibikv-" + old, "codis-" + old):
                self.assertTrue(vlib.matches_start(name + " -c abc", guards))
                self.assertFalse(vlib.matches_start(name + " -c abc2", guards))

    def test_failed_setup_never_removes_an_existing_directory(self):
        sentinel = self.work / "unrelated"
        sentinel.write_text("keep")
        with patch.object(vlib, "require_binaries"), patch.object(vlib, "ManagedProcess") as proc:
            self.assertEqual(setup_cluster.main(["--workdir", str(self.work), "--groups", "0"]), 1)
        self.assertTrue(sentinel.is_file())
        proc.assert_not_called()

    def test_setup_cannot_reuse_nonempty_workdir(self):
        (self.work / "data").mkdir()
        with patch.object(vlib, "require_binaries"), patch.object(setup_cluster, "check_coordinator",
                side_effect=vlib.ValidationError("too late")) as check:
            self.assertEqual(setup_cluster.main(["--workdir", str(self.work),
                                                "--etcd-endpoints", "http://127.0.0.1:1"]), 1)
        check.assert_not_called()
        self.assertTrue((self.work / "data").is_dir())

    def teardown(self, doc):
        self.cluster.write_text(json.dumps(doc))
        with contextlib.redirect_stdout(io.StringIO()):
            return teardown_cluster.main(["--cluster", str(self.cluster), "--output", str(self.report)])

    def test_unrelated_json_cannot_delete_its_parent_or_another_directory(self):
        for doc in ({}, {"workdir": str(self.work)}):
            with self.subTest(doc=doc):
                self.assertNotEqual(self.teardown(doc), 0)
                self.assertTrue(self.work.is_dir())

    def test_cleanup_retains_workdir_when_stop_or_port_check_fails(self):
        with patch.object(vlib, "require_binaries"), patch.object(setup_cluster, "check_coordinator",
                side_effect=vlib.ValidationError("test")):
            self.assertEqual(setup_cluster.main(["--workdir", str(self.work), "--keep-on-failure",
                "--output", str(self.cluster), "--etcd-endpoints", "http://127.0.0.1:1"]), 1)
        doc = vlib.load_cluster(self.cluster)
        with patch.object(teardown_cluster, "wait_ports_released", return_value=[10000]):
            self.assertEqual(self.teardown(doc), 1)
        self.assertTrue(self.work.is_dir())
        self.assertFalse(vlib.load_cluster(self.report)["workdir_removed"])
        self.assertEqual(self.teardown(doc), 0)
        self.assertFalse(self.work.exists())

    def test_invalid_pid_and_hidden_live_process_are_never_killed(self):
        with patch.object(vlib, "_ps_command", return_value="kibikv-server"), patch.object(
                vlib.os, "kill") as kill, patch.object(vlib, "_wait_pid_gone", return_value=True):
            for pid in (-1, "0", 1, True):
                self.assertEqual(vlib.stop_pid(pid, "test")["status"], "kill_failed")
            kill.assert_not_called()
        with patch.object(vlib, "_ps_command", return_value=None), patch.object(
                vlib, "_pid_alive", return_value=True):
            self.assertEqual(vlib.stop_pid(234, "test")["status"], "kill_failed")

    def test_config_in_an_unrelated_command_does_not_authorize_shutdown(self):
        conf = str(self.work / "proxy.toml")
        doc = {"proxies": [{"pid": 234, "index": 0, "conf": conf}]}
        name, pid, _, guards = teardown_cluster.stop_order(doc)[0]
        for command in ("vim " + conf, "/bin/sh -c kibikv-proxy -c " + conf,
                        "/bin/kibikv-proxy -c " + conf + ".other"):
            with (self.subTest(command=command), patch.object(vlib, "_ps_command", return_value=command),
                  patch.object(vlib.os, "kill") as kill, patch.object(vlib, "_wait_pid_gone", return_value=True)):
                result = vlib.stop_pid(pid, name, expect_prefix=guards)
                kill.assert_not_called()
                self.assertEqual(result["status"], "skipped_unexpected_command")
        for binary in ("kibikv-proxy", "codis-proxy"):
            self.assertTrue(vlib.matches_start("/bin/{} -c {} --core=host:71".format(binary, conf), guards))

    def test_proxy_restart_keeps_advertised_addresses_and_etcd_source(self):
        proxy = dict(conf="conf.toml", addr="127.0.0.1:2", admin_addr="127.0.0.1:3")
        cluster = dict(proxies=[proxy], bin_dir="bin", core={"addr": "127.0.0.1:1"},
                       coordinator={"connection_args": ["--etcd-config", "auth.toml", "--etcd=http://localhost:4"]})
        command = vlib.proxy_start_command(cluster, 0)
        self.assertIn("--host-admin=" + proxy["admin_addr"], command)
        self.assertIn("--host-proxy=" + proxy["addr"], command)
        self.assertEqual(command[-3:], cluster["coordinator"]["connection_args"])
        self.assertFalse(any(arg.startswith("--core=") for arg in command))
        cluster["coordinator"] = {"config_file": "old.toml"}
        command = vlib.proxy_start_command(cluster, 0)
        self.assertIn("--core=127.0.0.1:1", command)
        self.assertIn("old.toml", command)


if __name__ == "__main__":
    unittest.main()
