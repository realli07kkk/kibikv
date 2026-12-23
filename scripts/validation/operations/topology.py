"""真实 slot Action 队列、容量证据、计划切换和 Sentinel 协调。"""

import time

import vlib
from ha.run_ha import group_servers
from operations.lab import command, connect, equal, info, require, wait
from rdb.run_rdb_analysis import RdbApi, wait_job


def prepare(lab):
    lab.setup(dashboard=dict(planned_failover_enabled=True))


def settled(lab, slot, target):
    vlib.wait_slot_actions_drained(lab.repo, lab.dashboard["port"], timeout=90,
                                   expect=lambda slots: any(row["id"] == slot and row.get(
                                       "backend_addr_group_id", row.get("group_id")) == target for row in slots))


def balance(lab, case):
    """拉取两组 RDB，验证智能均衡凭据、一次性提交、键搬迁和实测 slot 数。"""
    path = "monitor/balance"
    query = dict(mode="weighted", weights="1:2,2:1", limit=1)
    require(not lab.api(path, query=query).get("ticket"), "executable plan without RDB evidence")
    keys = lab.keys("ops:balance", range(1024))
    for group in lab.groups:
        equal(command(group["servers"][0], "CONFIG", "SET", "maxmemory", "256mb"), "OK", "capacity")
    with connect(lab.proxies[0]) as client:
        for i, key in enumerate(keys):
            client.send("SET", key, str(i) + "b" * 4096)
            if i % 32 == 31:
                equal([client.read_reply() for _ in range(32)], ["OK"] * 32, "seed slots")
    api = RdbApi(lab.dashboard["addr"], lab.cluster["xauth"])
    jobs = []
    for group in lab.groups:
        node = group["servers"][0]
        equal(command(node, "SAVE"), "OK", "RDB")
        code, job = api.remote_fetch(node["addr"], {})
        equal(code, 200, "remote RDB")
        data = wait_job(api, job["id"], 60)
        equal((data["status"], data["source_group"], data["objects_read"]), ("done", group["gid"], 512),
              "RDB evidence")
        jobs.append(job["id"])

    def preview():
        view = lab.api(path, query=query)
        return view if view.get("ticket") else None

    view = wait("capacity-backed balance ticket", preview, timeout=35, interval=1)
    plan = view["plan"]
    equal([r["job"] for r in view["evidence"]], jobs, "RDB identities")
    require(plan["has_capacity"] and plan["after_score"] < plan["before_score"], "non-improving plan")
    equal(len(plan["moves"]), 1, "move budget")
    move = plan["moves"][0]
    equal((move["from"], move["to"]), (2, 1), "move direction")
    slot = move["slot"]
    request = dict(ticket=view["ticket"])
    submitted = lab.api("slots/smart-balance", request)
    equal(submitted["plan"]["moves"][0]["slot"], slot, "confirmed move")
    lab.api("slots/smart-balance", request, expected_error="invalid or expired")
    settled(lab, slot, 1)
    equal(command(lab.master(2), "EXISTS", keys[slot]), 0, "source drained")
    for node in (lab.master(1), *lab.proxies):
        equal(command(node, "GET", keys[slot]), str(slot) + "b" * 4096, "migrated value")

    def effect():
        result = lab.api("monitor/balance-effect")
        return result if result["status"] == "ready" else None

    result = wait("post-move samples", effect)
    equal((result["completed"], result["total"]), (1, 1), "move completion")
    counts = {g["id"]: g["current"]["slots"] for g in result["groups"]}
    equal(counts, {1: 513, 2: 511}, "observed balance")
    for row in result["groups"]:
        require(row["memory_ready"] and row["expected"]["slots"] == counts[row["id"]], "stale result")
    case.set(slot=slot, before_score=plan["before_score"], after_score=plan["after_score"], slots=counts)


