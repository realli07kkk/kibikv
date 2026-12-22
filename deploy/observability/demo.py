"""只由 stack.py start --demo 调用。把合成时间序列写进独立的回环样例库。"""

import http.client
import json
import math
import time

from dashboards import BAD, FLAGS, GOOD, read_catalog

PORT = 18428
UID = "kibikv-demo"
SERVICES = ("proxy", "dashboard", "fe", "ha", "admin", "shake")
RESOURCES = {"cluster": "total", "server": "db-a:6379", "proxy": "proxy-a:19000", "group": "1",
             "slot": "512", "migration": "import-01", "rule": "read-routing:reports", "command": "GET",
             "error": "BUSY"}
ATTRS = {"pool": "shared", "phase": "io", "command": "GET", "stage": "total", "signal": "traces",
         "source": "sentinel", "result": "ok", "success": "true", "operation": "ha.health", "reactor": "0",
         "queue": "backend", "code": "Unavailable", "http.route": "/api/model",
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
        if service in ("proxy", "dashboard"):
            fields["kibikv.product"] = "demo-shop"
        if m.scope:
            fields.update(scope=m.scope, resource=RESOURCES[m.scope])
        fields.update({key: ATTRS[key] for key in m.labels})
        if "source" in fields and service == "ha":
            fields["source"] = "ha"
        yield fields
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
        fixed = {"groups": 1, "groups_with_capacity": 1, "group": 1, "slots": 1024, "proxies": 1,
                 "primaries_online": 1, "replicas": 1, "proxies_online": 1, "replicas_online": 1,
                 "replicas_down": 0, "slots_unassigned": 0, "monitor_coverage": 1, "migration_failures": 0,
                 "backup_missing": 0, "backup_stale": 0, "capacity_bytes": 8 << 30, "primary": int(not replica),
                 "rdb_last_save_time": last - 4000, "ha_health_available": 1, "ha_proxies": 1, "ha_proxies_alive": 1,
                 "ha_servers": 2, "ha_servers_ready": 2, "process_uptime_seconds": 3600 + n * STEP,
                 "monitor_age_seconds": 4, "monitor_dropped": 0, "coordinator_lease_ttl_seconds": 30 - n % 10,
                 "gc_cpu_fraction": 0.012 + 0.01 * burst, "migration_paused": 0, "active_defrag_running": 0,
                 "rdb_bgsave_in_progress": 0, "aof_rewrite_in_progress": 0, "aof_rewrite_scheduled": 0}
        if k == "ha_identity_addresses_total":
            yield n * 2 if series["result"] == "ok" else max(0, min(6, n - 75))
        elif k == "ha_identity_stale_total":
            yield int(n >= 78)
        elif k == "ha_identity_pending_groups":
            yield int(76 <= n < 84)
        elif k == "ha_identity_recovered_total":
            yield int(n >= 84)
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


def rows(last):
    ts = [(last - STEP * i) * 1000 for i in reversed(range(POINTS))]
    for m in read_catalog().values():
        for fields in labels(m):
            def record(suffix, data, **extra):
                return dict(metric={"__name__": m.name + suffix, **fields, **extra}, values=data, timestamps=ts)
            if m.kind != "Histogram":
                yield record("", list(values(m, fields, last)))
                continue
            counts = [i * 100 for i in range(1, POINTS + 1)]
            yield record("_count", counts)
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
