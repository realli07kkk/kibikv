"""通过本轮独立集群的 PITR 失败记录验证跨任期接管。"""

import json

import vlib
from operations.lab import command, equal, info, require, wait
from pitr.run_pitr import PitrApi, prepare_truncate_point, verify_maintenance, wait_job


def prepare(lab):
    lab.setup(flags=("--no-fe",))


def recovery(lab, case):
    """旧任期的维护保护、版本冲突、确认归档与数据核对。"""
    master = lab.master()
    run_id = info(master, "server")["run_id"]
    point = prepare_truncate_point(master, lab.product, "recovery")
    api = PitrApi(lab.dashboard["addr"], lab.cluster["xauth"])

    # 仅在一次性主库拒绝关机，让真实作业在锁定 slot 后、截断前失败。
    equal(command(master, "ACL", "SETUSER", "default", "-shutdown"), "OK", "deny shutdown")
    try:
        status, result = api.create(master["addr"], point["truncate_ts"])
        equal(status, 200, "create PITR job")
        job_id = result["job_id"]
        job = wait_job(api, job_id, timeout=30)
        equal(job["state"], "failed", "PITR state")
        require("NOPERM" in job["error"] and "shutdown" in job["error"].lower(), "unexpected PITR failure")
    finally:
        equal(command(master, "ACL", "SETUSER", "default", "+shutdown"), "OK", "restore shutdown")

    def review():
        view = lab.api("recovery")
        record = view["operations"]["entries"][job_id]
        if record["state"] == "review":
            return record

    old = wait("PITR review record", review)
    equal((old["kind"], old["stage"], old["outcome"]), ("pitr", "shutdown", "unknown"), "failed step")
    ack = dict(operation_id=job_id, epoch=old["epoch"], version=old["version"])
    lab.api("recovery/ack", ack, expected_error="expected previous epoch")
    locked = verify_maintenance(lab, job_id)

    lab.replace("dashboard", {})

    def inspect():
        # 重启后端口可能先于持锁就绪。完整 JSON 超过了命令日志的截断上限。
        result = vlib.admin_cmd(lab.repo, lab.dashboard["port"], "recovery", check=False, truncate=False)
        if result["returncode"] == 0:
            view = json.loads(result["stdout"])
            if view["owner_confirmed"] and not view["snapshot_changed"]:
                return view

    view = wait("new Dashboard owner", inspect)
    epoch = view["local_epoch"]
    require(epoch > old["epoch"], "expected a new epoch")
    equal(view["review_operations"], [job_id], "handover review list")
    equal(view["operations"]["entries"][job_id], old, "handover record")
    group = next(g for g in view["groups"] if g["id"] == old["group"])
    equal(group["pitr_job_id"], job_id, "maintenance owner in recovery view")
    lab.api("recovery/ack", ack, expected_error="PITR maintenance still active")
    equal(verify_maintenance(lab, job_id), locked, "locked slots after rejected acknowledgement")

    def check_data():
        equal(info(master, "server")["run_id"], run_id, "original master process")
        for key in point["markers"]:
            equal(command(master, "GET", key), "validation", "PITR marker")

    check_data()
    # 只有原模块能解除组维护。随后才能按原任期和版本归档。
    lab.admin("--pitr-remove", "--job=" + job_id)
    equal(verify_maintenance(lab, ""), locked, "restored slots")
    changed = "operation changed or already reviewed"
    lab.api("recovery/ack", dict(ack, version=old["version"] - 1), expected_error=changed)
    equal(lab.api("recovery")["operations"]["entries"][job_id], old, "version conflict")
    result = lab.admin("--recovery-ack=" + job_id, "--record-epoch=" + str(old["epoch"]),
                       "--record-version=" + str(old["version"]), "--confirm")
    equal(result["stdout"].strip(), "OK", "archive acknowledgement")
    lab.api("recovery/ack", ack, expected_error=changed)
    final = lab.api("recovery")
    require(job_id not in final.get("review_operations", []), "closed operation still pending")
    record = final["operations"]["entries"][job_id]
    equal((record["state"], record["epoch"], record["reviewed_epoch"], record["version"], record["outcome"]),
          ("closed", old["epoch"], epoch, old["version"] + 1, "unknown"), "archived evidence")
    check_data()
    case.set(previous_epoch=old["epoch"], reviewed_epoch=epoch, locked_slots=locked,
             version=record["version"], state=record["state"], outcome=record["outcome"])


CASES = (("ops-recovery", recovery),)
