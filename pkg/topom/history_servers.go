package topom

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func infoNumber(m map[string]string, key string) (float64, bool) {
	n, e := strconv.ParseFloat(m[key], 64)
	return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func (f *frameBuilder) serverMetrics(snap *topoSnapshot, stats *statsSnapshot, fresh time.Duration) {
	f.Set(clusterResource, "groups", float64(len(snap.group)))
	f.Set(clusterResource, "primaries_online", 0)
	f.Set(clusterResource, "replicas_down", 0)
	var capacities, used int
	for _, gid := range slices.Sorted(maps.Keys(snap.group)) {
		g := snap.group[gid]
		id := "group/" + strconv.Itoa(gid)
		f.Set(id, "replicas", float64(max(0, len(g.Servers)-1)))
		f.Set(id, "replicas_online", 0)
		f.Set(id, "promoting", 0)
		if g.Promoting.State != "" {
			f.Set(id, "promoting", 1)
		}
		if len(g.Servers) == 0 {
			f.availability(id, false)
			continue
		}
		f.transition(id, "primary", g.Servers[0].Addr)
		if master := stats.masters[gid]; master != "" {
			f.Set(id, "sentinel_mismatch", 0)
			if master != g.Servers[0].Addr {
				f.Set(id, "sentinel_mismatch", 1)
			}
		}
		var primary map[string]string
		for i, server := range g.Servers {
			addr := server.Addr
			key := "server/" + addr
			st := stats.servers[addr]
			ok := st != nil && !st.Timeout && st.Error == nil && st.Stats != nil && st.UnixTime > 0 && st.UnixTime <= f.At+1 && f.At-st.UnixTime <= int64(fresh.Seconds())
			f.availability(key, ok)
			if i == 0 {
				f.availability(id, ok)
			}
			if !ok {
				if i > 0 {
					f.inc(clusterResource, "replicas_down", 1)
				}
				continue
			}
			m := st.Stats
			f.Set(key, "group", float64(gid))
			f.Set(key, "primary", 0)
			for field, metric := range map[string]string{"used_memory": "used_bytes", "maxmemory": "capacity_bytes", "used_memory_rss": "rss_bytes",
				"instantaneous_ops_per_sec": "qps", "connected_clients": "connections", "instantaneous_input_kbps": "input_kbps", "instantaneous_output_kbps": "output_kbps",
				"expired_keys": "expired_total", "evicted_keys": "evicted_total", "master_repl_offset": "replication_offset", "slave_repl_offset": "replica_offset"} {
				if n, ok := infoNumber(m, field); ok {
					f.Set(key, metric, n)
				}
			}
			f.ratio(key, "memory_percent", "used_bytes", "capacity_bytes")
			counters := make(map[string]float64)
			for metric, n := range collectEngineMetrics(m) {
				f.Set(key, metric, n)
				if rate, ok := engineRates[metric]; ok {
					counters[rate] = n
				}
			}
			for field, metric := range map[string]string{"evicted_keys": "evictions_per_second", "expired_keys": "expirations_per_second",
				"keyspace_hits": "hits_per_second", "keyspace_misses": "misses_per_second"} {
				if n, ok := infoNumber(m, field); ok {
					counters[metric] = n
				}
			}
			sys, a := infoNumber(m, "used_cpu_sys")
			user, b := infoNumber(m, "used_cpu_user")
			if a && b {
				counters["cpu_cores"] = user + sys
			}
			rates := f.delta(key, m["run_id"], counters)
			for name, v := range rates {
				f.Set(key, name, v)
			}
			hits, h := rates["hits_per_second"]
			misses, n := rates["misses_per_second"]
			if h && n && hits+misses > 0 {
				f.Set(key, "hit_percent", 100*hits/(hits+misses))
			}
			if i == 0 {
				if generation := capacityGeneration(m); generation != "" {
					if f.GroupRuns == nil {
						f.GroupRuns = make(map[int]string)
					}
					f.GroupRuns[gid] = generation
				}
				primary = m
				f.Set(key, "primary", 1)
				f.inc(clusterResource, "primaries_online", 1)
				for _, metric := range []string{"qps", "cpu_cores", "used_bytes", "capacity_bytes", "memory_percent", "replication_offset", "evictions_per_second", "expirations_per_second", "hit_percent"} {
					if v, ok := f.Values[key][metric]; ok {
						f.Set(id, metric, v)
					}
				}
				if v, ok := f.Values[id]["used_bytes"]; ok {
					used++
					f.inc(clusterResource, "used_bytes", v)
				}
				if v := f.Values[id]["capacity_bytes"]; v > 0 {
					capacities++
					f.inc(clusterResource, "capacity_bytes", v)
				}
			} else {
				link := m["master_link_status"]
				if link != "" {
					f.Set(key, "link_up", 0)
					if link == "up" {
						f.Set(key, "link_up", 1)
						f.inc(id, "replicas_online", 1)
					} else {
						f.inc(clusterResource, "replicas_down", 1)
					}
					f.transition(key, "replication", link)
				}
				if v, ok := infoNumber(m, "master_last_io_seconds_ago"); ok && v >= 0 {
					f.Set(key, "last_io_seconds", v)
					f.maxValue(id, "last_io_seconds", v)
				}
				if delta, state := replicationLag(g.Servers[0].Addr, primary, m); state == "ready" {
					lag := float64(delta)
					f.Set(key, "lag_bytes", lag)
					f.maxValue(id, "lag_bytes", lag)
					f.maxValue(clusterResource, "lag_bytes", lag)
				}
			}
		}
	}
	if capacities == len(snap.group) && used == capacities {
		f.ratio(clusterResource, "memory_percent", "used_bytes", "capacity_bytes")
	}
	f.Set(clusterResource, "groups_with_capacity", float64(capacities))
	f.Set(clusterResource, "ha_switches", float64(f.h.switches))
}

func (f *frameBuilder) topologyMetrics(s *Topom, snap *topoSnapshot) {
	f.Set(clusterResource, "slots_pending", 0)
	f.Set(clusterResource, "slots_migrating", 0)
	f.Set(clusterResource, "slots_unassigned", 0)
	for _, m := range snap.slots {
		if m == nil || m.GroupId == 0 {
			f.inc(clusterResource, "slots_unassigned", 1)
			continue
		}
		f.inc("group/"+strconv.Itoa(m.GroupId), "slots", 1)
		if m.Action.State != "" {
			f.inc(clusterResource, "slots_pending", 1)
		}
		if m.Action.State == models.ActionMigrating {
			f.inc(clusterResource, "slots_migrating", 1)
		}
	}
	f.Set(clusterResource, "migration_executors", float64(s.action.executor.Int64()))
	f.Set(clusterResource, "migration_interval_us", float64(s.action.interval.Int64()))
	if s.config != nil {
		pace := s.currentPace()
		f.Set(clusterResource, "migration_effective_us", float64(pace.EffectiveDelay))
		f.Set(clusterResource, "migration_parallel", float64(pace.EffectiveParallel))
		f.Set(clusterResource, "migration_paused", 0)
		if pace.EffectivePause {
			f.Set(clusterResource, "migration_paused", 1)
		}
		if pace.Sample.Coverage > 0 {
			f.Set(clusterResource, "migration_proxy_p99_us", float64(pace.Sample.P99))
		}
	}
	f.transition(clusterResource, "slot_queue", fmt.Sprintf("%.0f", f.Values[clusterResource]["slots_pending"]))
	if snap.acl != nil {
		f.transition(clusterResource, "acl", strconv.FormatInt(snap.acl.Revision, 10))
	}
	if snap.proxyQPSLimit != nil {
		f.transition(clusterResource, "qps_limit", strconv.FormatInt(snap.proxyQPSLimit.Limit, 10))
	}
	for kind, p := range snap.policies {
		f.transition("policy/"+kind, "policy", strconv.FormatInt(p.Revision, 10))
	}
	f.backupMetrics(s)
	if s.dataMigration == nil {
		return
	}
	f.Set(clusterResource, "migration_failures", 0)
	for _, job := range s.dataMigration.List() {
		name := "migration/" + job.ID
		f.transition(name, "migration", job.State)
		f.Set(name, "failed", 0)
		if job.State == DataMigrationStateFailed || job.State == DataMigrationStateStopped && (job.Error != "" || job.Stats.Stale || job.ExitCode != nil && *job.ExitCode != 0) {
			f.inc(clusterResource, "migration_failures", 1)
			f.Set(name, "failed", 1)
		}
		f.Set(name, "stale", 0)
		f.Set(name, "reconnect_attempts", float64(job.Stats.ReconnectAttempts))
		f.Set(name, "reconnects", float64(job.Stats.Reconnects))
		f.Set(name, "recovering", float64(job.Stats.Recovering))
		if job.Stats.Stale && !dataMigrationStateIsTerminal(job.State) {
			f.Set(name, "stale", 1)
		}
		if job.Stats.Stale {
			continue
		}
		m := job.Stats
		f.Set(name, "read_ops", m.ReadOps)
		f.Set(name, "write_ops", m.WriteOps)
		f.Set(name, "pending_entries", float64(m.PendingEntries))
		if m.RdbTotalBytes > 0 {
			f.Set(name, "rdb_percent", float64(m.RdbReceivedBytes)/float64(m.RdbTotalBytes)*100)
		}
		if m.AofLagBytes != nil && !dataMigrationStateIsTerminal(job.State) {
			f.Set(name, "lag_bytes", float64(*m.AofLagBytes))
		}
	}
}
