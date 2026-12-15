"""历史、告警、任务通知。回环接收器仅保存本轮所需的上报字段。"""

import csv
from http.server import BaseHTTPRequestHandler
import io
import json
import time

import vlib
from operations.lab import connect, equal, require, wait


def prepare(lab):
    lab.notifications = []
    lab.reports = set()

    class Receiver(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path == "/alert" and payload["product"] == lab.product:
                lab.notifications.append(payload["record"])
            elif self.path == "/metrics" and payload["model"]["product_name"] == lab.product:
                if payload["stats"]["online"]:
                    lab.reports.add(payload["model"]["proxy_addr"])
            else:
                self.send_error(400)
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b"{}")

    url = lab.receiver(Receiver)
    lab.setup(dashboard=dict(history_enabled=True, history_period="5s", history_directory=str(lab.root / "history"),
                             tasks_enabled=True, tasks_directory=str(lab.root / "tasks"),
                             alerts_enabled=True, alert_directory=str(lab.root / "alerts")),
              dashboard_lines=["[[alert_channels]]", 'name = "local"', 'type = "webhook"', f'url = "{url}/alert"'],
              proxy=dict(metrics_report_server=url + "/metrics"))


def history(lab, case):
    """以真实相邻采样比对时间段、落盘快照、CSV、Prometheus 和主动上报。"""
    query = dict(scope="cluster", metric="proxies_online", range="5m")

    def frames():
        view = lab.api("monitor/history", query=query)
        for row in view["rows"]:
            points = [p[0] for p in row["points"] if p[1] == 2]
            if len(points) >= 2:
                return points[-2:]

    earlier, later = wait("two complete history samples", frames, timeout=35, interval=1)
    snapshot = lab.api("monitor/snapshot", query=dict(at=earlier))
    equal((snapshot["at"], snapshot["values"]["cluster/total"]["proxies_online"]), (earlier, 2), "snapshot")
    period = later - earlier
    args = {"from": later - 1, "to": later + period - 1, "compare": "previous",
            "scope": "cluster", "metric": "proxies_online"}
    report = lab.api("monitor/history", query=args)
    equal((report["missing"], report["offset"]), (0, period), "comparison period")
    row = next(r for r in report["rows"] if r["name"] == "total")
    require([later, 2] in row["points"] and [earlier, 2] in row["compare"], "wrong comparison samples")
    raw = lab.api("monitor/history", query=dict(args, format="csv"))
    rows = list(csv.DictReader(io.StringIO(raw)))
    equal({r["period"] for r in rows if r["resource"] == "total" and r["metric"] == "proxies_online"
           and r["value"] == "2"}, {"current", "compare"}, "CSV values")
    metrics = lab.api("monitor/metrics")
    needle = 'codis_proxies_online{product="' + lab.product + '",scope="cluster",resource="total"} 2 '
    require(any(line.startswith(needle) for line in metrics.splitlines()), "Prometheus sample missing")
    wait("both proxies sent metrics", lambda: lab.reports == {p["addr"] for p in lab.proxies})
    case.set(earlier=earlier, later=later, csv_rows=len(rows), reporters=sorted(lab.reports))


def change_alert(lab, op, **kwargs):
    return lab.api("alerts", dict(op=op, expected_revision=lab.api("alerts")["revision"], **kwargs))


def notified(lab, rule, action, resource="cluster/total"):
    return any(r["rule_id"] == rule and r["action"] == action and r["resource"] == resource
               for r in lab.notifications.copy())


