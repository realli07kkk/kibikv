package topom

import (
	"bytes"
	"encoding/json"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestHistogramCommandBoundaries(t *testing.T) {
	old := regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}([|][a-z][a-z0-9_-]{0,63})?$")
	full := strings.Repeat("x", 64)
	for _, name := range []string{"get", "lcs|len", "a|b|c", "a|", "|a", "hset|0", "0|ok", "get\n", "x|a-1_", "x|Å", "SET", full, full + "a", full + "|" + full, "a" + full + "|a", "a|" + full + "a"} {
		if validHistogramCommand(name) != old.MatchString(name) {
			t.Fatalf("直方图命令名称校验改变 %q", name)
		}
	}
}

func TestEngineLatencyValkey(t *testing.T) {
	a := startMigrationRedis(t, migrationServerBinary(t), "--enable-debug-command", "yes")
	s := newEngineTestTopom(t, a.addr)
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/diagnostics/valkey/%s", api.xauth)
	for _, q := range []string{"?group=1", "?group=1&index=1", "?address=127.0.0.1:1", "?event=not_a_valid_event", "?command=GET%20secret", "?event=fork&event=command"} {
		if rpc.ApiGetJson(path+q, nil) == nil {
			t.Fatal(q)
		}
	}
	get := func(q string) engineDiagnostics {
		t.Helper()
		var v engineDiagnostics
		if e := rpc.ApiGetJson(path+q, &v); e != nil {
			t.Fatal(e)
		}
		for _, k := range []string{"node", "latest", "history", "histogram", "doctor"} {
			if v.Status[k] != "ok" {
				t.Fatalf("%v %#v", v.Status, v.Histograms)
			}
		}
		return v
	}
	a.do("GET", "sensitive-value")
	v := get("")
	if v.Doctor != "disabled" || len(v.Histograms) != 1 || v.Histograms[0].Calls != 1 || len(v.Histograms[0].Buckets) == 0 {
		t.Fatal(v.Doctor, v.Histograms)
	}
	for _, k := range []string{"mem_fragmentation_ratio", "connected_priority_clients", "latest_fork_usec", "io_threads_active", "used_memory_scripts", "rdb_save_failed", "aof_write_failed", "evicted_scripts"} {
		if _, ok := v.Metrics[k]; !ok {
			t.Error("missing", k)
		}
	}
	a.do("CONFIG", "SET", "latency-monitor-threshold", "1")
	a.do("DEBUG", "SLEEP", "0.025")
	v = get("?group=1&index=0&event=command&command=GET")
	if len(v.History) == 0 || v.History[len(v.History)-1][1] < 10 || v.Doctor != "spikes" {
		t.Fatal(v.Doctor, v.History, v.Latest)
	}
	found := false
	for _, row := range v.Latest {
		if row.Name == "command" && row.TotalMS != nil && row.Count != nil && *row.TotalMS >= 10 && *row.Count >= 1 {
			found = true
		}
	}
	if !found {
		t.Fatal(v.Latest)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "sensitive-value") {
		t.Fatal("leaked data")
	}
}
func TestEngineLatencyMalformed(t *testing.T) {
	v := engineDiagnostics{Command: "get"}
	if v.latest([]any{[]any{"command", int64(1), int64(45), int64(10)}}) || v.history([]any{[]any{"bad", int64(5)}}) || v.doctor("private-details") {
		t.Fatal("invalid response")
	}
	if !v.latest([]any{[]any{"secret-name", int64(1), int64(1), int64(1)}}) || len(v.Latest) != 0 || v.Omitted != 1 {
		t.Fatal("unknown event name exposed")
	}
	for _, b := range [][]any{{int64(1), int64(2), int64(1), int64(3)}, {int64(1), int64(4)}, {int64(1), int64(2)}, {"x", int64(3)}} {
		if v.histogram([]any{"get", []any{"calls", int64(3), "histogram_usec", b}}) {
			t.Fatal(b)
		}
	}
}

