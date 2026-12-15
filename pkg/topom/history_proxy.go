package topom

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func (f *frameBuilder) proxyMetrics(snap *topoSnapshot, st *statsSnapshot, samples map[string]*proxy.MonitorSnapshot, fresh time.Duration) {
	f.Set(clusterResource, "proxies", float64(len(snap.proxy)))
	f.Set(clusterResource, "proxies_online", 0)
	f.Set(clusterResource, "monitor_coverage", 0)
	capture := ""
	stable := len(snap.proxy) > 0
	for _, token := range slices.Sorted(maps.Keys(snap.proxy)) {
		p := snap.proxy[token]
		id := "proxy/" + p.ProxyAddr
		v := samples[token]
		if v == nil || v.Stats == nil {
			stable = false
			x := st.proxies[token]
			if x != nil && x.Error == nil && !x.Timeout && x.Stats != nil && x.UnixTime > 0 && x.UnixTime <= f.At+1 && f.At-x.UnixTime <= int64(fresh.Seconds()) {
				v = &proxy.MonitorSnapshot{Boot: p.StartTime, Stats: x.Stats}
			} else {
				f.availability(id, false)
				continue
			}
		}
		live := v.Stats.Online && !v.Stats.Closed
		f.availability(id, live)
		if !live {
			stable = false
			continue
		}
		f.transition(id, "restart", v.Boot)
		f.inc(clusterResource, "proxies_online", 1)
		f.proxyBase(id, v, v == samples[token])
		if v != samples[token] {
			continue
		}
		f.inc(clusterResource, "monitor_coverage", 1)
		if capture == "" {
			capture = v.CaptureID
		}
		if !v.Stable || capture == "" || capture != v.CaptureID {
			stable = false
		}
		for _, x := range v.Slots {
			if x.Slot < 0 || x.Slot >= len(snap.slots) || snap.slots[x.Slot] == nil || snap.slots[x.Slot].GroupId != x.Group || v.WindowSeconds < 1 {
				stable = false
				continue
			}
			for _, k := range []string{"slot/" + strconv.Itoa(x.Slot), "group/" + strconv.Itoa(x.Group)} {
				f.inc(k, "key_qps", float64(x.Requests)/v.WindowSeconds)
				f.inc(k, "key_bytes_per_second", float64(x.Bytes)/v.WindowSeconds)
				f.inc(k, "key_writes_per_second", float64(x.Writes)/v.WindowSeconds)
				f.maxValue(k, "key_p99_max_us", float64(x.P99US))
			}
		}
		if len(v.Slow)+len(v.Keys) > 0 {
			if len(f.diagnostics) < 16 {
				f.diagnostics = append(f.diagnostics, historyDiagnostic{Address: p.ProxyAddr, CaptureID: v.CaptureID, SampleEvery: v.SampleEvery,
					Seconds: v.WindowSeconds, Stable: v.Stable, Keys: v.Keys, Slow: v.Slow})
			} else {
				f.Dropped++
			}
		}
	}
	f.Set(clusterResource, "slot_data_stable", 0)
	if stable {
		f.Set(clusterResource, "slot_data_stable", 1)
	}
	f.ratio(clusterResource, "error_percent", "errors_per_second", "calls_per_second")
	f.ratio(clusterResource, "cache_hit_percent", "cache_hits_per_second", "cache_reads_per_second")
	for id, row := range f.Values {
		if qps := row["qps"]; len(id) > 8 && id[:8] == "command/" && qps > 0 {
			f.Set(id, "avg_us", row["usecs_per_second"]/qps)
			f.ratio(id, "error_percent", "errors_per_second", "qps")
		}
	}
}

