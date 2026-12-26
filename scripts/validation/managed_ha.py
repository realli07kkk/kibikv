#!/usr/bin/env python3
"""核对共享 Core 本机专项的选例与实跑证据，不推断 Linux 或生产验收。"""

import argparse
from collections import defaultdict, deque
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
import unittest
import uuid
from datetime import datetime, timezone

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = Path(__file__).with_suffix(".json")
MODULE = (ROOT / "go.mod").read_text().split()[1] + "/"
CLAUSES = {f"E{i:02d}" for i in range(1, 56)}
GO_NAME = re.compile(r"Test[A-Za-z0-9_]+")
EXE = {"KIBIKV_ETCD_SERVER_BINARY": r"etcd Version: 3\.7\.",
       "KIBIKV_TEST_KIBIKV_SERVER": r"Valkey server v=9\.2\.2 "}


def top(case):
    return case.split(":", 1)[0] + ":" + case.split(":", 1)[1].split("/", 1)[0]


def rows(data):
    # 附加必验也参与选取和判错，不借用无关 E 编号，也不影响条款覆盖数。
    return [*data["checks"], ("extra_required", "跨模块必验", data["extra_required"])]


def validate(data):
    if data["profile"] != "local":
        raise ValueError("只接受本机专项")
    packages = data["packages"]
    if not packages or len(packages) != len(set(packages)) or not all(
            re.fullmatch(r"(cmd|pkg)/[a-z0-9_/]+", p) for p in packages):
        raise ValueError("Go 包范围无效")
    prefixes = data["include_prefixes"]
    if not prefixes or not all(re.fullmatch(r"[A-Za-z0-9_]+", p) for p in prefixes):
        raise ValueError("扩展用例前缀无效")
    seen = set()
    for eid, label, cases in rows(data):
        if eid in seen or not isinstance(label, str) or not label.strip() or not isinstance(cases, list) or not cases or len(cases) != len(set(cases)):
            raise ValueError(f"{eid} 重复或缺少判据")
        seen.add(eid)
        for case in cases:
            pkg, _, name = case.partition(":")
            if pkg == "deploy" and re.fullmatch(r"Test\w+\.test_\w+", name):
                continue
            if pkg not in packages or not re.fullmatch(r"Test\w+(?:/[\w=-]+)*", name):
                raise ValueError(f"{eid} 用例定位无效 {case}")
    seen.remove("extra_required")
    pending = set(data["pending"])
    if not seen or seen & pending or seen | pending != CLAUSES or not all(data["pending"].values()):
        raise ValueError("E01–E55 映射缺失、重复或未说明待验原因")
    return {case for _, _, cases in rows(data) for case in cases}


def go_command(data, *flags):
    return ["go", "test", "-race", "-count=1", "-json", *flags, *("./" + p for p in data["packages"])]


def discover(data):
    listing = subprocess.run(go_command(data, "-list", "^Test"), cwd=ROOT, stdout=subprocess.PIPE,
                             text=True, check=True)
    found = set()
    for line in listing.stdout.splitlines():
        event = json.loads(line)
        name = event.get("Output", "").strip()
        if event["Action"] == "output" and GO_NAME.fullmatch(name):
            found.add(event["Package"].removeprefix(MODULE) + ":" + name)
    return found


def select(data, found):
    required = validate(data)
    missing = sorted(f"{eid} {case}" for eid, _, cases in rows(data)
                     for case in cases if top(case) not in found)
    if missing:
        raise ValueError("未发现必验用例 " + ", ".join(missing))
    prefixes = tuple("Test" + p for p in data["include_prefixes"])
    # Go 的 -run 对各包使用同一表达式。显式列入同名用例，但它不能替代缺少的指定包。
    names = {top(c).split(":")[1] for c in required if not c.startswith("deploy:")}
    return {c for c in found if c.startswith("deploy:") or c.split(":")[1].startswith(prefixes)
            or c.split(":")[1] in names}


