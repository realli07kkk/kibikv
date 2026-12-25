#!/usr/bin/env python3
"""由共享指标字典生成可导入、可文件预置的 Grafana Classic JSON。"""

import argparse
from collections import defaultdict
from dataclasses import dataclass
import json
from pathlib import Path
import zipfile

import external

ROOT = Path(__file__).resolve().parent
DICTIONARY = ROOT.parents[1] / "doc/shared/otel_metrics_zh.md"
OUTPUT = ROOT / "dashboards"
ALERT = ROOT.parents[1] / "pkg/alert"
DS = {"type": "prometheus", "uid": "$ds"}
SCOPES = {
    "cluster": "集群", "proxy": "入口", "server": "节点", "group": "存储组",
    "slot": "slot", "command": "命令", "rule": "策略规则", "error": "错误码",
    "migration": "作业",
}
# 每个看板的标题、排查方向、常用跳转与顶部读数。短名省略 kibikv_，范围.字段指监控帧。
BOARDS = {
    "overview": ("全局总览", "先查采集是否有效，再对照流量、错误、主库和容量。点击卡片进入专题。",
                 "cluster ingress server control availability",
                 "monitor_fresh cluster.proxies_online cluster.primaries_online cluster.qps cluster.error_percent cluster.memory_percent"),
    "cluster": ("集群健康", "按集群比较，集群层仅汇总有效样本。审计取 Core 自身。",
                "topology ingress control ha recovery",
                "cluster.groups cluster.proxies_online cluster.monitor_coverage cluster.replicas_down cluster.slots_unassigned cluster.backup_missing"),
    "topology": ("存储组与 slot", "组的容量取主库。slot 流量来自在线采集，分析热点前先核对采集批次。",
                 "server cluster migration",
                 "cluster.slot_data_stable cluster.slots_pending cluster.slots_migrating cluster.migration_parallel"),
    "server": ("存储节点", "先看角色、内存和复制延迟，再检查 I/O 线程、脚本和连接。",
               "topology storage ha",
               "server.online server.primary server.qps server.memory_percent server.hit_percent server.lag_bytes"),
    "storage": ("持久化与内存", "比较 fork、写时复制、后台快照与刷盘。未启用 AOF 时部分面板为空。",
                "server cluster topology",
                "server.rdb_save_failed server.aof_enabled server.aof_rewrite_failed server.aof_write_failed"),
    "ingress": ("代理入口", "按 Proxy 地址比较 Core 采集的窗口。扩展监控、审计和诊断可能按需启用。",
                "proxy reactor policy",
                "proxy.online proxy.qps proxy.connections proxy.error_percent proxy.pipeline_pending proxy.p99_us"),
    "proxy": ("代理进程", "直接查看 Proxy 的累计值、连接池和样本。请求分布按命令和阶段筛选。",
              "ingress reactor policy control availability",
              "proxy_qps proxy_connections proxy_backend_ready proxy_pipeline_pending proxy_sample_queue_depth proxy_samples_dropped_total"),
    "reactor": ("Reactor 调度", "只适用于 Reactor 引擎。对照忙时、周期扫描滞后和客户端背压。",
                "proxy ingress runtime",
                "reactor_slow_queue_depth reactor_slow_queue_capacity reactor_write_paused_clients reactor_pending_output_bytes"),
    "policy": ("命令与策略", "命令、错误码和规则分开筛选。错误窗口与命令 P99 需要在线延迟诊断。",
               "proxy ingress cluster",
               "command.qps command.error_percent rule.reject_percent error.window_errors"),
    "control": ("控制面与 etcd", "区分 Core 一元 RPC、锁所有权和 Proxy 在线注册，缺少续租样本时先看注册开关。",
                "ha runtime cluster infrastructure",
                "monitor_fresh monitor_age_seconds dashboard_pending_slots coordinator_lock_held coordinator_registered coordinator_lease_ttl_seconds"),
    "ha": ("高可用与切换", "集群筛选作用于 Core 和 Proxy。内置巡检看 Core，兼容部署看 HA，分开展示以免重复计数。多台 Sentinel 可报告同一故障。",
           "control topology ingress",
           "ha_health_available ha_proxies_alive ha_servers_ready ha_subscription_failures_total"),
    "migration": ("数据迁移", "作业按集群和作业 ID 筛选。Shake 没有集群标签，使用独立的进程选择器。",
                  "topology cluster runtime",
                  "migration.failed migration.stale migration.recovering migration.pending_entries"),
    "runtime": ("进程与遥测", "覆盖全部组件，按服务与进程筛选。短任务可切换到覆盖退出时刻的时间范围。",
                "control proxy migration",
                "process_uptime_seconds process_cpu_cores process_rss_bytes go_goroutines"),
    "infrastructure": ("主机与 etcd", "可选外部采集。先核对主机、成员数和独立采集器，再分析容量、仲裁与刷盘。",
                       "control server storage", ""),
    "recovery": ("备份与恢复", "分开看各组文件、同一候选集和隔离目标的实际恢复。切换集群查看目标记录。",
                 "cluster storage ha",
                 "cluster.backup_groups cluster.backup_fresh_groups cluster.backup_candidate cluster.backup_oldest_seconds cluster.backup_readback cluster.restore_last_success"),
    "availability": ("业务入口可用性", "可选只读探测。验证应用网络经 Proxy 读取每个预期组的专用键，未覆盖写路径。",
                     "ingress topology control infrastructure", ""),
}
EXTERNAL = {"infrastructure": external.infrastructure, "availability": external.availability}
STORAGE = {"内存碎片与异步回收", "后台子进程与写时复制", "RDB 快照", "AOF 持久化"}
# 只有语义明确的状态提供颜色，不替使用者假定延迟或内存 SLO。
GOOD = {"backup_candidate", "restore_last_success", "backup_readback", "probe", "reach", "leader", "observed",
        "core_leader_ready", "core_metadata_write_ready", "core_cluster_online", "online", "link_up", "slot_data_stable", "monitor_fresh", "ha_health_available",
        "coordinator_registered", "coordinator_lock_held"}
