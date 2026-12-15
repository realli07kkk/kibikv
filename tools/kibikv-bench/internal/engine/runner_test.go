package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
)

// fakeRedis is a fast, concurrent in-memory RESP2 server for self-check tests.
type fakeRedis struct {
	ln net.Listener

	mu               *sync.RWMutex
	store            map[string]string
	config           map[string]string
	aofRewrite       atomic.Int32
	rdbBgsave        atomic.Int32
	aofRewriteStatus atomic.Value // string
	runID            atomic.Value // string
	injectErrLeft    atomic.Int64
	requireUser      string
	requirePass      string
}

func newFakeRedis(t *testing.T) *fakeRedis {
	return newFakeRedisAuth(t, "", "", nil, new(sync.RWMutex))
}

func newFakeRedisAuth(t *testing.T, user, pass string, store map[string]string, mu *sync.RWMutex) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if store == nil {
		store = make(map[string]string, 4096)
	}
	f := &fakeRedis{
		ln:    ln,
		store: store, mu: mu, requireUser: user, requirePass: pass,
		config: map[string]string{
			"appendonly": "yes",
			"save":       "3600 1",
		},
	}
	f.aofRewriteStatus.Store("ok")
	f.runID.Store("fake")
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeRedis) addr() string { return f.ln.Addr().String() }

func (f *fakeRedis) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handleConn(c)
	}
}

