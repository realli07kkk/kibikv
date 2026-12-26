"""检测器自身的反例与固定预期，不调用被测版本更新黄金样本。"""

from copy import deepcopy
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts.validation import compatibility as check


class CompatibilityTest(unittest.TestCase):
    def test_provenance(self):
        with tempfile.TemporaryDirectory() as path:
            name = Path(path) / "input.json"
            with self.assertRaises(FileNotFoundError):
                check.fixture(name)
            for field, value in (("producer", "?"), ("format", "unknown"), ("data", {}), ("directions", [])):
                obj = check.fixture()
                obj[field] = value
                name.write_text(json.dumps(obj))
                with self.assertRaises(ValueError):
                    check.fixture(name)

    def test_semantics(self):
        data = check.fixture()["data"]
        self.assertEqual(data["route"]["acl"]["revision"], 2**53 + 1)
        self.assertEqual(data["pending"]["state"], "copying")
        self.assertEqual(data["done"]["state"], "committed")
        self.assertTrue(data["plan"]["online_slot_moves"])
        check.compare(data, dict(reversed(data.items())), "order")
        for field, attr, value in (
            ("route.acl", "revision", 2**53),
            ("route.acl", "revision", float(2**53 + 1)),
            ("route.acl", "users", []),
            ("plan", "online_slot_moves", 1),
            ("plan", "metadata_writes", False),
            ("plan", "cluster_id", check.MISSING),
            ("plan", "unsupported", {}),
            ("pending", "state", "maybe"),
            ("group", "servers", data["group"]["servers"][::-1]),
            ("move", "entries", data["move"]["entries"][::-1]),
        ):
            actual = deepcopy(data)
            obj = actual
            for key in field.split("."):
                obj = obj[key]
            if value is check.MISSING:
                del obj[attr]
            else:
                obj[attr] = value
            with self.assertRaises(ValueError) as error:
                check.compare(data, actual, "test")
            self.assertIn(f"test $.{field}.{attr}", str(error.exception))
        with self.assertRaises(ValueError):
            json.loads('{"plan":0,"plan":1}', object_pairs_hook=check.fields)

    def test_old_writer_is_guarded(self):
        obj = check.samples(check.fixture())["restrictions"]
        for field in ("work", "failover", "cluster_id", "online_slot_moves"):
            def remove(source):
                source["plan"].pop(field)
                source["plan"]["drain_id"] = "00000000-0000-4000-8000-000000000005"
                return source

            raw = json.dumps(obj).encode()
            writes = []
            with self.assertRaisesRegex(ValueError, "plan." + field):
                check.guarded_rewrite(raw, remove, writes.append)
            self.assertEqual(writes, [])
            self.assertEqual(raw, json.dumps(obj).encode())

    def test_missing_or_skipped(self):
        for actions in ([], ["run", "skip"], ["run", "pass", "pass"]):
            base = {"Package": "cmd/core"}
            events = [dict(base, Action="start")]
            events += [dict(base, Test="TestExample", Action=a) for a in actions]
            events.append(dict(base, Action="pass"))
            result = subprocess.CompletedProcess([], 0, "\n".join(map(json.dumps, events)))
            with patch.object(subprocess, "run", return_value=result), self.assertRaises(ValueError):
                check.go_cases(Path("."), "cmd/core", ["TestExample"])
