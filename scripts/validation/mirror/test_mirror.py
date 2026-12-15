import sys
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_mirror as mirror
from run_mirror import vlib


class MirrorTest(unittest.TestCase):
    def test_acl_error_does_not_skip_key_target_or_proxy_cleanup(self):
        ctx, target = {"cluster": {}}, Mock()
        with (patch.object(mirror, "put_acl", side_effect=vlib.ValidationError("cannot disable ACL")),
              patch.object(mirror, "cleanup_cluster_keys") as keys,
              patch.object(mirror, "restore_proxy0") as restore):
            with self.assertRaisesRegex(vlib.ValidationError, "cannot disable ACL"):
                mirror.restore_case(ctx, target, keys={0: ["test"]}, disable_acl=True)
        target.stop.assert_called_once()
        keys.assert_called_once_with({}, {0: ["test"]})
        restore.assert_called_once_with(ctx)

    def test_target_stop_failure_still_restores_config(self):
        target = Mock()
        target.stop.side_effect = OSError("failed to stop")
        with patch.object(mirror, "restore_proxy0") as restore, self.assertRaises(OSError):
            mirror.restore_case({}, target)
        restore.assert_called_once_with({})
