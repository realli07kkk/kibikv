"""校验分发物的第三方组件边界，临时样本无须编译整个项目。"""
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run_build_contract as build


class PackageLicenses(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.package = Path(temp.name)
        for binary in build.GO_BINARIES:
            (self.package / binary).touch()
            aliases = {
                "kibikv-core": ["kibikv-dashboard", "codis-dashboard"],
                "kibikv-console": ["kibikv-fe", "codis-fe"],
            }.get(binary, [binary.replace("kibikv-", "codis-")])
            for alias in aliases:
                (self.package / alias).symlink_to(binary)
        for notice in build.LICENSE_FILES + (build.CHART_SCRIPT, build.ANGULAR_SCRIPT):
            path = self.package / notice
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("test fixture\n")
        self.assertEqual(self.problems(), [])

    def problems(self):
        return build.check_package(self.package, server=False)

    def test_renamed_components_require_both_generations(self):
        for old in ("codis-dashboard", "codis-fe", "kibikv-dashboard", "kibikv-fe"):
            link = self.package / old
            target = link.readlink()
            link.unlink()
            self.assertTrue(any(old in problem for problem in self.problems()))
            link.symlink_to(target)

    def test_proxy_requires_allocator_notice(self):
        notice = "licenses/third_party/jemalloc-5.2.1/COPYING"
        (self.package / notice).unlink(missing_ok=True)
        self.assertTrue(any(notice in p for p in self.problems()))

    def test_requires_chart_runtime_and_notices(self):
        for name in ("@brickhouse-tech/angular-lts/angular.min.js", "@brickhouse-tech/angular-lts/LICENSE",
                     "echarts/dist/echarts.common.min.js", "echarts/LICENSE", "echarts/NOTICE",
                     "echarts/licenses/LICENSE-d3", "zrender/LICENSE", "tslib/LICENSE.txt",
                     "tslib/CopyrightNotice.txt"):
            with self.subTest(name=name):
                path = self.package / "assets/node_modules" / name
                path.unlink(missing_ok=True)
                self.assertTrue(any(name in p for p in self.problems()))
                path.write_text("test fixture\n")

    def test_retired_chart_bundle(self):
        old = self.package / "assets/node_modules/highcharts"
        old.mkdir(exist_ok=True)
        (old / "highcharts.js").touch()
        self.assertTrue(any("highcharts" in p for p in self.problems()))

    def test_stale_files_in_nested_build(self):
        output = self.package / "darwin-arm64-no-redis"
        for name in ("assets/node_modules/angular", "assets/js/highcharts-more.js", "licenses/third_party/jemalloc-go"):
            with self.subTest(name=name):
                path = output / name
                path.parent.mkdir(parents=True, exist_ok=True)
                if path.suffix:
                    path.touch()
                else:
                    path.mkdir()
                self.assertTrue(any(str(path.relative_to(self.package)) in p for p in self.problems()))

    def test_retired_allocator_module(self):
        with (self.package / "licenses/go/modules.tsv").open("a") as inventory:
            inventory.write("github.com/spinlock/jemalloc-go\tv0.0.0\told\n")
        self.assertTrue(any("jemalloc-go" in p for p in self.problems()))


if __name__ == "__main__":
    unittest.main()