class Events:
    """只消费本次子进程的事件。开始、完成和包级结果必须匹配。"""

    def __init__(self):
        self.states = {}
        self.errors = set()
        self.started = set()

    def accept(self, key, action):
        if action in ("start", "run"):
            previous, current = None, "running"
            self.started.add(key)
        elif action in ("pass", "fail", "skip"):
            previous, current = "running", action
        else:
            return
        if self.states.get(key) != previous:
            self.errors.add(key)
        self.states[key] = current

    def go_event(self, event):
        pkg = event.get("Package", "").removeprefix(MODULE)
        action = event["Action"]
        if not pkg:
            return
        key = pkg + ":" + event["Test"] if "Test" in event else pkg
        if action == "output" and "Test" not in event and "(cached)" in event.get("Output", ""):
            self.errors.add(pkg)
        self.accept(key, action)

    def result(self, key):
        if key in self.errors:
            return "invalid"
        return self.states.get(key, "missing")

    def summary(self, data, selected):
        required = validate(data)
        expected = selected | required | set(data["packages"])
        # 子测试可由运行时动态生成。遗漏必选子项，或任何已开始项被跳过，均不得签收。
        failures = {k: self.result(k) for k in sorted(expected | self.states.keys() | self.errors)
                    if self.result(k) != "pass"}
        checks = {eid: {c: self.result(c) if top(c) in selected else "unselected" for c in sorted(cases)}
                  for eid, _, cases in data["checks"]}
        extra = {c: self.result(c) if top(c) in selected else "unselected"
                 for c in sorted(data["extra_required"])}
        # 动态子测试名可能包含地址或业务输入。未列入清单的子项只输出摘要。
        safe = {k if k in expected else "unexpected-" + hashlib.sha256(k.encode()).hexdigest()[:16]: v
                for k, v in failures.items()}
        return {"selected": sorted(selected), "checks": checks, "extra_required": extra, "exceptions": safe,
                "started": sorted(expected & self.started),
                "results": {k: self.result(k) for k in sorted(expected)},
                "assertions": {eid: label for eid, label, _ in data["checks"]},
                "scope": "仅核对列出的本机断言，整项与未列子条件待验",
                "environments": {"local": "executed", "linux": "pending", "production": "pending"},
                "passed": not failures and all(s == "pass" for row in (*checks.values(), extra) for s in row.values())}


def deploy_name(test):
    return "deploy:" + test.__class__.__name__ + "." + test._testMethodName


def deployment():
    suite = unittest.defaultTestLoader.discover(str(ROOT / "deploy"), pattern="test_render.py")

    def cases(node):
        if isinstance(node, unittest.TestSuite):
            for child in node:
                yield from cases(child)
        else:
            yield deploy_name(node)
    return suite, set(cases(suite))


class RenderResults(unittest.TextTestResult):
    def startTest(self, test):
        self.events.accept(deploy_name(test), "run")
        super().startTest(test)

    def addSuccess(self, test):
        self.events.accept(deploy_name(test), "pass")
        super().addSuccess(test)

    def addSkip(self, test, reason):
        parent = getattr(test, "test_case", test)
        self.events.accept(deploy_name(parent), "skip")
        super().addSkip(test, reason)

    def stopTest(self, test):
        key = deploy_name(test)
        if self.events.result(key) == "running":
            self.events.accept(key, "fail")
        super().stopTest(test)


def run_suite(data, selected, suite):
    events = Events()
    names = sorted({c.split(":")[1] for c in selected if not c.startswith("deploy:")})
    if not names:
        raise ValueError("Go 选择集为空")
    command = go_command(data, "-run", "^(" + "|".join(names) + ")$")
    recent = defaultdict(lambda: deque(maxlen=32))
    with subprocess.Popen(command, cwd=ROOT, text=True, stdout=subprocess.PIPE) as proc:
        for line in proc.stdout:
            event = json.loads(line)
            events.go_event(event)
            # 原始诊断仅返给当前终端，不入库、不写入报告。
            key = (event.get("Package", ""), event.get("Test", ""))
            if event["Action"] == "output":
                recent[key].append(event["Output"])
            if event["Action"] in ("fail", "skip", "build-output"):
                print(*key, "".join(recent[key]) or event.get("Output", ""), file=sys.stderr)
            if event["Action"] in ("pass", "fail", "skip"):
                recent.pop(key, None)
        code = proc.wait()

    def result(*args, **kwargs):
        out = RenderResults(*args, **kwargs)
        out.events = events
        return out

    rendered = unittest.TextTestRunner(resultclass=result).run(suite)
    summary = events.summary(data, selected)
    summary["go_exit"] = code
    summary["deploy_ok"] = rendered.wasSuccessful()
    summary["passed"] = summary["passed"] and code == 0 and rendered.wasSuccessful()
    return summary


def revision():
    return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()


