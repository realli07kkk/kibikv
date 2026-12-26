"""只由 stack.py start --demo 调用。把合成时间序列写进独立的回环样例库。"""

import http.client
import json
import math
import time

from dashboards import BAD, FLAGS, GOOD, read_catalog

PORT = 18428
UID = "kibikv-demo"
SERVICES = ("proxy", "core", "console", "ha", "admin", "shake")
RESOURCES = {"cluster": "total", "server": "db-a:6379", "proxy": "proxy-a:19000", "group": "1",
             "slot": "512", "migration": "import-01", "rule": "read-routing:reports", "command": "GET",
             "error": "BUSY"}
ATTRS = {"path": "split", "reason": "slot_move_preflight", "resource_type": "group", "cluster_id": "d836e626-b0a4-4b68-9e26-3829f5eedd30", "pool": "shared", "phase": "io", "command": "GET", "stage": "total", "signal": "traces",
         "source": "sentinel", "result": "ok", "success": "true", "operation": "ha.health", "reactor": "0",
         "queue": "backend", "code": "Unavailable", "state": "pending", "http.route": "/api/model",
         "http.request.method": "GET", "http.response.status_code": "200"}
STEP = 30
POINTS = 121


def datasource():
    return {"apiVersion": 1, "prune": True, "datasources": [
        {"name": "KibiKV Demo", "uid": UID, "type": "prometheus", "access": "proxy", "editable": False,
         "url": f"http://127.0.0.1:{PORT}", "jsonData": {"httpMethod": "POST", "timeInterval": f"{STEP}s"}}]}


def labels(m):
    owners = SERVICES if m.source == "通用" else m.source.lower().split("、")
    if m.key == "operation_duration_seconds":
        owners = ["ha"]
    for service in owners:
        fields = {"service.name": "kibikv-" + service, "service.instance.id": "demo-" + service + "-01",
                  "kibikv.component": service, "service.version": "demo"}
        if service in ("proxy", "core") and not m.key.startswith("core_catalog_"):
            fields["kibikv.product"] = "demo-shop"
        if m.scope:
            fields.update(scope=m.scope, resource=RESOURCES[m.scope])
        fields.update({key: ATTRS[key] for key in m.labels})
        if service == "ha":
            fields.pop("cluster_id", None)
        if m.key in ("core_catalog_placement_steps", "core_catalog_placement_total"):
            fields["result"] = "feasible"
        if m.key == "core_revision_rereads_total":
            fields["result"] = "recovered"
        if m.key == "core_blocked_resources":
            for stage in ("group", "slot", "proxy"):
                yield dict(fields, resource_type=stage)
            continue
        if m.key == "core_takeover_incomplete_duration_seconds":
            for result in ("failed", "abandoned"):
                yield dict(fields, result=result)
            continue
        if m.key == "core_task_transitions_total":
            fields["result"] = "claimed"
        if m.key == "core_slot_moves_total":
            fields["result"] = "committed"
        if m.key == "core_failover_decisions_total":
            fields["result"] = "observe"
        if "source" in fields and service == "ha":
            fields["source"] = "ha"
        yield fields
        if m.name == "kibikv_dashboard_replication_actions":
            yield dict(fields, state="syncing")
            yield dict(fields, state="synced_failed")
        if m.scope == "proxy":
            yield dict(fields, resource="proxy-b:19000")
        if m.scope == "server":
            yield dict(fields, resource="db-b:6379")
        if "command" in fields:
            yield dict(fields, command="SET")
        if "result" in fields:
            yield dict(fields, result="timeout")
        if "signal" in fields:
            yield dict(fields, signal="logs")
            if "queue" not in m.key:
                yield dict(fields, signal="metrics")


