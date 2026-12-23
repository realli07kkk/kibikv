#!/usr/bin/env python3
"""Proxy-side functional checks on a validation cluster (etcd 3.7 line).

Covers the proxy features that are configured in ``proxy.toml`` rather than
through the dashboard: ``CLUSTER NODES`` compatibility (``all`` / ``self`` /
``disabled``), ``CLIENT LIST``, single-key Stream routing, the hot key cache
(with cross-proxy broadcast invalidation) and the session AUTH brute-force
guard, SDK discovery, global queries, and stateful sessions. Config-file
features are exercised by rewriting the proxy config and
restarting the proxy processes; every case restores the original config in
``finally``.

    python3 scripts/validation/proxy/run_proxy_functions.py --cluster <cluster.json>
"""

import argparse
import binascii
import re
import sys
import time
from contextlib import contextmanager
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib

SCRIPT = "scripts/validation/proxy/run_proxy_functions.py"
FEATURE = "proxy-functions"
SCOPE = (
    "CLUSTER NODES compat modes, CLIENT LIST, single-key Stream commands, hot "
    "key cache, AUTH guard, SDK discovery, same-tag writes, global queries "
    "and stateful sessions. ACL, QPS limit and slot routing are covered by "
    "their own scripts"
)


def connect(cluster, index):
    proxy = cluster["proxies"][index]
    return vlib.Resp(proxy["host"], proxy["port"], timeout=10)


def expect_error(case, client, args, needle=None, label=None):
    """Return the error text of a command that must fail."""
    try:
        reply = client.cmd(*args)
    except vlib.RedisError as err:
        text = str(err)
        if needle:
            needles = [needle] if isinstance(needle, str) else list(needle)
            if not any(item.lower() in text.lower() for item in needles):
                raise vlib.ValidationError("{} returned {!r}, expected one of {!r}".format(label or args, text, needles))
        return text
    raise vlib.ValidationError("{} returned {!r}, expected an error".format(label or args, reply))


def check(actual, expected, label):
    if actual != expected:
        raise vlib.ValidationError("{}: {!r}, expected {!r}".format(label, actual, expected))


def proxy_stats(cluster, index):
    return vlib.proxy_stats(cluster["proxies"][index]["admin_addr"])


def restart_all(ctx, note, set_values=None):
    for index in range(len(ctx["cluster"]["proxies"])):
        vlib.restart_proxy_with_config(
            ctx["cluster"], ctx["cluster_path"], index, ctx["repo"], note=note, set_values=set_values
        )


def restore_all(ctx, note):
    """单个节点恢复失败也要继续恢复其余配置。"""
    errors = []
    for index, original in ctx["original_config"].items():
        try:
            conf = Path(ctx["cluster"]["proxies"][index]["conf"])
            if conf.read_text(encoding="utf-8") != original:
                conf.write_text(original, encoding="utf-8")
                vlib.restart_proxy(ctx["cluster"], ctx["cluster_path"], index, ctx["repo"], note=note)
        except (OSError, vlib.ValidationError) as err:
            errors.append("proxy {}: {}".format(index, err))
    if errors:
        raise vlib.ValidationError("restore failed: " + "; ".join(errors))


@contextmanager
def configured_proxy(ctx, **settings):
    try:
        vlib.restart_proxy_with_config(ctx["cluster"], ctx["cluster_path"], 0, ctx["repo"],
                                       note=SCRIPT, set_values=settings)
        yield
    finally:
        restore_all(ctx, SCRIPT)


def case_cluster_nodes_all(evidence, ctx):
    with evidence.case("proxy-cluster-nodes-all", "compat=all lists every registered proxy with 0-16383 and one myself") as case:
        cluster = ctx["cluster"]
        if not cluster["features"].get("proxy_online"):
            case.skip("cluster was started with --no-online")
            return
        case.set(**vlib.wait_proxy_registry(cluster))


def case_cluster_nodes_modes(evidence, ctx):
    with evidence.case("proxy-cluster-nodes-modes", "compat=self and compat=disabled") as case:
        cluster = ctx["cluster"]
        proxy = cluster["proxies"][0]
        with configured_proxy(ctx, cluster_nodes_compat="self"):
            lines = vlib.cluster_nodes_view(proxy, [proxy["addr"]])
            case.step("compat=self", lines=lines)
            vlib.restart_proxy_with_config(cluster, ctx["cluster_path"], 0, ctx["repo"], note=SCRIPT,
                                           set_values={"cluster_nodes_compat": "disabled"})
            with connect(cluster, 0) as client:
                text = expect_error(case, client, ["CLUSTER", "NODES"], "not allowed")
                case.step("compat=disabled", error=text)
        if cluster["features"].get("proxy_online"):
            vlib.wait_proxy_registry(cluster)


