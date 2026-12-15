#!/usr/bin/env python3
"""End-to-end kibikv-ha checks on a validation cluster (etcd 3.7 line).

kibikv-ha checks the dashboard's health view and requests a guarded promotion
after probing a suspected failure. This script starts ``bin/kibikv-ha``, kills
the master of group 1 and probes client traffic through the proxy. The promoted
replica must serve traffic while the failed master stays registered and excluded
from replica reads. The script then restores the old master as a replica and
records the full group in cluster.json for subsequent runs and teardown.

    python3 scripts/validation/ha/run_ha.py --cluster <cluster.json>

No module internals are fault-injected: the failure signal is a real master
process that stops existing, which is what kibikv-ha is meant to survive.

The restore is an operator action on a disposable cluster with kibikv-ha stopped.
"""

import argparse
import json
import os
import re
import signal
import subprocess
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib

SCRIPT = "scripts/validation/ha/run_ha.py"
FEATURE = "codis-ha"
SCOPE = (
    "kibikv-ha whole-process behaviour on one validation cluster: dashboard "
    "discovery, master promotion after a SIGKILLed master, client recovery "
    "through the proxy, retention of the dead master in the topology and the "
    "operator-side restore of that server as a replica; coordinator fault "
    "injection, kibikv-ha unit behaviour and the dashboard proxy/server repair "
    "paths are covered elsewhere"
)
TARGET_GID = 1
INTERVAL = 1
HA_MARKERS = ("topom =", "set dashboard")
HA_START_TIMEOUT = 30
PROMOTE_TIMEOUT = 180
RESTORE_TIMEOUT = 90
LINK_TIMEOUT = 60
POLL_INTERVAL = 0.5
PROBE_KEYS = 64


# ---------------------------------------------------------------------------
# helpers
# ---------------------------------------------------------------------------


def stats_for(stats, addr):
    """Return the Redis INFO excerpt the dashboard cached for ``addr``."""
    info = ((stats.get("group") or {}).get("stats") or {}).get(addr) or {}
    return info.get("stats") or {}


def group_model(stats, gid):
    for group in (stats.get("group") or {}).get("models") or []:
        if group.get("id") == gid:
            return group
    return None


def group_servers(stats, gid):
    """Server order of group ``gid`` (index 0 is the master)."""
    group = group_model(stats, gid)
    if not group:
        return []
    return [server["server"] for server in group.get("servers") or []]


def cluster_group(cluster, gid):
    for group in cluster.get("groups") or []:
        if group.get("gid") == gid:
            return group
    raise vlib.ValidationError("group {} not found in cluster.json".format(gid))


def cluster_server(cluster, addr):
    for group in cluster.get("groups") or []:
        for server in group.get("servers") or []:
            if server.get("addr") == addr:
                return server
    raise vlib.ValidationError("{} not found in cluster.json".format(addr))


