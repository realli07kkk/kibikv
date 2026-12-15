import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_migration as migration
from run_migration import vlib


class MigrationTest(unittest.TestCase):
    def test_cleanup_skips_other_runs(self):
        jobs = [dict(id="1", name="validation-new-test", state="succeeded"),
                dict(id="2", name="validation-old-test", state="running")]
        with (patch.object(migration, "jobs", return_value=jobs),
              patch.object(migration, "stop_job") as stop,
              patch.object(migration, "remove_job", return_value=(200, {})) as remove):
            self.assertEqual(migration.prune_validation_jobs({}, "validation-new-"), jobs[:1])
            remove.assert_called_once_with({}, "1", expect_ok=False)
            stop.assert_not_called()

    def test_create_failure_requires_business_rejection(self):
        with patch.object(vlib, "topom_json") as response:
            for result in ((500, {"Cause": "internal"}), (800, {}), (200, {"id": "new"})):
                response.return_value = result
                with self.subTest(result=result), self.assertRaises(vlib.ValidationError):
                    migration.create({}, {}, expect_ok=False)
            response.return_value = (800, {"Cause": "invalid mode"})
            self.assertEqual(migration.create({}, {}, expect_ok=False)[0], 800)

    def test_report_must_reject_one_difference(self):
        result = dict(state="different", phase="finish", after_finish=True, equal=299,
                      different=1, uncertain=0, source={"keys": 300}, target={"keys": 300})
        checks = dict(finished=True, drained=True, topology=True, verification=False)
        report = dict(check_state="different", recovery="finished", equal=299, checks=checks)
        with patch.object(vlib, "topom_json", side_effect=[(200, result), (200, report)] * 2):
            self.assertEqual(migration.check_report({}, "1", 300, "scan", changed=True)["different"], 1)
            checks["verification"] = True
            with self.assertRaises(vlib.ValidationError):
                migration.check_report({}, "1", 300, "scan", changed=True)
