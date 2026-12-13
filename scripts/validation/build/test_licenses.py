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
            (self.package / binary.replace("kibikv-", "codis-")).symlink_to(binary)
        for notice in build.LICENSE_FILES:
            path = self.package / notice
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("test fixture\n")
        self.assertEqual(self.problems(), [])

    def problems(self):
        return build.check_package(self.package, server=False)

    def test_proxy_requires_allocator_notice(self):
        notice = "licenses/third_party/jemalloc-5.2.1/COPYING"
        (self.package / notice).unlink(missing_ok=True)
        self.assertTrue(any(notice in p for p in self.problems()))

    def test_retired_allocator_module(self):
        with (self.package / "licenses/go/modules.tsv").open("a") as inventory:
            inventory.write("github.com/spinlock/jemalloc-go\tv0.0.0\told\n")
        self.assertTrue(any("jemalloc-go" in p for p in self.problems()))


if __name__ == "__main__":
    unittest.main()