BAD = {"core_failover_sample_stale", "core_failover_drain_pending", "core_failover_fenced_pending", "core_recovery_blocked", "core_capacity_exhausted", "failed", "stale", "backup_unavailable", "acl_managed_drift", "audit_storage_error",
       "sentinel_mismatch", "rdb_save_failed", "aof_rewrite_failed", "aof_write_failed"}
FLAGS = {"backup_coordinated", "backup_remote_manifest", "primary", "promoting", "migration_paused", "rdb_bgsave_in_progress", "io_threads_active",
         "aof_enabled", "aof_rewrite_in_progress", "aof_rewrite_scheduled"}
UNITS = {"1": "short", "1/s": "ops", "s": "s", "us": "µs", "By": "bytes",
         "By/s": "Bps", "KiBy/s": "Bps", "%": "percent", "{cpu}": "suffix: 核",
         "ms/s": "suffix: ms/s", "us/s": "suffix: µs/s"}
SERIES = ("#70B5FF", "#60CEC2", "#96A8FF")
SOURCES = {"core": "Core 实例", "proxy": "Proxy 实例", "ha": "HA 实例",
           "shake": "Shake 实例", "any": "进程实例"}


@dataclass(frozen=True)
class Metric:
    name: str
    title: str
    kind: str
    unit: str
    source: str
    labels: tuple
    desc: str
    topic: str
    scope: str = ""

    @property
    def key(self):
        return self.name.removeprefix("kibikv_monitor_" if self.scope else "kibikv_")

    @property
    def ident(self):
        return f"{self.scope}.{self.key}" if self.scope else self.key

    def board(self):
        # 动态目录按进程统计，即使一个集群尚未载入也要能看到同步失败。
        if self.key.startswith("core_catalog_"):
            return "runtime"
        if self.scope:
            if self.scope == "cluster" and self.key.startswith(("backup_", "restore_")):
                return "recovery"
            if self.scope == "server":
                return "storage" if self.topic in STORAGE else "server"
            return {"cluster": "cluster", "proxy": "ingress", "group": "topology", "slot": "topology",
                    "command": "policy", "rule": "policy", "error": "policy", "migration": "migration"}[self.scope]
        return {"proxy": "proxy", "reactor": "reactor", "shake": "migration", "ha": "ha",
                "core": "control", "alert": "control", "dashboard": "control", "monitor": "control", "coordinator": "control"}.get(
                    self.key.split("_")[0], "runtime")

    def services(self):
        if self.board() == "runtime":
            return ["any"]
        return [s.lower() for s in self.source.split("、")]


