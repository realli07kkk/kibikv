"""私有 Console 账号和服务子密钥，签名链路上的审计和 Proxy 滚动部署。"""

from http.cookies import SimpleCookie
import json
import secrets
import subprocess
from urllib.parse import urlencode

import vlib
from operations.certificates import Authority, https
from operations.lab import HOST, command, connect, equal, private_json, redis_error, require, wait
from operations.monitoring import task, wait_task

NEEDS_OPENSSL = True


class Session:
    def __init__(self, lab):
        self.lab = lab
        self.cookie = None

    def request(self, path, body=None, *, method=None, status=200):
        headers = {"X-Codis-Console": "1"}
        if self.cookie:
            headers["Cookie"] = self.cookie
        result, hdr = https(self.lab.console_port, self.lab.context, path, body=body, headers=headers,
                            status=status, method=method or ("GET" if body is None else "PUT"))
        return result, hdr

    def login(self, name, password):
        _, hdr = self.request("/console/login", dict(name=name, password=password), method="POST")
        cookies = SimpleCookie(hdr["Set-Cookie"])
        equal(len(cookies), 1, "session cookie count")
        cookie = next(iter(cookies.values()))
        require(cookie["secure"] and cookie["httponly"] and cookie["samesite"].lower() == "strict",
                "session cookie flags missing")
        self.cookie = cookie.OutputString(attrs=[])
        equal(self.request("/console/me")[0]["name"], name, "session identity")
        return self

    def api(self, path, body=None, *, query=None, status=200):
        forward = urlencode(dict(forward=self.lab.product, **(query or {})))
        url = "/api/topom/" + path + "/" + self.lab.cluster["xauth"] + "?" + forward
        return self.request(url, body, status=status)[0]


def prepare(lab):
    lab.account = lab.root / "console"
    lab.password = secrets.token_hex(16)
    subprocess.run([lab.bin / "kibikv-console", "--init-console=" + str(lab.account)],
                   input=(lab.password + "\n").encode(), check=True, capture_output=True, timeout=15)
    lab.ca = Authority(lab.root)
    cert, key = lab.ca.issue("console")
    lab.context = lab.ca.context()
    audited = dict(audit_enabled=True, audit_directory=str(lab.root / "audit"))
    lab.setup(flags=("--no-console",), core=dict(audited, tasks_enabled=True, tasks_directory=str(lab.root / "tasks")),
              proxy=dict(audited, proxy_rollout_enabled=True))
    # 升级预检要求 Action 为空。只收尾建群时已验证成功的复制动作。
    for group in vlib.topom_stats(lab.cluster)["group"]["models"]:
        for member in group["servers"]:
            if member.get("action", {}).get("state") == "synced":
                lab.admin("--sync-action", "--remove", "--addr=" + member["server"])
    lab.manifest = lab.root / "rollout.json"
    lab.replace("core", dict(console_gateway_key_file=str(lab.account / "gateway.key"),
                                  proxy_rollout_file=str(lab.manifest)))
    lab.cli_env = {"KIBIKV_CORE_KEY_FILE": str(lab.account / "codis-admin.key")}
    lab.cli = [lab.bin / "kibikv-admin", "--core=" + lab.core["addr"], "--slots-status"]
    wait("signed core CLI", lambda: vlib.run(lab.cli, env=lab.cli_env, check=False)["returncode"] == 0)
    lab.console_port = vlib.free_port()
    lab.start("console", [lab.bin / "kibikv-console", f"--listen={HOST}:{lab.console_port}",
                          "--assets-dir=" + str(lab.bin / "assets"), "--console-auth-dir=" + str(lab.account),
                          "--tls-cert-file=" + cert, "--tls-key-file=" + key,
                          *lab.cluster["coordinator"]["connection_args"]])
    vlib.wait_tcp(f"{HOST}:{lab.console_port}", timeout=15)
    lab.admin_session = Session(lab).login("admin", lab.password)
    wait("Console product discovery", lambda: lab.product in lab.admin_session.request("/list")[0])


