import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_rdb_analysis as rdb
from run_rdb_analysis import vlib


class RDBHistoryTest(unittest.TestCase):
    def test_equal_total_does_not_hide_wrong_keys_groups_or_sizes(self):
        expected = {"growth": ("a", 1), "removed": ("b", 2), "added": ("c", 2)}
        diff = dict(shared=1, ambiguous=0, moved={"count": 0}, shrink={"count": 0}, retyped={"count": 0})
        for kind, (key, group) in expected.items():
            item = dict(db=0, key=key, before={"group": group}, after={"group": group},
                        delta=-5 if kind == "removed" else 5)
            diff[kind] = {"count": 1, "top": [item]}
        report = {"points": [{"keys": 2}, {"keys": 2}], "key_change": 0, "diff": diff}
        rdb.verify_history(report, expected)
        for obj, change in [(diff["added"]["top"][0], {"key": "b"}),
                            (diff["removed"]["top"][0], {"before": {"group": 1}}),
                            (diff["growth"]["top"][0], {"delta": 0}),
                            (diff["moved"], {"count": 1}), (diff, {"ambiguous": 1})]:
            with self.subTest(change=change), patch.dict(obj, change), self.assertRaises(vlib.ValidationError):
                rdb.verify_history(report, expected)
