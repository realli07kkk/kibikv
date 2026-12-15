"""对照节点和 Dashboard 诊断结果，验证真实客户端生命周期。"""

import json

from operations.lab import HOST, command, connect, equal, info, require, wait


def prepare(lab):
    lab.setup(proxy=dict(session_admin_kill_enabled=True, blocking_commands_enabled=True,
                         client_extensions_enabled=True))


def sessions(lab, case):
    """按 DB 分组、短连计数、独享连接、过期目标与精确批量终止。"""
    proxy = lab.proxies[0]
    path = "diagnostics/sessions"

    def snapshot():
        return next(p for p in lab.api(path, query=dict(group="db", db=7)) if p["address"] == proxy["addr"])

    for _ in range(5):
        equal(command(proxy, "PING"), "PONG", "short connection")
    with connect(proxy) as first, connect(proxy) as second, connect(proxy) as guard:
        for client in (first, second):
            equal(client.cmd("SELECT", 7), "OK", "session DB")
        first.send("BLPOP", "ops:waiting", 20)

        def dedicated():
            page = snapshot()
            if page["matched"] == 2 and page["dedicated"]["active"] == 1 and page["new_connections"] >= 5:
                return page

        page = wait("dedicated blocking session", dedicated, timeout=8)
        require(page["can_close"] and page["new_connections"] >= 5, "missing recent connections")
        require(any(s["ip"] == HOST and s["count"] >= 5 for s in page["sources"]), "short connection source")
        equal([(g["label"], g["count"]) for g in page["groups"]], [("7", 2)], "DB group")
        targets = [dict(token=page["token"], boot=page["boot"], id=r["id"], address=r["address"],
                        user=r["user"], db=r["db"]) for r in page["rows"]]
        equal({t["address"] for t in targets}, {f"{HOST}:{c.sock.getsockname()[1]}" for c in (first, second)},
              "exact peer addresses")
        equal(page["dedicated"]["rows"][0]["session"], next(r["id"] for r in page["rows"]
                                                            if r["command"] == "BLPOP"), "owner")
        close = path + "/close"
        stale = lab.api(close, dict(confirm=True, targets=[dict(targets[0], db=8)]))
        equal(stale[0]["status"], "stale", "changed target")
        equal(snapshot()["matched"], 2, "stale target kept")
        result = lab.api(close, dict(confirm=True, targets=targets))
        equal(sorted((r["id"], r["status"]) for r in result),
              sorted((t["id"], "requested") for t in targets), "batch result")
        wait("session release", lambda: snapshot()["matched"] == 0 and snapshot()["dedicated"]["active"] == 0)
        equal(guard.cmd("PING"), "PONG", "unselected session")
        case.set(closed=len(targets), new_connections=page["new_connections"], stale=1)


def server_logs(lab, case):
    """制造慢命令、大请求与大回复，核对日志 ID、节点归属、过滤与脱敏。"""
    master = lab.master()
    key, value = "ops:log-private-key", "private-value" * 2048
    equal(command(master, "CONFIG", "SET", "commandlog-execution-slower-than", 0,
                  "commandlog-request-larger-than", 1024, "commandlog-reply-larger-than", 1024), "OK", "thresholds")
    equal(command(master, "SET", key, value), "OK", "large SET")
    require(command(master, "GET", key) == value, "large GET mismatch")
    for kind, op in (("slow", "SET"), ("large-request", "SET"), ("large-reply", "GET")):
        entries = command(master, "COMMANDLOG", "GET", 100, kind)
        entry = next(row for row in entries if row[3][0].upper() == op and row[3][1] == key)
        query = dict(group=1, role="primary", kind=kind, command=op, order="value", limit=100)
        view = lab.api("diagnostics/server-logs", query=query)
        equal((view["responded"], view["nodes"][0]["status"], view["nodes"][0]["invalid"]), (1, "ok", 0),
              kind)
        row = next(r for r in view["rows"] if r["id"] == str(entry[0]))
        equal((row["command"], row["value"], row["group"]), (op, entry[2], 1), "log source")
        require(key not in json.dumps(view) and "private-value" not in json.dumps(view), "raw log leaked")
        if kind != "slow":
            require(row["value"] > 1024, "large log below threshold")
            query["minimum"] = row["value"] + 1
            equal(lab.api("diagnostics/server-logs", query=query)["matched"], 0, "minimum filter")
        case.step(kind, id=row["id"], value=row["value"])


def engine(lab, case):
    """触发复制压缩、命令直方图及持久化写入，与内核 INFO 交叉验证。"""
    master, replica = lab.groups[0]["servers"]
    for node in (master, replica):
        equal(command(node, "CONFIG", "SET", "repl-compression", "lz4"), "OK", "compression")
    equal(command(master, "CLIENT", "KILL", "TYPE", "replica"), 1, "reconnect replica")
    wait("replication compression", lambda: "repl_compression=lz4" in str(info(master, "replication")).lower())
    key = lab.keys("ops:compression")[0]
    with connect(master) as client:
        for i in range(8):
            equal(client.cmd("SET", key, str(i) + "z" * 65536), "OK", "payload")
            require(client.cmd("GET", key).startswith(str(i)), "GET failed")
        equal(client.cmd("WAIT", 1, 5000), 1, "replica ack")
    require(command(replica, "GET", key) == "7" + "z" * 65536, "replicated bytes mismatch")
    view = lab.api("diagnostics/valkey", query=dict(group=1, index=0, command="get", event="command"))
    for reader in ("node", "latest", "history", "histogram", "doctor"):
        equal(view["status"][reader], "ok", reader)
    h = next(h for h in view["histograms"] if h["name"] == "get")
    require(h["calls"] >= 8 and h["buckets_us"][-1][1] == h["calls"], "invalid GET histogram")
    metrics = view["metrics"]
    equal(metrics["repl_compressed_links"], 1, "compressed link")
    raw, compressed = metrics["repl_uncompressed_bytes"], metrics["repl_compressed_bytes"]
    require(raw >= 8 * 65536 and 0 < compressed < raw, "no compression savings")
    require(abs(metrics["repl_compression_ratio"] - compressed / raw) < 1e-6, "compression ratio")
    persistence = info(master, "persistence")
    for name in ("aof_enabled", "rdb_last_save_time", "aof_current_size"):
        equal(metrics[name], int(persistence[name]), name)
    equal((metrics["aof_enabled"], metrics["aof_write_failed"], metrics["rdb_save_failed"]), (1, 0, 0),
          "persistence")
    case.set(get_calls=h["calls"], compressed=compressed, original=raw, aof_bytes=metrics["aof_current_size"])


CASES = (("ops-sessions", sessions), ("ops-server-logs", server_logs), ("ops-engine", engine))
