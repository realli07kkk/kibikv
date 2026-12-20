#!/usr/bin/env python3
"""Mac 单次功能对照。只运行下表中的业务用例，不启动负载工具或循环采样。"""

import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[2]
BASE = "f78b296d436257dad825879951e17a7cd412625a"
# 包、夹具文件、Go 测试、期望的输出行。顺序固定，每种输入在两端各走一次。
CASES = (
    ("topom", "proxy_order", "TestOrderFlowValkey", ("order/shared", "order/wait", "order/tracking")),
    ("topom", "shipment", "TestShipmentValkey", ("shipment/shared", "shipment/wait", "shipment/tracking")),
    ("topom", "scan", "TestOrderScanValkey", ("order_scan",)),
    ("topom", "lcs", "TestRevisionDiffValkey", ("lcs/text", "lcs/length", "lcs/index")),
    ("topom", "transaction", "TestMigrationTransactionValkey", ("transaction/default", "transaction/unlimited")),
    ("topom", "route", "TestRouteTableForProxy", ("route",)),
    ("topom", "rdb", "TestInventoryRDBReport", ("inventory",)),
    ("balance", "plan", "TestExpansionPlan", ("expansion/weighted", "expansion/qps")),
    ("models/etcd", "refill", "TestIntegrationSlotRefill", ("refill/1", "refill/4")),
    ("proxy", "multikey", "TestAggregateGroupRequestCount", ("aggregate/MSET", "aggregate/MGET", "aggregate/EXISTS", "aggregate/DEL")),
    ("proxy/redis", "array", "TestMultiBulkFrameAllocation", ("decode",)),
    ("topom", "transport", "TestSharedTransportValkey", ("transport",)),
    ("proxy", "shared", "TestSharedShipmentWork", ("shared_work/MSET", "shared_work/MGET", "shared_work/DEL")),
)

# 固定计时边界与必填计数，工作量指标不作为耗时加总。
FIELDS = {
    "order": ("elapsed_ns",),
    "shipment": ("elapsed_ns", "create_ns", "read_ns", "delete_ns"),
    "order_scan": ("elapsed_ns", "pages", "slot_scans"),
    "lcs": ("elapsed_ns", "bytes"),
    "transaction": ("elapsed_ns", "commands"),
    "route": ("elapsed_ns", "slots", "allocations"),
    "inventory": ("elapsed_ns", "rows", "allocations", "digest"),
    "expansion": ("elapsed_ns", "digest"),
    "refill": ("elapsed_ns", "records", "payload"),
    "aggregate": ("keys", "subrequests"),
    "decode": ("keys", "allocations"),
    "transport": ("keys", "direct_single_ns", "shared_single_ns", "direct_shipment_ns", "shared_shipment_ns"),
    "shared_work": ("keys", "commands", "subrequests"),
    "pair": ("base_ns", "current_ns"),
}
TEXT_FIELDS = {"digest": r"[0-9a-f]{64}", "bytes": r"\d+,\d+"}


def run(args, cwd=ROOT, env=None):
    result = subprocess.run(args, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env)
    if result.returncode:
        raise RuntimeError(result.stdout[-4000:])
    return result.stdout.strip()


def binary(variable, version):
    path = Path(os.environ.get(variable, "")).resolve()
    if not path.is_file() or not os.access(path, os.X_OK):
        raise RuntimeError(f"请用 {variable} 指定本机服务端可执行文件")
    if not re.search(version, run([path, "--version"])):
        raise RuntimeError(f"{variable} 版本不匹配")
    os.environ[variable] = str(path)
    return hashlib.sha256(path.read_bytes()).hexdigest()


def source_digest():
    # 包含尚未提交的源码和夹具。构建及执行期间若源码变化，不混用两次结果。
    digest = hashlib.sha256()
    paths = [ROOT / "go.mod", ROOT / "go.sum", ROOT / "pkg/proxy/testdata/valkey_commands.tsv", Path(__file__).resolve()]
    for folder in ("pkg", "internal", "cmd"):
        paths.extend((ROOT / folder).rglob("*.go"))
    for path in sorted(paths):
        digest.update(path.relative_to(ROOT).as_posix().encode() + b"\0")
        digest.update(hashlib.sha256(path.read_bytes()).digest())
    return digest.hexdigest()


