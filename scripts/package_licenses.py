"""按已构建的可执行文件收集发布所需的许可和署名，不下载或修改依赖。"""
import json
import re
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
VALKEY = Path("extern/valkey-9.2.1")
GO_COMPONENTS = ("admin", "dashboard", "fe", "ha", "proxy", "shake", "bench")
NOTICES = re.compile(r"^(?:licen[cs]e|notice|copying|copyright|authors|patents)(?:[.-].*)?$", re.I)


def copy_file(src, dest):
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(src, dest)


def go(*args):
    return subprocess.check_output(["go", *args], cwd=ROOT, encoding="utf-8").strip()


def collect_go(package, licenses):
    versions = {}
    for component in GO_COMPONENTS:
        binary = package / ("kibikv-" + component)
        info = json.loads(go("version", "-m", "-json", str(binary)))
        for dep in info.get("Deps") or []:
            path, version = dep["Path"], dep["Version"]
            if versions.setdefault(path, version) != version:
                raise ValueError("inconsistent dependency versions for " + path)

    output = licenses / "go"
    runtime = Path(go("env", "GOROOT"))
    for name in ("LICENSE", "PATENTS"):
        source = runtime / name
        # Homebrew 将 LICENSE 移到了 libexec 上一级，PATENTS 仍在 GOROOT 内。
        if not source.is_file() and runtime.name == "libexec":
            source = runtime.parent / name
        copy_file(source, output / "runtime" / name)

    # 只查询已链接的模块，排除测试、无关平台和工具依赖。保留本地 replace 的真实模块名。
    lines = go("list", "-mod=readonly", "-m", "-f", "{{.Path}}\t{{.Version}}\t{{.Dir}}",
               *sorted(versions)).splitlines()
    inventory = ["module\tversion\tnotices"]
    for line in sorted(lines):
        name, version, directory = line.split("\t", 2)
        if versions.pop(name) != version or not directory:
            raise ValueError("build metadata does not match go.mod for " + name)
        files = sorted(f for f in Path(directory).iterdir() if f.is_file() and NOTICES.match(f.name))
        if name == "github.com/spinlock/jemalloc-go":
            # 只附带分配器许可，封装层的授权状态见根目录的第三方声明。
            inventory.append(name + "\t" + version + "\tsee THIRD_PARTY_NOTICES.md")
            continue
        if not any(f.name.lower().startswith(("license", "licence", "copying")) for f in files):
            raise ValueError("missing module license for " + name)
        for f in files:
            copy_file(f, output / name / f.name)
        inventory.append(name + "\t" + version + "\t" + ", ".join(f.name for f in files))
    if versions:
        raise ValueError("missing module sources for " + ", ".join(versions))
    (output / "modules.tsv").write_text("\n".join(inventory) + "\n", encoding="utf-8")


def collect(package):
    if not package.is_dir() or package == ROOT:
        raise ValueError("expected a binary output directory")
    for name in ("LICENSE", "MIT-LICENSE.txt", "wandoujia_license.txt", "AUTHORS.md",
                 "THIRD_PARTY_NOTICES.md"):
        copy_file(ROOT / name, package / name)
    dest = package / "licenses"
    for f in (ROOT / "licenses").glob("*.txt"):
        copy_file(f, dest / f.name)
    for name in ("pkg/shake/license.txt", "pkg/shake/client/proto/license.txt",
                 "third_party/rdb/LICENSE", "third_party/jemalloc-go/jemalloc-5.2.1/COPYING"):
        copy_file(ROOT / name, dest / name)
    # 这些版权条款直接写在源文件头，没有独立的许可文件。
    headers = [
        (Path("pkg/shake/utils/crc16.go"), "/*", "*/"),
    ]
    if (package / "kibikv-server").is_file():
        copy_file(ROOT / VALKEY / "COPYING", dest / VALKEY / "COPYING")
        for f in (ROOT / VALKEY / "LICENSES").glob("*.txt"):
            copy_file(f, dest / f.relative_to(ROOT))
        for f in (ROOT / VALKEY / "deps").glob("*/*"):
            if f.is_file() and NOTICES.match(f.name):
                copy_file(f, dest / f.relative_to(ROOT))
        headers.extend([
            (VALKEY / "deps/linenoise/linenoise.c", "/*", "*/"),
            (VALKEY / "deps/fast_float/ffc.h", "// fast_float", "// This file is auto-generated"),
        ])
    for name, start, end in headers:
        source = (ROOT / name).read_text(encoding="utf-8")
        i = source.index(start)
        j = source.index(end, i) + (2 if end == "*/" else 0)
        text = source[i:j]
        if "Copyright" not in text:
            raise ValueError("missing notice in " + str(name))
        out = dest / (str(name) + ".txt")
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(text.rstrip() + "\n", encoding="utf-8")

    collect_go(package, dest)


if __name__ == "__main__":
    collect(Path(sys.argv[1]).resolve())
