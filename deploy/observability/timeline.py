#!/usr/bin/env python3
"""从已有只读探测样本和独立核对记录计算恢复时间。不会连接集群或注入故障。"""

import argparse
from collections import Counter
import json
from pathlib import Path

from rules import inventory, unique

FAULTS = ("primary", "replica", "proxy", "core", "dashboard", "etcd", "sentinel", "partition", "storage")
OUTCOMES = ("ok", "timeout", "error", "missing", "mismatch", "unknown")
EVENTS = ("detected_ms", "primary_ms", "routes_ms", "business_ms")
EVIDENCE = set(EVENTS) | {"verified_through_ms", "unknown_writes", "lost_acknowledged"}


def integer(x, minimum=0):
    if type(x) is not int or not minimum <= x <= 2**53 - 1:
        raise ValueError("invalid number")
    return x


def records(path):
    # 一行一轮，逐行解析；禁止重复键和无界输入。
    with Path(path).open("rb") as f:
        count = 0
        while raw := f.readline(1048577):
            count += 1
            if count > 100000 or len(raw) > 1048576:
                raise ValueError("size")
            yield json.loads(raw, object_pairs_hook=unique)


def assess(layout, rounds, fault, at, stable, gap, evidence, rto=None, rpo=None):
    product, entries, groups, *_ = layout
    expected = {(entry, gid) for entry in entries for gid in groups}
    integer(at, 1)
    integer(stable, 1)
    integer(gap, 1)
    if fault not in FAULTS or not isinstance(evidence, dict) or evidence.keys() - EVIDENCE:
        raise ValueError("unrecognized input")
    for key, val in evidence.items():
        integer(val, at if key in EVENTS else 0)
    if "verified_through_ms" in evidence and not 0 < evidence["verified_through_ms"] <= at:
        raise ValueError("invalid watermark")
    if rto is not None:
        integer(rto)
    if rpo is not None:
        integer(rpo)
    counters = Counter(dict.fromkeys(OUTCOMES, 0))
    previous, baseline, start, confirmed, first_problem, first_read = 0, False, None, None, None, None
    interrupted, post, largest = False, 0, 0
    for row in rounds:
        if row["product"] != product or not isinstance(row["samples"], list):
            raise ValueError("product or format")
        seen, statuses = set(), []
        first, last = None, 0
        for sample in row["samples"]:
            pair = (sample["entry"], integer(sample["group"], 1))
            if pair not in expected or pair in seen or sample["status"] not in OUTCOMES:
                raise ValueError("coverage")
            seen.add(pair)
            begin = integer(sample["started_ms"], 1)
            end = integer(sample["finished_ms"], begin)
            integer(sample["duration_us"])
            first = begin if first is None else min(first, begin)
            last = max(last, end)
            statuses.append(sample["status"])
        if seen != expected or first < previous or last <= previous:
            raise ValueError("missing, duplicate, or unordered samples")
        good = all(x == "ok" for x in statuses)
        if last < at:
            baseline = good and at - last <= gap
            previous = last
            continue
        post += 1
        span = last - previous if previous else last - at
        largest = max(largest, span)
        previous = last
        counters.update(statuses)
        if span > gap or "unknown" in statuses:
            interrupted = True
            start = confirmed = None
        if not good:
            first_problem = first_problem or last
            start = confirmed = None
        elif first >= at:
            # 跨故障时刻发起的旧连接不能作为首次恢复证据。后续失败清除之前的稳定窗口。
            first_read = first_read or last
            start = start or last
            if last - start >= stable and confirmed is None:
                confirmed = last
    if post == 0:
        raise ValueError("no post-fault round")

    issues = []
    if not baseline:
        issues.append("missing_baseline")
    if interrupted:
        issues.append("incomplete_sampling")
    if not confirmed:
        issues.append("unstable")
    if not evidence.get("business_ms"):
        issues.append("business_unconfirmed")
    elif start and evidence["business_ms"] < start:
        issues.append("business_before_last_recovery")
    elif evidence["business_ms"] > previous:
        issues.append("business_outside_samples")
    recovery = None if issues else max(start, evidence["business_ms"]) - at
    loss = None
    if evidence.get("verified_through_ms") and evidence.get("unknown_writes") == 0 and "lost_acknowledged" in evidence:
        loss = at - evidence["verified_through_ms"]
        if loss == 0 and evidence["lost_acknowledged"] > 0:
            raise ValueError("ack loss contradicts watermark")
    else:
        issues.append("unconfirmed_write_history")

    def budget(actual, bound):
        if actual is None:
            return "unknown"
        if bound is None:
            return "unbudgeted"
        return "within" if actual <= bound else "exceeded"

    return {"fault": fault, "at_ms": at, "entries": len(entries), "groups": len(groups),
            "baseline_ok": baseline, "post_rounds": post, "outcomes": dict(counters),
            "max_gap_ms": largest, "allowed_gap_ms": gap, "required_stability_ms": stable,
            "first_problem_ms": first_problem, "first_full_read_ms": first_read,
            "stable_from_ms": start if confirmed else None, "confirmed_ms": confirmed,
            "last_observation_ms": previous, "independent_evidence": evidence, "gaps": issues,
            "rto_ms": recovery, "rpo_ms": loss, "rto_budget_ms": rto, "rpo_budget_ms": rpo,
            "rto_result": budget(recovery, rto), "rpo_result": budget(loss, rpo)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("inventory", help="--probe=keys 输出")
    parser.add_argument("samples", help="每行一个 --probe=sample 结果")
    parser.add_argument("--fault", choices=FAULTS, required=True)
    parser.add_argument("--at-ms", type=int, required=True, help="故障开始的 Unix 毫秒")
    parser.add_argument("--stable-ms", type=int, required=True, help="所有入口连续成功的最短观察窗口")
    parser.add_argument("--max-gap-ms", type=int, required=True, help="允许相邻两轮完成时间的最大差")
    parser.add_argument("--evidence", help="仅一行 JSON，独立确认的时间点及对账数字")
    parser.add_argument("--rto-ms", type=int, help="业务恢复预算")
    parser.add_argument("--rpo-ms", type=int, help="可接受的最大恢复点落后量")
    args = parser.parse_args()
    try:
        evidence = {}
        if args.evidence:
            with Path(args.evidence).open("rb") as f:
                raw = f.read(4097)
            if len(raw) > 4096:
                raise ValueError("size")
            evidence = json.loads(raw, object_pairs_hook=unique)
        report = assess(inventory(args.inventory), records(args.samples), args.fault, args.at_ms,
                        args.stable_ms, args.max_gap_ms, evidence, args.rto_ms, args.rpo_ms)
    except (AttributeError, KeyError, TypeError, ValueError, OSError, OverflowError, RecursionError):
        parser.error("核对集群、探测轮次是否完整、先后次序、时间单位和对账记录")
    print(json.dumps(report, indent=2, ensure_ascii=False))
