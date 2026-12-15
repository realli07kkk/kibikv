"""只操作本轮独立的源、目标实例，不触碰产品已有数据。"""

import time

from migration.run_migration import (TERMINAL, check_report, create, get_job, remove_job, stop_job,
                                     wait_job, wait_terminal)
from operations.lab import command, connect, equal, info, require, wait


def prepare(lab):
    lab.setup()


def cleanup(cluster, job_id):
    if get_job(cluster, job_id)["state"] not in TERMINAL:
        stop_job(cluster, job_id)
        wait_terminal(cluster, job_id)
    remove_job(cluster, job_id)


def measured_writes(source, target, count, limit):
    # 车道会先领额度再批量刷写。以源端开始写入为起点，避免从首个可见批次漏算前段等待。
    keys = [f"allow:{i}" for i in range(count)]
    values = [f"updated-{i}" for i in range(count)]
    with connect(source) as src, connect(target) as dest:
        equal(dest.cmd("MGET", *keys), [str(i) for i in range(count)], "full sync baseline")
        start = time.monotonic()
        for key, value in zip(keys, values):
            src.send("SET", key, value)
        equal([src.read_reply() for _ in keys], ["OK"] * count, "source burst")
        submitted = time.monotonic() - start
        wait("all incremental values", lambda: dest.cmd("MGET", *keys) == values, timeout=30, interval=0.02)
        elapsed = time.monotonic() - start
    # 首次可立即取得一个令牌，其余共享同一条时间线。
    minimum = (count - 1) / limit
    require(submitted < minimum / 4, f"source too slow to test the cap: {submitted:.3f}s")
    require(elapsed >= minimum, f"{count} writes in {elapsed:.3f}s, expected at least {minimum:.3f}s")
    return elapsed


def tuning(lab, case):
    """限定 DB、前缀和命令，在目标观测共享写速率，切断 PSYNC 并核对无重复续传。"""
    source = lab.server("source", extra=["repl-diskless-sync-delay 0"])
    target = lab.server("target")
    count, limit = 60, 20
    with connect(source) as client:
        for i in range(count):
            equal(client.cmd("SET", f"allow:{i}", i), "OK", "seed")
        for key in ("outside", "allow:skip:1"):
            equal(client.cmd("SET", key, "excluded"), "OK", "prefix boundary")
        equal(client.cmd("SELECT", 1), "OK", "DB boundary")
        equal(client.cmd("SET", "allow:alt", "excluded"), "OK", "other DB")
    spec = dict(name="ops-transfer", mode="sync",
                source=dict(kind="standalone", address=source["addr"]),
                target=dict(kind="standalone", address=target["addr"]),
                filter=dict(allow_key_prefix=["allow:"], block_key_prefix=["allow:skip:"],
                            allow_db=[0], block_command=["LPUSH"]),
                source_reconnect_attempts=2, target_redis_max_qps=limit, writer_parallel=4)
    job_id = create(lab.cluster, spec)
    lab.callback(cleanup, lab.cluster, job_id)

    def caught_up(job):
        return job["state"] == "running" and (job.get("stats") or {}).get("consistent") is True

    running = wait_job(lab.cluster, job_id, timeout=60, until=caught_up)
    with connect(target) as dest:
        equal(dest.cmd("DBSIZE"), count, "filtered snapshot")
        equal(dest.cmd("EXISTS", "outside", "allow:skip:1"), 0, "prefix filters")
        equal(dest.cmd("SELECT", 1), "OK", "other DB")
        equal(dest.cmd("DBSIZE"), 0, "DB excluded")
    elapsed = measured_writes(source, target, count, limit)
    with connect(source) as client:
        equal(client.cmd("LPUSH", "allow:blocked", "ignored"), 1, "excluded command")
        equal(client.cmd("SET", "allow:skip:live", "ignored"), "OK", "excluded prefix")
        equal(client.cmd("INCR", "allow:counter"), 1, "increment before disconnect")
    wait("incremental barrier", lambda: command(target, "GET", "allow:counter") == "1")
    equal(command(target, "EXISTS", "allow:blocked", "allow:skip:live"), 0, "incremental filters")
    # 让源、目标再次逐键相等。此后仅中断独立源上唯一的 worker 复制连接。
    equal(command(source, "SET", "allow:blocked", "included"), "OK", "allowed replacement")
    wait("replacement applied", lambda: command(target, "GET", "allow:blocked") == "included")
    before = info(source, "stats")
    equal(command(source, "CLIENT", "KILL", "TYPE", "replica"), 1, "single worker disconnect")
    for value in range(2, 7):
        equal(command(source, "INCR", "allow:counter"), value, "increment during reconnect")
    job = wait_job(lab.cluster, job_id, timeout=60,
                   until=lambda j: caught_up(j) and j["stats"].get("reconnects") == 1
                   and not j["stats"].get("recovering"))
    equal(job["pid"], running["pid"], "same worker")
    require(1 <= job["stats"]["reconnect_attempts"] <= 2, "reconnect budget")
    after = info(source, "stats")
    equal(int(after["sync_partial_ok"]), int(before["sync_partial_ok"]) + 1, "PSYNC CONTINUE")
    equal(after["sync_full"], before["sync_full"], "no full resync")
    equal(command(target, "GET", "allow:counter"), "6", "exactly once increments")
    stop_job(lab.cluster, job_id)
    final = wait_terminal(lab.cluster, job_id)
    equal((final["state"], final["exit_code"]), ("stopped", 0), "drained")
    checks = check_report(lab.cluster, job_id, count + 2, "sync")
    case.set(limit=limit, lanes=4, writes=count, elapsed=round(elapsed, 3),
             partial_sync=1, equal_keys=checks["equal"])


CASES = (("ops-migration-tuning", tuning),)