def console(lab, case):
    """未登录拒绝、按产品读写分权、修订失效、服务签名和退出。"""
    admin = lab.admin_session
    reader = Session(lab)
    reader.request("/list", status=401)
    equal(vlib.topom_json(lab.cluster, "GET", "/topom")[0], 403, "unsigned core")
    slots = json.loads(vlib.run(lab.cli, env=lab.cli_env, truncate=False)["stdout"])
    equal(len(slots), 1024, "signed CLI")
    revision = admin.request("/console/accounts")[0]["revision"]
    password = secrets.token_hex(16)
    change = dict(operation="save", expected_revision=revision, password=password,
                  account=dict(name="observer", grants={lab.product: "reader"}))
    admin.request("/console/accounts", change)
    admin.request("/console/accounts", change, status=409)
    reader.login("observer", password)
    equal(reader.request("/list")[0], [lab.product], "visible products")
    reader.request("/topom?forward=unassigned", status=403)
    reader.request("/console/accounts", status=403)
    equal(len(reader.api("stats")["slots"]), 1024, "authorized read")
    reader.api("proxy/qps-limit", dict(limit=2000), status=403)
    admin.request("/console/accounts", dict(operation="save", expected_revision=revision + 1,
                                           account=dict(name="observer", grants={lab.product: "operator"})))
    reader.request("/list", status=401)
    reader.login("observer", password)
    reader.api("proxy/qps-limit", dict(limit=2000))
    reader.api("proxy/qps-limit", dict(limit=0))
    reader.request("/console/logout", method="POST")
    reader.request("/list", status=401)
    case.set(roles=["reader", "operator"], unsigned=403, signed_slots=len(slots), expired_session=401)


def audit(lab, case):
    """读取 Console 登录、签名拒绝、管理员变更和 Proxy 写审计，验证导出与脱敏。"""
    admin = lab.admin_session
    equal(vlib.topom_json(lab.cluster, "GET", "/topom")[0], 403, "unsigned core")
    admin.api("proxy/qps-limit", dict(limit=3000))
    name, payload = "ops:private:" + secrets.token_hex(8), secrets.token_hex(24)
    with connect(lab.proxies[0]) as client:
        equal(client.cmd("SELECT", 5), "OK", "audit DB")
        equal(client.cmd("SET", name, payload), "OK", "audited write")

    def records():
        page = admin.api("audit", query=dict(limit=200))
        items = page["records"] or []
        if (any(x["operation"] == "console_auth" and x["code"] == "403" for x in items)
                and any(x["operation"] == "PUT /api/topom/proxy/qps-limit" and x["user"] == "admin"
                        and "qps=3000" in x.get("after", "") for x in items)
                and any(x["kind"] == "request" and x["operation"] == "SET" and x["db"] == 5 for x in items)):
            return page

    page = wait("management and request records", records, timeout=12)
    equal((page["incomplete"], len(page["sources"])), (False, 3), "audit source coverage")
    log = admin.request("/console/audit")[0]
    require(any(x["operation"] == "login" and x["user"] == "admin" and x["outcome"] == "ok"
                for x in log["records"]), "missing login")
    raw = admin.api("audit", query=dict(kind="request", operation="SET", db=5, format="jsonl"))
    rows = [raw] if isinstance(raw, dict) else [json.loads(line) for line in raw.splitlines()]
    equal(len(rows), 1, "filtered JSONL records")
    row = rows[0]
    require(row["write"] and row["key_id"] and row["key_count"] == 1 and row["outcome"] == "ok",
            "audit key fingerprint missing")
    text = json.dumps([log, page, rows])
    require(all(s not in text for s in (name, payload, lab.password)), "audit exposed raw input")
    admin.api("proxy/qps-limit", dict(limit=0))
    case.set(sources=3, exported=len(rows), redacted=True)


