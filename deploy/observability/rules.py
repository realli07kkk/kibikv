#!/usr/bin/env python3
"""读取 --probe=keys 的离线输出，生成可选的 PromQL 告警规则。仅输出到 stdout。"""

import argparse
import ipaddress
import json
from pathlib import Path
import re
import sys

from external import PROBE_TTL


def unique(pairs):
    value = dict(pairs)
    if len(pairs) != len(value):
        raise ValueError("duplicate fields")
    return value


def inventory(path):
    with Path(path).open("rb") as f:
        raw = f.read(1048577)
    if len(raw) > 1048576:
        raise ValueError("oversize")
    data = json.loads(raw, object_pairs_hook=unique)
    product, entries, hosts, peers = (data[k] for k in ("product", "entries", "hosts", "etcd"))
    if not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}", product):
        raise ValueError("product")
    for items in (entries, hosts, peers, data["canaries"]):
        if not isinstance(items, list) or not 1 <= len(items) <= 512:
            raise ValueError("invalid inventory")
    for addr in hosts + peers:
        if str(ipaddress.ip_address(addr)) != addr or "%" in addr:
            raise ValueError("host")
    if not set(peers) <= set(hosts):
        raise ValueError("etcd")
    for entry in entries:
        addr, _, port = entry.rpartition(":")
        ip = ipaddress.ip_address(addr.strip("[]"))
        canonical = f"[{ip}]" if ip.version == 6 else str(ip)
        if str(ip) not in hosts or addr != canonical or not port.isascii() or not port.isdecimal() or port.startswith("0") or not 0 < int(port) <= 65535:
            raise ValueError("entry")
    groups = [x["group"] for x in data["canaries"]]
    if len(groups)*len(entries) > 256 or any(type(g) is not int or not 1 <= g <= 9999 for g in groups):
        raise ValueError("groups")
    for values in (entries, hosts, peers, groups):
        if len(set(values)) != len(values):
            raise ValueError("duplicate")
    return product, entries, groups, hosts, peers


