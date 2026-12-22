import hashlib
import json
import signal
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import packages
import stack


class StackTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for module in (packages, stack):
            p = patch.object(module, "RUNTIME", self.root)
            p.start()
            self.addCleanup(p.stop)

    def test_disk_retention_only_for_logs_and_traces(self):
        for name in stack.SERVICES:
            with self.subTest(name=name):
                args = stack.command(name)
                limits = [arg for arg in args if arg.startswith("-retention.maxDisk")]
                expected = ["-retention.maxDiskSpaceUsageBytes=5GB"] if name in ("logs", "traces") else []
                self.assertEqual(limits, expected)
                if name in ("metrics", "logs", "traces"):
                    self.assertIn("-retentionPeriod=2d", args)
                    self.assertFalse(any(arg.startswith("-storage.minFreeDiskSpaceBytes") for arg in args))

    def test_bad_download_is_never_unpacked(self):
        def curl(args, **kwargs):
            self.assertEqual(args[0], "/usr/bin/curl")
            Path(args[args.index("-o") + 1]).write_bytes(b"wrong content")
            return subprocess.CompletedProcess(args, 0)

        with patch.object(subprocess, "run", side_effect=curl):
            with self.assertRaisesRegex(RuntimeError, "SHA-256"):
                packages.install("metrics")
        self.assertFalse(packages.home("metrics").exists())
        self.assertEqual(list((self.root / "downloads").iterdir()), [])

    def test_resume_and_reuse_verified_archive(self):
        dest = self.root / "downloads/test.tar.gz"
        url = "https://example.invalid/test.tar.gz"
        digest = hashlib.sha256(b"data").hexdigest()

        def curl(args):
            part = Path(args[args.index("-o") + 1])
            if not part.exists():
                part.write_bytes(b"da")
                return subprocess.CompletedProcess(args, 18)
            self.assertIn("-C", args)
            part.write_bytes(part.read_bytes() + b"ta")
            return subprocess.CompletedProcess(args, 0)

        with patch.object(subprocess, "run", side_effect=curl) as run, patch("time.sleep"):
            self.assertEqual(packages.archive(url, digest), dest)
            self.assertEqual(packages.archive(url, digest), dest)
            self.assertEqual(run.call_count, 2)

    def test_do_not_stop_unrelated_process(self):
        pid = 1234
        cmd = " ".join(stack.command("metrics"))
        record = stack.pid_file("metrics")
        with patch("os.kill") as kill, patch.object(subprocess, "run") as ps:
            for actual in (cmd + " another-arg", "/other/metrics", cmd):
                record.write_text(json.dumps({"pid": pid, "started": "different"}))
                ps.return_value.stdout = "S Thu Jan 1 10:00:00 2026 " + actual
                with self.assertRaises(RuntimeError):
                    stack.stop(["metrics"])
                self.assertTrue(record.exists())
            self.assertEqual([call.args[1] for call in kill.call_args_list], [0, 0, 0])
            record.write_text('{"pid": -1}')
            with self.assertRaises(RuntimeError):
                stack.stop(["metrics"])
            self.assertEqual(kill.call_count, 3)

    def test_rollback_only_started_services(self):
        with patch.object(stack, "download"), patch.object(stack, "preflight", return_value=["logs", "traces"]), \
                patch.object(stack, "launch", side_effect=[None, RuntimeError("failure")]), \
                patch.object(stack, "stop") as stop:
            with self.assertRaisesRegex(RuntimeError, "failure"):
                stack.start()
            stop.assert_called_once_with(["logs"])

    def test_wait_after_sigterm_does_not_recheck_disappearing_command(self):
        path = stack.pid_file("logs")
        record = {"pid": 1234, "started": "Thu Jan 1 10:00:00 2026"}
        path.write_text(json.dumps(record))
        with patch.object(stack, "identity", side_effect=[record]) as check, \
                patch("os.waitpid", side_effect=ChildProcessError), \
                patch("os.kill", side_effect=[None, ProcessLookupError]) as kill:
            stack.stop(["logs"])
            check.assert_called_once()
            self.assertEqual([call.args[1] for call in kill.call_args_list], [signal.SIGTERM, 0])
        self.assertFalse(path.exists())

    def test_occupied_port_does_not_start_any_service(self):
        with patch.object(stack, "download"), patch("socket.socket") as sock, \
                patch.object(stack, "launch") as launch:
            sock.return_value.__enter__.return_value.bind.side_effect = OSError("busy")
            with self.assertRaisesRegex(RuntimeError, "127.0.0.1:8428"):
                stack.start()
            launch.assert_not_called()


if __name__ == "__main__":
    unittest.main()
