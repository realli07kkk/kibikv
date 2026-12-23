"""使用 BUILD_TLS=yes 的同版本内核。所有受测后端都禁用明文端口。"""

from pathlib import Path
import shutil

import vlib
from env.setup_cluster import wait_dashboard_ready
from migration.run_migration import check_report, create, jobs, wait_job
from operations.certificates import Authority, fingerprint
from operations.lab import command, equal, require, wait
from operations.topology import settled
from operations.transfer import cleanup
from rdb.run_rdb_analysis import RdbApi, wait_job as wait_analysis

NEEDS_OPENSSL = True
NEEDS_TLS_SERVER = True


def options(authority, name, *, mutual=True, sentinel=False):
    cert, key = authority.issue(name)
    lines = [f'tls-cert-file "{cert}"', f'tls-key-file "{key}"', f'tls-ca-cert-file "{authority.ca}"',
             "tls-auth-clients " + ("yes" if mutual else "no"), "tls-replication yes"]
    if not sentinel:
        lines.append("tls-cluster yes")
    return lines


def prepare(lab):
    lab.binary = vlib.require_valkey_server(Path(lab.tls_server))
    ca = lab.backend_ca = Authority(lab.root)
    lab.external = Authority(lab.root, "external")
    lab.setup(dashboard=dict(data_migration_external_tls_ca_file=lab.external.ca))
    context = lab.backend_context = ca.context(ca.issue("test-client"))
    # 保留原来的四个地址、复制关系、目录和 PID 清单。所有配置只写本轮临时目录。
    secured = []
    for group in lab.groups:
        servers = []
        for node in group["servers"]:
            name = f"server-{node['port']}"
            stopped = vlib.stop_pid(node["pid"], name, expect_prefix=vlib.server_guards(node))
            equal(stopped["status"], "stopped", name)
            tls = options(ca, name)
            with open(node["conf"], "a", encoding="utf-8") as out:
                out.write("\n".join(["port 0", f"tls-port {node['port']}", *tls]) + "\n")
            proc = lab.start(name, [lab.binary, node["conf"]])
            node["pid"] = proc.pid
            vlib.save_cluster(lab.cluster, lab.path)
            wait(name, lambda: vlib.port_is_open(node["port"]) or not proc.is_running(), timeout=10)
            require(proc.is_running(), f"TLS startup failed for {name}")
            secured_node = dict(node, tls_context=context)
            equal(command(secured_node, "PING"), "PONG", "encrypted PING")
            servers.append(secured_node)
        secured.append(dict(group, servers=servers))
    lab.groups = secured
    lab.mirror = lab.server("mirror", binary=lab.binary, tls_context=context, extra=options(ca, "mirror"))
    lab.peers = {}

    def config(name):
        backend = ca.issue(name)
        lab.peers[name] = backend
        return {**ca.files(backend, "backend_tls", outbound=True),
                **ca.files(ca.issue(name + "-sentinel"), "sentinel_tls", outbound=True)}

    lab.replace("dashboard", config("dashboard"))
    wait_dashboard_ready(lab.repo, lab.dashboard["port"])
    for i, node in enumerate(lab.proxies):
        settings = config(f"proxy-{i}")
        settings.update(ca.files(ca.issue(f"proxy-{i}-mirror"), "mirror_tls", outbound=True),
                        mirror_enabled=True, mirror_addr=lab.mirror["addr"])
        lab.replace("proxy", settings, index=i)
        vlib.wait_proxy_online(node["admin_addr"], timeout=40)
    vlib.wait_groups_synced(lab.cluster, timeout=45)


