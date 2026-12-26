"""本仓库支持快照与当前检出的离线互读、混合运行和归档恢复回归。"""

import copy
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

if __package__:
    from .managed_ha import ROOT, Events, binaries
else:
    from managed_ha import ROOT, Events, binaries

SOURCE = "0f3636507a6b1b3737bb3674dffb739651a4cd9d"
FIXTURE = Path(__file__).with_name("compat") / "testdata" / (SOURCE[:8] + ".json")
DIRECTIONS = ["previous/current", "current/previous", "current/previous/current", "current/current"]
OBJECTS = {"plan", "directory", "group", "slot", "pending", "done", "move", "route", "admission"}
MISSING = object()


def fields(pairs):
    result = {}
    for name, value in pairs:
        if name in result:
            raise ValueError(f"重复字段 {name}")
        result[name] = value
    return result


def fixture(path=FIXTURE):
    item = json.loads(path.read_bytes(), object_pairs_hook=fields)
    if (item.get("producer") != SOURCE or item.get("format") != "managed-lease-1"
            or item.get("directions") != DIRECTIONS or set(item.get("data", {})) != OBJECTS
            or not item.get("route_digest")):
        raise ValueError("历史生产者、格式或样本不完整")
    return item


def compare(before, after, direction, path="$"):
    """只忽略对象字段顺序。不经浮点数做版本比较，失败只输出差异位置和类型。"""
    if type(before) is type(after):
        if isinstance(before, dict):
            for name in sorted(before.keys() | after.keys()):
                compare(before.get(name, MISSING), after.get(name, MISSING), direction, f"{path}.{name}")
            return
        if isinstance(before, list):
            for i in range(max(len(before), len(after))):
                compare(before[i] if i < len(before) else MISSING, after[i] if i < len(after) else MISSING,
                        direction, f"{path}[{i}]")
            return
        if before == after:
            return

    def kind(value):
        return "missing" if value is MISSING else type(value).__name__

    raise ValueError(f"{direction} {path} 内容变化 ({kind(before)} -> {kind(after)})")


def capture(cmd, cwd, data=None):
    return subprocess.check_output(cmd, cwd=cwd, input=data, timeout=180)


def archive(dest):
    dest.mkdir()
    # 只归档固定 Git 对象，临时目录没有 Git 元数据。产品源码保持原样。
    parts = ["go.mod", "go.sum", "pkg", "cmd", "internal", "third_party/rdb", "config"]
    with subprocess.Popen(["git", "archive", "--format=tar", SOURCE, *parts],
                          cwd=ROOT, stdout=subprocess.PIPE) as proc:
        subprocess.run(["tar", "-xf", "-", "-C", dest], stdin=proc.stdout, check=True)
        if proc.wait():
            raise ValueError("无法读取兼容来源提交")
    for name in ("engine_restore_test.go", "archive_compat_test.go"):
        shutil.copyfile(ROOT / "pkg/topom" / name, dest / "pkg/topom" / name)


def build(src, dest):
    dest.mkdir()
    capture(["go", "build", "-mod=readonly", "-o", str(dest) + os.sep,
             "./cmd/core", "./cmd/proxy", "./cmd/admin", "./cmd/console"], src)
    # 使用同一合成输入和待测提交自己的编解码器。
    codec = ROOT / "scripts/validation/compat/codec.go"
    if src != ROOT:
        codec = shutil.copyfile(codec, src / "codec.go")
    capture(["go", "build", "-mod=readonly", "-o", dest / "codec", codec], src)


def go_cases(src, package, names, **env):
    pattern = "^(" + "|".join(sorted({k.split("/")[0] for k in names})) + ")$"
    args = ["go", "test", "-json", "-mod=readonly", "-count=1", "-tags", "compatibility",
            "-run", pattern, "./" + package]
    result = subprocess.run(args, env={**os.environ, **env}, cwd=src, stdout=subprocess.PIPE,
                            text=True, timeout=180)
    events = Events()
    for line in result.stdout.splitlines():
        events.go_event(json.loads(line))
    want = [package] + [package + ":" + name for name in names]
    bad = [k for k in set(want) | events.states.keys() if events.result(k) != "pass"]
    if result.returncode or bad:
        raise ValueError(f"{package} 未通过或未执行 {sorted(bad)}")
    print(f"  {'current' if src == ROOT else 'previous'} {package} {', '.join(names)}", flush=True)


def guarded_rewrite(original, rewrite, publish):
    """旧写端看到的是副本。只允许改变排空号，先核对输出再交付给下一读端。"""
    expected = json.loads(original, object_pairs_hook=fields)
    proposal = rewrite(copy.deepcopy(expected))
    expected["plan"]["drain_id"] = "00000000-0000-4000-8000-000000000005"
    compare(expected, proposal, "current/previous/current")
    publish(proposal)