def case_cluster_unsupported(evidence, ctx):
    with evidence.case("proxy-cluster-unsupported", "CLUSTER SLOTS / INFO / KEYSLOT / SHARDS are rejected") as case:
        cluster = ctx["cluster"]
        replies = {}
        with connect(cluster, 0) as client:
            for sub in ("SLOTS", "INFO", "KEYSLOT", "SHARDS"):
                command = ["CLUSTER", sub] + (["key"] if sub == "KEYSLOT" else [])
                replies[sub] = expect_error(case, client, command, ["unsupported", "not allowed"], label="CLUSTER " + sub)
        case.set(replies=replies)


def case_client_list(evidence, ctx):
    with evidence.case("proxy-client-list", "CLIENT LIST and CLIENT INFO report the current proxy sessions") as case:
        cluster = ctx["cluster"]
        with connect(cluster, 0) as client:
            local = client.sock.getsockname()
            listing = str(client.cmd("CLIENT", "LIST"))
            info = str(client.cmd("CLIENT", "INFO")).strip()
            expect_error(case, client, ["CLIENT", "GETNAME"], "unsupported")
        lines = [line for line in listing.splitlines() if line.strip()]
        if not lines:
            raise vlib.ValidationError("CLIENT LIST returned no rows")
        mine = [line for line in lines if "addr=127.0.0.1:{}".format(local[1]) in line]
        if not mine:
            raise vlib.ValidationError("own session 127.0.0.1:{} not in CLIENT LIST: {!r}".format(local[1], lines[:3]))
        for line in lines:
            for field in ("addr=", "id="):
                if field not in line:
                    raise vlib.ValidationError("CLIENT LIST row lacks {}: {!r}".format(field, line))
        if len(info.splitlines()) != 1 or info.split()[0] != mine[0].split()[0] or "db=0" not in info.split():
            raise vlib.ValidationError("CLIENT INFO did not identify the current session and DB")
        case.set(rows=len(lines), own=mine[0][:200], client_info=info[:200])


def case_stream(evidence, ctx):
    with evidence.case("proxy-stream-routing", "single-key Stream commands route by key; multi-tag reads and BLOCK are rejected") as case:
        cluster = ctx["cluster"]
        tag = "s{}".format(vlib.new_run_id())
        key = "stream:{{{}}}:k".format(tag)
        sibling = "stream:{{{}}}:sibling".format(tag)
        other = "stream:{{o{}}}:other".format(tag)
        with connect(cluster, 0) as client, connect(cluster, 1) as reader:
            client.cmd("DEL", key)
            client.cmd("DEL", sibling)
            client.cmd("DEL", other)
            first = client.cmd("XADD", key, "*", "field", "one")
            second = client.cmd("XADD", key, "*", "field", "two")
            length = client.cmd("XLEN", key)
            if length != 2:
                raise vlib.ValidationError("XLEN {} = {!r}".format(key, length))
            rows = reader.cmd("XRANGE", key, "-", "+")
            if len(rows) != 2 or rows[0][0] != first:
                raise vlib.ValidationError("XRANGE via the other proxy = {!r}".format(rows))
            read = reader.cmd("XREAD", "COUNT", "10", "STREAMS", key, "0")
            if not read or read[0][0] != key or len(read[0][1]) != 2:
                raise vlib.ValidationError("XREAD = {!r}".format(read))
            reader.cmd("XGROUP", "CREATE", key, "app", "0")
            groups = reader.cmd("XINFO", "GROUPS", key)
            if not groups or not any(dict(zip(g[::2], g[1::2])).get("name") == "app" for g in groups):
                raise vlib.ValidationError("XINFO GROUPS = {!r}".format(groups))
            consumed = reader.cmd("XREADGROUP", "GROUP", "app", "consumer-1", "COUNT", "10", "STREAMS", key, ">")
            if not consumed or len(consumed[0][1]) != 2:
                raise vlib.ValidationError("XREADGROUP = {!r}".format(consumed))
            client.cmd("XADD", sibling, "*", "field", "sib")
            same_tag = reader.cmd("XREAD", "STREAMS", key, sibling, "0", "0")
            if not same_tag or [row[0] for row in same_tag] != [key, sibling]:
                raise vlib.ValidationError("same-tag multi-stream XREAD = {!r}".format(same_tag))
            reader.cmd("XADD", other, "*", "field", "x")
            multi = expect_error(case, reader, ["XREAD", "STREAMS", key, other, "0", "0"], "CROSSSLOT", label="XREAD across hash tags")
            blocked = expect_error(case, reader, ["XREAD", "BLOCK", "10", "STREAMS", key, "0"], "unsupported blocking", label="XREAD BLOCK")
            client.cmd("DEL", key)
            client.cmd("DEL", sibling)
            client.cmd("DEL", other)
        case.set(ids=[first, second], same_tag_rows=len(same_tag), multi_stream_error=multi, block_error=blocked)


