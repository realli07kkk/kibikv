import base64
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_cluster_functions as scenarios
from run_cluster_functions import vlib


class ClusterTest(unittest.TestCase):
    def test_group_roles_upstream_and_sync_are_required(self):
        primary, replica = "127.0.0.1:1", "127.0.0.1:2"
        group = {"servers": [{"server": primary}, {"server": replica}], "id": 1}
        fields = dict(role="slave", master_link_status="up", master_sync_in_progress="0", master_addr=primary)
        stats = {"group": {"models": [group], "stats": {
            primary: {"stats": {"role": "master"}}, replica: {"stats": fields}}}}
        self.assertEqual(vlib.group_problems(stats), [])
        for change in (dict(role="master"), dict(master_addr=replica), dict(master_sync_in_progress="1")):
            with self.subTest(change=change), patch.dict(fields, change):
                self.assertTrue(vlib.group_problems(stats))
        self.assertTrue(vlib.group_problems({}))

    def test_load_detects_stale_reads_and_does_not_count_them(self):
        load = scenarios.LoadGenerator({}, 0, ["k"], interval=0)
        client = Mock()
        def reply(*args):
            if args[0] == "SET":
                return "OK"
            load.stop.set()
            return "stale"
        client.cmd.side_effect = reply
        with patch.object(scenarios, "proxy_resp", return_value=client):
            load._run()
        self.assertEqual(load.ops, 0)
        self.assertTrue(load.errors)

    def test_range_case_is_selectable_by_its_reported_id(self):
        with tempfile.TemporaryDirectory() as d:
            doc, output = Path(d) / "cluster.json", Path(d) / "evidence.json"
            vlib.save_cluster({"bin_dir": d, "groups": [], "dashboard": {"port": 0}}, doc)
            case_id = "cluster-slot-migrate-range-under-load"
            argv = ["--cluster", str(doc), "--output", str(output), "--only", case_id]
            self.assertEqual(scenarios.main(argv), 2)
            self.assertEqual([case["id"] for case in vlib.load_cluster(output)["cases"]], [case_id])
            with self.assertRaises(SystemExit):
                scenarios.main(argv + ["--only", "typo"])

    def test_each_migrated_slot_has_an_untouched_key(self):
        stats = {"slots": [dict(id=n, group_id=1) for n in range(3)]}
        slots = [0, 0, 0, 0, 2, 1]
        def hashes(cluster, keys):
            return {k: slots[int(k)] for k in keys}
        with patch.object(scenarios, "slot_hashes", side_effect=hashes):
            keys, outside = scenarios.keys_by_slot_range({}, stats, 1, "", 0, 1, 4, 1, batch=3, max_rounds=2)
        self.assertEqual({slots[int(k)] for k in keys[:2]}, {0, 1})
        self.assertEqual(outside, ["4"])

    def test_offline_mode_cannot_remove_proxy(self):
        ctx = {"cluster": {"features": {"proxy_online": False}, "proxies": [{}, {}]}}
        evidence = vlib.Evidence("test", "test", "test")
        with patch.object(vlib, "admin_cmd") as admin:
            scenarios.case_proxy_remove_readd(evidence, ctx)
        self.assertEqual(evidence.status, "skipped")
        admin.assert_not_called()

    def test_failed_registry_assertion_still_restores_removed_proxy(self):
        cluster = dict(features={"proxy_online": True}, dashboard={"port": 1},
                       proxies=[{"index": 0}, {"index": 1, "admin_port": 2, "admin_addr": "host:2"}])
        ctx = dict(cluster=cluster, repo=Path("."), cluster_path="cluster.json")
        evidence = vlib.Evidence("test", "test", "test")
        with (patch.object(vlib, "admin_cmd"), patch.object(vlib, "wait_port_closed", return_value=True),
              patch.object(vlib, "wait_proxy_registry", side_effect=vlib.ValidationError("still listed")),
              patch.object(vlib, "restart_proxy") as restart):
            scenarios.case_proxy_remove_readd(evidence, ctx)
        self.assertEqual(evidence.status, "failed")
        restart.assert_called_once()

    def test_logical_slot_view_rejects_gaps_and_overlaps_even_when_total_matches(self):
        proxy = dict(host="host", port=1, addr="host:1")
        rows = "id1 host:1@1 myself,master - 0 0 0 connected {}\nid2 host:2@2 master - 0 0 0 connected {}"
        with patch.object(vlib, "Resp") as resp:
            cmd = resp.return_value.__enter__.return_value.cmd
            cmd.return_value = rows.format("0-8191", "8192-16383")
            self.assertEqual(len(vlib.cluster_nodes_view(proxy, ["host:1", "host:2"])), 2)
            for intervals in (("1-8192", "8192-16383"), ("0-8190", "8192-16383")):
                cmd.return_value = rows.format(*intervals)
                with self.assertRaises(vlib.ValidationError):
                    vlib.cluster_nodes_view(proxy, ["host:1", "host:2"])

    def test_resp3_push_is_distinct_from_a_normal_array(self):
        client = vlib.Resp.__new__(vlib.Resp)
        client._file = io.BytesIO(b"%1\r\n+proto\r\n:3\r\n>2\r\n+invalidate\r\n*1\r\n+k\r\n")
        self.assertEqual(client.read_reply(), {"proto": 3})
        self.assertEqual(client.read_reply(push=True), ["invalidate", ["k"]])
        for reply, push in ((b"*0\r\n", True), (b">0\r\n", False)):
            client._file = io.BytesIO(reply)
            with self.assertRaises(vlib.ValidationError):
                client.read_reply(push=push)

    def test_registry_checks_lease_and_token_address_pair(self):
        cluster = dict(product="test", coordinator={"mode": "local", "endpoints": ["http://127.0.0.1:2379"]})
        prefix, token, addr = "/codis3/test/online-proxies/", "abc", "127.0.0.1:1234"
        def encode(value):
            return base64.b64encode(value.encode()).decode()
        kv = dict(key=encode(prefix + token), value=encode(json.dumps(dict(token=token, addr=addr))), lease="23")
        response = {"kvs": [kv], "count": "1"}
        with patch.object(vlib, "http_json", return_value=(200, response)):
            self.assertEqual(vlib.local_online_records(cluster, {token: addr}), {prefix + token: 23})
            for change in (dict(lease="0"), dict(lease="bad"), dict(key=encode(prefix + "wrong")),
                           dict(value=encode(json.dumps(dict(token=token, addr="wrong"))))):
                with self.subTest(change=change), patch.dict(kv, change), self.assertRaises(vlib.ValidationError):
                    vlib.local_online_records(cluster, {token: addr})
            with patch.dict(response, more=True), self.assertRaises(vlib.ValidationError):
                vlib.local_online_records(cluster, {token: addr})


if __name__ == "__main__":
    unittest.main()
