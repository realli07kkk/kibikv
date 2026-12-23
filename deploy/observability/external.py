"""可选的主机、etcd 和业务探测查询。它们没有 OTLP 的 service.instance.id。"""

from dataclasses import dataclass


@dataclass(frozen=True)
class Series:
    title: str
    expression: str
    unit: str
    description: str
    legend: str = "{{host}}"
    flag: str = ""
    drill: str = ""


PROBE_FIELDS = ("timestamp_seconds", "observed", "success", "duration_seconds")
PROBE_TTL = 120
NODE = 'job="kibikv-node",product=~"$product",host=~"$host"'
ETCD = 'job="kibikv-etcd",product=~"$product",host=~"$host"'
ENTRY = 'product=~"$product",entry=~"$proxy",group=~"$group"'


def infrastructure():
    def node(key, extra=""):
        return "node_" + key + "{" + NODE + extra + "}"

    def rate(key, extra=""):
        return "rate(" + node(key, extra) + "[$__rate_interval])"

    def disk(action, operation):
        a = rate("disk_" + action + "_time_seconds_total")
        b = rate("disk_" + operation + "_completed_total")
        return a + " / (" + b + " > 0)"

    def etcd(key):
        return "etcd_" + key + "{" + ETCD + "}"

    def quantile(key):
        return "histogram_quantile(0.99, rate(" + etcd(key + "_bucket") + "[$__rate_interval]))"

    cpu = '100 * (1 - avg by (product, host) (' + rate("cpu_seconds_total", ',mode="idle"') + "))"
    # 使用相同分区的可用量与总量。保留设备和挂载点，避免相加重复计算。
    fs_filter = ',fstype!~"tmpfs|devtmpfs|overlay|squashfs"'
    fs = '100 * (1 - ' + node("filesystem_avail_bytes", fs_filter) + " / (" + node(
        "filesystem_size_bytes", fs_filter) + " > 0))"
    disk_key = "{{host}} · {{device}}"
    return [
        ("负载与文件系统", [
            Series("CPU 非空闲占比", cpu, "percent", "全部核心非空闲时间占比，包含 I/O 等待。"),
            Series("可用内存", node("memory_MemAvailable_bytes"), "bytes", "操作系统估算的可用量，另核对容器配额。"),
            Series("分区已用占比", fs, "percent", "按普通账号可用空间换算，检查数据、日志和快照目录。",
                   "{{host}} · {{mountpoint}}"),
            Series("系统文件句柄使用率", "100 * " + node("filefd_allocated") + " / (" + node("filefd_maximum") + " > 0)",
                   "percent", "系统层的文件句柄预算，进程限制需要另查。"),
        ]),
        ("设备与网络", [
            Series("每次读耗时", disk("read", "reads"), "s", "设备读请求平均时间，无完成请求时缺测。", disk_key),
            Series("每次写耗时", disk("write", "writes"), "s", "设备写请求平均时间，与后台保存及复制对照。", disk_key),
            Series("接收流量", rate("network_receive_bytes_total"), "Bps", "各网卡每秒接收字节数。", disk_key),
            Series("发送流量", rate("network_transmit_bytes_total"), "Bps", "各网卡每秒发送字节数。", disk_key),
            Series("TCP 重传", rate("netstat_Tcp_RetransSegs"), "ops", "系统范围内每秒重传的 TCP 报文段。"),
            Series("时钟偏差", node("timex_offset_seconds"), "s", "内核时间调整偏差，未采集 timex 时缺测。"),
        ]),
        ("etcd 仲裁与写入", [
            Series("抓取成员", "up{" + ETCD + "}", "short", "1 为独立采集器可达，不能据此断言具备仲裁。", flag="reach"),
            Series("成员观察到 Leader", etcd("server_has_leader"), "short", "逐成员观察，需分别核对没有样本的成员。", flag="leader"),
            Series("成员选主变动", "increase(" + etcd("server_leader_changes_seen_total") + "[$__rate_interval])",
                   "short", "每个成员报告的窗口增量，同一次选举可能被多台观察到。"),
            Series("WAL 刷盘 P99", quantile("disk_wal_fsync_duration_seconds"), "s", "仅有新增刷盘样本时判读。"),
            Series("成员往返 P99", quantile("network_peer_round_trip_time_seconds"), "s", "区分同机和跨机往返。",
                   "{{host}} → {{To}}"),
            Series("提案失败", "rate(" + etcd("server_proposals_failed_total") + "[$__rate_interval])",
                   "ops", "按成员显示失败提案速率，结合选主和刷盘检查。"),
        ]),
    ]


def availability():
    def probe(key):
        return "kibikv_probe_" + key + "{" + ENTRY + "}"

    age = "(time() - " + probe("timestamp_seconds") + ")"
    fresh = " and (" + age + " >= 0) and (" + age + " <= " + str(PROBE_TTL) + ")"
    observed = probe("observed")
    ok = probe("success") + " and (" + observed + " == 1)" + fresh
    tag = "{{entry}} · G{{group}}"
    return [
        ("入口与持有 slot 的组", [
            Series("专用键读回", ok, "short", "新建连接、PING、GET 且值一致为 1。超时、缺键、错误和不一致均为 0。",
                   tag, "probe", "ingress"),
            Series("探测耗时", probe("duration_seconds") + " and (" + observed + " == 1)" + fresh, "s",
                   "包括连接、认证和读取耗时。失败也有耗时，需同时查看结果。", tag, drill="topology"),
            Series("本轮已执行", observed + fresh, "short", "受整轮执行预算影响而没有确认结果时为 0。", tag, "observed"),
            Series("样本年龄", age, "s", "监控时钟减探测端完成时刻。负数应检查两端时钟。", tag),
        ]),
        ("按入口与组定位", [
            Series("每个入口已测组中的成功率", "100 * avg by (product, entry) (" + ok + ")", "percent",
                   "分母仅含近两分钟的有效样本，需对照应测组数。", "{{entry}}", drill="ingress"),
            Series("各组已测入口数", "count by (product, group) (" + ok + ")", "short",
                   "只统计有明确结果且在时限内的入口。缺测入口由外部规则独立告警。", "G{{group}}", drill="topology"),
        ]),
    ]