def read_catalog():
    # 资源指标一名多用。必须对每个 scope 单独生成查询，不能按名称直接合并。
    result = {}
    names = set()
    topic = ""
    for line in DICTIONARY.read_text(encoding="utf-8").splitlines():
        if line.startswith("### "):
            topic = line[4:].strip()
        if not line.startswith("| `kibikv_"):
            continue
        cols = [s.strip().replace("`", "") for s in line.strip("|").split("|")]
        name, title, kind, unit, origin, *attrs, desc = cols
        if (name in names or not topic or not title or not desc or unit not in UNITS
                or kind not in {"Gauge", "Sum", "Histogram"} or len(attrs) > 1):
            raise ValueError(line)
        names.add(name)
        labels = tuple(attrs[0].split("、")) if attrs and attrs[0] != "—" else ()
        for scope in ([""] if attrs else origin.split("、")):
            if scope and (scope not in SCOPES or not name.startswith("kibikv_monitor_")):
                raise ValueError(line)
            m = Metric(name, title, kind, unit, "Core" if scope else origin, labels, desc, topic, scope)
            result[m.ident] = m
    return result


def variable(name, label, expr, key):
    # 用 query_result 提取带点的原生 OTLP 标签，时间范围内已退出的实例也可选择。
    query = ('query_result(count by (choice) (label_replace(last_over_time(' + expr +
             '[$__range]), "choice", "$1", "' + key + '", "(.+)")))')
    return dict(name=name, type="query", label=label, datasource=DS, refresh=2, sort=1,
                multi=True, includeAll=True, allValue=".*", regex='/choice="([^"]+)"/',
                current={"text": "All", "value": "$__all"}, options=[],
                definition=query, query={"query": query, "refId": "StandardVariableQuery"})


def matchers(service):
    if service == "any":
        return ['"service.name"=~"$service"', '"service.instance.id"=~"$any_id"']
    # 滚动升级时也能查到旧 Core 实例，避免历史区间断档。
    out = ['"service.name"=~"kibikv-(core|dashboard)"' if service == "core" else f'"service.name"="kibikv-{service}"']
    if service in ("core", "proxy"):
        out.append('"kibikv.product"=~"$product"')
    return out + [f'"service.instance.id"=~"${service}_id"']


def variables(metrics):
    services = {s for m in metrics for s in m.services()}
    variables = [dict(type="datasource", name="ds", label="数据源", query="prometheus", refresh=1,
                      current={"text": "VictoriaMetrics", "value": "kibikv-metrics"}, options=[])]
    uptime = "kibikv_process_uptime_seconds"
    if services & {"core", "proxy"}:
        # 共享 Core 的进程指标没有集群标签，使用节点发布的集群在线状态补齐列表。
        discovery = '{__name__=~"kibikv_process_uptime_seconds|kibikv_core_cluster_online",'
        variables.append(variable("product", "集群", discovery + '"kibikv.product"!=""}', "kibikv.product"))
    if "any" in services:
        variables.append(variable("service", "服务", uptime, "service.name"))
    for service in SOURCES:
        if service in services:
            selector = ",".join(matchers(service)[:-1])
            source = discovery if service == "core" else uptime + "{"
            variables.append(variable(service + "_id", SOURCES[service], source + selector + "}",
                                      "service.instance.id"))
    for scope, title in SCOPES.items():
        if scope == "cluster" or not any(m.scope == scope for m in metrics):
            continue
        # 对资源直接取标签集合。低频错误或刚结束的迁移不依赖当前时刻有样本。
        selector = ",".join(matchers("core") + [f'scope="{scope}"'])
        anchor = {"server": "online", "group": "online", "proxy": "online", "migration": "failed",
                  "slot": "key_qps", "error": "window_errors"}.get(scope)
        if anchor:
            expr = "kibikv_monitor_" + anchor + "{" + selector + "}"
        else:
            expr = '{__name__=~"kibikv_monitor_.+",' + selector + '}'
        variables.append(variable(scope, title, expr, "resource"))
    for attr, title, key in (("reactor", "循环", "reactor_queue_depth"), ("command", "命令", "proxy_command_calls_total"),
                             ("stage", "采样阶段", "proxy_request_duration_seconds"), ("signal", "信号", "otel_export_attempts_total")):
        m = next((m for m in metrics if m.key == key and not m.scope), None)
        if not m:
            continue
        suffix = "_count" if m.kind == "Histogram" else ""
        selector = ",".join(matchers(m.services()[0]))
        variables.append(variable(attr, title, m.name + suffix + "{" + selector + "}", attr))
    return variables


