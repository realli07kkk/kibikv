#!/usr/bin/env python3
"""Stop the processes started by setup_cluster.py and clean the workdir.

Only pids recorded in cluster.json are killed (plus the pid found in a
kibikv-server pidfile when the originally recorded pid already exited, e.g.
after a PITR restart).
"""

import argparse
import json
import shutil
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib


def build_parser():
    parser = argparse.ArgumentParser(
        description="Stop a KibiKV validation cluster and write cleanup.json."
    )
    parser.add_argument("--cluster", required=True, help="path to cluster.json")
    parser.add_argument("--keep-dir", action="store_true", help="keep the workdir on disk")
    parser.add_argument(
        "--output", help="report path (default: <workdir>.cleanup.json, or <workdir>/cleanup.json with --keep-dir)"
    )
    return parser


def stop_order(cluster):
    """每个 PID 用该实例的配置、地址或数据目录核对，不能只匹配仓库路径。"""
    targets = []
    for proxy in reversed(cluster.get("proxies") or []):
        targets.append(
            ("kibikv-proxy-{}".format(proxy.get("index")), proxy.get("pid"), None,
             vlib.component_guards("proxy", "-c " + proxy["conf"]))
        )
    console = cluster.get("console") or {}
    if console:
        guards = vlib.component_guards("console", "--listen=" + console["listen"])
        targets.append(("kibikv-console", console.get("pid"), None, guards))
    core = cluster.get("core") or {}
    if core:
        targets.append(("kibikv-core", core.get("pid"), None,
                        vlib.component_guards("core", "-c " + core["conf"])))
    for group in reversed(cluster.get("groups") or []):
        for server in reversed(group.get("servers") or []):
            targets.append(
                (
                    "kibikv-server:{}".format(server.get("port")),
                    server.get("pid"),
                    server.get("pidfile"),
                    vlib.server_guards(server),
                )
            )
    coordinator = cluster.get("coordinator") or {}
    if coordinator.get("type") == "etcd" and coordinator.get("mode") == "local" and coordinator.get("pid"):
        binary = coordinator.get("binary")
        data_dir = coordinator.get("data_dir")
        guards = []
        if binary and data_dir:
            guards = [f"{binary} --name {name} --data-dir {data_dir} "
                      for name in ("kibikv-validation", "codis-validation")]
        targets.append(("etcd", coordinator.get("pid"), None, guards))
    return targets


def cluster_ports(cluster):
    ports = []
    coordinator = cluster.get("coordinator") or {}
    for key in ("client_port", "peer_port"):
        if coordinator.get("mode") == "local" and coordinator.get(key):
            ports.append(int(coordinator[key]))
    core = cluster.get("core") or {}
    if core.get("port"):
        ports.append(int(core["port"]))
    console = cluster.get("console") or {}
    if console.get("addr"):
        ports.append(int(console["addr"].rsplit(":", 1)[1]))
    for proxy in cluster.get("proxies") or []:
        for key in ("port", "admin_port"):
            if proxy.get(key):
                ports.append(int(proxy[key]))
    for group in cluster.get("groups") or []:
        for server in group.get("servers") or []:
            if server.get("port"):
                ports.append(int(server["port"]))
    seen = []
    for port in ports:
        if port not in seen:
            seen.append(port)
    return seen


def wait_ports_released(ports, timeout=10):
    """Return the ports that are still listening after ``timeout`` seconds."""
    deadline = time.time() + timeout
    pending = list(ports)
    while pending and time.time() < deadline:
        pending = [port for port in pending if vlib.port_is_open(port)]
        if pending:
            time.sleep(0.2)
    return [port for port in pending if vlib.port_is_open(port)]