def case_hot_key_cache(evidence, ctx):
    with evidence.case(
        "proxy-hot-key-cache", "GET on an allowlisted key is served from the cache; a write on another proxy invalidates it"
    ) as case:
        cluster = ctx["cluster"]
        key = "hk:validation:{}".format(vlib.new_run_id())
        try:
            restart_all(
                ctx,
                SCRIPT,
                {
                    "hot_key_cache_enabled": True,
                    "hot_key_cache_ttl": "30s",
                    "hot_key_cache_max_entries": 1024,
                    "hot_key_cache_max_value_size": "64kb",
                    "hot_key_cache_keys": [key],
                    "hot_key_cache_broadcast_enabled": True,
                    "hot_key_cache_broadcast_timeout": "2s",
                },
            )
            with connect(cluster, 0) as writer:
                writer.cmd("SET", key, "v1")
            with connect(cluster, 1) as reader:
                first = reader.cmd("GET", key)
                second = reader.cmd("GET", key)
            if first != "v1" or second != "v1":
                raise vlib.ValidationError("reads = {!r}/{!r}".format(first, second))
            stats = proxy_stats(cluster, 1).get("hot_key_cache") or {}
            if not stats.get("enabled") or stats.get("hits", 0) < 1 or stats.get("stores", 0) < 1:
                raise vlib.ValidationError("proxy-1 hot_key_cache stats do not show a hit: {!r}".format(stats))
            case.step("cached on proxy 1", **{k: stats.get(k) for k in ("enabled", "hits", "misses", "stores")})
            with connect(cluster, 0) as writer:
                writer.cmd("SET", key, "v2")
            deadline = time.time() + 10
            observed = None
            while time.time() < deadline:
                with connect(cluster, 1) as reader:
                    observed = reader.cmd("GET", key)
                if observed == "v2":
                    break
                time.sleep(0.3)
            stats = proxy_stats(cluster, 1).get("hot_key_cache") or {}
            if observed != "v2":
                raise vlib.ValidationError("stale value {!r} after the broadcast; stats={!r}".format(observed, stats))
            case.set(invalidated_within_sec=round(10 - max(0, deadline - time.time()), 2), stats=stats)
        finally:
            restore_all(ctx, SCRIPT)


def case_auth_guard(evidence, ctx):
    with evidence.case(
        "proxy-auth-guard", "N wrong AUTHs lock the source IP; the lock lifts after lock_duration"
    ) as case:
        cluster = ctx["cluster"]
        try:
            restart_all(
                ctx,
                SCRIPT,
                {
                    "codis_acl_enabled": False,
                    "session_auth": "guard-password",
                    "session_auth_bruteforce_enabled": True,
                    "session_auth_bruteforce_max_failures": 3,
                    "session_auth_bruteforce_lock_duration": "2s",
                },
            )
            with connect(cluster, 0) as client:
                errors = []
                for _ in range(3):
                    errors.append(expect_error(case, client, ["AUTH", "wrong"], label="AUTH wrong"))
                locked = expect_error(case, client, ["AUTH", "guard-password"], "too many invalid AUTH", label="AUTH while locked")
                case.step("locked", wrong_errors=errors, locked_error=locked)
                stats = proxy_stats(cluster, 0).get("session_auth_bruteforce") or {}
                if stats.get("locks", 0) < 1 or stats.get("locked_ips") != 1:
                    raise vlib.ValidationError("guard stats after lock: {!r}".format(stats))
                deadline = time.time() + 10
                while time.time() < deadline:
                    time.sleep(0.5)
                    try:
                        if client.cmd("AUTH", "guard-password") == "OK":
                            break
                    except vlib.RedisError:
                        continue
                else:
                    raise vlib.ValidationError("AUTH still locked after lock_duration")
                client.cmd("SET", "guard:after", "ok")
                stats = proxy_stats(cluster, 0).get("session_auth_bruteforce") or {}
                if stats.get("unlocks", 0) < 1:
                    raise vlib.ValidationError("guard stats after unlock: {!r}".format(stats))
                case.set(stats=stats)
        finally:
            restore_all(ctx, SCRIPT)