def compile_tests(folder):
    base = folder / "base"
    base.mkdir()
    with tempfile.TemporaryFile() as archive:
        subprocess.run(["git", "archive", BASE, "go.mod", "go.sum", "pkg", "internal", "cmd", "config",
                        "third_party"], cwd=ROOT, check=True, stdout=archive)
        archive.seek(0)
        subprocess.run(["tar", "-xf", "-", "-C", base], stdin=archive, check=True)
    for package, fixture, _, _ in CASES:
        path = Path("pkg", package, fixture + "_flow_test.go")
        if (base / path).exists():
            raise RuntimeError(f"基线已有同名文件 {path}")
        shutil.copyfile(ROOT / path, base / path)

    tests = {}
    for package in dict.fromkeys(c[0] for c in CASES):
        for side, cwd in (("base", base), ("current", ROOT)):
            exe = folder / (side + "-" + package.replace("/", "-") + ".test")
            run(["go", "test", "-mod=readonly", "-buildvcs=false", "-c", "-o", exe, "./pkg/" + package], cwd)
            tests[side, package] = (exe, cwd / "pkg" / package)
    return tests


def read_case(exe, cwd, name, expected, baseline, env=None):
    args = [exe, "-test.v", "-test.timeout=60s", "-test.run=^" + name + "$"]
    if baseline:
        # 旧实现不满足新增的工作量上限。所有数据、协议和顺序断言仍在两端执行。
        args.append("-test.skip=^" + name + "$/^candidateCost")
    output = run(args, cwd, env=env)
    if "--- SKIP:" in output or f"--- PASS: {name} " not in output:
        raise RuntimeError(f"{name} 未完整运行\n{output[-2000:]}")
    rows = {}
    for line in output.splitlines():
        match = re.search(r"_flow_test.go:\d+: (\w+) (.*)", line)
        if not match:
            continue
        fields = {}
        for field in match[2].split():
            label, sep, value = field.partition("=")
            if not sep or not value or label in fields:
                raise RuntimeError(f"{name} 输出字段不合法 {field}")
            fields[label] = value
        key = match[1]
        for field in ("mode", "dirty", "cmd"):
            if field in fields:
                key += "/" + fields.pop(field)
        if key in rows or key not in expected:
            raise RuntimeError(f"{name} 重复或未知的结果行 {key}")
        if set(fields) != set(FIELDS[match[1]]):
            raise RuntimeError(f"{key} 输出字段不完整或包含额外字段")
        row = rows[key] = {}
        for k, v in fields.items():
            if k in TEXT_FIELDS and re.fullmatch(TEXT_FIELDS[k], v):
                row[k] = v
            elif k not in TEXT_FIELDS and v.isdecimal():
                row[k] = int(v)
            else:
                raise RuntimeError(f"{key} 输出数值不合法 {k}={v}")
        if match[1] == "shipment" and sum(row[k] for k in ("create_ns", "read_ns", "delete_ns")) != row["elapsed_ns"]:
            raise RuntimeError(f"{key} 分段耗时不一致")
    if set(rows) != set(expected):
        raise RuntimeError(f"{name} 缺失或多出结果行 {set(rows) ^ set(expected)}")
    return rows


def compare(tests):
    rows = {}
    for index, (package, _, name, expected) in enumerate(CASES):
        # 相邻执行同一输入，交替先后，避免总是由同一端先启动。
        pair = {}
        for side in (("base", "current") if index % 2 == 0 else ("current", "base")):
            pair[side] = read_case(*tests[side, package], name, expected, side == "base")
        for key in expected:
            if key in rows:
                raise RuntimeError(f"用例重复计入 {key}")
            a, b = pair["base"][key], pair["current"][key]
            for field in ("digest", "commands", "rows", "slots", "keys", "bytes"):
                if a.get(field) != b.get(field):
                    raise RuntimeError(f"{key} 的 {field} 不一致")
            row = rows[key] = {"base": a, "current": b}
            if "elapsed_ns" not in FIELDS[key.split("/")[0]]:
                continue
            if a.get("elapsed_ns", 0) <= 0 or b.get("elapsed_ns", 0) <= 0:
                raise RuntimeError(f"{key} 缺少计时")
            row["ratio"] = round(a["elapsed_ns"] / b["elapsed_ns"], 3)
        print(f"{name} 已核对", file=sys.stderr, flush=True)
    return rows


