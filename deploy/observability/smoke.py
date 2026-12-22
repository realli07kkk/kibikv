"""通过 Collector 写入三种合成信号，要求后端能读回本次样本。"""

import base64
import http.client
import json
import secrets
import time
import urllib.parse

from packages import ROOT


def request(port, path, payload=None, password=None, timeout=4):
    # 固定回环地址，不走环境代理，也不跟随重定向。
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    headers = {}
    if password:
        auth = base64.b64encode(("admin:" + password).encode()).decode()
        headers["Authorization"] = "Basic " + auth
    try:
        if payload is not None:
            headers["Content-Type"] = "application/json"
            conn.request("POST", path, json.dumps(payload), headers)
        else:
            conn.request("GET", path, headers=headers)
        response = conn.getresponse()
        body = response.read().decode()
        if response.status != 200:
            raise OSError(f"{port}{path} 返回 HTTP {response.status}，{body[:200]}")
        return body
    except http.client.HTTPException as err:
        raise OSError(f"{port} HTTP 响应异常") from err
    finally:
        conn.close()


def verify(password):
    for name in ("metrics", "logs", "traces"):
        result = json.loads(request(3000, f"/api/datasources/uid/kibikv-{name}/health",
                                    password=password))
        if result.get("status") != "OK":
            raise RuntimeError(f"Grafana 数据源 {name} 不可用，{result.get('message')}")
    print("Grafana 三个数据源健康检查通过")
    templates = sorted((ROOT / "dashboards").glob("kibikv-*.json"))
    if not templates:
        raise RuntimeError("缺少 KibiKV 看板模板")
    for template in templates:
        uid = template.stem
        response = json.loads(request(3000, "/api/dashboards/uid/" + uid, password=password))
        board = response["dashboard"]
        if board.get("uid") != uid or not board.get("panels"):
            raise RuntimeError(f"Grafana 看板 {uid} 未正确加载")
    print(f"Grafana 已加载 {len(templates)} 个 KibiKV 看板")

    trace_id = secrets.token_hex(16)
    span_id = secrets.token_hex(8)
    message = "kibikv-probe-" + trace_id
    now = time.time_ns()
    # 随机值只进入样本值，避免每次验证在指标库里增加新的时序。
    value = secrets.randbelow(1_000_000_000) + 1
    metric = "kibikv_otel_probe"
    resource = {"attributes": [{"key": "service.name", "value": {"stringValue": "kibikv-probe"}}]}
    signals = {
        "Metrics": {"metrics": [{"name": metric, "gauge": {"dataPoints": [
            {"timeUnixNano": str(now), "asInt": str(value)}]}}]},
        "Logs": {"logRecords": [{"timeUnixNano": str(now), "traceId": trace_id, "spanId": span_id,
                                 "body": {"stringValue": message}}]},
        "Spans": {"spans": [{"traceId": trace_id, "spanId": span_id, "name": "kibikv.probe",
                            "kind": 1, "startTimeUnixNano": str(now - 1_000_000),
                            "endTimeUnixNano": str(now)}]},
    }
    for kind, records in signals.items():
        path = "traces" if kind == "Spans" else kind.lower()
        request(4318, "/v1/" + path, {"resource" + kind: [
            {"resource": resource, "scope" + kind: [records]}]})

    def metrics():
        params = urllib.parse.urlencode({"match[]": metric, "start": now // 1_000_000_000 - 1})
        rows = request(8428, "/api/v1/export?" + params)
        return any(value in json.loads(line)["values"] for line in rows.splitlines())

    def logs():
        params = urllib.parse.urlencode({"query": f'_time:5m "{message}"', "limit": 1})
        rows = request(9428, "/select/logsql/query?" + params)
        return any(json.loads(line).get("_msg") == message for line in rows.splitlines())

    def traces():
        result = json.loads(request(10428, "/select/jaeger/api/traces/" + trace_id))
        return any(t.get("traceID") == trace_id for t in result.get("data") or [])

    pending = {"metrics": metrics, "logs": logs, "traces": traces}
    deadline = time.monotonic() + 30
    last_error = ""
    while pending:
        time.sleep(1)
        for name, check in list(pending.items()):
            try:
                if check():
                    del pending[name]
                    print(f"OTLP/HTTP → {name} 写入和查询通过", flush=True)
            except OSError as err:
                last_error = str(err)
        if pending and time.monotonic() >= deadline:
            raise RuntimeError(f"{', '.join(pending)} 未读回样本，检查 collector.log。{last_error}")
    print(f"验证完成，trace_id={trace_id}")