func (f *fakeRedis) handleConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReaderSize(c, 64*1024)
	bw := bufio.NewWriterSize(c, 64*1024)
	authed := (f.requirePass == "")
	for {
		args, err := readRESPArray(br)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		if cmd == "AUTH" {
			if len(args) == 3 && args[1] == f.requireUser && args[2] == f.requirePass {
				authed = true
				_, _ = bw.WriteString("+OK\r\n")
			} else if len(args) == 2 && f.requireUser == "" && args[1] == f.requirePass {
				authed = true
				_, _ = bw.WriteString("+OK\r\n")
			} else {
				_, _ = bw.WriteString("-WRONGPASS invalid credentials\r\n")
			}
			_ = bw.Flush()
			continue
		}
		if !authed {
			_, _ = bw.WriteString("-NOAUTH Authentication required.\r\n")
			_ = bw.Flush()
			continue
		}
		if cmd == "GET" || cmd == "SET" || cmd == "MGET" || cmd == "MSET" {
			if f.injectErrLeft.Add(-1) >= 0 {
				_, _ = bw.WriteString("-ERR injected failure\r\n")
				if br.Buffered() == 0 {
					_ = bw.Flush()
				}
				continue
			}
		}

		switch cmd {
		case "PING":
			_, _ = bw.WriteString("+PONG\r\n")
		case "SELECT":
			_, _ = bw.WriteString("+OK\r\n")
		case "FLUSHALL":
			f.mu.Lock()
			clear(f.store)
			f.mu.Unlock()
			_, _ = bw.WriteString("+OK\r\n")
		case "DBSIZE":
			f.mu.RLock()
			n := len(f.store)
			f.mu.RUnlock()
			fmt.Fprintf(bw, ":%d\r\n", n)
		case "SET":
			if len(args) >= 3 {
				f.mu.Lock()
				f.store[args[1]] = args[2]
				f.mu.Unlock()
				_, _ = bw.WriteString("+OK\r\n")
			} else {
				_, _ = bw.WriteString("-ERR wrong number of arguments\r\n")
			}
		case "GET":
			f.mu.RLock()
			v, ok := f.store[args[1]]
			f.mu.RUnlock()
			if !ok {
				_, _ = bw.WriteString("$-1\r\n")
			} else {
				fmt.Fprintf(bw, "$%d\r\n%s\r\n", len(v), v)
			}
		case "MSET":
			f.mu.Lock()
			for i := 1; i+1 < len(args); i += 2 {
				f.store[args[i]] = args[i+1]
			}
			f.mu.Unlock()
			_, _ = bw.WriteString("+OK\r\n")
		case "MGET":
			n := len(args) - 1
			fmt.Fprintf(bw, "*%d\r\n", n)
			f.mu.RLock()
			for _, k := range args[1:] {
				if v, ok := f.store[k]; ok {
					fmt.Fprintf(bw, "$%d\r\n%s\r\n", len(v), v)
				} else {
					_, _ = bw.WriteString("$-1\r\n")
				}
			}
			f.mu.RUnlock()
		case "EXISTS":
			f.mu.RLock()
			_, ok := f.store[args[1]]
			f.mu.RUnlock()
			if ok {
				_, _ = bw.WriteString(":1\r\n")
			} else {
				_, _ = bw.WriteString(":0\r\n")
			}
		case "SCAN":
			limit := 10
			f.mu.RLock()
			keys := make([]string, 0, limit)
			for k := range f.store {
				keys = append(keys, k)
				if len(keys) >= limit {
					break
				}
			}
			f.mu.RUnlock()
			fmt.Fprintf(bw, "*2\r\n$1\r\n0\r\n*%d\r\n", len(keys))
			for _, k := range keys {
				fmt.Fprintf(bw, "$%d\r\n%s\r\n", len(k), k)
			}
		case "SLOTSINFO":
			var counts [keyspace.MaxSlotNum]int64
			f.mu.RLock()
			for k := range f.store {
				counts[keyspace.Slot([]byte(k))]++
			}
			f.mu.RUnlock()
			nonEmpty := 0
			for _, c := range counts {
				if c > 0 {
					nonEmpty++
				}
			}
			fmt.Fprintf(bw, "*%d\r\n", nonEmpty)
			for sl, c := range counts {
				if c > 0 {
					fmt.Fprintf(bw, "*2\r\n:%d\r\n:%d\r\n", sl, c)
				}
			}
		case "CONFIG":
			if len(args) >= 3 && strings.EqualFold(args[1], "GET") {
				f.mu.RLock()
				v := f.config[strings.ToLower(args[2])]
				f.mu.RUnlock()
				fmt.Fprintf(bw, "*2\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n", len(args[2]), args[2], len(v), v)
			} else if len(args) >= 4 && strings.EqualFold(args[1], "SET") {
				f.mu.Lock()
				f.config[strings.ToLower(args[2])] = args[3]
				f.mu.Unlock()
				_, _ = bw.WriteString("+OK\r\n")
			} else {
				_, _ = bw.WriteString("-ERR bad CONFIG\r\n")
			}
		case "INFO":
			statusStr, _ := f.aofRewriteStatus.Load().(string)
			body := fmt.Sprintf(
				"role:master\r\nrun_id:%s\r\n# Persistence\r\naof_enabled:1\r\naof_rewrite_in_progress:%d\r\nrdb_bgsave_in_progress:%d\r\naof_last_bgrewrite_status:%s\r\naof_current_size:1024\r\naof_base_size:512\r\n"+
					"# Memory\r\nused_memory:1048576\r\nused_memory_rss:2097152\r\n"+
					"# Clients\r\nconnected_clients:4\r\n"+
					"# CPU\r\nused_cpu_sys:0.10\r\nused_cpu_user:0.20\r\n",
				f.runID.Load(), f.aofRewrite.Load(), f.rdbBgsave.Load(), statusStr,
			)
			fmt.Fprintf(bw, "$%d\r\n%s\r\n", len(body), body)
		default:
			_, _ = bw.WriteString("-ERR unknown command\r\n")
		}
		if br.Buffered() == 0 {
			if err := bw.Flush(); err != nil {
				return
			}
		}
	}
}

func readRESPArray(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("bad array header %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil || n < 0 {
		return nil, fmt.Errorf("bad array len %q", line)
	}
	args := make([]string, n)
	for i := 0; i < n; i++ {
		hlen, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hlen = strings.TrimRight(hlen, "\r\n")
		if !strings.HasPrefix(hlen, "$") {
			return nil, fmt.Errorf("bad bulk header %q", hlen)
		}
		blen, err := strconv.Atoi(hlen[1:])
		if err != nil || blen < 0 {
			return nil, fmt.Errorf("bad bulk len %q", hlen)
		}
		buf := make([]byte, blen+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:blen])
	}
	return args, nil
}