def values(m, series, last):
    # 一小时内模拟一次短暂的负载上升。展示单位、维度和联动，不作为告警或容量基线。
    k = m.key
    replica = series.get("resource") == "db-b:6379"
    phase = sum(map(ord, k)) % 13
    for n in range(POINTS):
        burst = math.exp(-((n - 80) / 10) ** 2)
        load = 0.5 + 0.10 * math.sin(n / 7) + 0.06 * math.sin(n * 0.65) + 0.35 * burst
        if replica or series.get("command") == "SET":
            load *= 0.55
        fixed = {"groups": 1, "groups_with_capacity": 1, "group": 1, "slots": 1024, "proxies": 2,
                 "primaries_online": 1, "replicas": 1, "proxies_online": 2, "replicas_online": 1,
                 "replicas_down": 0, "slots_unassigned": 0, "monitor_coverage": 2, "migration_failures": 0,
                 "backup_groups": 1, "backup_fresh_groups": 1, "backup_oldest_seconds": 1800 + n * STEP,
                 "backup_skew_seconds": 0, "restore_age_seconds": 5400 + n * STEP, "alert_queue_depth": int(74 <= n < 80),
                 "backup_remote_manifest": 1, "backup_coordinated": 1, "backup_readback": 1,
                 "backup_missing": 0, "backup_stale": 0, "capacity_bytes": 8 << 30, "primary": int(not replica),
                 "rdb_last_save_time": last - 4000, "ha_health_available": 1, "ha_proxies": 2, "ha_proxies_alive": 2,
                 "ha_servers": 2, "ha_servers_ready": 2, "process_uptime_seconds": 3600 + n * STEP,
                 "monitor_age_seconds": 4, "monitor_dropped": 0, "coordinator_lease_ttl_seconds": 30 - n % 10,
                 "gc_cpu_fraction": 0.012 + 0.01 * burst, "migration_paused": 0, "active_defrag_running": 0,
                 "rdb_bgsave_in_progress": 0, "aof_rewrite_in_progress": 0, "aof_rewrite_scheduled": 0}
        if k in ("alert_delivery_failures_total", "alert_queue_dropped_total"):
            yield int(k == "alert_delivery_failures_total" and n >= 75)
        elif k == "ha_identity_addresses_total":
            yield n * 2 if series["result"] == "ok" else max(0, min(6, n - 75))
        elif k == "ha_identity_stale_total":
            yield int(n >= 78)
        elif k == "ha_identity_pending_groups":
            yield int(76 <= n < 84)
        elif k == "ha_identity_recovered_total":
            yield int(n >= 84)
        elif k == "core_catalog_loaded_clusters":
            yield 1 if n < 72 else 2
        elif k == "core_catalog_pending_clusters":
            yield int(68 <= n < 72)
        elif k == "core_catalog_sync_errors_total":
            yield int(n >= 65)
        elif k == "core_slot_move_active":
            yield int(48 <= n < 53)
        elif k in ("core_tasks_review", "core_task_deliveries_pending"):
            yield int(65 <= n < 71)
        elif k in ("core_tasks_running", "core_tasks_queued"):
            yield n % 3
        elif k in ("core_failover_sample_stale", "core_failover_drain_pending", "core_failover_fenced_pending"):
            yield int(65 <= n < 68)
        elif k in ("core_recovery_blocked", "core_capacity_exhausted"):
            yield int(k == "core_recovery_blocked" and 64 <= n < 70)
        elif k in ("core_failover_sample_age_seconds", "core_progress_age_seconds", "core_lease_ack_age_seconds", "core_ownership_age_seconds"):
            yield 0.2 + n % 4 * 0.4
        elif k in ("core_cluster_online", "core_leader_ready", "core_metadata_write_ready"):
            yield int(not 64 <= n < 70)
        elif m.name == "kibikv_dashboard_replication_actions":
            yield int((series["state"] == "pending" and n == 80) or
                      (series["state"] == "syncing" and 81 <= n < 84))
        elif m.kind == "Sum":
            yield int((n + POINTS) * (phase + 1) + n ** 2 / 10) * (1000 if m.unit in ("us", "By") else 1)
        elif k in fixed:
            yield fixed[k]
        elif k in GOOD | FLAGS:
            yield 1
        elif k in BAD:
            yield 0
        elif k in ("memory_percent", "used_bytes"):
            ratio = 0.47 + n / 1100 + 0.08 * burst
            yield ratio * 100 if m.unit == "%" else int(ratio * (8 << 30))
        elif k in ("qps", "proxy_qps", "calls_per_second"):
            yield int(14000 * load)
        elif k == "error_percent":
            yield 0.03 + 0.21 * burst + 0.012 * math.sin(n * 0.7)
        elif k in ("connections", "proxy_connections"):
            yield int(180 + 80 * load)
        elif k in ("p99_max_us", "p99_us"):
            yield int(220 + 480 * load + 2900 * burst)
        elif m.unit == "%":
            yield 20 + load * 64
        elif m.unit == "{cpu}":
            yield load * 2
        elif m.unit == "By":
            yield int((phase + 1) * load * 1048576)
        elif m.unit == "By/s":
            yield int(load * 3800000)
        elif k.endswith("_capacity"):
            yield 1024
        else:
            yield round((phase + 5) * load + 3 * math.sin((phase + n) / 6)) if load >= .5 else round(10 * load)


