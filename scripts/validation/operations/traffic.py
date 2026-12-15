"""治理策略、读路由和原生 ACL。观察、执行和反例都用真实业务连接。"""

import secrets
import time

import vlib
from operations.lab import HOST, command, connect, equal, redis_error, require, wait


def prepare(lab):
    lab.setup(proxy=dict(pubsub_enabled=True))


class Policy:
    def __init__(self, lab, kind):
        self.lab = lab
        self.kind = kind
        self.base = self.read()["revision"]
        self.revision = self.base
        self.canary = self.node()["token"]

    def read(self, body=None):
        return self.lab.api("policies", body, suffix="/" + self.kind)

    def node(self, index=0):
        address = self.lab.proxies[index]["addr"]
        return next(n for n in self.read()["proxies"] if n["address"] == address)

    def counter(self, name):
        return next(c for c in self.node()["counters"] if c["id"] == name)

    def update(self, **change):
        view = self.read(dict(expected_revision=self.revision, **change))
        self.revision += 0 if change.get("retry") else 1
        equal(view["revision"], self.revision, "policy revision")
        equal(len(view["proxies"]), 2, "policy node count")
        for node in view["proxies"]:
            equal((node["status"], node["revision"]), ("ready", self.revision), "policy receipt")
        return view

    def clear(self):
        self.update(rollback=self.base)
        equal(self.read()["rules"], [], "rollback rules")


def policy_rollout(lab, case):
    """单节点观察和执行，检查另一个节点、补发保留计数与回滚。"""
    policy = Policy(lab, "rate-limit")
    key = "ops:canary"
    rule = dict(id="canary", mode="observe", targets=[policy.canary], max_request=1,
                match=dict(key=key, key_type="exact", command="SET"))
    first, second = lab.proxies
    policy.update(rules=[rule])
    equal(command(first, "SET", key, "one"), "OK", "observe")
    equal(policy.counter("canary")["would_reject"], 1, "observed refusal")
    policy.update(rules=[dict(rule, mode="enforce")])
    with connect(first) as client:
        redis_error(client, "rate limit exceeded", "SET", key, "bad")
    equal(command(second, "GET", key), "one", "rejected write")
    equal(command(second, "SET", key, "two"), "OK", "untargeted proxy")
    before = policy.counter("canary")
    equal(before["rejected"], 1, "canary rejection")
    policy.update(retry=True)
    equal(policy.counter("canary")["rejected"], 1, "retry retains counters")
    policy.clear()
    equal(command(first, "SET", key, "three"), "OK", "released")
    equal(command(second, "GET", key), "three", "read after rollback")
    case.set(observed=1, rejected=before["rejected"], revision=policy.revision)


def limits(lab, case):
    """逐维排除误匹配，验证 QPS、上行拒绝和下行延迟。"""
    policy = Policy(lab, "rate-limit")
    key = lab.keys("ops:limit")[0]
    match = dict(source=HOST, user="default", db=3, command="SET", key=key, key_type="exact", slot=0, group=1)
    rule = dict(id="admission", mode="enforce", match=match, input_bps=8)
    misses = dict(source="192.0.2.0/24", user="another", db=4, command="GET", key=key + "x", slot=1, group=2)
    with connect(lab.proxies[0]) as client:
        equal(client.cmd("SELECT", 3), "OK", "test DB")
        for name, value in misses.items():
            policy.update(rules=[dict(rule, match={**match, name: value})])
            equal(client.cmd("SET", key, "before"), "OK", f"mismatched {name}")
            equal(policy.counter("admission")["matched"], 0, name)
        policy.update(rules=[rule])
        redis_error(client, "rate limit exceeded", "SET", key, "after")
        equal(client.cmd("GET", key), "before", "ingress rejection")
        equal(policy.counter("admission")["rejected"], 1, "input limit")
        policy.update(rules=[dict(id="qps", mode="enforce", match=match, qps=1, burst=1)])
        client.send("SET", key, "z" * 4096)
        client.send("SET", key, "second")
        equal(client.read_reply(), "OK", "first token")
        try:
            client.read_reply()
        except vlib.RedisError as err:
            require("rate limit exceeded" in str(err), f"QPS: {err}")
        else:
            raise vlib.ValidationError("QPS burst exceeded")
        policy.update(rules=[dict(id="output", mode="enforce", match=dict(match, command="GET"), output_bps=100)])
        start = time.monotonic()
        equal(client.cmd("GET", key), "z" * 4096, "delayed value")
        delay = time.monotonic() - start
        stats = policy.counter("output")
        equal((stats["delayed"], stats["capped"]), (1, 1), "egress cap")
        require(delay >= 0.18, "egress delay missing")
    # 七组反例加三次发布已超出八个历史版本，显式清空本组规则。
    policy.update(rules=[])
    case.set(dimensions=list(misses), delayed_ms=round(delay * 1000), output_bytes=stats["output"])