func TestPrepopulateAndCleanBenchmark(t *testing.T) {
	srv := newFakeRedis(t)
	cfg := Config{
		Targets:             []string{srv.addr()},
		Masters:             []string{srv.addr()},
		Workload:            WorkloadMixed,
		ReadWeight:          9,
		WriteWeight:         1,
		KeyPrefix:           "cb:",
		Keyspace:            2048,
		ValueSize:           32,
		ValueMode:           keyspace.ValueModeRandom,
		Workers:             2,
		ConnsPerWorker:      2,
		Pipeline:            8,
		WarmupSec:           0.05,
		DurationSec:         0.15,
		Samples:             3,
		MaxRetries:          1,
		MaxExtraSamples:     0,
		MaxCV:               0.50,
		MaxGenCPU:           0.99,
		AllowFlushAll:       true,
		CheckShardBalance:   true,
		PersistenceMode:     PersistenceKeep,
		InterferencePollSec: 0.05,
	}

	prep, err := Prepopulate(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("Prepopulate failed: %v", err)
	}
	if !prep.Flushed || !prep.DBSizeMatched || prep.TotalDBSize != 2048 {
		t.Fatalf("unexpected prepopulate report: %+v", prep)
	}
	if !prep.PlaceholderCheckOK || !prep.SlotsInfoAvailable {
		t.Fatalf("expected PlaceholderCheckOK and SlotsInfoAvailable: %+v", prep)
	}
	if prep.KeySlotCoverage.CoveredSlots < 800 {
		t.Fatalf("expected wide slot coverage for 2048 keys, got %d", prep.KeySlotCoverage.CoveredSlots)
	}

	res, err := RunBenchmark(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunBenchmark failed: %v", err)
	}
	if res.AllInvalid || res.ValidSamples != 3 || res.TotalErrors != 0 {
		t.Fatalf("expected 3 valid samples with 0 errors, got valid=%d invalid=%d errs=%d",
			res.ValidSamples, res.InvalidSamples, res.TotalErrors)
	}
	if res.RPS.Median <= 0 || res.Latency.Count == 0 {
		t.Fatalf("expected positive RPS and latency samples: %+v", res)
	}
}