func (f *frameBuilder) proxyBase(id string, v *proxy.MonitorSnapshot, extended bool) {
	f.auditMetrics(id, v.Audit, v.Boot)
	x := v.Stats
	f.Set(id, "qps", float64(x.Ops.QPS))
	f.Set(id, "connections", float64(x.Sessions.Alive))
	f.Set(id, "cpu_cores", x.Rusage.CPU)
	f.Set(id, "rss_bytes", float64(x.Rusage.Mem))
	f.inc(clusterResource, "qps", float64(x.Ops.QPS))
	f.inc(clusterResource, "connections", float64(x.Sessions.Alive))
	if l := x.Ops.Latency; l != nil && l.Samples > 0 {
		f.Set(id, "p99_us", float64(l.P99))
		f.maxValue(clusterResource, "p99_max_us", float64(l.P99))
	}
	counters := map[string]float64{"calls_per_second": float64(x.Ops.Total), "errors_per_second": float64(x.Ops.Fails + x.Ops.Redis.Errors),
		"new_connections_per_second": float64(x.Sessions.Total)}
	// 老版本缺少这一组计数时保留缺测，不能把缺字段当成零或参与速率计算。
	if sf := x.SessionFailures; sf != nil {
		f.Set(id, "pipeline_pending_bytes", float64(x.Pipeline.Live))
		f.Set(id, "pipeline_peak_bytes", float64(x.Pipeline.Peak))
		f.Set(id, "acl_backend_connections", float64(x.ACLPool.Active))
		counters["pipeline_rejected_per_second"] = float64(x.Pipeline.Rejected)
		counters["pipeline_slow_clients_per_second"] = float64(x.Pipeline.Disconnected)
		counters["acl_backend_rejected_per_second"] = float64(x.ACLPool.Rejected)
		counters["acl_backend_reconnects_per_second"] = float64(x.ACLPool.Reconnects)
		counters["acl_backend_evicted_per_second"] = float64(x.ACLPool.Evicted)
		counters["exec_prior_error_per_second"] = float64(sf.ExecPriorError)
		counters["exec_invalidated_per_second"] = float64(sf.ExecInvalidated)
		counters["exec_unknown_per_second"] = float64(sf.ExecUnknown)
		counters["wait_lost_per_second"] = float64(sf.WaitLost)
		counters["wait_reply_error_per_second"] = float64(sf.WaitReplyError)
		counters["wait_no_writes_per_second"] = float64(sf.WaitNoWrites)
		counters["wait_pending_per_second"] = float64(sf.WaitPending)
		var pending, oldest int64
		for _, group := range x.Sentinels.Routes {
			if group.Since > 0 {
				pending++
				oldest = max(oldest, f.At-group.Since)
			}
		}
		f.Set(id, "master_pending_groups", float64(pending))
		f.Set(id, "master_oldest_pending_seconds", float64(oldest))
	}
	if extended {
		counters["input_bps"] = float64(v.Input)
		counters["output_bps"] = float64(v.Output)
		f.Set(id, "pipeline_pending", float64(v.Pending))
		f.Set(id, "pipeline_max", float64(v.MaxPending))
		f.Set(id, "accepted_per_second", float64(v.RecentConnections)/10)
		f.Set(id, "backend_connections", float64(v.BackendConnections))
		f.Set(id, "backend_ready", float64(v.BackendReady))
		f.inc(clusterResource, "pipeline_pending", float64(v.Pending))
	}
	if rt := x.Runtime; rt != nil {
		f.Set(id, "gc_cpu_fraction", rt.GC.CPUFraction)
		f.Set(id, "heap_bytes", float64(rt.Heap.Alloc))
		f.Set(id, "goroutines", float64(rt.NumGoroutines))
		counters["gc_pause_ms_per_second"] = float64(rt.GC.TotalPauseMs)
		counters["gc_per_second"] = float64(rt.GC.Num)
	}
	if q := x.QPSLimit; q != nil {
		f.Set(id, "qps_limit", float64(q.Limit))
		if extended && q.Enabled {
			f.Set(id, "qps_remaining", v.RemainingQPS)
		}
		counters["qps_rejected_per_second"] = float64(q.Rejected)
		counters["qps_checked_per_second"] = float64(q.Accepted + q.Rejected)
	}
	if u := x.CacheUsage; u != nil {
		f.Set(id, "cache_resident_bytes", float64(u.Resident))
		f.inc(clusterResource, "cache_resident_bytes", float64(u.Resident))
		if u.Budget > 0 {
			f.Set(id, "cache_budget_bytes", float64(u.Budget))
		}
		counters["cache_saved_requests_per_second"] = float64(u.Avoided)
		counters["cache_served_bytes_per_second"] = float64(u.ServedBytes)
		counters["cache_budget_rejects_per_second"] = float64(u.Rejected)
	}
	if c := x.HotKeyCache; c != nil {
		f.Set(id, "cache_entries", float64(c.Entries))
		counters["cache_hits_per_second"] = float64(c.Hits)
		counters["cache_reads_per_second"] = float64(c.Hits + c.Misses)
		counters["cache_invalidations_per_second"] = float64(c.Invalidations)
		counters["cache_broadcast_failures_per_second"] = float64(c.BroadcastDropped + c.BroadcastFailures)
	}
	if a := x.SessionAuthBruteforce; a != nil {
		f.Set(id, "locked_ips", float64(a.LockedIPs))
		counters["auth_failures_per_second"] = float64(a.Failures)
	}
	for name, rate := range f.delta(id, v.Boot, counters) {
		f.Set(id, name, rate)
		f.inc(clusterResource, name, rate)
	}
	f.ratio(id, "error_percent", "errors_per_second", "calls_per_second")
	f.ratio(id, "cache_hit_percent", "cache_hits_per_second", "cache_reads_per_second")
	f.ratio(id, "rate_reject_percent", "qps_rejected_per_second", "qps_checked_per_second")
	for kind, rules := range v.Rules {
		boot := v.Boot
		if boot != "" {
			boot = fmt.Sprintf("%s/%d", boot, x.Policies[kind].Revision)
		}
		for _, r := range rules {
			name := "rule/" + kind + ":" + r.ID
			key := id + "/" + name
			measures := map[string]float64{"matched_per_second": float64(r.Matched), "rejected_per_second": float64(r.Rejected), "would_reject_per_second": float64(r.WouldReject)}
			if x := r.Reads; x != nil {
				measures["primary_reads_per_second"] = float64(x.Primary)
				measures["replica_reads_per_second"] = float64(x.Replica)
				measures["replica_fallback_per_second"] = float64(x.Fallback)
				measures["replica_reduced_per_second"] = float64(x.Reduced)
			}
			rates := f.delta(key, boot, measures)
			for k, n := range rates {
				f.inc(name, k, n)
			}
			f.ratio(name, "reject_percent", "rejected_per_second", "matched_per_second")
			if r.Remaining != nil {
				f.inc(name, "qps_remaining", *r.Remaining)
			}
		}
	}
	for _, o := range x.Ops.Cmd {
		if o == nil || proxy.DiagnosticCommand(o.OpStr) == "(unknown)" {
			continue
		}
		name := "command/" + o.OpStr
		rates := f.delta(id+"/"+name, v.Boot, map[string]float64{"qps": float64(o.Calls), "usecs_per_second": float64(o.Usecs),
			"errors_per_second": float64(o.Fails + o.RedisErrType)})
		for k, n := range rates {
			f.inc(name, k, n)
		}
	}
	for cmd, l := range v.Latency {
		if l.Samples > 0 {
			f.maxValue("command/"+cmd, "p99_max_us", float64(l.P99))
		}
	}
	for code, n := range v.ErrorCounts {
		f.inc("error/"+code, "window_errors", float64(n))
	}
}