def case_discovery(evidence, ctx):
    with evidence.case("proxy-discovery", "Cluster and Sentinel client discovery when enabled") as case:
        cluster = ctx["cluster"]
        if not cluster["features"].get("proxy_online"):
            case.blocked("requires online proxies")
            return
        with configured_proxy(ctx, cluster_discovery_enabled=True, sentinel_discovery_enabled=True):
            proxy = cluster["proxies"][0]
            lines = vlib.wait_proxy_registry(cluster)["views"][proxy["addr"]]
            expected = {}
            for line in lines:
                row = line.split()
                expected[row[1].split("@")[0]] = (row[0], row[8])
            with connect(cluster, 0) as client:
                slots = client.cmd("CLUSTER", "SLOTS")
                actual = {"{}:{}".format(node[0], node[1]): (node[2], "{}-{}".format(lo, hi))
                          for lo, hi, node in slots}
                check(actual, expected, "SLOTS vs NODES")
                check(len(slots), len(expected), "slot ranges")
                shards = client.cmd("CLUSTER", "SHARDS")
                check(len(shards), len(expected), "shards")
                for shard in shards:
                    fields = dict(zip(shard[::2], shard[1::2]))
                    node, = fields["nodes"]
                    node = dict(zip(node[::2], node[1::2]))
                    check((node["id"], "{}-{}".format(*fields["slots"])),
                          expected["{}:{}".format(node["endpoint"], node["port"])], "SHARDS vs NODES")
                info = client.cmd("CLUSTER", "INFO")
                check("cluster_state:ok" in info.splitlines(), True, "CLUSTER INFO")
                check(client.cmd("CLUSTER", "KEYSLOT", "{sdk}:key"),
                      binascii.crc_hqx(b"sdk", 0) % 16384, "SDK keyslot")
                for cmd in ("READONLY", "READWRITE"):
                    check(client.cmd(cmd), "OK", cmd)
                for sub in ("get-master-addr-by-name", "get-primary-addr-by-name"):
                    check(client.cmd("SENTINEL", sub, cluster["product"]),
                          [proxy["host"], str(proxy["port"])], sub)
                case.set(nodes=actual, shards=len(shards))


def case_global_queries(evidence, ctx):
    with evidence.case("proxy-global-queries", "same-tag writes, DBSIZE, SCAN and INFO AGGREGATE") as case:
        cluster = ctx["cluster"]
        if len(cluster["groups"]) < 2:
            case.blocked("cross-group queries require at least two groups")
            return
        prefix = "check:" + vlib.new_run_id() + ":"
        # 根据当前 slot 表选两个不同主库，固定的两个标签可能落在同一组。
        owners = {s["id"]: s["group_id"] for s in vlib.topom_stats(cluster)["slots"]}
        tags = {}
        for n in range(4096):
            tag = str(n)
            gid = owners[binascii.crc32(tag.encode()) % 1024]
            if gid:
                tags.setdefault(gid, prefix + "{" + tag + "}")
            if len(tags) == 2:
                break
        if len(tags) != 2:
            raise vlib.ValidationError("cannot find two distinct slot owners")
        (first, same_tag), (second, other_tag) = tags.items()
        a, b, other = same_tag + "a", same_tag + "b", other_tag + "c"
        with configured_proxy(ctx, same_tag_writes_enabled=True, global_dbsize_enabled=True,
                              global_scan_enabled=True, global_info_enabled=True), connect(cluster, 0) as client:
            check(client.cmd("SELECT", 13), "OK", "SELECT")
            size = client.cmd("DBSIZE")
            try:
                check(client.cmd("MSETEX", 2, a, "one", b, "two", "NX", "EX", 60), 1, "MSETEX")
                expect_error(case, client, ["MSETEX", 2, a, "changed", other, "bad"], "CROSSSLOT")
                check(client.cmd("MGET", a, b, other), ["one", "two", None], "no partial write")
                check(client.cmd("SET", other, "three", "EX", 60), "OK", "SET")
                for group in cluster["groups"]:
                    gid = group["gid"]
                    expected = {a: "one" if gid == first else None, b: "two" if gid == first else None,
                                other: "three" if gid == second else None}
                    vlib.verify_values(group["servers"][0], expected, db=13)
                case.set(verified_groups=[first, second])
                check(client.cmd("DBSIZE"), size + 3, "DBSIZE")
                info = client.cmd("INFO", "AGGREGATE", "KEYSPACE").splitlines()
                check(info[:3], ["# Aggregate", "primary_count:{}".format(len(cluster["groups"])),
                                 "slot_count:1024"], "INFO AGGREGATE")
                cursor, seen = "0", set()
                for page in range(1, 2049):
                    cursor, keys = client.cmd("SCAN", cursor, "MATCH", prefix + "*", "COUNT", 100)
                    seen.update(keys)
                    if cursor == "0":
                        break
                else:
                    raise vlib.ValidationError("SCAN did not terminate")
                check(seen, {a, b, other}, "SCAN keys")
                case.set(pages=page, keys=sorted(seen), initial_dbsize=size)
            finally:
                client.cmd("DEL", a, b, other)
            check(client.cmd("DBSIZE"), size, "DBSIZE after cleanup")