def external_rows(ts):
    """独立的演示标签。时间序列和 job 与可选外部采集的约定一致。"""
    def series(name, values, **attrs):
        return dict(metric={"__name__": name, "product": "demo-shop", **attrs},
                    values=[values(i) for i in range(len(ts))], timestamps=ts)

    for k, host in enumerate(("db-a", "db-b", "mgmt")):
        node = {"host": host, "job": "kibikv-node", "instance": host + ":9100"}
        etcd = {"host": host, "job": "kibikv-etcd", "instance": host + ":2379"}
        for source in (node, etcd):
            yield series("up", lambda _: 1, **source)
        def burst(i):
            return math.exp(-((i-76)/7)**2)

        for core in ("0", "1"):
            yield series("node_cpu_seconds_total", lambda i: 9000 + i * (20 + k) + 21 * math.sin(i/4),
                         **node, mode="idle", cpu=core)
        yield series("node_memory_MemAvailable_bytes", lambda i: int((6+k+math.cos(i/7)-burst(i))*2**30), **node)
        fs = dict(node, device="nvme0n1", mountpoint="/data", fstype="xfs")
        yield series("node_filesystem_size_bytes", lambda _: 500 << 30, **fs)
        yield series("node_filesystem_avail_bytes", lambda i: int((230 + k*12 - i/6)*2**30), **fs)
        yield series("node_filefd_allocated", lambda i: 2620 + k*20 + 2*i, **node)
        yield series("node_filefd_maximum", lambda _: 262144, **node)
        for action, op in (("read", "reads"), ("write", "writes")):
            yield series("node_disk_" + action + "_time_seconds_total",
                         lambda i: 100 + (2 + k)*i + 6*math.sin(i/5), **node, device="nvme0n1")
            yield series("node_disk_" + op + "_completed_total", lambda i: (i+100)*6000, **node, device="nvme0n1")
        for mode in ("receive", "transmit"):
            yield series("node_network_" + mode + "_bytes_total",
                         lambda i: int((i+100 + math.sin(i/3))*(k+2)*2**26), **node, device="eth0")
        yield series("node_netstat_Tcp_RetransSegs", lambda i: i//5, **node)
        yield series("node_timex_offset_seconds", lambda i: math.sin(i/10+k)*0.0008, **node)
        yield series("etcd_server_has_leader", lambda _: 1, **etcd)
        yield series("etcd_server_leader_changes_seen_total", lambda i: 5 + int(i>74), **etcd)
        yield series("etcd_server_proposals_failed_total", lambda i: int(i>75), **etcd)
        for name in ("disk_wal_fsync_duration", "network_peer_round_trip_time"):
            extra = {"To": "peer-"+str((k+1)%3)} if name.startswith("network") else {}
            for le, share in (("0.001", 95), ("0.005", 99), ("0.02", 100), ("+Inf", 100)):
                yield series("etcd_" + name + "_seconds_bucket", lambda i: (i+1)*share,
                             **etcd, le=le, **extra)

    for k, entry in enumerate(("proxy-a:19000", "proxy-b:19000")):
        labels = dict(entry=entry, group="1", job="kibikv-probe")
        yield series("kibikv_probe_timestamp_seconds", lambda i: ts[i]/1000-2, **labels)
        yield series("kibikv_probe_observed", lambda i: 1, **labels)
        yield series("kibikv_probe_success", lambda i: int(k!=0 or not 74<=i<=78), **labels)
        yield series("kibikv_probe_duration_seconds", lambda i: 0.003+0.001*math.cos(i/5)+0.025*burst(i)*(1-k), **labels)


def rows(last):
    ts = [(last - STEP * i) * 1000 for i in reversed(range(POINTS))]
    yield from external_rows(ts)
    for m in read_catalog().values():
        for fields in labels(m):
            def record(suffix, data, **extra):
                return dict(metric={"__name__": m.name + suffix, **fields, **extra}, values=data, timestamps=ts)
            if m.kind != "Histogram":
                yield record("", list(values(m, fields, last)))
                continue
            counts = [i * 100 for i in range(1, POINTS + 1)]
            yield record("_count", counts)
            if m.unit == "1":
                yield record("_sum", [n * 2 for n in counts])
                for le, fraction in (("0", 10), ("1", 30), ("2", 80), ("4", 100), ("+Inf", 100)):
                    yield record("_bucket", [n * fraction // 100 for n in counts], le=le)
                continue
            yield record("_sum", [n * 0.0025 for n in counts])
            for le, fraction in (("0.001", 55), ("0.005", 95), ("0.025", 100), ("+Inf", 100)):
                yield record("_bucket", [n * fraction // 100 for n in counts], le=le)


def seed():
    last = (int(time.time()) // STEP - 1) * STEP
    payload = "".join(json.dumps(v, separators=(",", ":")) + "\n" for v in rows(last))
    conn = http.client.HTTPConnection("127.0.0.1", PORT, timeout=15)
    try:
        conn.request("POST", "/api/v1/import", payload.encode(), {"Content-Type": "application/stream+json"})
        response = conn.getresponse()
        response.read()
        if response.status not in (200, 204):
            raise RuntimeError(f"样例导入失败，HTTP {response.status}")
    finally:
        conn.close()
    return (f"http://127.0.0.1:3000/d/kibikv-overview?var-ds={UID}"
            f"&from={(last - (POINTS - 1) * STEP) * 1000}&to={last * 1000}")