def rollout(lab, case):
    """执行同代双构建升级，验证摘流失败处置、受控排空、新进程与摘要。"""
    api = lab.admin_session.api
    node, survivor = lab.proxies
    candidate = lab.root / "kibikv-proxy"
    vlib.run(["go", "build", "-tags", "cgo_jemalloc", "-ldflags=-buildid=" + lab.product,
              "-o", candidate, "./cmd/proxy"], cwd=lab.repo, timeout=600)
    digest = vlib.sha256_file(candidate)
    hook = lab.root / "deploy"
    # Hook 不执行用户提供的命令。安装由持有 PID 清单的脚本执行，双方仅交换标记。
    hook.write_text("""#!/bin/sh
set -eu
[ "$#" = 5 ] && [ "$2" = "$(cat product)" ] && [ "$3" = "$(cat token)" ] &&
    [ "$4" = "$(cat digest)" ] && [ -n "$5" ] || exit 1
printf '%s %s\\n' "$1" "$5" >> phases
case "$1" in
    prepare) ;;
    withdraw) [ ! -f reject ] && touch withdrawn || exit 1 ;;
    install)
        [ -f withdrawn ] || exit 1
        touch installing
        while [ ! -f installed ]; do sleep 1; done ;;
    restore) [ -f installed ] && touch restored || exit 1 ;;
    *) exit 1 ;;
esac
""")
    hook.chmod(0o700)
    private_json(lab.manifest, dict(hook=str(hook), sha256=digest, min_online=1, drain_seconds=12,
                                    verify_seconds=30, soak_seconds=2))
    plan = api("tasks/rollout")
    equal((plan["available"], plan["digest"]), (2, digest), "upgrade preview")
    original = next(n for n in plan["nodes"] if n["address"] == node["addr"])
    token = original["token"]
    require(original["artifact"] != digest, "same artifact")
    for key, value in dict(product=lab.product, token=token, digest=digest).items():
        (lab.root / key).write_text(value)

    def create(name):
        fresh = api("tasks/rollout")
        spec = dict(kind="proxy-rollout", targets=[token], plan_digest=fresh["plan_digest"], digest=digest)
        api("tasks", dict(action="create", id=name, spec=spec))

    reject = lab.root / "reject"
    reject.touch()
    create("ops-reject")
    review = wait_task(api, "ops-reject", "review")
    require(not (lab.root / "installing").exists(), "unexpected install after failed withdraw")
    equal(command(node, "PING"), "PONG", "old process reachable")
    reject.unlink()
    equal(task(api("tasks", dict(action="ack", id=review["id"], version=review["version"])),
               review["id"])["state"], "closed", "review acknowledged")
    with connect(node) as active:
        equal(active.cmd("SET", "ops:release", "before"), "OK", "pre-upgrade write")
        create("ops-rollout")
        wait("proxy draining", lambda: any(p["token"] == token and p["status"] == "draining"
                                           for p in api("tasks/rollout")["nodes"]), timeout=10)
        with connect(node) as incoming:
            redis_error(incoming, "proxy draining", "PING")
        equal(active.cmd("GET", "ops:release"), "before", "existing session during drain")
        require(not (lab.root / "installing").exists(), "installed before drain")
    wait("install hook", lambda: (lab.root / "installing").exists(), timeout=15)
    equal(command(survivor, "GET", "ops:release"), "before", "remaining capacity")
    env = {"KIBIKV_CORE_KEY_FILE": str(lab.account / "codis-proxy.key")}
    lab.replace("proxy", {}, binary=candidate, env=env)
    vlib.wait_proxy_online(node["admin_addr"], timeout=25)
    equal(command(node, "GET", "ops:release"), "before", "replacement read")
    (lab.root / "installed").touch()
    wait_task(api, "ops-rollout", timeout=45)
    current = next(n for n in api("tasks/rollout")["nodes"] if n["token"] == token)
    equal((current["status"], current["artifact"]), ("ready", digest), "new process digest")
    phases = [s.split() for s in (lab.root / "phases").read_text().splitlines()]
    equal([p[0] for p in phases], ["prepare", "withdraw", "prepare", "withdraw", "install", "restore"],
          "hook sequence")
    require(phases[-1][1] != phases[-2][1] and (lab.root / "restored").exists(), "boot identity unchanged")
    equal(command(node, "SET", "ops:release", "after"), "OK", "restored write")
    equal(command(survivor, "GET", "ops:release"), "after", "peer read")
    case.set(previous=original["artifact"], current=digest, review="closed", boot_changed=True)


CASES = (("ops-console", console), ("ops-audit", audit), ("ops-rollout", rollout))