func TestErrorInvalidatesSampleAndRetainsAuditTrail(t *testing.T) {
	srv := newFakeRedis(t)
	cfg := Config{
		Targets:             []string{srv.addr()},
		Masters:             []string{srv.addr()},
		Workload:            WorkloadSet,
		Keyspace:            256,
		Workers:             1,
		ConnsPerWorker:      1,
		Pipeline:            4,
		WarmupSec:           0,
		Requests:            40,
		Samples:             1,
		MaxRetries:          2,
		MaxExtraSamples:     0,
		MaxGenCPU:           0.99,
		AllowFlushAll:       true,
		InterferencePollSec: 0.1,
	}
	// Inject 3 server errors so attempt 1 fails and is invalidated, then attempt 2 succeeds.
	srv.injectErrLeft.Store(3)

	res, err := RunBenchmark(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.InvalidSamples != 1 || res.ValidSamples != 1 || res.TotalAttempts != 2 {
		t.Fatalf("expected 1 invalid + 1 valid (2 attempts), got invalid=%d valid=%d total=%d",
			res.InvalidSamples, res.ValidSamples, res.TotalAttempts)
	}
	if res.Samples[0].Valid || res.Samples[0].Errors == 0 {
		t.Fatalf("attempt 1 must be retained as invalid with nonzero errors: %+v", res.Samples[0])
	}
	if res.Samples[0].ErrorTypes[string(resp.ErrKindServer)] == 0 {
		t.Fatalf("expected server_err classification, got %v", res.Samples[0].ErrorTypes)
	}
	if !res.Samples[1].Valid || res.Samples[1].Errors != 0 {
		t.Fatalf("attempt 2 must succeed cleanly: %+v", res.Samples[1])
	}
}

func TestInterferenceDetectionInvalidatesSample(t *testing.T) {
	srv := newFakeRedis(t)
	// Simulate active AOF rewrite during sample window (§11.1).
	srv.aofRewrite.Store(1)

	cfg := Config{
		Targets:             []string{srv.addr()},
		Masters:             []string{srv.addr()},
		Workload:            WorkloadSet,
		Keyspace:            128,
		Workers:             1,
		ConnsPerWorker:      1,
		Pipeline:            4,
		WarmupSec:           0,
		Requests:            40,
		Samples:             1,
		MaxRetries:          0,
		MaxExtraSamples:     0,
		MaxGenCPU:           0.99,
		InterferencePollSec: 0.05,
	}
	res, err := RunBenchmark(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !res.AllInvalid || res.ValidSamples != 0 || res.InvalidSamples != 1 {
		t.Fatalf("expected sample invalidated by aof_rewrite_in_progress, got %+v", res)
	}
	if !res.Samples[0].Interference.Detected {
		t.Fatalf("expected Interference.Detected=true")
	}

	// Also verify aof_last_bgrewrite_status != ok triggers interference.
	srv.aofRewrite.Store(0)
	srv.aofRewriteStatus.Store("err")
	snap := ProbeMasterInfo(srv.addr(), resp.Options{})
	if reasons := CheckSnapshotInterference(snap); len(reasons) == 0 {
		t.Fatalf("expected interference for aof_last_bgrewrite_status=err")
	}
}

func TestGeneratorLimitedDetection(t *testing.T) {
	srv := newFakeRedis(t)
	cfg := Config{
		Targets:              []string{srv.addr()},
		Masters:              []string{srv.addr()},
		Workload:             WorkloadSet,
		Keyspace:             256,
		Workers:              2,
		ConnsPerWorker:       1,
		Pipeline:             8,
		WarmupSec:            0,
		DurationSec:          0.1,
		Samples:              1,
		MaxRetries:           0,
		MaxExtraSamples:      0,
		MaxGenCPU:            0.99,
		CalibratedCeilingRPS: 10, // tiny ceiling forces rps > 70% * ceiling => generator_limited
		InterferencePollSec:  0.1,
	}
	res, err := RunBenchmark(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !res.GeneratorLimited || res.Verdict != "generator_limited" {
		t.Fatalf("expected generator_limited verdict, got limited=%v verdict=%q reasons=%v",
			res.GeneratorLimited, res.Verdict, res.GeneratorLimitReasons)
	}
}

func TestPersistenceDisableAndRestore(t *testing.T) {
	srv := newFakeRedis(t)
	saved, restore, err := ApplyPersistenceDisable([]string{srv.addr()}, resp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].AppendOnly != "yes" || saved[0].Save != "3600 1" {
		t.Fatalf("unexpected saved persistence: %+v", saved)
	}
	cli, err := resp.Dial(srv.addr(), resp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if v, _ := cli.ConfigGet("appendonly"); v != "no" {
		t.Fatalf("expected appendonly=no while disabled, got %q", v)
	}
	if v, _ := cli.ConfigGet("save"); v != "" {
		t.Fatalf("expected save=\"\" while disabled, got %q", v)
	}
	if errs := restore(); len(errs) > 0 {
		t.Fatalf("restore errors: %v", errs)
	}
	if v, _ := cli.ConfigGet("appendonly"); v != "yes" {
		t.Fatalf("expected appendonly restored to yes, got %q", v)
	}
	if v, _ := cli.ConfigGet("save"); v != "3600 1" {
		t.Fatalf("expected save restored to '3600 1', got %q", v)
	}
}

func TestMultikeyCrossSlotAndSoak(t *testing.T) {
	srv := newFakeRedis(t)
	cfg := Config{
		Targets:             []string{srv.addr()},
		Masters:             []string{srv.addr()},
		Workload:            WorkloadMGet,
		Keyspace:            1024,
		MultikeyBatch:       50,
		Workers:             1,
		ConnsPerWorker:      2,
		Pipeline:            2,
		WarmupSec:           0,
		Requests:            20,
		Samples:             1,
		MaxGenCPU:           0.99,
		AllowFlushAll:       true,
		InterferencePollSec: 0.1,
	}
	if _, err := Prepopulate(context.Background(), cfg, false); err != nil {
		t.Fatal(err)
	}
	res, err := RunBenchmark(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.AllInvalid || res.TotalErrors != 0 {
		t.Fatalf("multikey MGET failed: %+v", res)
	}
	if res.Samples[0].AvgUniqueSlotsPerBatch < 40 {
		t.Fatalf("expected cross-slot batch >= 40 unique slots, got %.1f", res.Samples[0].AvgUniqueSlotsPerBatch)
	}

	// Short soak smoke check.
	soakRes, err := RunSoak(context.Background(), cfg, 300*time.Millisecond, 150*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if soakRes.TotalOps == 0 || soakRes.TotalErrors != 0 || len(soakRes.Intervals) < 1 {
		t.Fatalf("unexpected soak result: %+v", soakRes)
	}
}

func TestParallelDirectOnlyTouchesOwnedSlots(t *testing.T) {
	a, b := newFakeRedis(t), newFakeRedis(t)
	var owners [keyspace.MaxSlotNum]int
	for i := range owners {
		owners[i] = 9
		if i%4 == 0 {
			owners[i] = 42
		}
	}
	cfg := Config{
		Targets: []string{a.addr(), b.addr()}, Masters: []string{a.addr(), b.addr()},
		ShardMap: keyspace.NewShardMapFromSlots([]keyspace.ShardInfo{
			{ID: 9, Label: "group-9", Target: a.addr()}, {ID: 42, Label: "group-42", Target: b.addr()},
		}, owners),
		Keyspace: 8192, Workers: 2, ConnsPerWorker: 2, Pipeline: 11, Requests: 4099, Samples: 1,
		AllowFlushAll: true, CheckShardBalance: true,
	}
	ctx := context.Background()
	cfg, err := DirectConfig(ctx, cfg, cfg.ShardMap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepopulate(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	for _, op := range []WorkloadKind{WorkloadGet, WorkloadSet, WorkloadMixed} {
		cfg.Workload = op
		res, err := RunBenchmark(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		s := res.Samples[0]
		if len(s.Targets) != 2 || s.Targets[0].Connections != 3 || s.Targets[1].Connections != 1 || s.Targets[0].TotalOps+s.Targets[1].TotalOps != cfg.Requests || s.Targets[0].TotalOps != s.SlotCoverage.PerShard[0].Count || s.Targets[1].TotalOps != s.SlotCoverage.PerShard[1].Count {
			t.Errorf("per-target mismatch: %+v %+v", s.Targets, s.SlotCoverage.PerShard)
		}
		if !s.Valid || s.TotalOps != cfg.Requests || s.Errors != 0 {
			t.Errorf("%s: ops=%d errors=%d reasons=%v", op, s.TotalOps, s.Errors, s.InvalidReasons)
		}
	}
	for i, srv := range []*fakeRedis{a, b} {
		srv.mu.RLock()
		for k := range srv.store {
			if cfg.ShardMap.SlotToShard[keyspace.Slot([]byte(k))] != i {
				t.Errorf("shard %d received foreign key %s", i, k)
				break
			}
		}
		srv.mu.RUnlock()
	}
}

func TestSequentialDirectOnlyPopulatesOwnedKeys(t *testing.T) {
	var shards []keyspace.ShardInfo
	var servers []*fakeRedis
	for i := range 3 {
		srv := newFakeRedis(t)
		servers = append(servers, srv)
		shards = append(shards, keyspace.ShardInfo{ID: i*5 + 4, Target: srv.addr()})
	}
	sm := keyspace.EqualShardMap(shards)
	base := Config{Workers: 2, ConnsPerWorker: 1, Keyspace: 5000, Requests: 123, Samples: 1, AllowFlushAll: true, Workload: WorkloadGet}
	cfg, err := DirectConfig(t.Context(), base, sm)
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for i, srv := range servers {
		one := cfg.SingleShard(i)
		rep, err := Prepopulate(t.Context(), one, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.VerifiedProbes) != 3 || !rep.DBSizeMatched || rep.KeySlotCoverage.TotalSlots != sm.SlotsPer[i] || rep.KeySlotCoverage.PerShard[0].ShardID != shards[i].ID {
			t.Fatalf("shard %d: %+v", i, rep)
		}
		total += rep.KeysWritten
		res, err := RunBenchmark(t.Context(), one)
		if err != nil || res.AllInvalid || res.TotalErrors != 0 {
			t.Fatalf("one shard GET: %v %+v", err, res)
		}
		srv.mu.RLock()
		for key := range srv.store {
			if sm.SlotToShard[keyspace.Slot([]byte(key))] != i {
				t.Errorf("wrong shard %d key=%q", i, key)
				break
			}
		}
		srv.mu.RUnlock()
	}
	if total != cfg.Keyspace {
		t.Fatalf("filled %d, want %d", total, cfg.Keyspace)
	}
}

func TestBackendIdentitySeparatedFromProxy(t *testing.T) {
	// 两个入口共享同一数据集，模拟不同身份访问相同主库。
	store := map[string]string{}
	mu := new(sync.RWMutex)
	proxy := newFakeRedisAuth(t, "user", "proxy-secret", store, mu)
	backend := newFakeRedisAuth(t, "service", "backend-secret", store, mu)
	cfg := Config{
		Targets: []string{proxy.addr()}, Masters: []string{backend.addr()}, Username: "user", Password: "proxy-secret", DB: 4,
		Backend:  &resp.Options{Username: "service", Password: "backend-secret"},
		Keyspace: 600, AllowFlushAll: true, Workers: 2, ConnsPerWorker: 1, Samples: 1, Requests: 137, Workload: WorkloadGet,
		Observe: func([]string) (*cluster.Snapshot, error) { return &cluster.Snapshot{}, nil },
	}
	rep, err := Prepopulate(t.Context(), cfg, false)
	if err != nil || rep.TotalDBSize != 600 {
		t.Fatalf("prepopulate: %v, %v", rep, err)
	}
	res, err := RunBenchmark(t.Context(), cfg)
	if err != nil || res.AllInvalid || res.TotalErrors != 0 || len(res.Samples[0].Interference.ProbeErrors) != 0 {
		t.Fatalf("proxy benchmark: err=%v res=%v", err, res)
	}
	direct, err := DirectConfig(t.Context(), cfg, cfg.WithDefaults().ShardMap)
	if err != nil {
		t.Fatal(err)
	}
	if direct.Username != "service" || direct.BackendOptions().DB != 4 {
		t.Fatal("lost service identity or selected DB")
	}
	res, err = RunBenchmark(t.Context(), direct)
	if err != nil || res.AllInvalid || res.TotalErrors != 0 {
		t.Fatalf("direct benchmark: err=%v res=%v", err, res)
	}
}

func TestTopologyChangeKeepsInvalidAttemptAndStops(t *testing.T) {
	s := newFakeRedis(t)
	calls := 0
	cfg := Config{Targets: []string{s.addr()}, Workload: WorkloadSet, Workers: 1, ConnsPerWorker: 1, Samples: 3, MaxRetries: 3, Requests: 40,
		Observe: func([]string) (*cluster.Snapshot, error) {
			calls++
			if calls == 4 {
				return nil, fmt.Errorf("slot owner changed")
			}
			return &cluster.Snapshot{}, nil
		},
	}
	res, err := RunBenchmark(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Aborted == "" || res.Verdict != "aborted" || res.ValidSamples != 1 || res.InvalidSamples != 1 || len(res.Samples) != 2 || res.Samples[1].Valid || res.Samples[1].TotalOps != 40 || calls != 4 {
		t.Fatalf("unexpected result %+v calls=%d", res, calls)
	}
}

func TestInsufficientClientsCannotFlush(t *testing.T) {
	a, b := newFakeRedis(t), newFakeRedis(t)
	a.store["keep"] = "sentinel"
	cfg := Config{Targets: []string{a.addr(), b.addr()}, Workers: 1, ConnsPerWorker: 1, AllowFlushAll: true, Keyspace: 128}
	if _, err := Prepopulate(t.Context(), cfg, true); err == nil || !strings.Contains(err.Error(), "connections") {
		t.Fatalf("insufficient connections: %v", err)
	}
	if a.store["keep"] != "sentinel" {
		t.Fatal("cleared data before checking clients")
	}
}

func TestPrepopulateRejectsMisplacedSlot(t *testing.T) {
	a, b := newFakeRedis(t), newFakeRedis(t)
	cfg := Config{Targets: []string{a.addr(), b.addr()}, Workers: 2, ConnsPerWorker: 1, Keyspace: 1024}.WithDefaults()
	key := keyspace.KeyString(cfg.KeyPrefix, 1)
	wrong := 1 - cfg.ShardMap.SlotToShard[keyspace.Slot([]byte(key))]
	srv := []*fakeRedis{a, b}[wrong]
	srv.mu.Lock()
	srv.store[key] = "stale"
	srv.mu.Unlock()
	if _, err := Prepopulate(t.Context(), cfg, true); err == nil || !strings.Contains(err.Error(), "unowned slot") {
		t.Fatalf("misplaced key: %v", err)
	}
}

func TestAllowNilRecordsAllMissingKeys(t *testing.T) {
	s := newFakeRedis(t)
	cfg := Config{Targets: []string{s.addr()}, Workload: WorkloadMGet, Workers: 1, ConnsPerWorker: 1, Samples: 1, Requests: 20, MultikeyBatch: 5, Keyspace: 1024, AllowNilGet: true}
	res, err := RunBenchmark(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.AllInvalid || res.Samples[0].ReadMisses != 100 {
		t.Fatalf("missing MGET keys not reported: %+v", res.Samples[0])
	}
}

func TestInsufficientSamplesWithRetryBudgetExhausted(t *testing.T) {
	s := newFakeRedis(t)
	s.injectErrLeft.Store(1)
	res, err := RunBenchmark(t.Context(), Config{Targets: []string{s.addr()}, Workload: WorkloadSet, Workers: 1, ConnsPerWorker: 1, Requests: 40, Samples: 2, MaxRetries: 0})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != "insufficient_samples" || res.ValidSamples != 1 || res.InvalidSamples != 1 || res.AllInvalid {
		t.Fatalf("incomplete measurement: %+v", res)
	}
}

func TestSoakRejectsChangesBetweenIntervals(t *testing.T) {
	s := newFakeRedis(t)
	calls := 0
	cfg := Config{Targets: []string{s.addr()}, Workload: WorkloadSet, Workers: 1, ConnsPerWorker: 1,
		Observe: func([]string) (*cluster.Snapshot, error) {
			calls++
			p := cluster.ProxyView{}
			p.Model.PID = 123
			if calls >= 3 {
				p.Model.PID++
			}
			return &cluster.Snapshot{Proxies: map[string]cluster.ProxyView{s.addr(): p}}, nil
		},
	}
	res, err := RunSoak(t.Context(), cfg, time.Second, 150*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Aborted, "restarted") || len(res.Intervals) != 1 || calls != 3 {
		t.Fatalf("proxy restart ignored: aborted=%q intervals=%d probes=%d", res.Aborted, len(res.Intervals), calls)
	}
}

func TestBackendRestartBetweenSamplesStopsBeforeNextWrite(t *testing.T) {
	s := newFakeRedis(t)
	calls := 0
	cfg := Config{Targets: []string{s.addr()}, Workload: WorkloadSet, Workers: 1, ConnsPerWorker: 1, Samples: 2, Requests: 40,
		Observe: func([]string) (*cluster.Snapshot, error) {
			calls++
			if calls == 3 {
				s.runID.Store("restarted")
			}
			return &cluster.Snapshot{}, nil
		},
	}
	res, err := RunBenchmark(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Aborted, "process changed") || res.ValidSamples != 1 || len(res.Samples) != 2 || res.Samples[1].TotalOps != 0 || s.injectErrLeft.Load() != -40 {
		t.Fatalf("expected a blocked second window, got %q valid=%d commands=%d", res.Aborted, res.ValidSamples, -s.injectErrLeft.Load())
	}
}

func TestSoakRecordsResourcesByProxy(t *testing.T) {
	var view cluster.Snapshot
	if err := json.Unmarshal([]byte(`{"proxies":{
		"p1":{"model":{"pid":1},"stats":{"runtime":{"num_goroutines":34},"sessions":{"alive":5,"total":72},"rusage":{"mem":4096}}},
		"p2":{"model":{"pid":2},"stats":{"runtime":{"num_goroutines":65},"sessions":{"alive":2,"total":93},"rusage":{"mem":8192}}}
	}}`), &view); err != nil {
		t.Fatal(err)
	}
	var pt SoakIntervalPoint
	pt.recordProxies(&view, "p2")
	if len(pt.Proxies) != 2 || pt.Proxies["p1"].Rusage.Mem != 4096 || pt.Proxies["p2"].Sessions.Total != 93 ||
		pt.ProxyGoroutines != 65 || pt.ProxySessions != 2 || pt.ProxyProc != nil || pt.Proxies["p1"].Process != nil {
		t.Fatalf("unexpected proxy statistics: %+v", pt)
	}
}

func TestProbeKeysCoverAllOwners(t *testing.T) {
	shards := []keyspace.ShardInfo{{Target: "a"}, {Target: "b"}, {Target: "c"}, {Target: "d"}}
	cfg := Config{KeyPrefix: "cb:", Keyspace: 4096, ShardMap: keyspace.EqualShardMap(shards)}
	for _, direct := range []bool{false, true} {
		if direct {
			var err error
			cfg, err = DirectConfig(t.Context(), cfg, cfg.ShardMap)
			if err != nil {
				t.Fatal(err)
			}
		}
		got := cfg.probeKeys()
		for i, shard := range shards {
			if len(got[shard.Target]) == 0 {
				t.Errorf("no probe for %s, direct=%t: %v", shard.Target, direct, got)
			}
			for _, key := range got[shard.Target] {
				if cfg.ShardMap.SlotToShard[keyspace.Slot([]byte(key))] != i {
					t.Fatalf("misplaced probe %s on %s", key, shard.Target)
				}
			}
		}
	}
}