def main(argv=None):
    args = build_parser().parse_args(argv)

    cluster_path = Path(args.cluster).expanduser().resolve()
    cluster = vlib.load_cluster(cluster_path)
    if cluster.get("schema") != 2 or not cluster.get("run_id") or not cluster.get("workdir"):
        vlib.log("refusing cleanup: not a setup_cluster.py manifest")
        return 1
    workdir = Path(cluster["workdir"]).expanduser().resolve()
    output = (
        Path(args.output).expanduser().resolve()
        if args.output
        else workdir / "cleanup.json"
    )

    # 兼容旧清单的停机操作，但旧清单无法证明整个目录都归本轮所有。
    legacy = "workdir_id" not in cluster
    if not legacy and not vlib.owns_workdir(cluster, workdir):
        vlib.log("refusing cleanup: missing or mismatched validation marker in {}".format(workdir))
        return 1

    report = {
        "cluster": str(cluster_path),
        "generated_at": vlib.utc_now(),
        "coordinator": {
            "type": (cluster.get("coordinator") or {}).get("type"),
            "mode": (cluster.get("coordinator") or {}).get("mode"),
            "endpoints": (cluster.get("coordinator") or {}).get("endpoints"),
            "stopped_by_this_script": (cluster.get("coordinator") or {}).get("mode") == "local",
        },
        "stopped": [],
        "ports_released": False,
        "workdir_removed": False,
        "errors": [],
    }

    vlib.log("tearing down cluster {}".format(cluster_path))
    for name, pid, pidfile, guards in stop_order(cluster):
        if not guards:
            report["errors"].append({"name": name, "error": "missing process identity"})
            continue
        result = vlib.stop_pid(pid, name, expect_prefix=guards)
        report["stopped"].append(result)
        vlib.log("{} pid={} -> {}".format(name, pid, result["status"]))
        if result["status"] in ("skipped_unexpected_command", "kill_failed"):
            report["errors"].append(
                {
                    "name": name,
                    "pid": pid,
                    "status": result["status"],
                    "command": result.get("command"),
                    "error": result.get("error"),
                }
            )
        if not pidfile:
            continue
        # A PITR restart replaces the process: pick the new pid from the pidfile.
        live_pid = vlib.read_pidfile(pidfile)
        if not live_pid or live_pid == pid:
            continue
        extra = vlib.stop_pid(
            live_pid, "{}:pidfile".format(name), expect_prefix=guards
        )
        report["stopped"].append(extra)
        vlib.log("{} pidfile pid={} -> {}".format(name, live_pid, extra["status"]))
        if extra["status"] in ("skipped_unexpected_command", "kill_failed"):
            report["errors"].append(
                {
                    "name": extra["name"],
                    "pid": live_pid,
                    "status": extra["status"],
                    "command": extra.get("command"),
                    "error": extra.get("error"),
                }
            )

    ports = cluster_ports(cluster)
    still_open = wait_ports_released(ports, timeout=10)
    report["ports_released"] = not still_open
    if still_open:
        report["errors"].append(
            {"kind": "port_still_open", "ports": sorted(still_open)}
        )
        vlib.log("ports still listening: {}".format(sorted(still_open)))
    else:
        vlib.log("all {} cluster ports released".format(len(ports)))

    if args.keep_dir or report["errors"] or legacy:
        if legacy and not args.keep_dir:
            report["retained_reason"] = "legacy manifest has no workdir ownership marker"
        vlib.log("keeping workdir {}".format(workdir))
    elif workdir.is_dir():
        try:
            if not vlib.owns_workdir(cluster, workdir):
                raise OSError("validation marker changed during cleanup")
            shutil.rmtree(str(workdir))
            report["workdir_removed"] = True
            vlib.log("removed workdir {}".format(workdir))
        except OSError as err:
            report["errors"].append({"kind": "workdir_remove_failed", "error": str(err)})
            vlib.log("failed to remove {}: {}".format(workdir, err))
    else:
        report["workdir_removed"] = True

    escaped_output = None
    if not args.keep_dir and _is_inside(output, workdir):
        # The default output lives inside the workdir that was just removed;
        # keep a sibling copy so the evidence survives the cleanup.
        escaped_output = workdir.parent / "{}.cleanup.json".format(workdir.name)
    vlib.save_cluster(report, escaped_output or output)
    if escaped_output:
        vlib.log("cleanup report written to {}".format(escaped_output))
    else:
        vlib.log("cleanup report written to {}".format(output))

    sys.stdout.write(json.dumps(report, indent=2, sort_keys=True) + "\n")
    return 0 if not report["errors"] else 1


def _is_inside(path, directory):
    try:
        Path(path).resolve().relative_to(Path(directory).resolve())
        return True
    except ValueError:
        return False


if __name__ == "__main__":
    sys.exit(main())
