#!/usr/bin/env python3
"""在一次性本机 VictoriaMetrics 中核对历史趋势查询，不接入已有数据库。"""
import argparse
import http.client
import json
import math
from pathlib import Path
import re
import socket
import subprocess
import tempfile
import time
from urllib.parse import urlencode

BASE = Path(__file__).with_name("testdata") / "0f363650.json"


def call(port, path, payload=None):
    client = http.client.HTTPConnection("127.0.0.1", port, timeout=3)
    try:
        client.request("GET" if payload is None else "POST", path, payload)
        response = client.getresponse()
        data = response.read()
        if response.status not in (200, 204):
            raise RuntimeError(f"{path.partition('?')[0]} 返回 {response.status} {data[:180]}")
        return data
    finally:
        client.close()


def replay(port, baseline, end, phase):
    times = list(range(end - 120, end + 1, 30))
    rows = []

    def add(name, service, values, **labels):
        row = {"__name__": "kibikv_" + name, "service.name": "kibikv-" + service,
               "service.instance.id": service, "kibikv.product": "fixture", **labels}
        rows.append(json.dumps(dict(metric=row, values=values, timestamps=[t*1000 for t in times])))

    add("monitor_online", "core", [1, 0, 0, 0, 1], scope="proxy", resource="p")
    add("monitor_online", "core", [0]*5, scope="server", resource="p")
    add("core_leader_ready", "dashboard", [1, 1, 0, 0, 0], cluster_id="fixture")
    add("core_leader_ready", "core", [0, 0, 1, 1, 1], cluster_id="fixture")
    add("proxy_requests_total", "proxy", [0, 30, 60, 90, 120])
    add("otel_export_attempts_total", "proxy", [1, 2, 3, 4, 5], signal="metrics")
    add("otel_export_attempts_total", "proxy", [9]*5, signal="logs")
    name = "proxy_backend_connect_duration_seconds"
    counts = [0, 1, 2, 3, 4]
    add(name + "_count", "proxy", counts, pool="shared")
    add(name + "_sum", "proxy", [n * .002 for n in counts], pool="shared")
    for limit in baseline["buckets"] + ["+Inf"]:
        add(name + "_bucket", "proxy", counts if float(limit) >= .002 else [0]*5,
            pool="shared", le=str(limit))
    # 在相同实例的三个独立时间段重放。中间阶段的有限枚举不能污染旧告警或旧看板。
    additions = json.loads((BASE.parent / "additions.json").read_text())
    work = "proxy_work_unsent_total"
    if phase == "mixed":
        for index, path in enumerate(additions[work]["labels"]["path"], 1):
            add(work, "proxy", [index * n for n in counts], path=path)
    call(port, "/api/v1/import", ("\n".join(rows) + "\n").encode())

    def query(key, idx=0, at=end, resource="p", by_instance=False):
        expr = baseline["queries"][key][idx].replace("$__rate_interval", "90s")
        expr = expr.replace("$proxy\"", resource + "\"").replace("$signal", "metrics")
        expr = re.sub(r"\$[a-z_]+", ".*", expr)
        return read(expr, at, by_instance)

    def read(expr, at, by_instance=False):
        raw = call(port, "/api/v1/query?" + urlencode(dict(query=expr, time=at, step="30s", nocache=1)))
        reply = json.loads(raw)
        if reply["status"] != "success":
            raise RuntimeError(expr)
        rows = reply["data"]["result"]
        if by_instance:
            return sorted((row["metric"]["service.instance.id"], float(row["value"][1])) for row in rows)
        return sorted(float(series["value"][1]) for series in rows)

    # 三轮共用同一库。即时查询可能命中上一轮尾值，用限定窗口的原始点数确认本轮已可见。
    deadline = time.monotonic() + 15
    expected_paths = [4, 8, 12, 16, 20] if phase == "mixed" else []
    while True:
        samples = read('sum(count_over_time(kibikv_monitor_online{scope="proxy",resource="p"}[150s]))', end)
        values = read(f'last_over_time(kibikv_{work}{{"service.name"="kibikv-proxy"}}[90s])', end)
        if samples == [5] and values == expected_paths:
            break
        if time.monotonic() > deadline:
            raise RuntimeError(f"{phase} 缺少本轮采样或新增枚举不符，采样 {samples}，枚举 {values}")
        time.sleep(.15)
    for at, expected, core in zip(times, [1, 0, 0, 0, 1], [0, 0, 1, 1, 1]):
        leaders = query("core_leader_ready", at=at, by_instance=True)
        if query("proxy.online", at=at) != [expected] or leaders != [("core", core), ("dashboard", 1-core)]:
            raise RuntimeError(f"在线状态或换任不符 {at}")
    if query("proxy.online", resource="missing"):
        raise RuntimeError("空范围被当成有效样本")
    for key, idx, want in (("proxy_requests_total", 0, 120), ("proxy_requests_total", 1, 1),
                           ("otel_export_attempts_total", 0, 5), ("otel_export_attempts_total", 1, 1/30),
                           (name, 2, .002)):
        got = query(key, idx)
        if len(got) != 1 or not math.isclose(got[0], want):
            raise RuntimeError(f"{key} {idx} 期望 {want}，得到 {got}")
    for idx in (0, 1):
        got = query(name, idx)
        if len(got) != 1 or not .001 <= got[0] <= .0025:
            raise RuntimeError(f"{name} 分位数落桶不符 {got}")
    print(f"{phase} 5 组历史查询通过，覆盖换任、缺测、恢复、累计与速率、均值与分位数。新增序列 {len(values)} 条。")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path, help="本机 VictoriaMetrics 可执行文件")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as directory:
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        cmd = [args.binary.resolve(), f"-httpListenAddr=127.0.0.1:{port}", "-retentionPeriod=2d",
               "-memory.allowedBytes=128MiB", "-loggerLevel=ERROR", "-storageDataPath=" + directory]
        with subprocess.Popen(cmd, cwd=directory) as proc:
            try:
                deadline = time.monotonic() + 15
                while proc.poll() is None and time.monotonic() < deadline:
                    try:
                        call(port, "/health")
                    except OSError:
                        time.sleep(.1)
                    else:
                        if proc.poll() is None:
                            baseline = json.loads(BASE.read_text())
                            end = int(time.time()) - 120
                            for phase, offset in (("previous", 7200), ("mixed", 3600), ("disabled", 0)):
                                replay(port, baseline, end - offset, phase)
                            return
                raise RuntimeError("临时 VictoriaMetrics 未就绪")
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()


if __name__ == "__main__":
    main()
