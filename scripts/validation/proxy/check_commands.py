"""用 INFO commandstats 或逐行命令名在本地预检路由。只读文件，无需连接实例。"""

import argparse
import csv
import json
import re
import sys
from collections import Counter
from pathlib import Path


def inventory():
    path = Path(__file__).resolve().parents[3] / "pkg/proxy/testdata/valkey_commands.tsv"
    with path.open(encoding="utf-8") as stream:
        return {row["command"]: row["route"] for row in csv.DictReader(stream, delimiter="\t")}


def check(lines, matrix):
    counts = Counter()
    for n, line in enumerate(lines, 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        row = re.fullmatch(r"cmdstat_([A-Za-z0-9_.|-]+):calls=(\d+)(?:,.*)?", line)
        if row:
            counts[row[1].upper()] += int(row[2])
        elif re.fullmatch(r"[A-Za-z0-9_.|-]+", line):
            counts[line.upper()] += 1
        else:
            raise ValueError(f"第 {n} 行不符合 INFO commandstats 或单个命令名格式")
    if not counts:
        raise ValueError("缺少待检查的命令")
    result = []
    for name, calls in counts.most_common():
        route = matrix.get(name.partition("|")[0], "unknown")
        verdict = "review"
        if route in ("unknown", "denied"):
            verdict = "blocked"
        elif route == "key":
            verdict = "routed"
        result.append(dict(command=name, calls=calls, route=route, verdict=verdict))
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("file", type=argparse.FileType("r", encoding="utf-8"), help="文件路径，- 代表标准输入")
    parser.add_argument("--strict", action="store_true", help="需要人工确认参数的命令也令检查失败")
    args = parser.parse_args()
    try:
        rows = check(args.file, inventory())
    except ValueError as err:
        parser.error(str(err))
    print(json.dumps(rows, ensure_ascii=False, indent=2))
    failed = {"blocked", "review"} if args.strict else {"blocked"}
    return int(any(r["verdict"] in failed for r in rows))


if __name__ == "__main__":
    sys.exit(main())