def rules(layout, *, otel=False, node=False, etcd=False, disk_percent=None):
    product, entries, groups, hosts, peers = layout
    result = []

    def add(name, expression, summary, *, page="access", board="availability",
            level="warning", hold="1m", **labels):
        result.append({"alert": "KibiKV" + name, "expr": expression, "for": hold,
                       "labels": dict(product=product, severity=level, **labels),
                       "annotations": dict(summary=summary, runbook_path="/docs/troubleshooting/" + page + "/",
                                           dashboard_uid="kibikv-" + board)})

    # 每个预期组合单独核对，缺测和来源冲突均不计为业务读失败。
    # 将缺少多个字段和预算耗尽合并为同一条告警，避免按采集端附加标签重复通知。
    for group in groups:
        failures = []
        for entry in entries:
            sel = f'{{product="{product}",entry="{entry}",group="{group}"}}'
            stamp, seen, ok = ("kibikv_probe_" + k + sel for k in ("timestamp_seconds", "observed", "success"))
            age = "(time() - " + stamp + ")"
            single = " and ".join(f"(count({x}) == 1)" for x in (stamp, seen, ok))
            valid = f"({age} >= 0) and ({age} <= {PROBE_TTL}) and ({seen} == 1) and on() ({single})"
            fail = f"({ok} == 0) and {valid}"
            unknown = f"vector(1) unless on() ((({ok} == 0) or ({ok} == 1)) and {valid})"
            add("ProbeMissing", unknown, "探测缺测、来源重复、时钟异常或预算耗尽，核对采集器与验证键。",
                entry=entry, group=str(group), page="monitoring")
            add("ProbeReadFailed", fail, "专用键读回失败，核对业务链路、权限和预期值。", entry=entry, group=str(group))
            failures.append("(" + fail + ")")
        add("GroupAllReadsFailed", "vector(1) and on() " + " and on() ".join(failures),
            "同一预期组从全部入口读回失败。先分辨探测身份、标记键和实际业务影响。",
            group=str(group), level="critical", page="routing", hold="30s")

    if otel:
        dash = f'{{"service.name"=~"kibikv-(core|dashboard)","kibikv.product"="{product}"}}'
        for service, title in (("core", "Core"), ("proxy", "Proxy")):
            src = dash if service == "core" else f'{{"service.name"="kibikv-proxy","kibikv.product"="{product}"}}'
            heartbeat = "kibikv_process_uptime_seconds" + src
            if service == "core":
                # 共享 Core 的进程序列不带单个集群的名称。清单在线状态为 0 也证明节点还在采集。
                heartbeat = '{__name__=~"kibikv_process_uptime_seconds|kibikv_core_cluster_online",' + src[1:]
            add(service.title() + "MetricsMissing", f"absent_over_time({heartbeat}[2m])",
                title + " 所有进程的原生指标中断，核对进程、Collector 和存储。", page="monitoring", board="runtime")
        # 只有租约模式发出这些序列。允许新旧节点的采样在短时切换窗口内交叠。
        add("CoreLeaderCount", f"sum by (cluster_id) (last_over_time(kibikv_core_leader_ready{dash}[90s])) != 1",
            "集群中就绪的 Master 数量异常，请逐台核对选主版本和探针状态。", hold="2m", page="control", board="control")
        add("CoreLeaseDeadline", f"min by (cluster_id) (last_over_time(kibikv_core_lease_remaining_seconds{dash}[30s])) < 1",
            "续租确认剩余时间不足一秒，请核对 etcd 请求耗时、调度和网络。", hold="0s", page="control", board="control")
        add("CoreLeaderFlapping", f"sum by (cluster_id) (increase(kibikv_core_leadership_losses_total{dash}[5m])) >= 3",
            "五分钟内退出 Master 至少三次，核对维护窗口和选主记录。", hold="0s", page="control", board="control")
        add("CoreHandoffPending", f"max by (cluster_id) (last_over_time(kibikv_core_handoff_pending{dash}[90s])) > 0",
            "切换 Master、节点维护或容量迁出仍在等待。请查原操作、任务和预留容量。", hold="2m", page="control", board="control")
        for key, name, title in (("capacity_exhausted", "CapacityExhausted", "接管容量不足，请检查节点和并发恢复预算。"),
                                 ("failover_sample_stale", "FailoverStale", "内置 HA 暂无巡检结果或结果已过期。请检查 Core 接管状态和节点连通性。"),
                                 ("failover_drain_pending", "FailoverDrain", "尚未确认所有 Proxy 已暂停转发并处理完已有请求。请逐台检查。"),
                                 ("failover_fenced_pending", "FailoverFenced", "请确认原主库仍被隔离，并检查副本是否已提升为主库。"),
                                 ("tasks_review", "TaskReview", "共享任务结果未知，请在原执行节点核对执行记录。"),
                                 ("task_deliveries_pending", "DeliveryPending", "通知持续未确认，请核对接收端，避免重复发送。"),
                                 ("recovery_blocked", "RecoveryBlocked", "接管尚未完成。请检查节点身份、复制状态、路由和 Proxy 返回的确认结果。")):
            add("Core" + name, f"max by (cluster_id) (last_over_time(kibikv_core_{key}{dash}[90s])) > 0",
                title, hold="2m", page="control", board="control")
        review = dash[:-1] + ',result="review"}'
        add("CoreSlotMoveReview", f"sum by (cluster_id) (increase(kibikv_core_slot_moves_total{review}[5m])) > 0",
            "在线 slot 迁移待核对。按原操作号检查参与入口和两端数据，保留私有副本。", hold="0s", page="control", board="control")
        add("CoreSlotCopyCleanup", f"sum by (cluster_id) (increase(kibikv_core_slot_copy_cleanup_errors_total{dash}[5m])) > 0",
            "迁移副本清理失败。请在执行节点核对操作回执和磁盘。", hold="0s", page="control", board="control")
        capacity = dash[:-1] + ',result="capacity"}'
        add("CoreTaskCapacity", f"sum by (cluster_id) (increase(kibikv_core_task_transitions_total{capacity}[5m])) > 0",
            "共享任务容量受限，请先核实结果未知的执行记录。", hold="0s", page="control", board="control")
        add("CoreLegacyHA", f"sum by (cluster_id) (increase(kibikv_core_failover_legacy_rejected_total{dash}[5m])) > 0",
            "检测到旧 HA 服务请求，请核对自动拉起和密钥回收。", hold="0s", page="control", board="control")
        fresh = "kibikv_monitor_fresh" + dash
        add("FrameStale", f"absent_over_time({fresh}[2m]) or (max({fresh}) == 0)",
            "Core 监控数据缺失或已过期。请暂停变更并检查采集状态。", page="monitoring", board="control")
        for key, name, title in (("delivery_failures", "DeliveryFailed", "告警通知发生渠道失败。"),
                                 ("queue_dropped", "AlertDropped", "告警通知队列已丢弃记录。")):
            add(name, f"sum(increase(kibikv_alert_{key}_total{dash}[5m])) > 0",
                title + "请核对外发历史。", hold="0s", page="monitoring", board="control")

    if node:
        for host in hosts:
            labels = f'job="kibikv-node",product="{product}",host="{host}"'
            up = "up{" + labels + "}"
            add("HostMissing", f"absent({up}) or ({up} == 0)", "主机采集不可达，检查目标与标签。",
                host=host, page="monitoring", board="infrastructure")
            if disk_percent is not None:
                disk = "{" + labels + ',fstype!~"tmpfs|devtmpfs|overlay|squashfs"}'
                expr = f"100 * (1 - node_filesystem_avail_bytes{disk} / (node_filesystem_size_bytes{disk} > 0))"
                add("FilesystemBudget", expr + " > " + str(disk_percent), "文件系统超过本环境配置的容量预算。",
                    host=host, page="capacity", board="infrastructure", hold="5m")

    if etcd:
        healthy = []
        for host in peers:
            sel = f'{{job="kibikv-etcd",product="{product}",host="{host}"}}'
            up, leader = "up" + sel, "etcd_server_has_leader" + sel
            add("EtcdMemberMissing", f"vector(1) unless on() (({up} == 1) and on(host,product) {leader})",
                "未取得成员状态，请独立核实 etcd 和采集端。", host=host, page="control", board="infrastructure")
            add("EtcdNoLeader", f"({leader} == 0) and on(host,product) ({up} == 1)",
                "成员报告未见 Leader，请核查其他成员与网络。", host=host, page="control", board="infrastructure")
            healthy.append(f"(max(({leader} == 1) and on(host,product) ({up} == 1)) or vector(0))")
        add("EtcdMajorityUnconfirmed", " + ".join(healthy) + " < " + str(len(peers)//2+1),
            "无法确认多数成员可达且观察到 Leader。暂停管理变更，检查仲裁和采集链路。",
            level="critical", page="control", board="infrastructure")
    return {"groups": [{"name": "kibikv-" + product, "rules": result}]}


def yaml_text(value):
    """规则的字符串全部使用 JSON 双引号格式，避免主机、标点或 PromQL 被解释为 YAML 标记。"""
    def quote(s):
        return json.dumps(s, ensure_ascii=False)
    lines = ["groups:"]
    for group in value["groups"]:
        lines.extend(["  - name: " + quote(group["name"]), "    rules:"])
        for row in group["rules"]:
            lines.extend(["      - alert: " + row["alert"], "        expr: " + quote(row["expr"]),
                          "        for: " + quote(row["for"])])
            for part in ("labels", "annotations"):
                lines.append("        " + part + ":")
                lines.extend("          " + k + ": " + quote(v) for k, v in row[part].items())
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("inventory", help="kibikv-admin --cluster-plan=FILE --probe=keys 的 JSON 输出")
    parser.add_argument("--otel", action="store_true", help="启用带原生 OTLP 标签的心跳与告警投递规则")
    parser.add_argument("--node", action="store_true", help="按清单主机生成独立主机采集规则")
    parser.add_argument("--etcd", action="store_true", help="按清单成员生成 etcd 观测规则")
    parser.add_argument("--disk-percent", type=int, help="按实际预算选择磁盘占用上限，与 --node 配合")
    args = parser.parse_args()
    if args.disk_percent is not None and (not args.node or not 0 < args.disk_percent < 100):
        parser.error("--disk-percent 需要 --node，取值为 1–99")
    try:
        layout = inventory(args.inventory)
    except (KeyError, TypeError, ValueError, OSError, AttributeError, OverflowError, RecursionError):
        parser.error("请重新生成并核对探测清单")
    sys.stdout.write(yaml_text(rules(layout, otel=args.otel, node=args.node, etcd=args.etcd,
                                     disk_percent=args.disk_percent)))