def samples(item):
    extra = json.loads(FIXTURE.with_name(SOURCE[:8] + "-restrictions.json").read_bytes(), object_pairs_hook=fields)
    if extra["producer"] != SOURCE or extra["format"] != item["format"]:
        raise ValueError("额外控制计划缺少来源")
    plan = extra["plan"]
    if not plan["work"]["notifications"] or not plan["work"]["archive"] or plan["failover"]["failover_mode"] != "observe":
        raise ValueError("缺少任务、通知或巡检限制")
    return {"produce": item["data"], "restrictions": item["data"] | {"plan": plan}}


def formats(previous, current, item):
    def codec(folder, mode, obj=None):
        payload = json.dumps(obj, separators=(",", ":")).encode() if obj is not None else None
        return json.loads(capture([folder / "codec", mode], folder, payload), object_pairs_hook=fields)

    for folder in (previous, current):
        compare(item["route_digest"], capture([folder / "codec", "digest"], folder).decode().strip(),
                folder.name, "$.route_digest")
    for direction in DIRECTIONS:
        src, *dest = direction.split("/")
        for sample, data in samples(item).items():
            for folder in (previous, current):
                compare(data, codec(folder, sample), folder.name)
            actual = data if src == "previous" else codec(current, sample)
            expected = copy.deepcopy(data)
            for i, target in enumerate(dest):
                folder = previous if target == "previous" else current
                if i == 0 and len(dest) > 1:
                    writes = []
                    guarded_rewrite(json.dumps(actual).encode(), lambda v: codec(folder, "rewrite", v), writes.append)
                    actual, = writes
                    expected["plan"]["drain_id"] = "00000000-0000-4000-8000-000000000005"
                else:
                    actual = codec(folder, "read", actual)
                compare(expected, actual, direction)
        # 每个方向都要拒绝未知协议和缺失身份，不能将其重新编码成可写计划。
        for change in ({"protocol": 99}, {"cluster_id": ""}):
            bad = copy.deepcopy(data)
            bad["plan"].update(change)
            for target in dest:
                folder = previous if target == "previous" else current
                r = subprocess.run([folder / "codec", "read"], cwd=folder, input=json.dumps(bad).encode(),
                                   capture_output=True, timeout=10)
                if r.returncode != 1 or r.stdout:
                    raise ValueError(f"{direction} {target} 非法计划未按预期拒绝")
        print(f"  {direction} JSON {len(data)} 类对象和拒绝样本通过", flush=True)
    # 旧写端会抹掉未知限制。验证器必须在这类组合进入滚动演练前识别丢失。
    future = copy.deepcopy(data)
    future["plan"]["future_restriction"] = {"allow": False}
    original = json.dumps(future).encode()
    writes = []
    try:
        guarded_rewrite(original, lambda v: codec(previous, "rewrite", v), writes.append)
    except ValueError as err:
        if "$.plan.future_restriction" not in str(err):
            raise
    else:
        raise ValueError("旧写端能力已变化，需重新审定组合")
    if writes or json.dumps(future).encode() != original:
        raise ValueError("拒绝的组合覆盖原始数据")
    print("  已拒绝不能保留未知限制的写端组合，原始字节未变，发布次数 0。", flush=True)
    for name in ("proxy", "core"):
        old = capture([previous / name, "--default-config"], previous)
        if not old.strip() or old != capture([current / name, "--default-config"], current):
            raise ValueError(f"{name} 默认配置变化，需评审")


def main():
    item = fixture()
    binaries()
    with tempfile.TemporaryDirectory(prefix="kibikv-compat-") as directory:
        temp = Path(directory).resolve()
        src, previous, current = temp / "source", temp / "previous", temp / "current"
        archive(src)
        build(src, previous)
        build(ROOT, current)
        formats(previous, current, item)
        for root in (src, ROOT):
            go_cases(root, "internal/compat", ["TestClusterConfigAliases", "TestProductAndConfigCompatibility"])
            go_cases(root, "cmd/console", ["TestConsoleCoreListCompatibility",
                                           "TestConsoleStaticLoaderRejectsMalformedList"])
        go_cases(ROOT, "pkg/models/etcd", ["TestSharedPlanCannotEraseRestrictions"])
        go_cases(ROOT, "cmd/core", ["TestCompatibilityRollingBinaries"],
                 KIBIKV_COMPAT_OLD=str(previous), KIBIKV_COMPAT_CURRENT=str(current),
                 KIBIKV_COMPAT_OLD_ASSETS=str(src / "cmd/console/assets"))
        cases = ["TestHistoricalArchiveExchange" + suffix for suffix in ("", "/ordinary", "/coordinated")]
        for origin in (src, ROOT):
            path = temp / ("old-archive" if origin == src else "new-archive")
            path.mkdir(mode=0o700)
            go_cases(origin, "pkg/topom", cases, KIBIKV_COMPAT_ARCHIVES=str(path), KIBIKV_COMPAT_MODE="write")
            for target in ([ROOT] if origin == src else [src, ROOT]):
                go_cases(target, "pkg/topom", cases, KIBIKV_COMPAT_ARCHIVES=str(path), KIBIKV_COMPAT_MODE="read")
    compare(item, fixture(), "fixture")
    print(f"{SOURCE[:8]} 与当前检出兼容回归通过。仅限本机测试组合。")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.SubprocessError) as err:
        sys.exit(str(err))