def selector(m, service, suffix=""):
    labels = matchers(service)
    if m.scope:
        labels.append(f'scope="{m.scope}"')
        if m.scope != "cluster":
            labels.append('resource=~"$' + m.scope + '"')
    for dim in m.labels:
        if dim in ("command", "stage", "signal", "reactor"):
            labels.append(f'{dim}=~"${dim}"')
    return m.name + suffix + "{" + ",".join(labels) + "}"


def legend(m, service):
    labels = []
    if service in ("core", "proxy"):
        labels.append("kibikv.product")
    if m.scope and m.scope != "cluster":
        labels.append("resource")
    if not m.scope and (service == "any" or len(m.services()) > 1):
        labels.append("service.name")
    labels.extend(m.labels)
    labels.append("service.instance.id")
    return " · ".join("{{" + k + "}}" for k in labels)


def target(expr, series, index=0, instant=False):
    return {"refId": chr(65 + index), "expr": expr, "legendFormat": series, "datasource": DS,
            "format": "time_series", "editorMode": "code", "range": not instant, "instant": instant}


def queries(m, service, mode):
    base = selector(m, service)
    series = legend(m, service)
    if m.kind == "Histogram":
        count = selector(m, service, "_count")
        if mode == "samples":
            return [target(count, series)]
        total = selector(m, service, "_sum")
        buckets = selector(m, service, "_bucket")
        # 每个属性组合保持独立，按 le 求分位数。单样本任务保留自启动以来均值。
        hist = f"rate({buckets}[$__rate_interval])"
        return [target(f"histogram_quantile({q}, {hist})", label + series, i)
                for i, (q, label) in enumerate(((0.95, "P95 · "), (0.99, "P99 · ")))] + [
                    target(f"{total} / ({count} > 0)", "累计均值 · " + series, 2)]
    if m.key == "rdb_last_save_time":
        base += " * 1000"
    elif m.unit == "KiBy/s":
        base += " * 1024"
    if m.kind == "Sum" and mode != "stat":
        return [target(base, "累计 · " + series),
                target(f"rate({base}[$__rate_interval])", "每秒 · " + series, 1)]
    return [target(base, series, instant=mode == "stat")]


def link(dest, title):
    return {"type": "link", "title": title, "url": "/d/kibikv-" + dest,
            "targetBlank": False, "includeVars": True, "keepTime": True, "icon": "dashboard"}