def pace(lab, case):
    """关闭迁移窗口阻止入队动作执行，固定速率放行，自适应从缺样暂停到恢复。"""
    path = "monitor/migration-pace"
    base = lab.api(path)
    config = dict(base["config"], mode="fixed", parallel=1, min_us=5000, max_us=50000,
                  utc_offset_minutes=0, slow_p99_us=500000, pause_p99_us=1000000, min_samples=5)
    minute = int(time.time() // 60) % 1440

    def change(**kwargs):
        previous = lab.api(path)["revision"]
        result = lab.api("slots/migration-pace", dict(expected_revision=previous, **kwargs))
        equal(result["revision"], previous + 1, "pacing revision")
        return result

    closed = change(config=dict(config, start_minute=(minute + 30) % 1440, end_minute=(minute + 60) % 1440))
    equal((closed["effective_pause"], closed["effective_reason"]), (True, "window"), "closed window")
    slot = 17
    key = lab.keys("ops:pace", [slot])[0]
    equal(command(lab.proxies[0], "SET", key, "paced"), "OK", "paced key")
    lab.admin("--slot-action", "--create", f"--sid={slot}", "--gid=2")
    time.sleep(1.2)
    row = vlib.topom_stats(lab.cluster)["slots"][slot]
    equal((row["group_id"], row["action"]["state"], row["action"]["target_id"]), (1, "pending", 2),
          "queued outside window")
    fixed = change(config=config)
    equal((fixed["effective_pause"], fixed["effective_delay_us"], fixed["effective_parallel"]),
          (False, 5000, 1), "fixed pacing")
    settled(lab, slot, 2)
    equal(command(lab.master(2), "GET", key), "paced", "window reopened")
    adaptive = change(config=dict(config, mode="adaptive"))
    require(adaptive["effective_pause"], "adaptive should pause on cold start")
    wait("insufficient samples", lambda: lab.api(path)["effective_reason"] in ("samples", "coverage"))
    lab.api("diagnostics/latency", dict(sample_every=1, slow_us=5000, seconds=90))
    for node in lab.proxies:
        with connect(node) as client:
            for _ in range(40):
                equal(client.cmd("GET", key), "paced", "latency samples")

    def resumed():
        view = lab.api(path)
        return view if not view["effective_pause"] and view["effective_reason"] == "normal" else None

    result = wait("adaptive recovery", resumed, timeout=40, interval=0.5)
    equal(result["sample"]["coverage"], 2, "sampled proxies")
    require(result["effective_delay_us"] < adaptive["effective_delay_us"], "adaptive delay unchanged")
    rolled = change(rollback=base["revision"])
    equal(rolled["config"], base["config"], "pacing rollback")
    case.set(slot=slot, sample=result["sample"], resumed_us=result["effective_delay_us"])


def failover(lab, case):
    """先直接计划切换，再由三台 Sentinel 协调另一组，复核选举、上游与双代理路由。"""
    path = "/api/topom/group/failover/{xauth}"

    def probe(body, gid, expected=None):
        # 预检和结果核对允许等待副本水位与选举收敛，绝不重发 start。
        last = ""
        deadline = time.monotonic() + 65
        while time.monotonic() < deadline:
            code, result = vlib.topom_json(lab.cluster, "PUT", path, dict(body, group=gid))
            if code == 200:
                return result
            equal(code, 800, "failover probe")
            last = vlib.cause_text(result)
            if expected and group_servers(vlib.topom_stats(lab.cluster), gid)[0] == expected:
                return dict(status="auto-verified", target=expected)
            time.sleep(0.3)
        raise vlib.ValidationError(f"{body['action']} did not converge: {last[:240]}")

    for gid, mode, slot in ((2, "direct", 900), (1, "sentinel", 100)):
        old, new = lab.groups[gid - 1]["servers"]
        members = []
        if mode == "sentinel":
            for index in range(3):
                node = lab.server(f"sentinel-{index}", sentinel=True)
                lab.api("sentinels/add", {}, suffix="/" + node["addr"])
                members.append(node)
            lab.api("sentinels/resync-all", {})
            lab.api("group/failover", dict(action="check", group=gid, index=1),
                    expected_error="Sentinel selects the replica")
        key = lab.keys("ops:switch", [slot])[0]
        equal(command(lab.proxies[0], "SET", key, "before"), "OK", "seed before failover")
        vlib.verify_values(new, {key: "before"}, timeout=10)
        plan = probe(dict(action="check", index=0 if members else 1), gid)
        equal((plan["mode"], plan["status"], plan["source"], plan.get("target"), plan["proxies"]),
              (mode, "ready", old["addr"], None if members else new["addr"], 2), "preview")
        request = dict(action="start", group=gid, ticket=plan["ticket"], confirm="FAILOVER")
        accepted = lab.api("group/failover", request)
        equal(accepted["status"], "accepted", "planned failover")
        result = probe(dict(action="verify", id=accepted["id"]), gid, new["addr"])
        require(result["status"] in ("switched", "auto-verified"), "failover not completed")
        equal(result["target"], new["addr"], "chosen replica")
        equal(group_servers(vlib.topom_stats(lab.cluster), gid), [new["addr"], old["addr"]], "logical roles")
        equal(info(new, "replication")["role"], "master", "new primary")
        upstream = info(old, "replication")
        equal((upstream["master_host"], upstream["master_port"], upstream["master_link_status"]),
              (new["host"], str(new["port"]), "up"), "old primary follows new primary")
        for node in members:
            elected = command(node, "SENTINEL", "GET-PRIMARY-ADDR-BY-NAME", f"{lab.product}-{gid}")
            equal(":".join(elected), new["addr"], "Sentinel convergence")
        for proxy in lab.proxies:
            equal(command(proxy, "GET", key), "before", "preserved key")
        equal(command(lab.proxies[1], "SET", key, "after"), "OK", "write via new primary")
        for node in (old, new):
            vlib.verify_values(node, {key: "after"}, timeout=10)
        case.step(mode, group=gid, sentinels=len(members), result=result["status"], slots=plan["slots"])


CASES = (("ops-balance", balance), ("ops-pace", pace), ("ops-failover", failover))