def admission(lab, case):
    """地址组白名单试算、定向拒绝、连接名额回收和速率恢复。"""
    policy = Policy(lab, "access-control")
    first, second = lab.proxies
    rules = [dict(id="local", action="group", sources=[HOST]),
             dict(id="allow", action="whitelist", mode="enforce", groups=["local"]),
             dict(id="deny", action="deny", mode="enforce", groups=["local"], priority=10,
                  targets=[policy.canary])]
    for ip, expected in ((HOST, [False, True]), ("192.0.2.1", [False, False])):
        code, data = vlib.topom_json(lab.cluster, "POST", "/api/topom/access-preview/{xauth}",
                                     dict(ip=ip, rules=rules))
        equal(code, 200, "IP preview")
        equal([data[policy.node(n)["token"]]["allowed"] for n in (0, 1)], expected, "allow list")
    equal(policy.read()["revision"], policy.base, "non-mutating preview")
    with connect(first) as existing:
        equal(existing.cmd("PING"), "PONG", "established")
        policy.update(rules=rules)
        with connect(first) as client:
            redis_error(client, "access denied", "PING")
        equal(existing.cmd("PING"), "PONG", "existing connection survives")
        equal(command(second, "PING"), "PONG", "allowed node")
    policy.clear()
    policy = Policy(lab, "connection-limit")
    rule = dict(id="per-ip", source=HOST, mode="enforce", targets=[policy.canary])
    policy.update(rules=[dict(rule, max_online=1)])
    with connect(first) as existing:
        equal(existing.cmd("PING"), "PONG", "online token")
        with connect(first) as client:
            redis_error(client, "connection limit exceeded", "PING")
    equal(policy.counter("per-ip")["rejected"], 1, "concurrent connection limit")
    equal(command(first, "PING"), "PONG", "connection released")
    policy.update(rules=[dict(rule, new_per_second=1, burst=1)])
    equal(command(first, "PING"), "PONG", "first connection")
    with connect(first) as client:
        redis_error(client, "connection limit exceeded", "PING")
    equal(policy.counter("per-ip")["rejected"], 1, "connection rate limit")
    time.sleep(1.05)
    equal(command(first, "PING"), "PONG", "token restored")
    policy.clear()
    case.set(preview_ips=2, refused=["access", "max_online", "new_per_second"])