def paired_shared(tests):
    # 同一客户端发出相同字节，两份代理各有独立进程，复用同一对临时后端。
    # 独立于 17 项功能总数，不补差、不抵扣，也不参与挑选快照。
    keys = ("pair/ordinary", "pair/shipment", "pair/untagged")
    env = dict(os.environ, KIBIKV_MAC_FUNCTIONAL_PAIR="1")
    env.pop("KIBIKV_MAC_PAIR_PEERS", None)
    pairs = read_case(*tests["current", "topom"], "TestMacSharedPair", keys, False, env)
    for k, pair in pairs.items():
        if min(pair.values()) <= 0:
            raise RuntimeError(f"{k} 缺少有效配对计时")
        pair["ratio"] = round(pair["base_ns"] / pair["current_ns"], 3)
    return pairs


def timed_cases(rows):
    # 固定标签扫描只核对结果和工作量。它的耗时保留在 rows，不得参与任何合计。
    return [key for key in rows if key != "order_scan" and "elapsed_ns" in FIELDS[key.split("/")[0]]]


def summarize(rows):
    timed = timed_cases(rows)
    groups = {
        "all": timed,
        "shared": [key for key in timed if key.endswith("/shared")],
        "client": [key for key in timed if key.split("/")[0] in ("order", "shipment", "lcs")],
    }
    result = {}
    for label, keys in groups.items():
        a, b = (sum(rows[key][side]["elapsed_ns"] for key in keys) for side in ("base", "current"))
        result[label] = {"cases": len(keys), "base_ns": a, "current_ns": b, "ratio": round(a / b, 3),
                         "at_least_10x": a >= 10 * b}
    return result


def acceptance(rows, summary):
    # 每道门槛独立计算。主路径和已知回退不能靠其他操作的收益抵销。
    gates = {
        "overall_10x": summary["all"]["at_least_10x"],
        "shared_10x": summary["shared"]["at_least_10x"],
        "shipment_no_regression": rows["shipment/shared"]["current"]["elapsed_ns"] <= rows["shipment/shared"]["base"]["elapsed_ns"],
        "route_no_regression": rows["route"]["current"]["elapsed_ns"] <= rows["route"]["base"]["elapsed_ns"],
    }
    times = {k: (rows[k]["base"]["elapsed_ns"], rows[k]["current"]["elapsed_ns"]) for k in timed_cases(rows)}
    return {"passed": all(gates.values()), "gates": gates,
            "slower": [k for k, (a, b) in times.items() if b > a],
            "faster_count": sum(b < a for a, b in times.values()),
            "at_least_10x_count": sum(a >= 10 * b for a, b in times.values())}


def main():
    if sys.platform != "darwin":
        raise RuntimeError("此检查仅用于 Mac 本机")
    os.environ.update(GOWORK="off", GOFLAGS="", GOOS="darwin", GOARCH=run(["go", "env", "GOHOSTARCH"]))
    info = {"base": BASE, "head": run(["git", "rev-parse", "HEAD"]), "go": run(["go", "version"]),
            "macos": platform.mac_ver()[0], "source_sha256": source_digest(),
            "valkey_sha256": binary("KIBIKV_TEST_KIBIKV_SERVER", r"Valkey server v=9\.2\.2\b"),
            "etcd_sha256": binary("KIBIKV_ETCD_SERVER_BINARY", r"etcd Version: 3\.7\.\d+\b")}
    with tempfile.TemporaryDirectory(prefix="kibikv-functional-") as directory:
        tests = compile_tests(Path(directory))
        rows = compare(tests)
        paired = paired_shared(tests)
    if source_digest() != info["source_sha256"]:
        raise RuntimeError("对照期间源码发生变化，请重新执行")
    summary = summarize(rows)
    print(json.dumps({"environment": info, "summary": summary, "acceptance": acceptance(rows, summary),
                      "paired_shared": paired, "rows": rows}, indent=2))


if __name__ == "__main__":
    main()