def fields(m, mode, index):
    unit = UNITS[m.unit]
    if m.key == "gc_cpu_fraction":
        unit = "percentunit"
    elif m.key == "rdb_last_save_time":
        unit = "dateTimeAsIso"
    elif m.key == "active_defrag_running":
        unit = "percent"
    if mode == "samples":
        unit = "short"
    fixed = mode == "stat"
    color = SERIES[index % len(SERIES)]
    defaults = {"unit": unit, "noValue": "无样本", "mappings": [],
                "color": {"mode": "fixed", "fixedColor": color} if fixed else {"mode": "palette-classic"},
                "thresholds": {"mode": "absolute", "steps": [{"color": "blue", "value": None}]}}
    overrides = []
    if not fixed:
        defaults["custom"] = dict(drawStyle="line", lineInterpolation="linear", lineWidth=2, fillOpacity=10,
                                  gradientMode="opacity", showPoints="auto", pointSize=4, spanNulls=False,
                                  axisPlacement="auto", axisLabel="", scaleDistribution={"type": "linear"})
        if m.kind == "Sum":
            rate_unit = {"By": "Bps", "us": "suffix: µs/s", "1": "ops"}[m.unit]
            overrides.append({"matcher": {"id": "byFrameRefID", "options": "B"}, "properties": [
                {"id": "unit", "value": rate_unit}, {"id": "custom.axisPlacement", "value": "right"},
                {"id": "custom.fillOpacity", "value": 0}, {"id": "custom.lineStyle", "value": {"fill": "dash"}}]})
    if m.key in GOOD | BAD | FLAGS:
        defaults.update(min=0, max=1, decimals=0)
        if not fixed:
            defaults["custom"]["lineInterpolation"] = "stepAfter"
        if m.key in GOOD | BAD:
            colors = ["red", "green"] if m.key in GOOD else ["green", "red"]
            # 健康备节点、只读演练的 0 值是正常状态，需结合其他节点和配置判断。
            if m.key in {"core_cluster_online", "core_leader_ready", "core_metadata_write_ready"}:
                colors = ["blue", "green"]
            defaults["thresholds"]["steps"] = [{"color": colors[0], "value": None}, {"color": colors[1], "value": 1}]
            if fixed:
                defaults["color"] = {"mode": "thresholds"}
            states = {"backup_candidate": ("无候选", "有候选"), "backup_readback": ("待校验", "已读取校验"),
                      "restore_last_success": ("需复查", "完成"), "probe": ("失败", "一致"),
                      "reach": ("不可达", "可达"), "leader": ("未见", "有主"), "observed": ("未确认", "有结果"),
                      "online": ("离线", "在线"), "link_up": ("断开", "连通"),
                      "core_leader_ready": ("本机未就绪", "本机 Master 就绪"),
                      "core_metadata_write_ready": ("暂不可用", "允许增删空分组"),
                      "core_slot_move_active": ("没有正在执行的迁移", "迁移中"),
                      "core_recovery_blocked": ("无阻塞", "接管受阻"),
                      "core_failover_sample_stale": ("巡检结果有效", "缺失或过期"),
                      "core_failover_drain_pending": ("无待确认项", "排空未确认"),
                      "core_failover_fenced_pending": ("无待确认项", "隔离待核对"),
                      "core_capacity_exhausted": ("有余量或未竞争", "容量不足"),
                      "core_cluster_online": ("未接管或停止", "运行中"), "monitor_fresh": ("无有效帧", "有效"), "slot_data_stable": ("未就绪", "稳定"),
                      "coordinator_lock_held": ("未确认", "持有"), "coordinator_registered": ("未登记", "已登记"),
                      "ha_health_available": ("缺测", "可用")}.get(m.key, ("正常", "异常"))
            defaults["mappings"] = [{"type": "value", "options": {
                str(j): {"color": colors[j], "text": state, "index": j} for j, state in enumerate(states)}}]
    return {"defaults": defaults, "overrides": overrides}


def panel(m, service, mode="trend", index=0, dest=None):
    title = m.title
    if len(m.services()) > 1:
        title = SOURCES[service].split()[0] + " · " + title
    desc = m.desc + "\n\n" + m.name + " · " + m.kind + " · " + m.unit
    if m.scope:
        desc += " · scope=" + m.scope
    if mode == "samples":
        title += " · 样本数"
        desc += "\n统计起点以来的样本总数。先看当前窗口内是否有新增样本，再判断分位数。"
        if m.key == "ha_failure_detection_duration_seconds" and service == "core":
            desc += "多台 Sentinel 可分别确认同一次故障。"
    elif m.kind == "Histogram":
        desc += "\nP95、P99 按速率窗口计算。累计均值从上报实例统计起点计算。无新样本不补零。"
    elif m.kind == "Sum" and mode != "stat":
        desc += "\n实线为累计值，右轴虚线为每秒速率。短任务单点只看累计值。"
    fixed = mode == "stat"
    config = fields(m, mode, index)
    if dest:
        config["defaults"]["links"] = [{"title": "查看" + BOARDS[dest][0],
                                          "url": "/d/kibikv-" + dest + "?${__url_time_range}&${__all_variables}"}]
    elif m.scope in {"group", "proxy"} and m.key in {"online", "qps", "lag_bytes"}:
        config["defaults"]["links"] = [drill("availability", m.scope, "resource")]
    elif m.scope == "server" and m.key in {"rdb_save_failed", "aof_write_failed", "memory_percent", "qps"}:
        peer = "server" if m.board() == "storage" else "storage"
        config["defaults"]["links"] = [drill(peer, "server", "resource")]
    if fixed:
        options = dict(colorMode="value", graphMode="none", justifyMode="auto", orientation="auto",
                       textMode="auto", wideLayout=True, reduceOptions={"calcs": ["lastNotNull"], "fields": "", "values": False})
    else:
        options = {"legend": {"displayMode": "table", "placement": "bottom", "calcs": ["lastNotNull", "max"],
                              "showLegend": True, "height": 70},
                   "tooltip": {"mode": "multi", "sort": "desc", "maxHeight": 480}}
    return {"title": title, "description": desc, "type": "stat" if fixed else "timeseries",
            "datasource": DS, "fieldConfig": config, "options": options, "targets": queries(m, service, mode)}