def routing(lab, case):
    """核实真实读副本、同连接写后读主、无副本时回主及严格拒绝。"""
    policy = Policy(lab, "read-routing")
    replica = lab.groups[0]["servers"][1]
    key = lab.keys("ops:routing")[0]
    rule = dict(id="read", mode="enforce", match=dict(command="GET", key=key, key_type="exact"),
                route="prefer_replica", primary_after_write_ms=3000, max_lag_bytes=1048576)

    def replicas(enabled):
        lab.admin("--replica-groups", "--gid=1", "--addr=" + replica["addr"], "--enable" if enabled else "--disable")
        lab.admin("--resync-group", "--all")
        vlib.wait_groups_synced(lab.cluster)

    def reads():
        return policy.counter("read")["reads"]

    replicas(True)
    equal(command(lab.proxies[0], "SET", key, "one"), "OK", "seed")
    vlib.verify_values(replica, {key: "one"}, timeout=10)
    policy.update(rules=[rule])
    wait("eligible replica", lambda: any(n["address"] == replica["addr"] and n["state"] == "ready"
                                         and n["weight_percent"] == 100 for n in policy.node().get("replicas", [])),
         timeout=45)
    with connect(lab.proxies[0]) as client:
        def read_replica():
            equal(client.cmd("GET", key), "one", "read replica")
            current = reads()
            return current if current["replica"] else None

        # INFO 达标时共享连接池可能仍在建立首条可读连接。
        before = wait("first replica read", read_replica, timeout=15)
        case.step("已从副本读取", counters=before)
        equal(client.cmd("SET", key, "two"), "OK", "write")
        equal(client.cmd("GET", key), "two", "read own write")
        after = reads()
        equal((after["primary"], after["fallback"]), (before["primary"] + 1, before["fallback"]),
              "primary read within write window")
    replicas(False)
    equal(command(lab.proxies[0], "GET", key), "two", "fallback")
    summary = reads()
    equal(summary["fallback"], after["fallback"] + 1, "fallback counter")
    policy.update(rules=[dict(rule, route="replica_only", primary_after_write_ms=0)])
    with connect(lab.proxies[0]) as client:
        redis_error(client, "TRYAGAIN", "GET", key)
    policy.clear()
    case.set(reads=summary, strict="TRYAGAIN")


def roles(lab, case):
    """创建原生角色、校验四节点成员绑定和频道隔离，再解绑删除。"""
    name = "ops_member"
    password = secrets.token_hex(16)
    roles = [dict(name="reader", rules=["+get", "~orders:*"]),
             dict(name="events", rules=["+publish", "+subscribe", "+unsubscribe", "&orders:*"])]
    user = dict(name=name, enabled=True, new_password=password, rules=["role=reader,events", "+ping"])
    rev = lab.api("acl")["revision"]
    view = lab.api("acl", dict(enabled=True, users=[user], roles=roles, expected_revision=rev))
    equal((view["revision"], len(view["roles"])), (rev + 1, 2), "ACL revision")
    nodes = [n for g in lab.groups for n in g["servers"]]
    for node in nodes:
        for role in roles:
            require(name in str(command(node, "ACL", "GETROLE", role["name"])), "membership missing")
    with connect(lab.proxies[0]) as sub, connect(lab.proxies[1]) as pub:
        for client in (sub, pub):
            equal(client.cmd("AUTH", name, password), "OK", "member auth")
        equal(pub.cmd("GET", "orders:1"), None, "read permission")
        redis_error(pub, "NOPERM", "GET", "other:1")
        redis_error(pub, "NOPERM", "PUBLISH", "other:1", "denied")
        equal(sub.cmd("SUBSCRIBE", "orders:1"), ["subscribe", "orders:1", 1], "subscribe")
        equal(pub.cmd("PUBLISH", "orders:1", "event"), 1, "publish")
        equal(sub.read_reply(), ["message", "orders:1", "event"], "channel event")
    lab.api("acl", dict(enabled=True, users=[user], roles=[], expected_revision=rev + 1),
            expected_error="invalid ACL role membership")
    lab.api("acl", dict(enabled=True, users=[dict(name=name, enabled=True, rules=["+ping"])],
                        roles=[], expected_revision=rev + 1))
    for node in nodes:
        require({"events", "reader"}.isdisjoint(command(node, "ACL", "ROLES")), "removed role still present")
    with connect(lab.proxies[0]) as client:
        equal(client.cmd("AUTH", name, password), "OK", "preserved password")
        redis_error(client, "NOPERM", "GET", "orders:1")
        redis_error(client, "NOPERM", "PUBLISH", "orders:1", "revoked")
    case.set(nodes=len(nodes), roles_removed=2, channels_allowed=1)


CASES = (("ops-policy-rollout", policy_rollout), ("ops-rate", limits), ("ops-ip-access", admission),
         ("ops-read-routing", routing), ("ops-acl-roles", roles))
