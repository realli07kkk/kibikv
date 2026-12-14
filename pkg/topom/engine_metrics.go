package topom

import (
	"math"
	"strconv"
	"strings"
)

// INFO 的累积计数按 run_id 求相邻采样差值。即时诊断只展示当前值和累积值。
var engineRates = map[string]string{
	"evicted_scripts":               "script_evictions_per_second",
	"rejected_connections":          "rejected_connections_per_second",
	"rejected_priority_connections": "priority_rejections_per_second",
	"io_threaded_reads_processed":   "io_threaded_reads_per_second",
	"io_threaded_writes_processed":  "io_threaded_writes_per_second",
	"io_threaded_accept_processed":  "io_threaded_accepts_per_second",
	"io_threaded_poll_processed":    "io_threaded_polls_per_second",
	"eventloop_priority_cycles":     "priority_cycles_per_second",
	"aof_delayed_fsync":             "aof_delayed_fsync_per_second",
	"total_forks":                   "forks_per_second",
}
var engineGauges = []string{
	"mem_fragmentation_ratio", "mem_fragmentation_bytes", "allocator_frag_ratio", "allocator_frag_bytes",
	"active_defrag_running", "lazyfree_pending_objects", "latest_fork_usec", "current_cow_peak", "current_cow_size",
	"used_memory_scripts", "used_memory_scripts_eval", "used_memory_vm_eval", "used_memory_vm_functions",
	"number_of_cached_scripts", "number_of_functions", "number_of_libraries", "io_threads_active", "connected_priority_clients",
	"instantaneous_eventloop_duration_usec", "instantaneous_eventloop_cycles_per_sec", "repl_backlog_size", "repl_backlog_histlen",
	"rdb_changes_since_last_save", "rdb_last_save_time", "rdb_bgsave_in_progress", "rdb_last_bgsave_time_sec", "rdb_last_cow_size",
	"aof_enabled", "aof_rewrite_in_progress", "aof_rewrite_scheduled", "aof_current_size", "aof_base_size", "aof_pending_bio_fsync",
	"aof_last_rewrite_time_sec", "aof_last_cow_size", "aof_rewrites_consecutive_failures",
}
var persistenceFailures = map[string]string{
	"rdb_last_bgsave_status":    "rdb_save_failed",
	"aof_last_bgrewrite_status": "aof_rewrite_failed",
	"aof_last_write_status":     "aof_write_failed",
}

func collectEngineMetrics(info map[string]string) map[string]float64 {
	out := map[string]float64{}
	for _, key := range engineGauges {
		if n, ok := infoNumber(info, key); ok && (n >= 0 || key == "mem_fragmentation_bytes") {
			out[key] = n
		}
	}
	for key := range engineRates {
		if n, ok := infoNumber(info, key); ok && n >= 0 {
			out[key] = n
		}
	}
	for key, name := range persistenceFailures {
		switch info[key] {
		case "ok":
			out[name] = 0
		case "err":
			out[name] = 1
		}
	}
	for key, flag := range map[string]string{"aof_current_rewrite_time_sec": "aof_rewrite_in_progress", "rdb_current_bgsave_time_sec": "rdb_bgsave_in_progress"} {
		switch info[flag] {
		case "0":
			out[key] = 0
		case "1":
			if n, ok := infoNumber(info, key); ok && n >= 0 {
				out[key] = n
			}
		}
	}
	compressionMetrics(info, out)
	return out
}

// 每条复制链路分别累计。按字节加权，不对多个压缩比取平均；未协商压缩时不填充。
func compressionMetrics(info map[string]string, out map[string]float64) {
	var links, compressed, original uint64
	for name, value := range info {
		index, ok := strings.CutPrefix(name, "slave")
		if !ok {
			index, ok = strings.CutPrefix(name, "replica")
		}
		if !ok || !strings.Contains(value, "repl_compression=") {
			continue
		}
		if _, e := strconv.ParseUint(index, 10, 32); e != nil {
			continue
		}
		fields := map[string]string{}
		for part := range strings.SplitSeq(value, ",") {
			key, v, ok := strings.Cut(part, "=")
			if !ok || !strings.HasPrefix(key, "repl_") {
				continue
			}
			if _, dup := fields[key]; dup {
				return
			}
			fields[key] = v
		}
		if fields["repl_compression"] == "" || fields["repl_compression"] == "no" {
			continue
		}
		c, e := strconv.ParseUint(fields["repl_compressed_bytes"], 10, 64)
		u, e2 := strconv.ParseUint(fields["repl_uncompressed_bytes"], 10, 64)
		if e != nil || e2 != nil || c > math.MaxUint64-compressed || u > math.MaxUint64-original {
			return
		}
		compressed += c
		original += u
		links++
	}
	if links == 0 {
		return
	}
	out["repl_compressed_links"] = float64(links)
	out["repl_compressed_bytes"] = float64(compressed)
	out["repl_uncompressed_bytes"] = float64(original)
	if original != 0 {
		out["repl_compression_ratio"] = float64(compressed) / float64(original)
		out["repl_compression_saved_percent"] = 100 * (1 - out["repl_compression_ratio"])
	}
}

func (b *reportBuilder) engineHealth(id string, info map[string]string) {
	v := collectEngineMetrics(info)
	for _, row := range []struct{ key, label string }{
		{"rdb_save_failed", "上次 RDB 保存失败"}, {"aof_rewrite_failed", "上次 AOF 重写失败"}, {"aof_write_failed", "AOF 写入或同步失败"},
	} {
		if v[row.key] == 1 {
			b.add("critical", "持久化", row.key, id, row.label, "先核对磁盘、目录权限、节点日志和复制状态，再安排重试。")
		}
	}
	if v["aof_current_rewrite_time_sec"] >= 600 || v["rdb_current_bgsave_time_sec"] >= 600 {
		b.add("warning", "持久化", "persistence_slow", id, "后台持久化已持续至少 10 分钟", "结合数据量、磁盘吞吐和写时复制内存检查任务进展。")
	}
	if v["mem_fragmentation_ratio"] >= 1.5 && v["mem_fragmentation_bytes"] >= 64<<20 {
		b.add("warning", "容量", "fragmentation", id, "内存碎片率和额外占用偏高", "同时核对 RSS、分配器碎片与近期批量删除，评估主动整理的 CPU 成本。")
	}
	if v["latest_fork_usec"] >= 100000 {
		b.add("notice", "性能", "fork_latency", id, "最近一次 fork 耗时至少 100 ms", "核对发生时间、延迟事件和写时复制开销，最近值不表示持续阻塞。")
	}
}