class Layout:
    def __init__(self):
        self.panels = []
        self.y = self.seq = 0

    def place(self, item, x, y, w, h):
        self.seq += 1
        item.update(id=self.seq, gridPos=dict(x=x, y=y, w=w, h=h))

    def row(self, title, items, folded=False, cards=False):
        # 展开与折叠用同一套坐标。Grafana 折叠行的图表必须内嵌到 row.panels。
        if title:
            row = {"type": "row", "title": title, "collapsed": folded, "panels": []}
            self.place(row, 0, self.y, 24, 1)
            self.panels.append(row)
            self.y += 1
        height = 4 if cards else 9
        y = self.y
        columns = len(items) if cards else (3 if len(items) % 3 == 0 and len(items) > 2 else 2)
        for start in range(0, len(items), columns):
            line = items[start:start+columns]
            width = 24 // len(line)
            for pos, item in enumerate(line):
                self.place(item, pos * width, y, width, height)
                (row["panels"] if folded else self.panels).append(item)
            y += height
        if not folded:
            self.y = y


def drill(dest, variable, label):
    # 只传递目标支持的筛选项，点击单条曲线时以该行的资源替代 All。
    return {"title": "定位到" + BOARDS[dest][0], "url": (
        "/d/kibikv-" + dest + "?${__url_time_range}&${ds:queryparam}&${product:queryparam}"
        "&var-" + variable + "=${__field.labels." + label + ":percentencode}")}


def external_layout(slug, layout):
    items = EXTERNAL[slug]()
    def draw(series, fixed=False, i=0):
        kind = "stat" if fixed else "trend"
        style = Metric("kibikv_" + series.flag, series.title, "Gauge", "1", "Core", (), "", "")
        chart = panel(style, "core", kind, i)
        defaults = chart["fieldConfig"]["defaults"]
        defaults["unit"] = series.unit
        if series.drill == "ingress":
            defaults["links"] = [drill("ingress", "proxy", "entry")]
        if series.drill == "topology":
            defaults["links"] = [drill("topology", "group", "group")]
        chart["targets"] = [target(series.expression, series.legend, instant=fixed)]
        chart["description"] = series.description + "\n\n可选外部采集，缺测时检查标签与样本时间。"
        return chart

    cards = items[0][1]
    layout.row(None, [draw(v, True, i) for i, v in enumerate(cards)], cards=True)
    for heading, rows in items:
        layout.row(heading, [draw(v) for v in rows])
    result = variables([])
    if slug == "infrastructure":
        src = 'up{job=~"kibikv-node|kibikv-etcd",product!=""}'
        result.extend([variable("product", "集群", src, "product"),
                       variable("host", "主机", src.replace('!=""', '=~"$product"'), "host")])
    else:
        src = 'kibikv_probe_timestamp_seconds{product=~"$product"}'
        result.extend([variable("product", "集群", 'kibikv_probe_timestamp_seconds{product!=""}', "product"),
                       variable("proxy", "业务入口", src, "entry"),
                       variable("group", "预期组", src, "group")])
    return result