def backend(lab, case):
    """加密后端读写、复制、镜像、HTTPS RDB、半异步迁移 slot 及 Sentinel 监控。"""
    slot = 42
    key = lab.keys("ops:encrypted", [slot])[0]
    equal(command(lab.proxies[0], "SET", key, "secret-value"), "OK", "encrypted SET")
    for server in [*lab.groups[0]["servers"], lab.mirror]:
        wait("replica and mirror", lambda: command(server, "GET", key) == "secret-value")
    equal(command(lab.master(), "SAVE"), "OK", "save")
    api = RdbApi(lab.dashboard["addr"], lab.cluster["xauth"])
    status, job = api.remote_fetch(lab.master()["addr"], {})
    equal(status, 200, "RDB over HTTPS")
    analysis = wait_analysis(api, job["id"], 40)
    require(analysis["status"] == "done" and analysis["source"].startswith("remote-https:")
            and analysis["objects_read"] >= 1, "unconfirmed HTTPS RDB")
    lab.admin("--slot-action", "--create", f"--sid={slot}", "--gid=2")
    settled(lab, slot, 2)
    equal(command(lab.master(), "EXISTS", key), 0, "encrypted source drained")
    for node in (lab.master(2), lab.proxies[1]):
        equal(command(node, "GET", key), "secret-value", "TLS migration result")
    sentinel = lab.server("sentinel", binary=lab.binary, sentinel=True, tls_context=lab.backend_context,
                          extra=options(lab.backend_ca, "sentinel", sentinel=True))
    lab.api("sentinels/add", {}, suffix="/" + sentinel["addr"])
    lab.api("sentinels/resync-all", {})
    name = lab.product + "-2"
    primary = command(sentinel, "SENTINEL", "GET-PRIMARY-ADDR-BY-NAME", name)
    equal(":".join(primary), lab.master(2)["addr"], "encrypted sentinel primary")
    wait("Sentinel replica discovery", lambda: len(command(sentinel, "SENTINEL", "REPLICAS", name)) == 1)
    validate_probes(lab, "sentinel", {}, {sentinel["addr"]})
    case.set(transport="mTLS", slot=slot, mirror=True, replication=True, rdb="HTTPS", sentinel=True)


def profile(lab, scope, query):
    view = lab.api("parameters/tls", query=query)
    return next(p for p in view["profiles"] if p["scope"] == scope)


def validate_probes(lab, scope, query, addresses):
    previous = profile(lab, scope, query)
    require(previous["enabled"] and len(previous["trust"]) == 64, "loaded trust store")
    request = dict(action="probe", scope=scope, before=previous["generation"])
    checked = lab.api("parameters/tls", request, query=query)
    require(checked["ready"] and not checked["applied"], "handshake preflight")
    equal(checked["candidate"]["trust"], vlib.sha256_file(lab.backend_ca.ca), "candidate trust store")
    equal({p["address"] for p in checked["probes"]}, addresses, "probe targets")
    for p in checked["probes"]:
        require(p["status"] == "ok" and p["protocol"] in ("TLS 1.2", "TLS 1.3")
                and len(p["server"]["sha256"]) == 64, "missing peer TLS evidence")
    return checked