def alerts(lab, case):
    """用真实连接触发告警，核实静默、父规则抑制、解除、认领与恢复通知。"""
    rule = dict(scope="cluster", metric="connections", op="ge", threshold=2, severity="warning",
                channels=["local"])
    change_alert(lab, "save", rule=dict(rule, id="parent"))
    change_alert(lab, "save", rule=dict(rule, id="child", inhibit_by="parent"))
    change_alert(lab, "silence", id="parent", until=int(time.time()) + 120)

    def active():
        return {a["rule_id"]: a for a in lab.api("alerts")["active"].values()}

    with connect(lab.proxies[0]) as a, connect(lab.proxies[1]) as b:
        for client in (a, b):
            equal(client.cmd("PING"), "PONG", "open session")
        incidents = wait("alerts active", lambda: rows if len(rows := active()) == 2 else None)
        equal(incidents["parent"]["suppressed"], "silenced", "silenced parent")
        equal(incidents["child"]["suppressed"], "inhibited", "inhibited child")
        equal([incidents[k]["notified"] for k in ("parent", "child")], [0, 0], "premature notification")
        change_alert(lab, "silence", id="parent", until=0)
        wait("firing webhook", lambda: notified(lab, "parent", "firing"))
        change_alert(lab, "ack", incident_id=incidents["parent"]["id"])
        require(active()["parent"]["ack"] > 0, "ack missing")
    wait("resolved webhook", lambda: notified(lab, "parent", "resolved") and not active())
    require(not any(r["rule_id"] == "child" for r in lab.notifications.copy()), "suppressed webhook delivered")
    wait("delivery receipt", lambda: any(r["rule_id"] == "parent" and r["action"] == "resolved"
                                          and r["delivery"] == "sent" for r in lab.api("alerts")["history"]))
    for name in ("child", "parent"):
        change_alert(lab, "delete", id=name)
    case.set(incident=incidents["parent"]["id"], notifications=["firing", "resolved"], inhibited="child")


def task(view, name):
    return next(t for t in view["tasks"] if t["id"] == name)


def wait_task(api, name, expected="succeeded", timeout=30):
    def done():
        job = task(api("tasks"), name)
        if job["state"] not in ("queued", "running", "canceling"):
            equal(job["state"], expected, f"{name}, log {job['log'][-1]['message']}")
            return job
    return wait(name, done, timeout=timeout)


def tasks(lab, case):
    """定时批量探测、幂等创建、按摘要补发、掉线待核对及双向事件通知。"""
    for event in ("task_result", "task_failed"):
        change_alert(lab, "save", rule=dict(id=event, event=event, severity="info", channels=["local"]))
    targets = [p["token"] for p in lab.api("tasks")["proxies"]]
    equal(len(targets), 2, "target count")
    schedule = int(time.time()) + 3
    request = dict(action="create", id="ops-probe", spec=dict(kind="proxy-probe", targets=targets, at=schedule))
    for _ in range(2):
        job = task(lab.api("tasks", request), request["id"])
        equal((job["state"], job["due"]), ("queued", schedule), "future job")
    job = wait_task(lab.api, "ops-probe")
    equal((job["attempt"], job["progress"]), (1, 100), "probe completed once")
    require(job["updated"] >= schedule, "job executed early")
    lab.api("policies", dict(expected_revision=0, rules=[
        dict(id="watch", mode="observe", match=dict(command="GET"), qps=1)]), suffix="/rate-limit")
    policy = lab.api("tasks")["policies"]["rate-limit"]
    spec = dict(kind="policy-sync", targets=targets, policy="rate-limit", **policy)
    lab.api("tasks", dict(action="create", id="ops-sync", spec=spec))
    wait_task(lab.api, "ops-sync")
    equal(lab.api("tasks")["policies"]["rate-limit"], policy, "no new revision")
    proxy = lab.proxies[1]
    stopped = vlib.stop_pid(proxy["pid"], "ops-proxy",
                            expect_prefix=vlib.component_guards("proxy", "-c " + proxy["conf"]))
    equal(stopped["status"], "stopped", "stop one owned proxy")
    try:
        lab.api("tasks", dict(action="create", id="ops-review", spec=spec))
        review = wait_task(lab.api, "ops-review", "review")
    finally:
        vlib.restart_proxy(lab.cluster, lab.path, 1, lab.repo, note="ops-review")
    view = lab.api("policies", suffix="/rate-limit")
    equal([(n["revision"], n["digest"]) for n in view["proxies"]], [(policy["revision"], policy["digest"])] * 2,
          "verified after restart")
    ack = lab.api("tasks", dict(action="ack", id=review["id"], version=review["version"]))
    equal(task(ack, "ops-review")["state"], "closed", "review acknowledged")
    wait("task notifications", lambda: notified(lab, "task_result", "event", "task/ops-probe")
         and notified(lab, "task_failed", "event", "task/ops-review"))
    case.set(targets=len(targets), revision=policy["revision"], review="closed", notified=["result", "failed"])


CASES = (("ops-history", history), ("ops-alerts", alerts), ("ops-tasks", tasks))