def digest():
    # 证据绑定源文件内容，包含未跟踪文件。排除运行产物和用户数据。
    files = [ROOT / p for p in ("Makefile", "go.mod", "go.sum", "deploy/render.py", "deploy/test_render.py", "deploy/testdata/managed-features.json", "deploy/testdata/managed-manifest.json", "deploy/observability/testdata/additions.json", "deploy/observability/testdata/0f363650.json")]
    files.extend([MANIFEST, Path(__file__).resolve()])
    files.extend(ROOT / "deploy/products" / product / name for product in ("alpha", "beta")
                 for name in ("config.json", "gen.py", "render.py"))
    for folder in ("cmd", "pkg", "internal", "third_party/rdb", "deploy/templates"):
        files.extend(p for p in (ROOT / folder).rglob("*") if p.is_file() and
                     not p.is_symlink() and (p.suffix in {".go", ".js", ".cjs", ".html", ".json", ".tsv", ".svg", ".ico", ".css", ".toml", ".c", ".h"}
                                              or folder == "deploy/templates"))
    h = hashlib.sha256()
    for path in sorted(files):
        h.update(path.relative_to(ROOT).as_posix().encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
    return h.hexdigest()


def binaries():
    pins = {}
    for key, pattern in EXE.items():
        path = Path(os.environ.get(key, "")).resolve()
        if not path.is_file() or not os.access(path, os.X_OK):
            raise ValueError(f"请设置 {key}")
        version = subprocess.check_output([path, "--version"], text=True, timeout=10)
        if not re.search(pattern, version):
            raise ValueError(f"{key} 版本不匹配")
        pins[key] = hashlib.sha256(path.read_bytes()).hexdigest()
        os.environ[key] = str(path)
    return pins


def plan(data):
    validate(data)
    suite, py = deployment()
    found = discover(data) | py
    selected = select(data, found)
    print(f"本机专项选中 {len(selected)} 项，映射 {len(data['checks'])} 条本机检查，"
          f"另有 {len(data['pending'])} 条待专项。", flush=True)
    return suite, found, selected


def execute(report):
    report["stage"] = "preflight"
    if subprocess.check_output(["go", "env", "GOOS"], text=True).strip() not in {"darwin", "linux"}:
        raise ValueError("本机隔离需要 Unix 套接字与进程信号")
    pins, head, source = binaries(), revision(), digest()
    report.update(head=head, source=source, binaries=pins,
                  go=subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip())
    report["stage"] = "discovery"
    data = json.loads(MANIFEST.read_text())
    suite, found, selected = plan(data)
    report.update(available=sorted(found), selected=sorted(selected), pending=data["pending"], stage="run")
    report.update(run_suite(data, selected, suite))
    report["stage"] = "verify"
    same = (pins, head, source) == (binaries(), revision(), digest())
    report.update(unchanged=same, passed=report["passed"] and same)
    report["stage"] = "passed" if report["passed"] else "failed"


def recorded(dest, run):
    dest.parent.mkdir(exist_ok=True, parents=True)
    report = dict(run=run, started_at=datetime.now(timezone.utc).isoformat(), profile="local",
                  arch=platform.machine(), platform=platform.system(), python=platform.python_version(),
                  stage="preflight", passed=False)
    with dest.open("x", encoding="utf-8") as f:
        # 进程被外部强杀时，保留不可签收的开始记录。
        json.dump(report, f)
        f.flush()
        try:
            execute(report)
        except (ValueError, KeyError, TypeError, OSError, subprocess.SubprocessError, KeyboardInterrupt) as exc:
            print("专项中止", report["stage"], exc, file=sys.stderr)
            report.update(error=type(exc).__name__, passed=False,
                          outcome="blocked" if report["stage"] in ("preflight", "discovery") else "incomplete")
        report["finished_at"] = datetime.now(timezone.utc).isoformat()
        f.seek(0)
        json.dump(report, f, ensure_ascii=False, indent=2, sort_keys=True)
        f.write("\n")
        f.truncate()
    print("本机报告", dest.name)
    if not report["passed"]:
        for eid, row in report.get("checks", {}).items():
            for case, state in row.items():
                if state != "pass":
                    print(eid, case, state, file=sys.stderr)
        print("本轮未通过", report.get("exceptions", report["stage"]),
              "输入版本一致", report.get("unchanged"), file=sys.stderr)
        return 1
    print("本机专项通过。未签收 Linux、生产或整项 E 条款。")
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", action="store_true", help="只核实必选集合，不签收")
    parser.add_argument("--report", type=Path, help="本轮脱敏结果，默认保存在 .runtime/managed-ha")
    args = parser.parse_args()
    if args.plan:
        _, _, selected = plan(json.loads(MANIFEST.read_text()))
        for case in sorted(selected):
            print(case)
        return 0
    run = uuid.uuid4().hex
    return recorded(args.report or ROOT / ".runtime" / "managed-ha" / (run + ".json"), run)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ValueError, OSError, subprocess.SubprocessError) as exc:
        sys.exit(f"专项检查未完成：{exc}")