def rotation(lab, case):
    """Dashboard 和 Proxy 拒绝错误信任与旧凭据，热加载新外连身份并再次握手。"""
    models = vlib.topom_stats(lab.cluster)["proxy"]["models"]
    token = next(p["token"] for p in models if p["proxy_addr"] == lab.proxies[0]["addr"])
    masters = {g["servers"][0]["addr"] for g in lab.groups}
    servers = {n["addr"] for g in lab.groups for n in g["servers"]}
    validate_probes(lab, "mirror", dict(proxy=token), {lab.mirror["addr"]})
    trust_path = Path(lab.backend_ca.ca)
    original = trust_path.read_bytes()
    next_bundle = original + b"\n" + Path(Authority(lab.root, "rollover").ca).read_bytes()
    for name, query, endpoints in (("dashboard", {}, servers), ("proxy-0", dict(proxy=token), masters)):
        current = profile(lab, "backend", query)
        previous = current["generation"]
        equal(current["client"]["sha256"], fingerprint(lab.peers[name]), "loaded client")
        request = dict(scope="backend", action="probe", before=previous)
        # 错误的候选信任库不得破坏进程内仍在使用的身份。
        try:
            trust_path.write_bytes(Path(lab.external.ca).read_bytes())
            bad = lab.api("parameters/tls", request, query=query)
            require(not bad["ready"] and not bad["applied"]
                    and {p["status"] for p in bad["probes"]} == {"untrusted"}, "wrong CA accepted")
        finally:
            trust_path.write_bytes(next_bundle)
        equal(profile(lab, "backend", query)["generation"], previous, "failed probe changed identity")
        new = lab.backend_ca.issue(name + "-next")
        for src, dst in zip(new, lab.peers[name]):
            shutil.copyfile(src, dst)
        checked = validate_probes(lab, "backend", query, endpoints)
        candidate = checked["candidate"]
        equal(candidate["client"]["sha256"], fingerprint(new), "candidate identity")
        require(candidate["generation"] != previous and candidate["trust"] != current["trust"],
                "generation or trust unchanged")
        apply = dict(request, action="reload", checked_at=checked["checked_at"], confirm="RELOAD",
                     proof=checked["proof"])
        # Dashboard 对下游 Proxy 的错误只返回统一提示，两种拒绝都要核对进程的实际代际。
        proxy_error = "proxy TLS operation unconfirmed" if query else None
        lab.api("parameters/tls", dict(apply, proof="0" * 64), query=query,
                expected_error=proxy_error or "TLS files or endpoints changed")
        equal(profile(lab, "backend", query), current, "invalid proof changed active profile")
        result = lab.api("parameters/tls", apply, query=query)
        require(result["ready"] and result["applied"], "reload not confirmed")
        equal(profile(lab, "backend", query), candidate, "active generation")
        lab.api("parameters/tls", apply, query=query, expected_error=proxy_error or "TLS profile changed")
        equal(profile(lab, "backend", query), candidate, "stale proof changed active profile")
        validate_probes(lab, "backend", query, endpoints)
        case.step(name, targets=len(endpoints), sha256=fingerprint(new))
    equal(command(lab.proxies[0], "SET", "ops:post-tls", "after"), "OK", "write after reload")
    equal(command(lab.proxies[1], "GET", "ops:post-tls"), "after", "peer read")


def migration_tls(lab, case):
    """独立外部 CA，拒绝错误证书，验证两端 TLS 全量迁移及终态逐键校验。"""
    def external(name, authority):
        return lab.server(name, binary=lab.binary, tls_context=authority.context(),
                          extra=options(authority, name, mutual=False))

    source = external("source", lab.external)
    target = external("target", lab.external)
    wrong = external("untrusted", lab.backend_ca)
    equal(command(source, "SET", "ops:protected", "value"), "OK", "source")
    spec = dict(name="external-tls", mode="scan",
                source=dict(kind="standalone", address=source["addr"], tls=True),
                target=dict(kind="standalone", address=target["addr"], tls=True))
    for address, expected in ((wrong["addr"], "failed"), (source["addr"], "passed")):
        request = dict(spec, source=dict(spec["source"], address=address))
        code, result = vlib.topom_json(lab.cluster, "POST", "/api/topom/data-migration/preflight/{xauth}",
                                       request, timeout=60)
        equal((code, result["state"]), (200, expected), "external CA check")
        equal(command(target, "DBSIZE"), 0, "read-only preflight")
    equal(jobs(lab.cluster), [], "preflight created jobs")
    job_id = create(lab.cluster, spec)
    lab.callback(cleanup, lab.cluster, job_id)
    detail = wait_job(lab.cluster, job_id, timeout=90)
    equal(detail["state"], "succeeded", "TLS migration")
    for side in ("source", "target"):
        require(detail[side]["tls_verify"] and lab.external.ca not in str(detail[side]), "endpoint trust")
    equal(command(target, "GET", "ops:protected"), "value", "target")
    result = check_report(lab.cluster, job_id, 1, "scan")
    case.set(wrong_ca_rejected=True, verified_endpoints=2, equal_keys=result["equal"])


CASES = (("tls-backend", backend), ("tls-reload", rotation), ("tls-migration", migration_tls))
