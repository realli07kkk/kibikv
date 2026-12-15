"""在真实管理链路上验证独立的入口证书与重启轮换。"""

import hashlib
import ssl

import vlib
from operations.certificates import Authority, fingerprint, https
from operations.lab import HOST, connect, equal, require, wait

NEEDS_OPENSSL = True


def prepare(lab):
    lab.setup(flags=("--no-fe",))


def refused(probe):
    try:
        probe()
    except (ssl.SSLError, ConnectionResetError):
        return
    raise vlib.ValidationError("missing client certificate accepted")


def ingress(lab, case):
    """FE、Dashboard、Proxy 管理面和业务端双向 TLS，重启轮换并比对指纹。"""
    management = Authority(lab.root, "management")
    business = Authority(lab.root, "business")
    client = management.issue("management-client")
    context = management.context(client)
    application = business.context(business.issue("app-client"))
    dashboard = management.issue("dashboard")
    admin_env = management.environment(client, "KIBIKV_PROXY_ADMIN_TLS")
    callers = management.environment(client)
    lab.replace("dashboard", management.files(dashboard), env=admin_env)
    port = lab.dashboard["port"]
    model = https(port, context, "/api/topom/model")[0]
    equal((model["tls"]["sha256"], model["tls"]["mutual"]), (fingerprint(dashboard), True), "dashboard TLS")
    refused(lambda: https(port, management.context(), "/api/topom/model"))
    fe, fe_port = management.issue("frontend"), vlib.free_port()
    lab.start("frontend", [lab.bin / "kibikv-fe", f"--listen={HOST}:{fe_port}",
                           "--assets-dir=" + str(lab.bin / "assets"), "--tls-cert-file=" + fe[0],
                           "--tls-key-file=" + fe[1], "--tls-client-ca-file=" + management.ca,
                           *lab.cluster["coordinator"]["connection_args"]], env=callers)
    vlib.wait_tcp(f"{HOST}:{fe_port}")
    status = https(fe_port, context, "/console/tls")[0]
    equal((status["listener"]["sha256"], status["dashboard_https"]), (fingerprint(fe), True), "FE TLS")
    refused(lambda: https(fe_port, management.context(), "/list"))
    wait("FE discovery", lambda: lab.product in https(fe_port, context, "/list")[0])
    forwarded = https(fe_port, context, "/api/topom/model?forward=" + lab.product)[0]
    equal(forwarded["tls"]["sha256"], fingerprint(dashboard), "FE to Dashboard")

    def rotate(index, generation):
        node = lab.proxies[index]
        name = f"proxy-{index}-{generation}"
        service, admin = business.issue(name), management.issue(name + "-admin")
        lab.replace("proxy", {**business.files(service), **management.files(admin, "admin_tls")},
                    index=index, env=callers)
        wait("encrypted proxy online", lambda: https(node["admin_port"], context, "/proxy/stats")[0]["online"])
        model = https(node["admin_port"], context, "/api/proxy/model")[0]
        equal(model["admin_tls"]["sha256"], fingerprint(admin), "Proxy admin fingerprint")
        equal(model["tls"]["sha256"], fingerprint(service), "Proxy frontend fingerprint")
        refused(lambda: https(node["admin_port"], management.context(), "/proxy/stats"))
        with connect(dict(node, tls_context=application)) as client:
            equal(client.cmd("PING"), "PONG", "mTLS PING")
            equal(hashlib.sha256(client.sock.getpeercert(binary_form=True)).hexdigest(), fingerprint(service),
                  "served leaf")
        return fingerprint(service)

    old = rotate(0, 1)
    rotate(1, 1)
    first, second = [dict(p, tls_context=application) for p in lab.proxies]
    with connect(first) as conn:
        equal(conn.cmd("SET", "ops:tls", "secure"), "OK", "TLS write")
    new = rotate(0, 2)
    require(old != new, "leaf unchanged after restart")
    for node in (first, second):
        with connect(node) as conn:
            equal(conn.cmd("GET", "ops:tls"), "secure", "TLS read after rotation")
    def no_identity():
        with connect(dict(first, tls_context=business.context())) as conn:
            conn.cmd("PING")
    refused(no_identity)
    case.set(old_sha256=old, new_sha256=new, mutual=["dashboard", "fe", "proxy", "proxy-admin"])


CASES = (("ops-ingress-tls", ingress),)
