"""真实快照和恢复。S3 小对象仅通过本机路径式 HTTP 接收器收发。"""

import base64
import hashlib
from http.server import BaseHTTPRequestHandler
import json
import secrets
import shutil
import time
from urllib.parse import urlsplit

import vlib
from env.setup_cluster import wait_dashboard_ready
from operations.lab import command, connect, equal, info, private_json, require, wait

PATH = "rdb-analysis/backups"


def object_store(lab):
    # 不读外部凭据，不允许调用者指定桶或地址。只实现本用例的单对象 PUT/GET。
    lab.objects = {}
    lab.requests = []
    lab.corrupt = None
    prefix = f"/ops-bucket/archive/{lab.product}/"
    access = secrets.token_hex(10)

    class Store(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def handle_object(self):
            name = urlsplit(self.path).path
            if not name.startswith(prefix) or not self.headers.get("Authorization", "").startswith(
                    "AWS4-HMAC-SHA256 Credential=" + access + "/"):
                self.send_error(403)
                return
            name = name[len(prefix):]
            lab.requests.append((self.command, name))
            if self.command == "PUT":
                length = int(self.headers.get("Content-Length", "-1"))
                if not 0 < length <= 5 * 1024 * 1024 or self.headers.get("If-None-Match") != "*":
                    self.send_error(400)
                    return
                data = self.rfile.read(length)
                md5 = base64.b64encode(hashlib.md5(data, usedforsecurity=False).digest()).decode()
                if (self.headers.get("Content-MD5") != md5 or
                        self.headers.get("X-Amz-Meta-Codis-Sha256") != hashlib.sha256(data).hexdigest()):
                    self.send_error(400)
                    return
                if name in lab.objects:
                    self.send_error(412)
                    return
                lab.objects[name] = data
                data = b""
            elif name not in lab.objects:
                self.send_error(404)
                return
            else:
                data = lab.objects[name]
                if name == lab.corrupt:
                    data = bytes([data[0] ^ 1]) + data[1:]
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        do_PUT = do_GET = handle_object

    config = lab.root / "s3.json"
    private_json(config, dict(endpoint=lab.receiver(Store), region="us-east-1", bucket="ops-bucket",
                              prefix="archive", allow_private_http=True, path_style=True, access_key_id=access,
                              secret_access_key=secrets.token_hex(24), timeout_seconds=15))
    return str(config)


def maintenance_window(start, end):
    now = int(time.time() // 60 + 480)

    def clock(minute):
        return f"{minute // 60 % 24:02}:{minute % 60:02}"

    return clock(now + start) + "-" + clock(now + end)


def prepare(lab):
    lab.archives = lab.root / "archives"
    lab.window = maintenance_window(-30, 30)
    lab.setup(dashboard=dict(backup_enabled=True, backup_directory=str(lab.archives),
                             backup_snapshot_enabled=True, backup_rewrite_enabled=True,
                             backup_coordinated_enabled=True, backup_retention_days=2,
                             backup_s3_config_file=object_store(lab), backup_maintenance_window=lab.window))
    lab.seeds = lab.keys("ops:archive")
    lab.expires = int(time.time() * 1000) + 600000
    lab.snapshots = {}
    with connect(lab.proxies[0]) as client:
        for i, key in enumerate(lab.seeds):
            equal(client.cmd("SET", key, f"v{i}", "PXAT", lab.expires), "OK", "seed TTL value")
        equal(client.cmd("SELECT", 3), "OK", "seed DB")
        for i, key in enumerate(lab.seeds):
            equal(client.cmd("HSET", key, "field", f"h{i}"), 1, "seed hash")


def run_backup(lab, action, *, expected="done", **args):
    if action in ("bgsave", "rewrite", "snapshot", "coordinated"):
        args.update(confirm="PAUSE-WRITES" if action == "coordinated" else action.upper(),
                    topology_digest=lab.api(PATH)["topology_digest"])
    job = lab.api(PATH, dict(action=action, **args))

    def detail():
        row = lab.api(PATH, suffix="/" + job["id"])
        if row["state"] != "running":
            equal(row["operation"], action, "backup operation")
            errors = [x.get("error") or x.get("upload_error") or x.get("persistence", {}).get("status")
                      for x in row["files"]]
            equal(row["state"], expected, f"{action}: {row.get('error')}, {errors}")
            return row

    return wait(action, detail, timeout=75)


def snapshot(lab, action):
    if action not in lab.snapshots:
        row = run_backup(lab, action)
        equal((row["fresh"], row["collected"], row["groups"], row["topology_changed"]), (True, 2, 2, False),
              "fresh and complete")
        for f in row["files"]:
            equal((f["keys"], f["off_slot"], f["crc"], f["format"]), (2, 0, True, "VALKEY081"), "snapshot file")
        lab.snapshots[action] = row
    return lab.snapshots[action]


def persistence(lab, case):
    """检查维护窗口、旧拓扑拒绝、定向 BGSAVE、AOF 重写及双组主动快照。"""
    view = lab.api(PATH)
    equal((view["window"], view["in_window"], view["snapshot_enabled"], view["rewrite_enabled"]),
          (lab.window, True, True, True), "maintenance window")
    lab.api(PATH, dict(action="snapshot", topology_digest="0" * 64, confirm="SNAPSHOT"),
            expected_error="unstable or changed topology")
    for action, metric in (("bgsave", "rdb_saves"), ("rewrite", "aof_rewrites")):
        before = [int(info(lab.master(i), "persistence")[metric]) for i in (1, 2)]
        row = run_backup(lab, action, group=1)
        equal((row["only_group"], row["completed"], row["collected"]), (1, 1, 0), "maintenance only")
        after = [int(info(lab.master(i), "persistence")[metric]) for i in (1, 2)]
        equal(after, [before[0] + 1, before[1]], "selected primary only")
        case.step(action, before=before, after=after)
    row = snapshot(lab, "snapshot")
    for file in row["files"]:
        p = file["persistence"]
        require(p["accepted"] and p["last_save"] > p["previous_save"] and p["after"] == p["before"] + 1,
                "missing fresh BGSAVE receipt")
    case.set(window=lab.window, files=len(row["files"]))


def restore_target(lab):
    if not hasattr(lab, "target"):
        target = lab.nested()
        target.setup(flags=("--no-online", "--proxies=0", "--replicas=0", "--no-fe"),
                     dashboard=dict(backup_enabled=True, backup_snapshot_enabled=True, backup_restore_enabled=True,
                                    backup_restore_source_product=lab.product,
                                    backup_restore_source_directory=str(lab.archives),
                                    backup_restore_require_coordinated=True,
                                    backup_directory=str(target.root / "restore")))
        require(target.product != lab.product and not target.proxies, "restore target not isolated")
        lab.target = target
    return lab.target


def restore_job(target, action, job_id, *, expected="done", **kwargs):
    request = dict(action=action, id=job_id, topology_digest=target.api(PATH)["topology_digest"], **kwargs)
    started = target.api(PATH, request)

    def finished():
        current = target.api(PATH)["restore"]
        equal((current["id"], current["operation"]), (started["id"], action), "restore identity")
        if current["state"] != "running":
            equal(current["state"], expected, f"{action}: {current.get('error')}")
            return current

    return wait(action, finished, timeout=60)


def coordinated(lab, case):
    """核实两组共同停写窗口、复制水位、自动解暂停和普通集拒绝。"""
    plain = snapshot(lab, "snapshot")
    digest = lab.api(PATH)["topology_digest"]
    lab.api(PATH, dict(action="coordinated", confirm="SNAPSHOT", topology_digest=digest),
            expected_error="invalid persistence operation or confirmation")
    row = snapshot(lab, "coordinated")
    window = row["snapshot_window"]
    require(row["coordinated"] and 0 <= window["elapsed_ms"] < window["pause_ms"], "invalid common window")
    equal(window["topology_digest"], digest, "snapshot topology")
    for f in row["files"]:
        p = f["persistence"]
        require(p["accepted"] and p["after"] == p["before"] + 1 and int(p["paused_offset"]) > 0
                and 0 < p["pause_remaining_ms"] <= window["pause_ms"], "missing pause evidence")
    for key in lab.keys("ops:unpaused"):
        equal(command(lab.proxies[0], "SET", key, "new"), "OK", "automatic resume")
    target = restore_target(lab)
    denied = restore_job(target, "preflight", plain["id"], expected="failed")
    equal(denied["error"], "coordination", "ordinary archive rejection")
    case.set(pause_ms=window["pause_ms"], elapsed_ms=window["elapsed_ms"], rejected=denied["error"])


def restore(lab, case):
    """在全新产品上预检、拒绝错误确认并恢复，核对两个 DB 的值和绝对 TTL。"""
    row = snapshot(lab, "coordinated")
    target = restore_target(lab)
    plan = restore_job(target, "preflight", row["id"])
    equal((plan["coordinated"], plan["keys"], plan["checked"]), (True, 4, 2), "approved preflight")
    target.api(PATH, dict(action="restore", id=plan["id"], topology_digest=plan["topology_digest"],
                          confirm=lab.product), expected_error="exact target confirmation required")
    for gid in (1, 2):
        equal(command(target.master(gid), "DBSIZE"), 0, "preflight must not write")
    done = restore_job(target, "restore", plan["id"], confirm=target.product)
    equal((done["completed"], done["restored"], done["verified"], done["expired"]), (2, 4, 4, 0), "restore")
    for i, key in enumerate(lab.seeds):
        with connect(target.master(i + 1)) as client:
            equal(client.cmd("DBSIZE"), 1, "no post-snapshot key")
            equal(client.cmd("GET", key), f"v{i}", "restored value")
            equal(client.cmd("PEXPIRETIME", key), lab.expires, "absolute TTL")
            equal(client.cmd("SELECT", 3), "OK", "DB 3")
            equal(client.cmd("HGET", key, "field"), f"h{i}", "restored hash")
    denied = restore_job(target, "preflight", row["id"], expected="failed")
    equal(denied["error"], "not_empty", "non-empty target refused")
    case.set(target=target.product, restored=done["restored"], verified=done["verified"])


def retention(lab, first, latest):
    # 只对两个已完成归档的私有副本模拟过期。原归档、系统时钟和对象存储保持不变。
    product_dir = hashlib.sha256(lab.product.encode()).hexdigest()
    source = lab.archives / product_dir
    isolated = lab.root / "retention" / product_dir
    isolated.mkdir(parents=True, mode=0o700)
    for row in (first, latest):
        name = row["id"] + ".json"
        metadata = vlib.load_cluster(source / name)
        metadata["created_at"] -= 3 * 86400
        private_json(isolated / name, metadata)
        for f in row["files"]:
            data = f"{row['id']}-group-{f['group']}.rdb"
            shutil.copyfile(source / data, isolated / data)
    lab.replace("dashboard", dict(backup_directory=str(isolated.parent),
                                  backup_maintenance_window=maintenance_window(30, 60)))
    wait_dashboard_ready(lab.repo, lab.dashboard["port"])
    view = lab.api(PATH)
    require(view["enabled"] and not view["in_window"], "closed maintenance window")
    lab.api(PATH, dict(action="snapshot", topology_digest=view["topology_digest"], confirm="SNAPSHOT"),
            expected_error="outside maintenance window")
    wait("expired set pruned", lambda: [s["id"] for s in lab.api(PATH)["sets"]] == [latest["id"]],
         timeout=35, interval=1)
    require(not list(isolated.glob(first["id"] + "*")), "expired files not pruned")
    for f in latest["files"]:
        data = isolated / f"{latest['id']}-group-{f['group']}.rdb"
        equal(vlib.sha256_file(data), f["sha256"], "protected latest archive")


def archive(lab, case):
    """手工归档、保留目录、S3 条件写、整套读回和等长损坏检测。"""
    first = snapshot(lab, "snapshot")
    row = run_backup(lab, "collect")
    equal((row["s3"], row["manifest"], row["uploaded"]), (True, True, 2), "S3 delivery")
    view = lab.api(PATH)
    equal(view["retention_days"], 2, "retention config")
    require({first["id"], row["id"]} <= {r["id"] for r in view["sets"]}, "recent sets not retained")
    root = row["id"] + "/"
    objects = [root + "group-1.rdb", root + "group-2.rdb", root + "manifest.json"]
    receipts = [(method, name) for method, name in lab.requests if name.startswith(root)]
    equal(receipts, [(method, name) for name in objects for method in ("PUT", "GET")], "manifest last")
    manifest = json.loads(lab.objects[objects[2]])
    equal((manifest["id"], manifest["product"]), (row["id"], lab.product), "manifest identity")
    equal(sorted(f["group"] for f in manifest["files"]), [1, 2], "manifest groups")
    for f in manifest["files"]:
        data = lab.objects[objects[f["group"] - 1]]
        equal((len(data), hashlib.sha256(data).hexdigest()), (f["size"], f["sha256"]), "object integrity")
    lab.corrupt = objects[0]
    try:
        bad = run_backup(lab, "verify", id=row["id"], revision=row["revision"], expected="failed")
        require(not bad["manifest"] and bad["files"][0].get("upload_error"), "remote damage not detected")
    finally:
        lab.corrupt = None
    fixed = run_backup(lab, "verify", id=bad["id"], revision=bad["revision"])
    require(fixed["manifest"] and fixed["verified_at"] > 0, "re-verification failed")
    retention(lab, first, fixed)
    case.set(transport="loopback S3 single PUT/GET", objects=3, retained_days=2, damage_detected=True,
             expired_pruned=1, latest_protected=True, outside_window_rejected=True)


CASES = (("ops-persistence", persistence), ("ops-coordinated", coordinated),
         ("ops-restore", restore), ("ops-archive", archive))
