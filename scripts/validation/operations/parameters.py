"""参数中心。逐个核对启动值、发布版本和引擎实际值。"""

import hashlib

from operations.lab import command, equal, require


def prepare(lab):
    lab.setup(core={"function_management_enabled": True, "function_backfill_enabled": True})


def parameters(lab, case):
    """模板不生效、单 Proxy 灰度、版本冲突、补发与回滚。"""
    path = "parameters"
    view = lab.api(path)
    nodes = [n for n in view["nodes"] if n["component"] == "proxy"]
    equal(len(nodes), 2, "proxy count")
    token = nodes[0]["token"]
    field = "session_max_pipeline"
    initial = {n["token"]: n["startup"][field] for n in nodes}
    rev = view["revision"]
    template = dict(id="base", component="proxy", template=True, values={field: 3456})
    # Core 在参数组协议与持久化数据中沿用 dashboard 标识。
    rules = [template, dict(id="gray", component="proxy", targets=[token], values={field: 4567}),
             dict(id="pace", component="dashboard", values={"migration_parallel_slots": 3})]

    def check(revision, applied):
        current = lab.api(path)
        equal(current["revision"], revision, "revision")
        equal(field in (current["inconsistent"] or []), applied, "per-proxy difference")
        proxies = [n for n in current["nodes"] if n["component"] == "proxy"]
        equal({n["token"] for n in proxies}, set(initial), "proxy identities")
        for node in proxies + [next(n for n in current["nodes"] if n["component"] == "dashboard")]:
            equal((node["status"], node["revision"]), ("ready", revision), "receipt")
            name = field if node["component"] == "proxy" else "migration_parallel_slots"
            expected = node["startup"][name]
            if applied and node.get("token") == token:
                expected = "4567"
            if applied and node["component"] == "dashboard":
                expected = "3"
            equal((node["target"][name], node["current"][name]), (expected, expected), name)
        return current

    lab.api(path, dict(expected_revision=rev, rules=[template]))
    check(rev + 1, False)
    lab.api(path, dict(expected_revision=rev, rules=rules), expected_error="policy changed")
    lab.api(path, dict(expected_revision=rev + 1, rules=rules))
    check(rev + 2, True)
    lab.api(path, dict(expected_revision=rev + 2, retry=True))
    check(rev + 2, True)
    lab.api(path, dict(expected_revision=rev + 2, rollback=rev + 1))
    rolled = check(rev + 3, False)
    equal([r["id"] for r in rolled["rules"]], ["base"], "template restored")
    case.set(revision=rolled["revision"], proxies=len(nodes), canary_value=4567)


def valkey(lab, case):
    """分两批修改主副本，拒绝过期回执，逐批回滚并直接回读。"""
    path = "parameters/valkey"
    old = lab.api(path)
    nodes = old["nodes"]
    equal(len(nodes), 4, "node count")
    name = "hz"
    original = [n["current"][name] for n in nodes]
    live = [s for g in lab.groups for s in g["servers"]]
    equal([s["addr"] for s in live], [n["address"] for n in nodes], "node order")
    rev = old["revision"]
    expected = original.copy()
    for step, indexes in enumerate(((0, 1), (2, 3), (0, 1), (2, 3))):
        view = lab.api(path)
        checks = [dict(group=nodes[i]["group"], index=nodes[i]["index"], run_id=nodes[i]["run_id"],
                       before={name: expected[i]}) for i in indexes]
        request = dict(expected_revision=rev + step, topology=old["topology"], confirm="APPLY", nodes=checks)
        if step < 2:
            request["values"] = {name: str(23 + step)}
        else:
            request["rollback"] = rev + step - 1
        equal(view["revision"], rev + step, "batch start")
        receipt = lab.api(path, request)
        equal((receipt["complete"], receipt["revision"], len(receipt["nodes"])),
              (True, rev + step + 1, 2), "batch receipt")
        if step == 0:
            lab.api(path, request, expected_error="parameter revision or topology changed")
        for i in indexes:
            expected[i] = str(23 + step) if step < 2 else original[i]
        equal([command(s, "CONFIG", "GET", name)[1] for s in live], expected, "CONFIG GET hz")
        case.step("核对全部主从运行值", revision=receipt["revision"], hz=expected.copy())
    equal(expected, original, "batch rollback")


def functions(lab, case):
    """按组发布函数库，制造并修复漂移，回滚后检查新组首主补齐。"""
    path, name = "parameters/functions", "ops_lib"
    versions = {n: f"#!lua name={name}\nredis.register_function('ops_version', function() return {n} end)"
                for n in (1, 2)}
    digests = {n: hashlib.sha256(code.encode()).hexdigest() for n, code in versions.items()}
    base = lab.api(path)["revision"]

    def apply(action, groups, revision, **kwargs):
        view = lab.api(path)
        checks = [dict(group=n["group"], run_id=n["run_id"],
                       before=n.get("libraries", {}).get(name, {}).get("hash", ""))
                  for n in view["nodes"] if n["index"] == 0 and n["group"] in groups]
        equal(len(checks), len(groups), "primary count")
        result = lab.api(path, dict(expected_revision=view["revision"], topology=view["topology"],
                                    name=name, action=action, confirm=action.upper(), nodes=checks,
                                    all=len(groups) == 2, **kwargs))
        equal((result["complete"], result["revision"]), (True, revision), action)
        equal(len(result["nodes"]), 2 * len(groups), "primary and replica receipts")
        case.step(action, groups=groups, revision=revision)

    def check(expected):
        view = lab.api(path)
        equal(len(view["nodes"]), 4, "function nodes")
        for n in view["nodes"]:
            version = expected[n["group"] - 1]
            actual = n.get("libraries", {}).get(name, {}).get("hash")
            equal((n["status"], actual, n.get("drift") or []), ("ok", digests.get(version), []), "library")
            if version:
                server = lab.groups[n["group"] - 1]["servers"][n["index"]]
                if not n["index"]:
                    equal(command(server, "FCALL", "ops_version", 0), version, "function result")

    apply("publish", [1], base + 1, source=versions[1])
    check([1, None])
    apply("publish", [1, 2], base + 2, source=versions[2])
    check([2, 2])
    equal(command(lab.master(), "FUNCTION", "DELETE", name), "OK", "remove on one primary")
    primary = next(n for n in lab.api(path)["nodes"] if n["group"] == 1 and not n["index"])
    require(name in primary.get("drift", []), "deleted function missing from drift")
    apply("repair", [1], base + 2)
    check([2, 2])
    apply("rollback", [1, 2], base + 3, rollback=base + 1)
    check([1, 1])
    candidate = lab.server("new-primary")
    equal(command(candidate, "FUNCTION", "LIST"), [], "empty candidate")
    lab.admin("--create-group", "--gid=3")
    lab.admin("--group-add", "--gid=3", "--addr=" + candidate["addr"])
    equal(command(candidate, "FCALL", "ops_version", 0), 1, "backfill on admission")
    case.set(backfilled=3, sha256=digests[1])


CASES = (("ops-parameters", parameters), ("ops-valkey-batch", valkey), ("ops-functions", functions))