def ps_command(pid):
    try:
        result = subprocess.run(
            ["ps", "-ww", "-o", "command=", "-p", str(pid)],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=10,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if result.returncode != 0:
        return None
    return result.stdout.decode("utf-8", "replace").strip() or None


def command_matches_server(command, server):
    """kibikv-server rewrites its process title to ``kibikv-server <addr>``."""
    if not command:
        return False
    return vlib.matches_start(command, vlib.server_guards(server))


def live_pid(server):
    """Pid of the running kibikv-server for ``server``, guarded by its conf/addr."""
    candidates = []
    if server.get("pidfile"):
        pidfile_pid = vlib.read_pidfile(server["pidfile"])
        if pidfile_pid:
            candidates.append(pidfile_pid)
    if server.get("pid"):
        try:
            candidates.append(int(server["pid"]))
        except (TypeError, ValueError):
            pass
    for pid in candidates:
        # A promoted/restarted server writes its new pid to the pidfile; the
        # conf/addr check rules out a pid that a different process now owns.
        if 1 < pid < 2**31 and command_matches_server(ps_command(pid), server):
            return pid
    return None


def process_table():
    """Return ``[(pid, command)]`` for every process we are allowed to look at."""
    try:
        result = subprocess.run(
            ["ps", "-axww", "-o", "pid=,command="],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=20,
        )
    except (OSError, subprocess.SubprocessError) as err:
        raise vlib.ValidationError("cannot check for existing HA processes: {}".format(err)) from err
    if result.returncode != 0 or not result.stdout.strip():
        raise vlib.ValidationError("ps did not return the process table")
    rows = []
    for line in result.stdout.decode("utf-8", "replace").splitlines():
        line = line.strip()
        pid, _, command = line.partition(" ")
        try:
            rows.append((int(pid), command.strip()))
        except ValueError:
            continue
    return rows


def ha_pids(dashboard_addr):
    """kibikv-ha processes that point at *this* cluster's dashboard."""
    matches = []
    for pid, command in process_table():
        args = command.split()
        if not args or Path(args[0]).name not in ("kibikv-ha", "codis-ha"):
            continue
        for index, arg in enumerate(args[1:], start=1):
            name, sep, value = arg.partition("=")
            if name not in ("--dashboard", "-dashboard"):
                continue
            if not sep and index + 1 < len(args):
                value = args[index + 1]
            if value == dashboard_addr:
                matches.append(pid)
                break
    return matches


def file_size(path):
    try:
        return Path(path).stat().st_size
    except OSError:
        return 0


def read_from(path, offset=0):
    try:
        with Path(path).open("rb") as handle:
            handle.seek(offset)
            return handle.read().decode("utf-8", "replace")
    except OSError:
        return ""


def redis_info(addr, section="replication"):
    host, port = vlib.split_addr(addr)
    with vlib.Resp(host, port, timeout=5) as client:
        text = client.cmd("INFO", section)
    fields = {}
    for line in str(text or "").splitlines():
        if line.startswith("#") or ":" not in line:
            continue
        key, value = line.split(":", 1)
        fields[key.strip()] = value.strip()
    return fields


def wait_link_up(addr, master_addr, timeout=LINK_TIMEOUT):
    """Wait until ``addr`` replicates from ``master_addr`` with a healthy link."""
    host, port = vlib.split_addr(master_addr)
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            fields = redis_info(addr)
        except (OSError, vlib.RedisError) as err:
            last = "{}: {}".format(type(err).__name__, err)
            time.sleep(POLL_INTERVAL)
            continue
        last = "role={} master={}:{} link={} sync={}".format(
            fields.get("role"),
            fields.get("master_host"),
            fields.get("master_port"),
            fields.get("master_link_status"),
            fields.get("master_sync_in_progress"),
        )
        if (
            fields.get("role") == "slave"
            and fields.get("master_host") == host
            and fields.get("master_port") == str(int(port))
            and fields.get("master_link_status") == "up"
            and fields.get("master_sync_in_progress", "0") == "0"
        ):
            return fields
        time.sleep(POLL_INTERVAL)
    raise vlib.ValidationError(
        "{} did not replicate from {} within {}s (last: {})".format(addr, master_addr, timeout, last)
    )


def pick_group_key(cluster, gid):
    """Return ``(key, slot)`` of a key whose slot is owned by group ``gid``.

    ``SLOTSHASHKEY`` is asked from the group's master (the proxy answers the
    same mapping); the slot is then resolved through ``topom_stats.slots``.
    """
    stats = vlib.topom_stats(cluster)
    servers = group_servers(stats, gid)
    owners = {slot["id"]: slot.get("group_id") for slot in stats.get("slots") or []}
    keys = ["ha:live"] + ["ha:live:{}".format(index) for index in range(PROBE_KEYS)]
    sources = list(servers[:1]) + [cluster["proxies"][0]["addr"]]
    reply = None
    answered = None
    for addr in sources:
        host, port = vlib.split_addr(addr)
        try:
            with vlib.Resp(host, port, timeout=10) as client:
                reply = client.cmd("SLOTSHASHKEY", *keys)
            answered = addr
            break
        except (OSError, vlib.RedisError):
            reply = None
    slots = [int(slot) for slot in (reply or [])]
    if len(slots) != len(keys):
        raise vlib.ValidationError(
            "unexpected SLOTSHASHKEY reply from {}: {!r}".format(sources, reply)
        )
    for key, slot in zip(keys, slots):
        if owners.get(slot) == gid:
            return key, slot, answered
    raise vlib.ValidationError("none of {} probe keys belongs to group {}".format(len(keys), gid))


def proxy_set_get(cluster, key, value, index=0, timeout=2):
    """SET then GET one key through the proxy; raises on a proxy/backend error."""
    proxy = cluster["proxies"][index]
    with vlib.Resp("127.0.0.1", proxy["port"], timeout=timeout) as client:
        if client.cmd("SET", key, value) != "OK" or client.cmd("GET", key) != value:
            raise vlib.ValidationError("proxied SET/GET mismatch for {}".format(key))
        return value


def wait_proxy_value(cluster, key, expected, index=0, timeout=30):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            last = proxy_set_get(cluster, key, expected, index=index, timeout=5)
            if last == expected:
                return last
        except (OSError, vlib.RedisError) as err:
            last = "{}: {}".format(type(err).__name__, err)
        time.sleep(POLL_INTERVAL)
    raise vlib.ValidationError(
        "proxy could not serve {} after the failover within {}s: {!r}".format(key, timeout, last)
    )


def point_at_master(conf_path, master_addr):
    """Rewrite the ``replicaof`` line of a kibikv-server conf in place.

    Only the ``replicaof``/``slaveof`` lines are touched, so ``port``, ``dir``,
    ``pidfile`` and the AOF settings of the server stay as they were.
    """
    host, port = vlib.split_addr(master_addr)
    path = Path(conf_path)
    lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    kept = [
        line
        for line in lines
        if not line.strip().lower().startswith(("replicaof", "slaveof"))
    ]
    replicaof = "replicaof {} {}".format(host, int(port))
    for position, line in enumerate(kept):
        if line.strip().startswith("# Generated by CONFIG REWRITE"):
            kept.insert(position, replicaof)
            break
    else:
        kept.append(replicaof)
    path.write_text("\n".join(kept) + "\n", encoding="utf-8")
    return {"conf": str(path), "replicaof": replicaof}


def start_ha(ctx):
    """Start ``bin/kibikv-ha`` towards this cluster's dashboard."""
    cluster = ctx["cluster"]
    log_path = Path(cluster["workdir"]) / "logs" / "kibikv-ha.log"
    command = [
        vlib.component_path(Path(ctx["bin_dir"]) / "kibikv-ha"),
        "--dashboard={}".format(cluster["dashboard"]["addr"]),
        "--interval={}".format(INTERVAL),
    ]
    # The log is appended to across runs: remember where this run starts so
    # discovery markers and promote lines are read per run, not cumulatively.
    offset = file_size(log_path)
    proc = vlib.ManagedProcess("kibikv-ha", command, ctx["repo"], log_path).start()
    ctx["ha"].update({"proc": proc, "log": log_path, "pid": proc.pid, "offset": offset})
    return proc


def ha_running(ctx):
    proc = ctx["ha"].get("proc")
    return proc is not None and proc.is_running()


def stop_ha(ctx):
    """只停止本次启动的进程，禁止按 Dashboard 地址批量清理。"""
    proc = ctx["ha"].get("proc")
    result = proc.stop(timeout=10) if proc is not None else {"name": "kibikv-ha", "status": "not_started"}
    result["ok"] = result.get("status") in ("stopped", "not_running", "not_started")
    if result["ok"]:
        ctx["ha"]["proc"] = None
    return result


def wait_ha_log(ctx, markers, timeout=HA_START_TIMEOUT):
    """Wait until the kibikv-ha log shows one of ``markers`` while the process lives."""
    log_path = Path(ctx["ha"]["log"])
    offset = ctx["ha"].get("offset", 0)
    deadline = time.time() + timeout
    text = ""
    while time.time() < deadline:
        text = read_from(log_path, offset)
        hit = [marker for marker in markers if marker in text]
        if hit:
            return hit[0]
        if not ha_running(ctx):
            raise vlib.ValidationError(
                "kibikv-ha exited before logging {!r}: {}".format(markers, text[-800:])
            )
        time.sleep(POLL_INTERVAL)
    raise vlib.ValidationError(
        "kibikv-ha log {} did not show {!r} within {}s (tail: {})".format(
            log_path, markers, timeout, text[-800:]
        )
    )


def update_cluster(cluster, cluster_path, gid, servers, restored, restored_pid):
    """Record the new group order in cluster.json so a second run and teardown see it."""
    group = cluster_group(cluster, gid)
    entries = {server["addr"]: server for server in group["servers"]}
    if sorted(entries) != sorted(servers) or restored not in servers[1:]:
        raise vlib.ValidationError("cluster.json membership mismatch for group {}".format(gid))
    # 必须保留未参与切换的副本，后续复跑和清理仍依赖其配置及 pid。
    for index, addr in enumerate(servers):
        entry = entries[addr]
        entry["role"] = "master" if index == 0 else "replica"
        pid = vlib.read_pidfile(entry.get("pidfile")) if entry.get("pidfile") else None
        if pid:
            entry["pid"] = int(pid)
    if restored_pid:
        entries[restored]["pid"] = int(restored_pid)
    group["servers"] = [entries[addr] for addr in servers]
    vlib.save_cluster(cluster, cluster_path)
    return [
        {"addr": server["addr"], "role": server.get("role"), "pid": server.get("pid")}
        for server in group["servers"]
    ]


# ---------------------------------------------------------------------------
# failover and restore: shared by the cases and by the exit guard
# ---------------------------------------------------------------------------


def check_promotion(stats, gid, original, promoted):
    """确认升主完成，旧主仍受管且未自动参与同步或副本读。"""
    servers = group_servers(stats, gid)
    if promoted not in original[1:] or sorted(servers) != sorted(original) or servers[0] != promoted:
        raise vlib.ValidationError("unexpected group {} after promotion: {!r} -> {!r}".format(gid, original, servers))
    group = group_model(stats, gid)
    if (group.get("promoting") or {}).get("state") or stats_for(stats, promoted).get("role") != "master":
        raise vlib.ValidationError("group {} promotion of {} is incomplete".format(gid, promoted))
    old = group["servers"][servers.index(original[0])]
    if old.get("replica_group") or (old.get("action") or {}).get("state"):
        raise vlib.ValidationError("old master unexpectedly enabled for replica reads or sync: {!r}".format(old))
    return servers


def restore_group(ctx, report=None):
    """Bring the retained master back as a replica after checking the topology."""
    note = report or (lambda message, **data: None)
    cluster = ctx["cluster"]
    cluster_path = Path(ctx["cluster_path"])
    repo = Path(ctx["repo"])
    admin_port = cluster["dashboard"]["port"]
    gid = ctx["ha"]["gid"]
    promoted = ctx["ha"].get("replica")
    dead = ctx["ha"]["master"]
    server = cluster_server(cluster, dead)

    servers = check_promotion(vlib.topom_stats(cluster), gid, ctx["ha"]["original"], promoted)
    note("confirmed retained group membership before restoring the old master", servers=servers)

    # 确认旧主进程已经退出。
    still_up = live_pid(server)
    if still_up or vlib.port_is_open(server["port"], host=server["host"], timeout=1):
        stopped = vlib.stop_pid(
            still_up,
            "kibikv-server:{}".format(server["port"]),
            expect_prefix=vlib.server_guards(server),
        )
        note("stopped a surviving kibikv-server on the killed master's port", **stopped)
        if not vlib.wait_port_closed(server["port"], host=server["host"], timeout=15):
            raise vlib.ValidationError("port {} stayed open after the kill".format(server["port"]))

    # 保留原端口、数据目录、pidfile 和 AOF，仅改为跟随新主。
    written = point_at_master(server["conf"], promoted)
    note("rewrote the conf of the killed master", **written)

    proc = vlib.ManagedProcess(
        "kibikv-server:{}".format(server["port"]),
        [vlib.component_path(Path(ctx["bin_dir"]) / "kibikv-server"), server["conf"]],
        repo,
        server["log"],
    ).start()
    ctx["ha"]["restore_proc"] = proc
    vlib.wait_tcp(server["addr"], timeout=30)
    fields = wait_link_up(server["addr"], promoted, timeout=LINK_TIMEOUT)
    note(
        "restarted server follows the new master",
        addr=server["addr"],
        pid=proc.pid,
        role=fields.get("role"),
        link=fields.get("master_link_status"),
    )

    # 旧主一直留在组内。人工确认复制关系后再让 Dashboard 执行同步。
    vlib.admin_cmd(repo, admin_port, "--sync-action", "--create", "--addr={}".format(dead))
    vlib.admin_cmd(repo, admin_port, "--resync-group", "--all", timeout=60, check=False)
    stats = vlib.wait_groups_synced(cluster, timeout=RESTORE_TIMEOUT)

    if group_servers(stats, gid) != servers:
        raise vlib.ValidationError("group {} changed during restore".format(gid))
    roles = {addr: stats_for(stats, addr).get("role") for addr in servers}
    if roles[promoted] != "master" or any(roles[addr] != "slave" for addr in servers[1:]):
        raise vlib.ValidationError("group {} roles {!r}".format(gid, roles))
    for addr in servers[1:]:
        wait_link_up(addr, promoted)
    link = stats_for(stats, dead).get("master_link_status")
    if link != "up":
        raise vlib.ValidationError("{} master_link_status={!r} after restore".format(dead, link))
    recorded = update_cluster(cluster, cluster_path, gid, servers, dead, proc.pid)
    note("group {} restored and synced".format(gid), servers=servers, roles=roles, cluster_json=recorded)
    for group in cluster["groups"]:
        expected = [s["addr"] for s in group["servers"]]
        if group_servers(stats, group["gid"]) != expected:
            raise vlib.ValidationError("group {} membership changed after restore".format(group["gid"]))
    return {
        "gid": gid,
        "servers": servers,
        "roles": roles,
        "master_link_status": link,
        "restored_pid": proc.pid,
        "cluster_json": recorded,
        "groups": [group["id"] for group in stats["group"]["models"]],
    }


def topology_restored(cluster, gid):
    """True when group ``gid`` is master+replica with a healthy link."""
    try:
        stats = vlib.topom_stats(cluster)
    except vlib.ValidationError:
        return False
    servers = group_servers(stats, gid)
    if len(servers) < 2 or servers != [s["addr"] for s in cluster_group(cluster, gid)["servers"]]:
        return False
    return stats_for(stats, servers[0]).get("role") == "master" and all(
        stats_for(stats, addr).get("role") == "slave" and stats_for(stats, addr).get("master_link_status") == "up"
        for addr in servers[1:]
    )


# ---------------------------------------------------------------------------
# cases
# ---------------------------------------------------------------------------


def case_precheck(evidence, ctx):
    with evidence.case(
        "ha-precheck",
        "bin/kibikv-ha runs, every group has a replica, groups are synced and the dashboard answers",
    ) as case:
        cluster = ctx["cluster"]
        if cluster.get("status") != "ready":
            raise vlib.ValidationError("cluster status is {!r}".format(cluster.get("status")))
        ha_bin = vlib.component_path(Path(ctx["bin_dir"]) / "kibikv-ha")
        if not ha_bin.is_file():
            raise vlib.ValidationError("{} is missing (build bin/kibikv-ha first)".format(ha_bin))
        version = vlib.run([str(ha_bin), "--version"], cwd=ctx["repo"], timeout=30, check=False)
        if version["returncode"] != 0 or "version" not in version["stdout"]:
            raise vlib.ValidationError(
                "kibikv-ha --version failed: rc={} stdout={!r} stderr={!r}".format(
                    version["returncode"], version["stdout"][:300], version["stderr"][:300]
                )
            )
        case.step("kibikv-ha --version", stdout=version["stdout"].strip(), binary=str(ha_bin))

        stats = vlib.topom_stats(cluster)
        groups = stats["group"]["models"]
        ids = [group["id"] for group in groups]
        if not ids:
            case.blocked("the dashboard lists no group")
            return
        single = [group["id"] for group in groups if len(group["servers"]) < 2]
        if single:
            case.blocked("groups {} have no replica to promote".format(single))
            return
        if not cluster.get("proxies"):
            case.blocked("cluster has no proxy: client traffic cannot be probed")
            return
        stats = vlib.wait_groups_synced(cluster, timeout=90)
        problems = vlib.group_problems(stats)
        if problems:
            raise vlib.ValidationError("group problems: {}".format("; ".join(problems)))
        case.step(
            "topom stats readable and every group synced",
            groups=ids,
            servers={group["id"]: [server["server"] for server in group["servers"]] for group in groups},
        )

        stray = ha_pids(cluster["dashboard"]["addr"])
        if stray:
            case.blocked("dashboard already has HA processes {}".format(stray))
            return
        case.set(groups=ids, dashboard=cluster["dashboard"]["addr"], proxies=len(cluster["proxies"]))


def case_process_starts(evidence, ctx):
    with evidence.case(
        "ha-process-starts", "kibikv-ha discovers the dashboard, logs it and keeps running"
    ) as case:
        cluster = ctx["cluster"]
        if ha_running(ctx):
            case.step("kibikv-ha already running from an earlier case", pid=ctx["ha"].get("pid"))
        else:
            proc = start_ha(ctx)
            case.step("started kibikv-ha", pid=proc.pid, command=" ".join(proc.args), log=str(proc.log_path))
        marker = wait_ha_log(ctx, HA_MARKERS, timeout=HA_START_TIMEOUT)
        if not ha_running(ctx):
            raise vlib.ValidationError("kibikv-ha is not running after logging {!r}".format(marker))
        case.step("dashboard discovered in the kibikv-ha log", marker=marker, pid=ctx["ha"].get("pid"))
        case.set(
            pid=ctx["ha"].get("pid"),
            log=str(ctx["ha"]["log"]),
            markers=[m for m in HA_MARKERS if m in read_from(ctx["ha"]["log"], ctx["ha"].get("offset", 0))],
            interval_sec=INTERVAL,
        )


def case_promotes_replica(evidence, ctx):
    with evidence.case(
        "ha-promotes-replica",
        "a replica replaces the SIGKILLed master and proxied traffic recovers",
    ) as case:
        cluster = ctx["cluster"]
        gid = TARGET_GID
        if not ha_running(ctx):
            start_ha(ctx)
            case.step("started kibikv-ha for this case", pid=ctx["ha"].get("pid"))
            wait_ha_log(ctx, HA_MARKERS, timeout=HA_START_TIMEOUT)
        stats = vlib.topom_stats(cluster)
        model = group_model(stats, gid)
        if model is None:
            raise vlib.ValidationError("group {} is missing from the dashboard".format(gid))
        servers = [server["server"] for server in model["servers"]]
        if len(servers) < 2:
            case.blocked("group {} has a single server {}: no replica to promote".format(gid, servers))
            return
        if sorted(servers) != sorted(s["addr"] for s in cluster_group(cluster, gid)["servers"]):
            raise vlib.ValidationError("cluster.json membership mismatch for group {}".format(gid))
        master = servers[0]
        replicas = servers[1:]
        if stats_for(stats, master).get("role") != "master":
            raise vlib.ValidationError(
                "group {} index 0 is {} with role {!r}".format(gid, master, stats_for(stats, master).get("role"))
            )
        for addr in replicas:
            if stats_for(stats, addr).get("role") != "slave":
                raise vlib.ValidationError(
                    "group {} replica {} reports role {!r}".format(gid, addr, stats_for(stats, addr).get("role"))
                )
        # 只使用实际升主结果恢复旧主，不能预先假定首个副本一定当选。
        ctx["ha"].update({"gid": gid, "master": master, "original": servers})
        case.set(gid=gid, master=master, replicas=replicas, servers=servers)
        case.step("recorded the failover pair", master=master, replicas=replicas)

        key, slot, slot_source = pick_group_key(cluster, gid)
        case.step("picked a probe key owned by the group", key=key, slot=slot, slot_source=slot_source)
        proxy_set_get(cluster, key, "before-failover", timeout=5)
        for addr in replicas:
            vlib.verify_values(cluster_server(cluster, addr), {key: "before-failover"}, timeout=10)
        case.step("verified probe value on all replicas", replicas=replicas)

        server = cluster_server(cluster, master)
        if not ha_running(ctx) or ha_pids(cluster["dashboard"]["addr"]) != [ctx["ha"]["pid"]]:
            raise vlib.ValidationError("expected only this run's HA process before failover")
        pid = live_pid(server)
        if pid is None:
            raise vlib.ValidationError(
                "no live kibikv-server process for {} (conf {})".format(master, server.get("conf"))
            )
        log_offset = file_size(ctx["ha"]["log"])
        os.kill(pid, signal.SIGKILL)
        ctx["ha"]["killed"] = {
            "server": server,
            "pid": pid,
            "log_offset": log_offset,
            "key": key,
            "slot": slot,
        }
        case.step("SIGKILLed the master", addr=master, pid=pid, conf=server["conf"])
        if not vlib.wait_port_closed(server["port"], host=server["host"], timeout=15):
            raise vlib.ValidationError("master port {} stayed open after SIGKILL".format(server["port"]))

        started = time.monotonic()
        promote_sec = None
        promoted = None
        errors = 0
        samples = 0
        first_error = None
        while time.monotonic() - started < PROMOTE_TIMEOUT:
            # Client traffic on a key of the failed group, through the proxy.
            samples += 1
            try:
                proxy_set_get(cluster, key, "during-failover", timeout=2)
            except (OSError, vlib.RedisError) as err:
                errors += 1
                if first_error is None:
                    first_error = "{}: {}".format(type(err).__name__, err)
            try:
                now = vlib.topom_stats(cluster)
            except vlib.ValidationError:
                now = None
            if now is not None:
                current = group_servers(now, gid)
                if (
                    current and current[0] in replicas
                    and not (group_model(now, gid).get("promoting") or {}).get("state")
                    and stats_for(now, current[0]).get("role") == "master"
                ):
                    promote_sec = round(time.monotonic() - started, 2)
                    promoted = current[0]
                    check_promotion(now, gid, servers, promoted)
                    break
            time.sleep(POLL_INTERVAL)
        else:
            raise vlib.ValidationError(
                "group {} was not promoted to one of {} within {}s (last servers: {!r})".format(
                    gid, replicas, PROMOTE_TIMEOUT, group_servers(vlib.topom_stats(cluster), gid)
                )
            )
        ctx["ha"]["replica"] = promoted

        case.step(
            "kibikv-ha promoted the replica and retained the old master",
            promoted=promoted,
            promote_sec=promote_sec,
            probe_errors=errors,
            probes=samples,
        )
        wait_proxy_value(cluster, key, "after-failover", timeout=30)
        case.step("proxied SET/GET works again on the promoted master", key=key, slot=slot)

        # 等 HA 下一轮也观察到新主，再次确认旧主没有被清理或加入自动同步。
        pattern = re.compile(r"\bgroup-0*{} \[0+\] {}(?=\s|$)".format(gid, re.escape(promoted)))
        deadline = time.monotonic() + HA_START_TIMEOUT
        while ha_running(ctx) and time.monotonic() < deadline:
            match = pattern.search(read_from(ctx["ha"]["log"], log_offset))
            if match:
                marker = match.group()
                break
            time.sleep(POLL_INTERVAL)
        else:
            raise vlib.ValidationError("kibikv-ha did not observe {} as master of group {}".format(promoted, gid))
        stats = vlib.topom_stats(cluster)
        current = check_promotion(stats, gid, servers, promoted)
        roles = {addr: stats_for(stats, addr).get("role") for addr in current}
        case.set(
            promoted=promoted,
            promote_sec=promote_sec,
            probes=samples,
            probe_errors=errors,
            first_probe_error=first_error,
            promote_log_line=marker,
            roles=roles,
            servers=current,
            key=key,
            slot=slot,
        )


def case_restores_topology(evidence, ctx):
    with evidence.case(
        "ha-restores-topology",
        "the killed master returns as a replica of the promoted server and the group is synced again",
    ) as case:
        cluster = ctx["cluster"]
        if not ctx["ha"].get("killed"):
            case.blocked("no failover happened in this run: nothing to restore")
            return
        # 恢复前暂停自动升主，避免人工操作期间再次切换。
        stopped = stop_ha(ctx)
        case.step("stopped kibikv-ha before restoring the replica", **stopped)
        if not stopped.get("ok"):
            raise vlib.ValidationError("kibikv-ha did not stop cleanly: {}".format(json.dumps(stopped, sort_keys=True)))

        report = restore_group(ctx, report=case.step)
        stats = vlib.topom_stats(cluster)
        problems = vlib.group_problems(stats)
        if problems:
            raise vlib.ValidationError("group problems after restore: {}".format("; ".join(problems)))
        if ha_pids(cluster["dashboard"]["addr"]):
            raise vlib.ValidationError("a kibikv-ha process is still running")
        case.set(**report)
        case.set(codis_ha_stop=stopped, group_problems=[])


# ---------------------------------------------------------------------------
# main
# ---------------------------------------------------------------------------


def build_parser():
    parser = argparse.ArgumentParser(
        description="Run kibikv-ha end-to-end failover checks and write Evidence JSON."
    )
    parser.add_argument("--repo", help="repository root (default: auto-detected)")
    parser.add_argument("--cluster", required=True, help="path to cluster.json")
    parser.add_argument(
        "--output",
        help="evidence path (default: <repo>/.runtime/realmachine/run_ha-<run-id>.json)",
    )
    vlib.add_case_selection(parser, CASES)
    return parser


CASES = (
    ("ha-precheck", case_precheck),
    ("ha-process-starts", case_process_starts),
    ("ha-promotes-replica", case_promotes_replica),
    ("ha-restores-topology", case_restores_topology),
)


def finalize(evidence, ctx):
    """发生异常时尝试安全恢复，清理失败也要反映在退出码和报告中。"""
    state = ctx["ha"]
    try:
        if state.get("proc") is not None:
            stopped = stop_ha(ctx)
            evidence.note("kibikv-ha stop at exit: {}".format(json.dumps(stopped, sort_keys=True)))
            if not stopped["ok"]:
                raise vlib.ValidationError("could not stop this run's HA process")
        if not state.get("killed") or topology_restored(ctx["cluster"], state["gid"]):
            return
        if ha_pids(ctx["cluster"]["dashboard"]["addr"]):
            raise vlib.ValidationError("another HA process is running, refusing manual restore")
        # 中断可能发生在升主完成与用例记录结果之间。只认可 Dashboard 确认的实际结果。
        if not state.get("replica"):
            stats = vlib.topom_stats(ctx["cluster"])
            servers = group_servers(stats, state["gid"])
            promoted = servers[0] if servers else None
            check_promotion(stats, state["gid"], state["original"], promoted)
            state["replica"] = promoted
        report = restore_group(ctx)
        evidence.note("restored group at exit: {}".format(json.dumps(report, sort_keys=True)))
    except Exception as err:
        evidence.error = "HA cleanup failed: {}: {}".format(type(err).__name__, err)
        evidence.note(evidence.error)


def main(argv=None):
    args = build_parser().parse_args(argv)
    repo = vlib.find_repo(args.repo)
    cluster_path = Path(args.cluster).expanduser().resolve()
    cluster = vlib.load_cluster(cluster_path)
    output = (
        Path(args.output).expanduser().resolve()
        if args.output
        else repo / ".runtime" / "realmachine" / "run_ha-{}.json".format(vlib.new_run_id())
    )
    ctx = {
        "repo": repo,
        "cluster": cluster,
        "cluster_path": cluster_path,
        "bin_dir": Path(cluster.get("bin_dir") or (repo / "bin")),
        "ha": {},
    }
    evidence = vlib.Evidence(SCRIPT, FEATURE, SCOPE, cluster_path=str(cluster_path))
    evidence.attach_repo(repo)
    evidence.note(
        "cluster {} (product {}) at {}".format(cluster.get("run_id"), cluster.get("product"), cluster_path)
    )

    def run():
        try:
            prechecked = False
            for case_id, fn in CASES:
                if args.only and case_id not in args.only and case_id != "ha-precheck":
                    continue
                if case_id in args.skip:
                    with evidence.case(case_id, "skipped by --skip") as case:
                        case.skip("--skip")
                    continue
                if case_id != "ha-precheck" and not prechecked:
                    with evidence.case(case_id, "requires a healthy cluster") as case:
                        case.blocked("ha-precheck did not pass")
                    continue
                fn(evidence, ctx)
                if case_id in ("ha-precheck", "ha-process-starts"):
                    prechecked = evidence.cases[-1].status == "passed"
        finally:
            finalize(evidence, ctx)
        return evidence.exit_code()

    return vlib.main_guard(evidence, run, output)


if __name__ == "__main__":
    sys.exit(main())
