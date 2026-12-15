import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_benchmark as bench


class BenchmarkTest(unittest.TestCase):
    def test_regular_and_profile_loads_have_a_keyspace(self):
        args = bench.build_parser().parse_args([])
        ctx = {"bin_dir": Path("bin"), "workdir": Path("tmp"), "repo": Path(".")}
        with patch.object(bench.vlib, "run") as run:
            for opts in ({}, {"duration": 10}, {"user": "user", "password": "secret"}, {"keyspace": 17}):
                bench.benchmark_job(ctx, args, "localhost", 1234, log_name="sample", **opts)
                command = run.call_args.args[0]
                self.assertIn("-r", command)
                self.assertEqual(int(command[command.index("-r") + 1]), opts.get("keyspace", 10000))

    def test_missing_latency_is_not_a_valid_measurement(self):
        result = dict(timed_out=False, returncode=0,
                      stdout="====== SET ======\nthroughput summary: 123.45 requests per second\n")
        self.assertEqual(bench.parse_benchmark(result["stdout"])["SET"]["throughput_rps"], 123.45)
        with self.assertRaises(bench.vlib.ValidationError):
            bench.validate_sections(result, 10, "direct", "set")


if __name__ == "__main__":
    unittest.main()
