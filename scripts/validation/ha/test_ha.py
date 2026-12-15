import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_ha as ha
from run_ha import vlib


class HATest(unittest.TestCase):
    def test_existing_ha_is_not_ours_to_stop(self):
        cluster = {"dashboard": {"addr": "127.0.0.1:71"}, "proxies": [{}], "status": "ready"}
        stats = {"group": {"models": [{"id": 1, "servers": [{"server": "A"}, {"server": "B"}]}]}}
        evidence = vlib.Evidence("test", "test", "test")
        ctx = {"cluster": cluster, "bin_dir": ".", "repo": ".", "ha": {}}
        with (patch.object(vlib, "component_path", return_value=Path(__file__)),
              patch.object(vlib, "run", return_value=dict(returncode=0, stdout="version")),
              patch.object(vlib, "topom_stats", return_value=stats),
              patch.object(vlib, "wait_groups_synced", return_value=stats),
              patch.object(vlib, "group_problems", return_value=[]),
              patch.object(ha, "ha_pids", return_value=[123]),
              patch.object(vlib, "stop_pid") as stop):
            ha.case_precheck(evidence, ctx)
            ha.finalize(evidence, ctx)
            stop.assert_not_called()
            self.assertEqual(evidence.status, "blocked")

    def test_only_promote_requires_precheck(self):
        with tempfile.TemporaryDirectory() as d:
            doc, result = Path(d) / "cluster.json", Path(d) / "result.json"
            vlib.save_cluster({"status": "starting", "dashboard": {"addr": "localhost:71"}}, doc)
            argv = ["--cluster", str(doc), "--output", str(result), "--only", "ha-promotes-replica"]
            with (patch.object(ha, "start_ha") as start, patch.object(ha, "ha_pids", return_value=[]),
                  patch.object(vlib, "topom_stats", return_value={})):
                self.assertEqual(ha.main(argv), 1)
                self.assertEqual(vlib.load_cluster(result)["cases"][0]["id"], "ha-precheck")
                self.assertEqual(ha.main(argv + ["--skip", "ha-precheck"]), 2)
                start.assert_not_called()
                with self.assertRaises(SystemExit):
                    ha.main(argv + ["--only", "typo"])

    def test_matches_exact_dashboard(self):
        rows = [(1, "kibikv-ha --dashboard=host:710"), (2, "codis-ha --dashboard=host:71"),
                (3, "/bin/kibikv-ha --dashboard host:71"), (4, "another --dashboard=host:71")]
        with patch.object(ha, "process_table", return_value=rows):
            self.assertEqual(ha.ha_pids("host:71"), [2, 3])

    def test_exit_cleanup_failure_fails_evidence(self):
        proc = Mock()
        proc.stop.return_value = {"status": "kill_failed"}
        ctx = {"ha": {"proc": proc}, "cluster": {"dashboard": {"addr": "host:71"}}}
        evidence = vlib.Evidence("test", "test", "test")
        with evidence.case("ok", "ok"):
            pass
        with patch.object(ha, "ha_pids", return_value=[]), patch.object(ha, "topology_restored"):
            ha.finalize(evidence, ctx)
        self.assertEqual(evidence.exit_code(), 1)


if __name__ == "__main__":
    unittest.main()