func TestEngineMetricHistoryAndReport(t *testing.T) {
	h := new(historyCollector)
	now := time.Now()
	snap := &topoSnapshot{group: map[int]*models.Group{1: statsTestGroup(1, "srv")}}
	m := map[string]string{"run_id": "a", "role": "master", "evicted_scripts": "2", "rejected_priority_connections": "1", "io_threaded_reads_processed": "50",
		"slave0":                  "ip=private,repl_compression=zstd,repl_compressed_bytes=20,repl_uncompressed_bytes=50",
		"slave1":                  "ip=private,repl_compression=lz4,repl_compressed_bytes=30,repl_uncompressed_bytes=150",
		"aof_rewrite_in_progress": "1", "aof_current_rewrite_time_sec": "720", "aof_last_write_status": "err", "aof_last_bgrewrite_status": "err", "rdb_last_bgsave_status": "err",
		"latest_fork_usec": "123456", "mem_fragmentation_bytes": "90000000", "mem_fragmentation_ratio": "1.8", "rdb_last_bgsave_time_sec": "-1"}
	stats := &statsSnapshot{servers: map[string]*RedisStats{"srv": {UnixTime: now.Unix(), Stats: m}}}
	build := func() *frameBuilder {
		f := h.frame(now)
		f.serverMetrics(snap, stats, time.Minute)
		h.previous = f.counters
		h.state = f.state
		h.up = f.up
		now = now.Add(10 * time.Second)
		return f
	}
	f := build()
	if row := f.Values["server/srv"]; row["repl_compression_saved_percent"] != 75 || row["aof_current_rewrite_time_sec"] != 720 || row["repl_compressed_links"] != 2 {
		t.Fatal(row)
	}
	if _, ok := f.Values["server/srv"]["rdb_last_bgsave_time_sec"]; ok {
		t.Fatal("unavailable duration")
	}
	var buf bytes.Buffer
	f.Prometheus(&buf, "test")
	if !strings.Contains(buf.String(), "codis_aof_write_failed{") || strings.Contains(buf.String(), "private") {
		t.Fatal("bad export")
	}
	b := reportBuilder{rows: map[string][]HealthFinding{}}
	b.Totals = map[string]int{}
	b.engineHealth("srv", m)
	if b.Totals["critical"] != 3 || b.Totals["warning"] != 2 || b.Totals["notice"] != 1 {
		t.Fatal(b.Totals)
	}
	m["aof_rewrite_in_progress"] = "0"
	m["evicted_scripts"] = "22"
	m["rejected_priority_connections"] = "11"
	m["io_threaded_reads_processed"] = "80"
	row := build().Values["server/srv"]
	if row["script_evictions_per_second"] != 2 || row["priority_rejections_per_second"] != 1 || row["io_threaded_reads_per_second"] != 3 || row["aof_current_rewrite_time_sec"] != 0 {
		t.Fatal(row)
	}
	m["run_id"] = "b"
	m["slave1"] = "repl_compression=lz4,repl_compressed_bytes=invalid"
	row = build().Values["server/srv"]
	for _, k := range []string{"script_evictions_per_second", "priority_rejections_per_second", "repl_compression_ratio"} {
		if _, ok := row[k]; ok {
			t.Fatal(k, row)
		}
	}
}

func TestEngineMetricReplicationLZ4(t *testing.T) {
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin, "--repl-compression", "lz4")
	host, port, _ := net.SplitHostPort(a.addr)
	b := startMigrationRedis(t, bin, "--repl-compression", "lz4", "--replicaof", host, port)
	waitMigrationCheck(t, func() bool {
		m, e := b.c.Info()
		return e == nil && m["master_link_status"] == "up"
	})
	a.do("SET", "compression-test", strings.Repeat("abcd", 65536))
	waitMigrationCheck(t, func() bool {
		return b.do("STRLEN", "compression-test") == int64(262144)
	})
	m, e := a.c.Info()
	if e != nil {
		t.Fatal(e)
	}
	metrics := collectEngineMetrics(m)
	if metrics["repl_compressed_links"] != 1 || metrics["repl_uncompressed_bytes"] < 262144 || metrics["repl_compression_saved_percent"] <= 0 || metrics["repl_compressed_bytes"] <= 0 {
		t.Fatal("no real compression metrics", metrics)
	}
}