def check_stateful(case, ctx, engine):
    cluster = ctx["cluster"]
    log = Path(cluster["proxies"][0]["log"])
    offset = log.stat().st_size
    key = "{state-" + vlib.new_run_id() + "}"
    with configured_proxy(ctx, proxy_engine=engine, proxy_engine_experimental=engine == "reactor",
                          client_extensions_enabled=True, resp3_enabled=True, session_reset_enabled=True,
                          transactions_enabled=True, blocking_commands_enabled=True, client_unblock_enabled=True,
                          pubsub_enabled=True, client_tracking_enabled=True, wait_enabled=True, waitaof_enabled=True):
        if engine == "reactor":
            with log.open("rb") as handle:
                handle.seek(offset)
                startup = handle.read().decode("utf-8", "replace")
            if not re.search(r'proxy_engine = "reactor", [1-9]\d* reactors', startup) or "falling back" in startup:
                raise vlib.ValidationError("reactor startup not confirmed or fell back to legacy")
        with connect(cluster, 0) as client, connect(cluster, 0) as peer:
            for conn in (client, peer):
                check(conn.cmd("SELECT", 13), "OK", "SELECT")
            try:
                # 同一连接流水线中检查握手前后的回复类型和顺序。
                client.send("PING")
                client.send("HELLO", 3, "SETNAME", "validation")
                client.send("GET", key)
                check(client.read_reply(), "PONG", "pipeline PING")
                check(client.read_reply()["proto"], 3, "HELLO")
                check(client.read_reply(), None, "pipeline GET")
                check(client.cmd("CLIENT", "TRACKING", "ON"), "OK", "TRACKING ON")
                check(client.cmd("GET", key), None, "tracked GET")
                check(peer.cmd("SET", key, "v1", "EX", 60), "OK", "invalidation write")
                check(client.read_reply(push=True), ["invalidate", [key]], "invalidation push")
                check(client.cmd("CLIENT", "TRACKING", "OFF"), "OK", "TRACKING OFF")
                hello2 = client.cmd("HELLO", 2)
                check(dict(zip(hello2[::2], hello2[1::2]))["proto"], 2, "HELLO 2")
                check(client.cmd("CLIENT", "GETNAME"), "validation", "connection name")
                case.step("protocol and invalidation", engine=engine)

                check(client.cmd("MULTI"), "OK", "MULTI")
                check(client.cmd("SET", key, "v2", "EX", 60), "QUEUED", "queue SET")
                check(client.cmd("GET", key), "QUEUED", "queue GET")
                check(client.cmd("EXEC"), ["OK", "v2"], "EXEC")
                if all(len(g["servers"]) > 1 for g in cluster["groups"]):
                    if client.cmd("WAIT", 1, 5000) < 1:
                        raise vlib.ValidationError("WAIT did not confirm a replica")
                    if cluster["features"].get("aof"):
                        local, replicas = client.cmd("WAITAOF", 1, 1, 5000)
                        if local != 1 or replicas < 1:
                            raise vlib.ValidationError("WAITAOF did not confirm persistence")
                        case.step("WAIT and WAITAOF", engine=engine, local=local, replicas=replicas)
                check(client.cmd("WATCH", key), "OK", "WATCH")
                peer.cmd("SET", key, "conflict", "EX", 60)
                client.cmd("MULTI")
                check(client.cmd("DEL", key), "QUEUED", "queue DEL")
                check(client.cmd("EXEC"), None, "WATCH conflict")
                check(client.cmd("GET", key), "conflict", "aborted transaction")

                session_id = client.cmd("CLIENT", "ID")
                client.send("BLPOP", key + ":empty", 5)
                deadline = time.monotonic() + 4
                while peer.cmd("CLIENT", "UNBLOCK", session_id, "TIMEOUT") != 1:
                    if time.monotonic() >= deadline:
                        raise vlib.ValidationError("CLIENT UNBLOCK missed the blocked client")
                    time.sleep(0.05)
                check(client.read_reply(), None, "unblocked BLPOP")
                check(peer.cmd("CLIENT", "UNBLOCK", session_id), 0, "completed wait")
                check(client.cmd("SUBSCRIBE", key), ["subscribe", key, 1], "SUBSCRIBE")
                check(peer.cmd("PUBLISH", key, "message"), 1, "PUBLISH")
                check(client.read_reply(), ["message", key, "message"], "subscription")
                check(client.cmd("UNSUBSCRIBE", key), ["unsubscribe", key, 0], "UNSUBSCRIBE")
                check(client.cmd("RESET"), "RESET", "RESET")
                check(client.cmd("CLIENT", "GETNAME"), None, "name after RESET")
                check(client.cmd("CLIENT", "ID"), session_id, "ID after RESET")
                check("db=0" in client.cmd("CLIENT", "INFO").split(), True, "DB after RESET")
                case.step("transactions, blocking, subscription and reset", engine=engine)
            finally:
                peer.cmd("DEL", key)