def make_board(slug, catalog):
    title, brief, nearby, top = BOARDS[slug]
    metrics = [m for m in catalog.values() if m.board() == slug]
    cards = [catalog[k] for k in top.split()]
    layout = Layout()
    opts = None
    if slug in EXTERNAL:
        opts = external_layout(slug, layout)
    else:
        layout.row(None, [panel(m, m.services()[0], "stat", i, m.board() if m.board() != slug else None)
                      for i, m in enumerate(cards)], cards=True)
    if slug == "overview":
        for topic, keys in [
            ("客户端体验", "cluster.qps cluster.p99_max_us cluster.error_percent cluster.connections"),
            ("服务完整性", "cluster.monitor_coverage cluster.replicas_down cluster.slots_unassigned cluster.lag_bytes"),
            ("内存与容量", "cluster.used_bytes cluster.capacity_bytes cluster.memory_percent cluster.groups_with_capacity"),
            ("控制面与数据保护", "monitor_collect_duration_seconds coordinator_lock_held cluster.ha_switches cluster.backup_stale")]:
            series = [catalog[k] for k in keys.split()]
            metrics += series
            layout.row(topic, [panel(m, m.services()[0], dest=m.board()) for m in series])
    elif slug not in EXTERNAL:
        rows = defaultdict(list)
        for m in metrics:
            topic = m.topic
            if m.scope in ("group", "slot", "rule", "command", "error", "migration"):
                topic = SCOPES[m.scope] + " · " + topic
            for service in m.services():
                row = rows[topic]
                row.append(panel(m, service))
                if m.kind == "Histogram":
                    row.append(panel(m, service, "samples"))
        for i, (topic, items) in enumerate(rows.items()):
            layout.row(topic, items, folded=i > 0)
    links = [link(k, BOARDS[k][0]) for k in (["overview"] if slug != "overview" else []) + nearby.split()]
    links.append({"type": "dashboards", "title": "全部专题", "asDropdown": True, "tags": ["KibiKV"],
                  "includeVars": True, "keepTime": True, "targetBlank": False})
    number = list(BOARDS).index(slug)
    return {"uid": "kibikv-" + slug, "title": f"KibiKV {number:02} · {title}", "description": brief,
            "schemaVersion": 39, "editable": True, "tags": ["KibiKV", "外部采集" if slug in EXTERNAL else "OpenTelemetry", title],
            "timezone": "browser", "refresh": "30s", "time": {"from": "now-1h", "to": "now"},
            "graphTooltip": 1, "links": links, "templating": {"list": opts or variables(metrics + cards)},
            "panels": layout.panels}


def alert_panels(boards, catalog):
    """告警只指向同作用域的趋势图。卡片和编号不能作为长期标识。"""
    guides = json.loads((ALERT / "guides.json").read_text(encoding="utf-8"))
    targets = {}
    for key in sorted(guides):
        if key.startswith("event."):
            continue
        metric = catalog[key]
        board = boards[metric.board()]
        matches = []
        for row in board["panels"]:
            for panel in row.get("panels", []) or [row]:
                if panel["type"] != "timeseries":
                    continue
                if any(metric.name + "{" in q["expr"] and f'scope="{metric.scope}"' in q["expr"]
                       for q in panel["targets"]):
                    matches.append(panel["id"])
        required = {"product"} | ({metric.scope} - {"cluster"})
        if len(matches) != 1 or not required <= {v["name"] for v in board["templating"]["list"]}:
            raise ValueError(f"{key} 需要唯一的趋势图和筛选变量，实际 {matches}")
        targets[key] = {"uid": board["uid"], "panel": matches[0], "unit": metric.unit}
    return json.dumps(targets, indent=2, ensure_ascii=False) + "\n"


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--check", action="store_true", help="只比对仓库里的 JSON，不改写")
    cli.add_argument("--bundle", type=Path, help="额外导出模板、预置文件、指标说明和导入指南的 ZIP")
    opts = cli.parse_args()
    catalog = read_catalog()
    expected = {}
    boards = {slug: make_board(slug, catalog) for slug in BOARDS}
    for board in boards.values():
        expected[OUTPUT / (board["uid"] + ".json")] = json.dumps(board, ensure_ascii=False, indent=2) + "\n"
    expected[ALERT / "panels_gen.json"] = alert_panels(boards, catalog)
    if opts.check:
        different = set(OUTPUT.glob("*.json")) - expected.keys()
        different.update(p for p, body in expected.items() if not p.exists() or p.read_text(encoding="utf-8") != body)
        if different:
            raise SystemExit("请复核并重新生成看板 " + ", ".join(p.name for p in sorted(different)))
    else:
        OUTPUT.mkdir(exist_ok=True)
        for path, body in expected.items():
            path.write_text(body, encoding="utf-8")
    if opts.bundle:
        opts.bundle.parent.mkdir(parents=True, exist_ok=True)
        # 只带经审核的静态文件，不遍历 .runtime 或打包本机密码。
        with zipfile.ZipFile(opts.bundle, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            for path in expected:
                if path.parent == OUTPUT:
                    archive.write(path, "dashboards/" + path.name)
            archive.write(ROOT / "provisioning/dashboards/kibikv.yaml", "provisioning/dashboards/kibikv.yaml")
            archive.write(ROOT / "grafana.md", "README.md")
            archive.write(DICTIONARY, "otel_metrics_zh.md")
    print(f"{len(boards)} 个看板，{len({m.name for m in catalog.values()})} 个指标，"
          f"{sum(bool(m.scope) for m in catalog.values())} 个范围与字段组合")


if __name__ == "__main__":
    main()