def case_stateful(evidence, ctx):
    with evidence.case("proxy-stateful", "RESP3, tracking, transactions, write barriers, blocking and pubsub") as case:
        engines = ["legacy"]
        if sys.platform.startswith("linux"):
            engines.append("reactor")
        else:
            evidence.note("Reactor requires Linux epoll, only legacy exercised")
        for engine in engines:
            check_stateful(case, ctx, engine)
        case.set(engines=engines)


CASES = (
    ("proxy-cluster-nodes-all", case_cluster_nodes_all),
    ("proxy-cluster-nodes-modes", case_cluster_nodes_modes),
    ("proxy-cluster-unsupported", case_cluster_unsupported),
    ("proxy-client-list", case_client_list),
    ("proxy-stream-routing", case_stream),
    ("proxy-hot-key-cache", case_hot_key_cache),
    ("proxy-auth-guard", case_auth_guard),
    ("proxy-discovery", case_discovery),
    ("proxy-global-queries", case_global_queries),
    ("proxy-stateful", case_stateful),
)


def build_parser():
    parser = argparse.ArgumentParser(description="Run proxy-side functional checks and write Evidence JSON.")
    parser.add_argument("--repo", help="repository root (default: auto-detected)")
    parser.add_argument("--cluster", required=True, help="path to cluster.json")
    parser.add_argument("--output", help="evidence path (default: <repo>/.runtime/realmachine/run_proxy_functions-<run-id>.json)")
    vlib.add_case_selection(parser, CASES)
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    repo = vlib.find_repo(args.repo)
    cluster_path = Path(args.cluster).expanduser().resolve()
    cluster = vlib.load_cluster(cluster_path)
    output = (
        Path(args.output).expanduser().resolve()
        if args.output
        else repo / ".runtime" / "realmachine" / "run_proxy_functions-{}.json".format(vlib.new_run_id())
    )
    ctx = {
        "repo": repo,
        "cluster": cluster,
        "cluster_path": cluster_path,
        "bin_dir": Path(cluster["bin_dir"]),
        "original_config": {p["index"]: Path(p["conf"]).read_text(encoding="utf-8") for p in cluster["proxies"]},
    }
    evidence = vlib.Evidence(SCRIPT, FEATURE, SCOPE, cluster_path=str(cluster_path))
    evidence.attach_repo(repo)
    evidence.note("config-file features are exercised by rewriting proxy TOML and restarting proxies; original values restored per case")

    def run():
        for case_id, fn in CASES:
            if args.only and case_id not in args.only:
                continue
            if case_id in args.skip:
                with evidence.case(case_id, fn.__name__) as case:
                    case.skip("--skip")
                continue
            if not cluster["proxies"] or (fn in (case_stream, case_hot_key_cache) and len(cluster["proxies"]) < 2):
                with evidence.case(case_id, fn.__name__) as case:
                    case.blocked("not enough proxies for this case")
                continue
            fn(evidence, ctx)
        return evidence.exit_code()

    return vlib.main_guard(evidence, run, output)


if __name__ == "__main__":
    sys.exit(main())
