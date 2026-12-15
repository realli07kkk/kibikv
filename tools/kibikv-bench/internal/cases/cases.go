package cases

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/engine"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/evidence"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/sysinfo"
)

// AllCaseIDs defines the canonical execution order of all 11 measurement cases (§7).
var AllCaseIDs = []string{
	"direct-master",
	"direct-shards",
	"proxy-single",
	"proxy-multi",
	"multikey",
	"scenario-qps",
	"scenario-acl",
	"scenario-hotkey",
	"scenario-mirror",
	"soak",
	"pprof",
}

// DefaultCaseIDs is the core throughput/multikey set run when --only is omitted.
var DefaultCaseIDs = []string{
	"direct-master",
	"direct-shards",
	"proxy-single",
	"proxy-multi",
	"multikey",
}

// CaseDescriptions documents every case for --list and --help.
var CaseDescriptions = map[string]string{
	"direct-master":   "Direct benchmark against first active group master (or --target), bypassing Proxy",
	"direct-shards":   "Direct benchmark against all group masters (per-shard + aggregate)",
	"proxy-single":    "Single Proxy independent capacity (proxy 0 active, others idle)",
	"proxy-multi":     "All Proxies concurrently (cluster end-to-end capacity)",
	"multikey":        "Cross-slot N-key MGET/MSET (default 100 keys/op)",
	"scenario-qps":    "Product QPS limiter enabled via Dashboard API (restored in defer)",
	"scenario-acl":    "KibiKV ACL enabled via Dashboard API with AUTH per conn (restored in defer)",
	"scenario-hotkey": "HotKeyCache enabled via static proxy TOML + restart (restored in defer)",
	"scenario-mirror": "Mirror enabled via static proxy TOML + disposable target (restored in defer)",
	"soak":            "Long-running soak test (throughput stability, errors, memory/FD/goroutine growth)",
	"pprof":           "Aligned cpu.pprof + allocs.pprof capture from proxy admin HTTP endpoint",
}

const (
	hotKeyPrefix = "cb:hk:"
	hotKeyCount  = 100
	hotKeyTTL    = "30s"
)

// Options holds all user-configured benchmark and scenario options.
type Options struct {
	Preflight            bool
	CommandLine          string
	ClusterPath          string
	RepoDir              string
	BinDir               string
	StandaloneTargets    []string
	Workdir              string
	BaseConfig           engine.Config
	OpsList              []string // e.g. ["get", "set"] or ["mixed"]
	SkipPrepopulate      bool
	ShardsMode           string // "sequential" or "parallel"
	Calibrate            bool
	CalibrateDurationSec float64
	ScenarioQPSLimit     int
	SoakDuration         time.Duration
	SoakInterval         time.Duration
	PprofProxyIndex      int
	PprofSeconds         int
	PprofDelay           time.Duration
}

// Context bundles resolved cluster, binary fingerprints, and runtime state for a run.
type Context struct {
	Opts       Options
	Cluster    *cluster.Spec
	Control    *cluster.Control
	BinDir     string
	Binaries   map[string]sysinfo.BinaryDigest
	Head       sysinfo.GitInfo
	Host       sysinfo.HostFingerprint
	ShardMap   keyspace.ShardMap
	Topology   cluster.Topology
	Calibrated float64

	// Measured stores primary RPS & p99 series per case/op for A/B aggregation.
	Measured map[string]CaseMetrics
}

// CaseMetrics captures extracted primary metrics from a case for A/B comparisons.
type CaseMetrics struct {
	CaseID           string
	Metrics          map[string]MetricSeries // key e.g. "get.rps", "get.p99_ms"
	GeneratorLimited bool
}

// MetricSeries stores valid sample values for one metric.
type MetricSeries struct {
	Values         []float64
	HigherIsBetter bool
	Noisy          bool
}

// ResolveSelection computes the ordered case list from --only, --skip, and --all.
func ResolveSelection(only, skip []string, runAll bool) ([]string, error) {
	known := make(map[string]bool, len(AllCaseIDs))
	for _, id := range AllCaseIDs {
		known[id] = true
	}
	selected := make(map[string]bool)
	if len(only) > 0 {
		for _, id := range only {
			if !known[id] {
				return nil, fmt.Errorf("unknown case %q (known: %s)", id, strings.Join(AllCaseIDs, ", "))
			}
			selected[id] = true
		}
	} else if runAll {
		for _, id := range AllCaseIDs {
			selected[id] = true
		}
	} else {
		for _, id := range DefaultCaseIDs {
			selected[id] = true
		}
	}
	for _, id := range skip {
		if !known[id] {
			return nil, fmt.Errorf("unknown --skip case %q (known: %s)", id, strings.Join(AllCaseIDs, ", "))
		}
		delete(selected, id)
	}
	var ordered []string
	for _, id := range AllCaseIDs {
		if selected[id] {
			ordered = append(ordered, id)
		}
	}
	if len(ordered) == 0 {
		return nil, fmt.Errorf("no measurement cases left after --only/--skip")
	}
	return ordered, nil
}

// ParseRWRatio parses strings like "9:1", "get:set=9:1", "1:0", "0:1".
func ParseRWRatio(spec string) (int, int, error) {
	s := strings.TrimSpace(strings.ToLower(spec))
	s = strings.TrimPrefix(s, "get:set=")
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid --rw-ratio %q (want e.g. 9:1 or get:set=9:1)", spec)
	}
	r, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	w, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || r < 0 || w < 0 || (r == 0 && w == 0) {
		return 0, 0, fmt.Errorf("invalid --rw-ratio %q (weights must be >= 0 and not both 0)", spec)
	}
	return r, w, nil
}

// BuildContext loads cluster.json (if provided), resolves shard maps, and fingerprints binaries.
func BuildContext(opts Options, host sysinfo.HostFingerprint) (*Context, error) {
	var spec *cluster.Spec
	if opts.ClusterPath != "" {
		var err error
		spec, err = cluster.Load(opts.ClusterPath)
		if err != nil {
			return nil, err
		}
	}
	repoDir := opts.RepoDir
	if repoDir == "" && spec != nil && spec.Repo != "" {
		repoDir = spec.Repo
	}
	binDir := opts.BinDir
	if binDir == "" && spec != nil && spec.BinDir != "" {
		binDir = spec.BinDir
	}
	if binDir == "" && repoDir != "" {
		binDir = filepath.Join(repoDir, "bin")
	}

	ctrl := cluster.NewControl(spec, opts.ClusterPath, repoDir)
	var sm keyspace.ShardMap
	var topology cluster.Topology
	if spec != nil {
		if err := ctrl.ConfigureTLS(); err != nil {
			return nil, err
		}
		var err error
		topology, err = ctrl.FetchTopology()
		if err != nil {
			return nil, err
		}
		sm = topology.Map
		opts.BaseConfig.Observe = func(targets []string) (*cluster.Snapshot, error) {
			return ctrl.Snapshot(&topology, targets)
		}
	} else {
		// --target 没有独立的后端地址，统一沿用指定目标的登录方式。
		opts.BaseConfig.Backend = nil
		if len(opts.StandaloneTargets) == 0 {
			return nil, fmt.Errorf("at least one --target address is required")
		}
		shards := make([]keyspace.ShardInfo, len(opts.StandaloneTargets))
		seen := map[string]bool{}
		for i, addr := range opts.StandaloneTargets {
			if seen[addr] {
				return nil, fmt.Errorf("duplicate --target address %s", addr)
			}
			seen[addr] = true
			shards[i] = keyspace.ShardInfo{ID: i + 1, Label: fmt.Sprintf("target-%d", i+1), Target: addr}
		}
		sm = keyspace.EqualShardMap(shards)
	}

	if len(opts.OpsList) == 0 {
		opts.OpsList = []string{"mixed"}
	}
	if opts.ShardsMode == "" {
		opts.ShardsMode = "sequential"
	}
	if opts.ShardsMode != "sequential" && opts.ShardsMode != "parallel" {
		return nil, fmt.Errorf("invalid --shards-mode %q", opts.ShardsMode)
	}
	for _, op := range opts.OpsList {
		switch strings.ToLower(op) {
		case "get", "set", "mixed":
		default:
			return nil, fmt.Errorf("unsupported --ops value %q", op)
		}
	}
	cfg := opts.BaseConfig.WithDefaults()
	if cfg.KeyDist != keyspace.DistUniform && cfg.KeyDist != keyspace.DistZipf {
		return nil, fmt.Errorf("invalid --key-dist %q", cfg.KeyDist)
	}
	if cfg.ValueMode != keyspace.ValueModeFixed && cfg.ValueMode != keyspace.ValueModeRandom {
		return nil, fmt.Errorf("invalid --value-mode %q", cfg.ValueMode)
	}
	if cfg.PersistenceMode != engine.PersistenceKeep && cfg.PersistenceMode != engine.PersistenceDisable {
		return nil, fmt.Errorf("invalid --persistence %q", cfg.PersistenceMode)
	}
	if err := keyspace.ValidateKeys([]string{keyspace.KeyString(cfg.KeyPrefix, 0)}); err != nil {
		return nil, err
	}
	if opts.ScenarioQPSLimit <= 0 {
		opts.ScenarioQPSLimit = 1_000_000
	}
	if opts.SoakDuration <= 0 {
		opts.SoakDuration = 30 * time.Minute
	}
	if opts.SoakInterval <= 0 {
		opts.SoakInterval = 30 * time.Second
	}
	if opts.PprofSeconds <= 0 {
		opts.PprofSeconds = 10
	}
	if opts.PprofDelay <= 0 {
		opts.PprofDelay = 2 * time.Second
	}
	if opts.CalibrateDurationSec <= 0 {
		opts.CalibrateDurationSec = 5
	}

	return &Context{
		Opts:       opts,
		Cluster:    spec,
		Control:    ctrl,
		BinDir:     binDir,
		Binaries:   sysinfo.FingerprintBinDir(binDir),
		Head:       sysinfo.CollectGitInfo(repoDir),
		Host:       host,
		ShardMap:   sm,
		Topology:   topology,
		Calibrated: opts.BaseConfig.CalibratedCeilingRPS,
		Measured:   map[string]CaseMetrics{},
	}, nil
}

// RunCalibration measures the generator's own direct RPS ceiling (§6.3).
func RunCalibration(ctx context.Context, doc *evidence.Document, bctx *Context) {
	if !bctx.ready(doc, "calibrate") {
		return
	}
	c := doc.StartCase("calibrate", "Self-calibration: measure generator RPS ceiling against direct backend")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	targets := bctx.masterAddrs()
	if len(targets) == 0 {
		c.Blocked("no direct master or --target available for calibration")
		return
	}
	cfg, err := engine.DirectConfig(ctx, bctx.Opts.BaseConfig, bctx.ShardMap)
	if err != nil {
		c.Fail(err.Error())
		return
	}
	cfg.Workload = engine.WorkloadGet
	cfg.WarmupSec = 2
	cfg.DurationSec = bctx.Opts.CalibrateDurationSec
	cfg.Requests = 0
	cfg.Samples = 3
	cfg.MaxRetries = 1
	cfg.MaxExtraSamples = 0
	cfg.CheckShardBalance = false
	cfg.AllowNilGet = true
	if cfg.Pipeline < 64 {
		cfg.Pipeline = 64
	}

	c.Set("targets", targets)
	c.Step("running direct calibration workload", map[string]any{
		"targets": targets, "workers": cfg.Workers, "conns": cfg.ConnsPerWorker,
		"pipeline": cfg.Pipeline, "duration_sec": cfg.DurationSec,
	})
	res, err := engine.RunBenchmark(ctx, cfg)
	if err != nil {
		c.Fail(err.Error())
		return
	}
	c.Set("result", res)
	if res.Aborted != "" {
		c.Fail(res.Aborted)
		return
	}
	if res.ValidSamples < res.Config.Samples {
		c.Blocked("insufficient valid calibration samples")
		return
	}
	bctx.Calibrated = res.RPS.Max
	bctx.Opts.BaseConfig.CalibratedCeilingRPS = res.RPS.Max
	c.Set("calibrated_ceiling_rps", res.RPS.Max)
	c.Set("limit_threshold_70pct_rps", res.RPS.Max*0.70)
	c.Set("summary_line", fmt.Sprintf("ceiling=%.0f rps (70%% threshold=%.0f rps, genCPU=%.1f%%)",
		res.RPS.Max, res.RPS.Max*0.70, meanGenCPU(res.Samples)))
	c.Step("calibration complete", map[string]any{"ceiling_rps": res.RPS.Max})
}

// RunSelected executes the selected measurement cases in canonical order.
func RunSelected(ctx context.Context, doc *evidence.Document, bctx *Context, selected []string) {
	if len(selected) > 1 && !bctx.ready(doc, selected...) {
		return
	}
	if bctx.Opts.Calibrate {
		RunCalibration(ctx, doc, bctx)
		if doc.ComputeStatus() != evidence.StatusPassed {
			return
		}
	}
	for _, id := range selected {
		if ctx.Err() != nil || !bctx.ready(doc, id) {
			break
		}
		switch id {
		case "direct-master":
			runDirectMaster(ctx, doc, bctx)
		case "direct-shards":
			runDirectShards(ctx, doc, bctx)
		case "proxy-single":
			runProxySingle(ctx, doc, bctx)
		case "proxy-multi":
			runProxyMulti(ctx, doc, bctx)
		case "multikey":
			runMultikey(ctx, doc, bctx)
		case "scenario-qps":
			runScenarioQPS(ctx, doc, bctx)
		case "scenario-acl":
			runScenarioACL(ctx, doc, bctx)
		case "scenario-hotkey":
			runScenarioHotKey(ctx, doc, bctx)
		case "scenario-mirror":
			runScenarioMirror(ctx, doc, bctx)
		case "soak":
			runSoakCase(ctx, doc, bctx)
		case "pprof":
			runPprofCase(ctx, doc, bctx)
		}
		if doc.ComputeStatus() == evidence.StatusFailed {
			return
		}
	}
	if ctx.Err() != nil {
		doc.ForceStatus(evidence.StatusFailed, ctx.Err().Error())
	}
}

func attachCommonMeta(c *evidence.Case, bctx *Context) {
	c.Set("command", bctx.Opts.CommandLine)
	c.Set("bin_dir", bctx.BinDir)
	c.Set("binaries", bctx.Binaries)
	c.Set("head", bctx.Head)
	c.Set("host", bctx.Host)
	c.Set("shard_map_live_from_topom", bctx.Topology.Source == "dashboard")
	if bctx.Cluster != nil {
		c.Set("topology", bctx.Topology)
	}
	cfg := bctx.Opts.BaseConfig
	be := cfg.BackendOptions()
	c.Set("connections", map[string]any{
		"db": cfg.DB, "user": cfg.Username, "tls": cfg.TLS != nil, "auth": cfg.Password != "" || cfg.Username != "",
		"backend_user": be.Username, "backend_tls": be.TLS != nil, "backend_auth": be.Password != "" || be.Username != "",
	})
	c.Set("no_thresholds", true)
}

func (b *Context) masterAddrs() []string {
	if b.Cluster != nil {
		ms := b.ShardMap.Shards
		out := make([]string, len(ms))
		for i, m := range ms {
			out[i] = m.Target
		}
		return out
	}
	return append([]string(nil), b.Opts.StandaloneTargets...)
}

func (b *Context) proxyAddrs() []string {
	if b.Cluster != nil {
		out := make([]string, len(b.Cluster.Proxies))
		for i, p := range b.Cluster.Proxies {
			out[i] = p.ConnectAddr()
		}
		return out
	}
	return append([]string(nil), b.Opts.StandaloneTargets...)
}

// withPersistence applies --persistence=disable if configured and restores in defer.
func withPersistence(c *evidence.Case, masters []string, cfg engine.Config) (func(), error) {
	if cfg.PersistenceMode != engine.PersistenceDisable || len(masters) == 0 {
		return func() {}, nil
	}
	opts := cfg.BackendOptions()
	saved, restore, err := engine.ApplyPersistenceDisable(masters, opts)
	if err != nil {
		return func() {}, err
	}
	c.Step("persistence disabled via CONFIG SET for measurement window", map[string]any{"masters": len(saved)})
	return func() {
		if errs := restore(); len(errs) > 0 {
			c.Fail("restoring persistence failed: " + strings.Join(errs, ", "))
		} else {
			c.Step("persistence config restored", map[string]any{"masters": len(saved)})
		}
	}, nil
}

// runPhases executes every configured op in OpsList (e.g. get, set, or mixed)
// against target(s) and records full results and metrics.
func runPhases(
	ctx context.Context,
	c *evidence.Case,
	bctx *Context,
	caseID string,
	baseCfg engine.Config,
	directByShard bool,
) (map[string]*engine.BenchmarkResult, bool) {
	baseCfg = baseCfg.WithDefaults()
	baseCfg.CalibratedCeilingRPS = bctx.Calibrated

	restorePersist, err := withPersistence(c, baseCfg.Masters, baseCfg)
	if err != nil {
		c.Fail("disable persistence failed: " + err.Error())
		return nil, false
	}
	defer restorePersist()

	if !bctx.Opts.SkipPrepopulate {
		c.Step("prepopulating deterministic keyspace", map[string]any{
			"keyspace": baseCfg.Keyspace, "value_size": baseCfg.ValueSize,
			"allow_flushall": baseCfg.AllowFlushAll,
		})
		prep, err := engine.Prepopulate(ctx, baseCfg, directByShard)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("prepopulate failed: " + err.Error())
			return nil, false
		}
		c.Step("prepopulate verified", map[string]any{
			"keys_written": prep.KeysWritten, "total_dbsize": prep.TotalDBSize,
			"duration_sec": prep.DurationSec, "covered_slots": prep.KeySlotCoverage.CoveredSlots,
		})
	} else {
		baseCfg.AllowNilGet = true
	}

	ops := bctx.Opts.OpsList
	if caseID == "multikey" {
		ops = []string{"mget", "mset"}
	}
	results := make(map[string]*engine.BenchmarkResult, len(ops))
	c.Set("phases", results)
	cm := CaseMetrics{CaseID: caseID, Metrics: map[string]MetricSeries{}}
	var summaryParts []string
	insufficient := false

	for _, op := range ops {
		opCfg := baseCfg
		opCfg.Workload = engine.WorkloadKind(strings.ToLower(op))
		c.Step("running workload "+op, map[string]any{
			"targets": opCfg.Targets, "workers": opCfg.Workers,
			"conns_per_worker": opCfg.ConnsPerWorker, "pipeline": opCfg.Pipeline,
			"samples": opCfg.Samples, "duration_sec": opCfg.DurationSec,
		})
		res, err := engine.RunBenchmark(ctx, opCfg)
		if err != nil {
			c.Fail(fmt.Sprintf("%s error: %v", op, err))
			return results, false
		}
		results[op] = res
		if res.Aborted != "" {
			c.Fail(res.Aborted)
			return results, false
		}
		if res.ValidSamples < res.Config.Samples {
			insufficient = true
		}
		if res.GeneratorLimited {
			cm.GeneratorLimited = true
		}
		var rpsVals, p99Vals []float64
		for _, s := range res.Samples {
			if s.Valid {
				rpsVals = append(rpsVals, s.RPS)
				p99Vals = append(p99Vals, s.Latency.P99Ms)
			}
		}
		cm.Metrics[op+".rps"] = MetricSeries{Values: rpsVals, HigherIsBetter: true, Noisy: res.Noisy}
		cm.Metrics[op+".p99_ms"] = MetricSeries{Values: p99Vals, HigherIsBetter: false, Noisy: res.Noisy}

		if caseID == "multikey" {
			summaryParts = append(summaryParts, fmt.Sprintf("%s=%.0f cmd/s (%.0f keys/s, p99=%.2fms, %s)", op, res.RPS.Median, res.KeysPerSec.Median, res.Latency.P99Ms, res.Verdict))
			continue
		}
		summaryParts = append(summaryParts, fmt.Sprintf("%s=%.0f rps (p99=%.2fms cv=%.2f%% %s)",
			op, res.RPS.Median, res.Latency.P99Ms, res.RPS.CV*100, res.Verdict))
	}

	c.Set("summary_line", strings.Join(summaryParts, " | "))
	bctx.Measured[caseID] = cm
	if insufficient {
		c.Blocked("insufficient valid samples for one or more phases (see data.phases.*.samples for reasons)")
		return results, false
	}
	return results, true
}

func runDirectMaster(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("direct-master", "Direct benchmark against first active group master (no Proxy)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	masters := bctx.masterAddrs()
	if len(masters) == 0 {
		c.Blocked("no master server or --target configured")
		return
	}
	target := masters[0]
	c.Set("component", fmt.Sprintf("kibikv-server-master-%d", bctx.ShardMap.Shards[0].ID))
	c.Set("target", target)
	c.Set("capacity_mode", "direct-single-master")

	cfg, err := engine.DirectConfig(ctx, bctx.Opts.BaseConfig, bctx.ShardMap)
	if err != nil {
		c.Fail(err.Error())
		return
	}
	runPhases(ctx, c, bctx, "direct-master", cfg.SingleShard(0), false)
}

func runDirectShards(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("direct-shards", "Direct benchmark against all group masters (per-shard + aggregate)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	masters := bctx.masterAddrs()
	if len(masters) == 0 {
		c.Blocked("no group masters configured")
		return
	}
	c.Set("component", "kibikv-server-all-masters")
	c.Set("targets", masters)
	c.Set("shard_count", len(masters))
	c.Set("shards_mode", bctx.Opts.ShardsMode)

	direct, err := engine.DirectConfig(ctx, bctx.Opts.BaseConfig, bctx.ShardMap)
	if err != nil {
		c.Fail(err.Error())
		return
	}
	if bctx.Opts.ShardsMode == "parallel" {
		runPhases(ctx, c, bctx, "direct-shards", direct, true)
		return
	}

	// Sequential per-shard measurement + aggregate sum throughput & worst tail latency.
	perShard := make(map[string]map[string]*engine.BenchmarkResult, len(masters))
	aggSum := make(map[string]float64)
	aggP99 := make(map[string]float64)
	anyInvalid := false

	c.Set("per_shard", perShard)
	perShardPrep := make(map[string]*engine.PrepopulateReport)
	c.Set("prepopulate_by_shard", perShardPrep)
	cm := CaseMetrics{CaseID: "direct-shards", Metrics: map[string]MetricSeries{}}
	noisy := map[string]bool{}
	for idx := range masters {
		cfg := direct.SingleShard(idx)
		label := cfg.ShardMap.Shards[0].Label
		cfg.CalibratedCeilingRPS = bctx.Calibrated

		restorePersist, err := withPersistence(c, cfg.Masters, cfg)
		if err != nil {
			c.Fail(fmt.Sprintf("%s disable persistence: %v", label, err))
			return
		}
		if !bctx.Opts.SkipPrepopulate {
			prep, err := engine.Prepopulate(ctx, cfg, false)
			perShardPrep[label] = prep
			if err != nil {
				restorePersist()
				c.Fail(fmt.Sprintf("%s prepopulate: %v", label, err))
				return
			}
			c.Step(label+" prepopulated", map[string]any{"dbsize": prep.TotalDBSize, "duration_sec": prep.DurationSec})
		} else {
			cfg.AllowNilGet = true
		}

		shardRes := make(map[string]*engine.BenchmarkResult, len(bctx.Opts.OpsList))
		perShard[label] = shardRes
		for _, op := range bctx.Opts.OpsList {
			opCfg := cfg
			opCfg.Workload = engine.WorkloadKind(strings.ToLower(op))
			res, err := engine.RunBenchmark(ctx, opCfg)
			if err != nil {
				restorePersist()
				c.Fail(fmt.Sprintf("%s %s: %v", label, op, err))
				return
			}
			shardRes[op] = res
			if res.Aborted != "" {
				c.Fail(res.Aborted)
				restorePersist()
				return
			}
			cm.GeneratorLimited = cm.GeneratorLimited || res.GeneratorLimited
			noisy[op] = noisy[op] || res.Noisy
			if res.ValidSamples < res.Config.Samples {
				anyInvalid = true
			}
			aggSum[op] += res.RPS.Median
			if res.Latency.P99Ms > aggP99[op] {
				aggP99[op] = res.Latency.P99Ms
			}
		}
		restorePersist()
		if c.Status == evidence.StatusFailed {
			return
		}
	}

	agg := make(map[string]any, len(aggSum))
	var parts []string
	for _, op := range bctx.Opts.OpsList {
		agg[op] = map[string]any{
			"throughput_rps_sum": aggSum[op],
			"worst_p99_ms":       aggP99[op],
		}
		parts = append(parts, fmt.Sprintf("%s_sum=%.0f rps (worst_p99=%.2fms)", op, aggSum[op], aggP99[op]))
		cm.Metrics[op+".rps"] = MetricSeries{Values: []float64{aggSum[op]}, HigherIsBetter: true, Noisy: noisy[op]}
		cm.Metrics[op+".p99_ms"] = MetricSeries{Values: []float64{aggP99[op]}, HigherIsBetter: false, Noisy: noisy[op]}
	}
	bctx.Measured["direct-shards"] = cm
	c.Set("aggregate", agg)
	c.Set("summary_line", strings.Join(parts, " | "))
	if anyInvalid {
		c.Blocked("insufficient valid samples for one or more shards")
	}
}

func runProxySingle(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("proxy-single", "Single Proxy independent capacity (proxy 0 active, others idle)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	proxies := bctx.proxyAddrs()
	if len(proxies) == 0 {
		c.Blocked("no proxy or --target configured")
		return
	}
	active := proxies[0]
	var idle []string
	if len(proxies) > 1 {
		idle = proxies[1:]
	}
	c.Set("component", "kibikv-proxy-0")
	c.Set("capacity_mode", "single-proxy")
	c.Set("active_proxies", []string{active})
	c.Set("idle_proxies", idle)
	c.Set("target", active)

	cfg := bctx.Opts.BaseConfig
	cfg.Targets = []string{active}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	runPhases(ctx, c, bctx, "proxy-single", cfg, false)
}

func runProxyMulti(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("proxy-multi", "All Proxies concurrent capacity (cluster end-to-end)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	proxies := bctx.proxyAddrs()
	if len(proxies) < 2 {
		c.Blocked(fmt.Sprintf("proxy-multi requires >= 2 proxies (found %d)", len(proxies)))
		return
	}
	cfg := bctx.Opts.BaseConfig.WithDefaults()
	c.Set("component", "kibikv-proxy-all")
	c.Set("capacity_mode", "all-proxies-concurrent")
	c.Set("targets", proxies)
	c.Set("proxy_count", len(proxies))
	c.Set("total_clients", cfg.Workers*cfg.ConnsPerWorker)

	cfg.Targets = proxies
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	runPhases(ctx, c, bctx, "proxy-multi", cfg, false)
}

func runMultikey(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("multikey", "Cross-slot N-key MGET/MSET through Proxy")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	proxies := bctx.proxyAddrs()
	if len(proxies) == 0 {
		c.Blocked("no proxy or --target configured")
		return
	}
	target := proxies[0]
	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{target}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.CalibratedCeilingRPS = bctx.Calibrated

	c.Set("component", "kibikv-proxy-0")
	c.Set("target", target)
	c.Set("multikey_batch", cfg.MultikeyBatch)
	cfg.KeyDist = keyspace.DistUniform
	cfg.CheckShardBalance = true
	if err := keyspace.BuildCrossSlotTable(cfg.KeyPrefix, cfg.Keyspace).Arrange(cfg.ShardMap, cfg.MultikeyBatch); err != nil {
		c.Fail(err.Error())
		return
	}

	runPhases(ctx, c, bctx, "multikey", cfg, false)
}

func runScenarioQPS(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("scenario-qps", fmt.Sprintf("Product QPS limiter enabled (limit=%d, restored in defer)", bctx.Opts.ScenarioQPSLimit))
	defer c.Finish()
	attachCommonMeta(c, bctx)

	if bctx.Cluster == nil || bctx.Cluster.Dashboard == nil || len(bctx.Cluster.Proxies) == 0 {
		c.Blocked("scenario-qps requires --cluster with dashboard and at least 1 proxy")
		return
	}
	proxy := bctx.Cluster.Proxies[0]
	adminAddr := proxy.ConnectAdminAddr()
	if adminAddr == "" {
		c.Blocked("proxy 0 has no admin_addr")
		return
	}
	limit := bctx.Opts.ScenarioQPSLimit
	c.Set("target", proxy.ConnectAddr())
	c.Set("admin_addr", adminAddr)
	c.Set("qps_limit", limit)

	initial, err := bctx.Control.GetQPSLimit()
	if err != nil {
		c.Fail("GET qps-limit: " + err.Error())
		return
	}
	c.Set("initial_view", initial)
	if !stable(initial.SyncStatus) || initial.Enabled || initial.Limit != 0 {
		c.Blocked("existing QPS limit or incomplete sync; leaving it unchanged")
		return
	}
	current, err := bctx.Control.ReadLimiterCounters(adminAddr)
	if err != nil || current.Enabled || current.Limit != 0 || current.Revision != initial.Revision {
		c.Blocked("proxy QPS state does not confirm the disabled baseline")
		return
	}

	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{proxy.ConnectAddr()}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.CalibratedCeilingRPS = bctx.Calibrated

	if !bctx.Opts.SkipPrepopulate {
		prep, err := engine.Prepopulate(ctx, cfg, false)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("prepopulate failed: " + err.Error())
			return
		}
	} else {
		cfg.AllowNilGet = true
	}

	baseline, ok := scenarioRun(ctx, c, "baseline", cfg)
	if !ok {
		return
	}
	latest, err := bctx.Control.GetQPSLimit()
	if err != nil || latest != initial {
		c.Blocked("QPS state changed during baseline")
		return
	}
	defer restoreQPS(c, bctx.Control, initial.Revision, limit)
	appliedView, err := bctx.Control.PutQPSLimit(limit)
	if err != nil {
		c.Fail("PUT qps-limit failed: " + err.Error())
		return
	}
	c.Set("applied_view", appliedView)
	if appliedView.Revision != initial.Revision+1 || appliedView.Limit != limit || appliedView.SyncStatus != "ready" {
		c.Fail("QPS application unconfirmed")
		return
	}
	before, err := bctx.Control.WaitLimiter(adminAddr, limit, 30*time.Second)
	if err != nil {
		c.Fail(err.Error())
		return
	}

	scenario, ok := scenarioRun(ctx, c, "scenario", cfg)
	after, err := bctx.Control.ReadLimiterCounters(adminAddr)
	if err != nil || before.Revision != appliedView.Revision || after.Revision != before.Revision || after.Rejected < before.Rejected {
		c.Fail("QPS counters unavailable or revision changed")
		return
	}
	rejectedDelta := after.Rejected - before.Rejected
	c.Set("limiter_before", before)
	c.Set("limiter_after", after)
	c.Set("rejected_delta", rejectedDelta)
	if !ok {
		return
	}
	ratio := safeRatio(scenario.RPS.Median, baseline.RPS.Median)
	c.Set("throughput_ratio", ratio)
	c.Set("summary_line", fmt.Sprintf("off=%.0f on=%.0f ratio=%.3fx rejected_delta=%d",
		baseline.RPS.Median, scenario.RPS.Median, ratio, rejectedDelta))
}

func runScenarioACL(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("scenario-acl", "KibiKV ACL enabled via Dashboard API (restored in defer)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	if bctx.Cluster == nil || bctx.Cluster.Dashboard == nil || len(bctx.Cluster.Proxies) == 0 {
		c.Blocked("scenario-acl requires --cluster with dashboard and at least 1 proxy")
		return
	}
	proxy := bctx.Cluster.Proxies[0]
	target := proxy.ConnectAddr()
	c.Set("target", target)
	initial, err := bctx.Control.GetACL()
	if err != nil {
		c.Fail("GET acl: " + err.Error())
		return
	}
	if !stable(initial.SyncStatus) || initial.Enabled || initial.BackendPending || len(initial.Users) != 0 || len(initial.Roles) != 0 {
		c.Blocked("ACL configured or pending; use --user with a core case to measure the existing identity")
		return
	}
	c.Set("initial_view", initial)
	aclBenchUser := "perfbench_" + rand.Text()
	aclBenchPassword := rand.Text()
	c.Set("acl_user", aclBenchUser)

	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{target}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.CalibratedCeilingRPS = bctx.Calibrated

	if !bctx.Opts.SkipPrepopulate {
		prep, err := engine.Prepopulate(ctx, cfg, false)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("prepopulate failed: " + err.Error())
			return
		}
	} else {
		cfg.AllowNilGet = true
	}

	baseline, ok := scenarioRun(ctx, c, "baseline", cfg)
	if !ok {
		return
	}

	aclBody := map[string]any{
		"expected_revision": initial.Revision,
		"enabled":           true,
		"users": []map[string]any{{
			"name":            aclBenchUser,
			"enabled":         true,
			"password_hashes": []string{fmt.Sprintf("%x", sha256.Sum256([]byte(aclBenchPassword)))},
			"rules":           []string{"+get", "+set", "+select", "+ping", "~*"},
		}},
	}
	defer restoreACL(c, bctx.Control, initial.Revision, aclBenchUser)
	appliedView, err := bctx.Control.PutACL(aclBody)
	if err != nil {
		c.Fail("PUT acl failed: " + err.Error())
		return
	}
	c.Set("applied_view", appliedView)
	if appliedView.Revision != initial.Revision+1 || !appliedView.Enabled || appliedView.SyncStatus != "ready" {
		c.Fail("ACL application unconfirmed")
		return
	}

	// Verify unauthenticated PING is rejected by proxy.
	probeCli, err := resp.Dial(target, resp.Options{TLS: cfg.TLS, DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second})
	if err != nil {
		c.Fail("ACL probe dial failed: " + err.Error())
		return
	}
	_, pingErr := probeCli.Ping()
	_ = probeCli.Close()
	if resp.KindOf(pingErr) != resp.ErrKindServer || !strings.Contains(pingErr.Error(), "NOAUTH") {
		c.Fail("unauthenticated PING did not return NOAUTH after enabling ACL")
		return
	}
	c.Step("ACL enforcement verified", map[string]any{"unauth_ping_error": pingErr.Error()})

	aclCfg := cfg
	aclCfg.Username = aclBenchUser
	aclCfg.Password = aclBenchPassword
	scenario, ok := scenarioRun(ctx, c, "scenario", aclCfg)
	if !ok {
		return
	}
	ratio := safeRatio(scenario.RPS.Median, baseline.RPS.Median)
	c.Set("throughput_ratio", ratio)
	c.Set("summary_line", fmt.Sprintf("acl_off=%.0f acl_on=%.0f ratio=%.3fx",
		baseline.RPS.Median, scenario.RPS.Median, ratio))
}

func runScenarioHotKey(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("scenario-hotkey", "HotKeyCache enabled (static TOML + proxy restart, restored in defer)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	if bctx.Cluster == nil || len(bctx.Cluster.Proxies) == 0 {
		c.Blocked("scenario-hotkey requires --cluster with at least 1 proxy")
		return
	}
	proxy := bctx.Cluster.Proxies[0]
	if err := bctx.Control.CheckLocalProxy(0); err != nil {
		c.Blocked(err.Error())
		return
	}
	adminAddr := proxy.ConnectAdminAddr()

	hotKeys := make([]string, hotKeyCount)
	for i := 0; i < hotKeyCount; i++ {
		hotKeys[i] = keyspace.KeyString(hotKeyPrefix, uint64(i))
	}
	c.Set("target", proxy.ConnectAddr())
	c.Set("conf", proxy.Conf)
	c.Set("hot_key_count", len(hotKeys))
	c.Set("hot_key_sample", hotKeys[:5])

	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{proxy.ConnectAddr()}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.KeyPrefix = hotKeyPrefix
	cfg.Keyspace = hotKeyCount
	cfg.Workload = engine.WorkloadGet
	cfg.KeyDist = keyspace.DistZipf
	cfg.CheckShardBalance = false
	cfg.CalibratedCeilingRPS = bctx.Calibrated

	if !bctx.Opts.SkipPrepopulate {
		prep, err := engine.Prepopulate(ctx, cfg, false)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("prepopulate hot keys failed: " + err.Error())
			return
		}
	}

	baseline, ok := scenarioRun(ctx, c, "baseline", cfg)
	if !ok {
		return
	}

	restore, err := switchProxy(bctx, c, "hotkey", map[string]any{
		"hot_key_cache_enabled":     true,
		"hot_key_cache_ttl":         hotKeyTTL,
		"hot_key_cache_max_entries": 1024,
		"hot_key_cache_keys":        hotKeys,
	})
	if err != nil {
		c.Fail(err.Error())
		return
	}
	defer restore()

	scenario, ok := scenarioRun(ctx, c, "scenario", cfg)
	if !ok {
		return
	}
	pStats, _ := bctx.Control.ProxyStats(adminAddr)
	hkStats, _ := pStats["hot_key_cache"].(map[string]any)
	c.Set("hot_key_cache", hkStats)
	hits := int64(floatFromMap(hkStats, "hits"))
	if hits <= 0 {
		c.Fail(fmt.Sprintf("hot_key_cache.hits=%d; cache was not exercised", hits))
		return
	}
	ratio := safeRatio(scenario.RPS.Median, baseline.RPS.Median)
	c.Set("throughput_ratio", ratio)
	c.Set("summary_line", fmt.Sprintf("hk_off=%.0f hk_on=%.0f ratio=%.3fx hits=%d",
		baseline.RPS.Median, scenario.RPS.Median, ratio, hits))
}

func runScenarioMirror(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("scenario-mirror", "Mirror enabled (static TOML + disposable target, restored in defer)")
	defer c.Finish()
	attachCommonMeta(c, bctx)

	if bctx.Cluster == nil || len(bctx.Cluster.Proxies) == 0 {
		c.Blocked("scenario-mirror requires --cluster with at least 1 proxy")
		return
	}
	proxy := bctx.Cluster.Proxies[0]
	if err := bctx.Control.CheckLocalProxy(0); err != nil {
		c.Blocked(err.Error())
		return
	}
	adminAddr := proxy.ConnectAdminAddr()

	target, err := cluster.StartMirrorTarget(bctx.BinDir, bctx.Opts.Workdir)
	if err != nil {
		c.Blocked("cannot start disposable mirror target: " + err.Error())
		return
	}
	defer target.Stop()
	c.Set("mirror_target", target.Addr)
	c.Step("disposable mirror target started", map[string]any{"addr": target.Addr})

	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{proxy.ConnectAddr()}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.Workload = engine.WorkloadSet
	cfg.CalibratedCeilingRPS = bctx.Calibrated

	baseline, ok := scenarioRun(ctx, c, "baseline", cfg)
	if !ok {
		return
	}

	restore, err := switchProxy(bctx, c, "mirror", map[string]any{
		"mirror_enabled":      true,
		"mirror_addr":         target.Addr,
		"mirror_mode":         "write",
		"mirror_trigger":      "success",
		"mirror_queue_size":   4096,
		"mirror_max_pipeline": 4096,
	})
	if err != nil {
		c.Fail(err.Error())
		return
	}
	defer restore()

	scenario, ok := scenarioRun(ctx, c, "scenario", cfg)
	if !ok {
		return
	}
	mStats := bctx.Control.WaitMirrorDrained(adminAddr, 15*time.Second)
	c.Set("mirror", mStats)
	cmds := int64(floatFromMap(mStats, "commands"))
	if cmds <= 0 {
		c.Fail(fmt.Sprintf("mirror.commands=%d; mirror path was not exercised", cmds))
		return
	}
	ratio := safeRatio(scenario.RPS.Median, baseline.RPS.Median)
	c.Set("throughput_ratio", ratio)
	c.Set("summary_line", fmt.Sprintf("mirror_off=%.0f mirror_on=%.0f ratio=%.3fx commands=%d",
		baseline.RPS.Median, scenario.RPS.Median, ratio, cmds))
}

func runSoakCase(ctx context.Context, doc *evidence.Document, bctx *Context) {
	c := doc.StartCase("soak", fmt.Sprintf("Soak test (%s, interval %s)", bctx.Opts.SoakDuration, bctx.Opts.SoakInterval))
	defer c.Finish()
	attachCommonMeta(c, bctx)

	proxies := bctx.proxyAddrs()
	if len(proxies) == 0 {
		c.Blocked("no proxy or --target configured for soak")
		return
	}
	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = proxies
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.Requests = 0

	if !bctx.Opts.SkipPrepopulate {
		prep, err := engine.Prepopulate(ctx, cfg, false)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("soak prepopulate failed: " + err.Error())
			return
		}
	} else {
		cfg.AllowNilGet = true
	}

	c.Set("targets", proxies)
	c.Set("soak_duration_sec", bctx.Opts.SoakDuration.Seconds())
	c.Set("soak_interval_sec", bctx.Opts.SoakInterval.Seconds())

	res, err := engine.RunSoak(ctx, cfg, bctx.Opts.SoakDuration, bctx.Opts.SoakInterval)
	if err != nil {
		c.Fail(err.Error())
		return
	}
	c.Set("soak", res)
	if res.Aborted != "" {
		c.Fail(res.Aborted)
		return
	}
	if res.TotalOps == 0 {
		c.Fail("no successful soak operations")
		return
	}
	c.Set("summary_line", fmt.Sprintf("ops=%d errs=%d median=%.0f rps cv=%.2f%% rss_delta=%+dKB",
		res.TotalOps, res.TotalErrors, res.RPSStability.Median, res.RPSStability.CV*100, res.ProxyRSSGrowthKB))
	if res.TotalErrors > 0 {
		c.Fail(fmt.Sprintf("soak encountered %d errors (error_rate=%.6f)", res.TotalErrors, res.ErrorRate))
	}
}

func runPprofCase(ctx context.Context, doc *evidence.Document, bctx *Context) {
	window := bctx.Opts.PprofSeconds
	c := doc.StartCase("pprof", fmt.Sprintf("Aligned cpu.pprof (%ds) and allocs.pprof capture", window))
	defer c.Finish()
	attachCommonMeta(c, bctx)

	if bctx.Cluster == nil || len(bctx.Cluster.Proxies) == 0 {
		c.Blocked("pprof requires --cluster with proxy admin_addr")
		return
	}
	idx := bctx.Opts.PprofProxyIndex
	if idx < 0 || idx >= len(bctx.Cluster.Proxies) {
		c.Blocked(fmt.Sprintf("proxy index %d out of range (%d proxies)", idx, len(bctx.Cluster.Proxies)))
		return
	}
	proxy := bctx.Cluster.Proxies[idx]
	adminAddr := proxy.ConnectAdminAddr()
	if adminAddr == "" {
		c.Blocked(fmt.Sprintf("proxy %d has no admin_addr", idx))
		return
	}

	c.Set("proxy", map[string]any{
		"index":      idx,
		"addr":       proxy.ConnectAddr(),
		"admin_addr": adminAddr,
		"pid":        proxy.PID,
	})

	status, body, err := bctx.Control.FetchPprof(adminAddr, "/debug/pprof/", 10*time.Second)
	if err != nil || status != 200 {
		c.Blocked(fmt.Sprintf("GET /debug/pprof/ on %s failed (status=%d err=%v): pprof is loopback-only", adminAddr, status, err))
		return
	}
	_ = body
	c.Step("pprof index reachable", map[string]any{"admin_addr": adminAddr, "status": status})

	cfg := bctx.Opts.BaseConfig.WithDefaults()
	cfg.Targets = []string{proxy.ConnectAddr()}
	cfg.Masters = bctx.masterAddrs()
	cfg.ShardMap = bctx.ShardMap
	cfg.WarmupSec = 0
	cfg.Samples = 1
	cfg.MaxRetries = 0
	cfg.MaxExtraSamples = 0
	cfg.Requests = 0
	delay := bctx.Opts.PprofDelay
	// Ensure load completely brackets [delay, delay+window] with margin.
	cfg.DurationSec = delay.Seconds() + float64(window) + 3.0

	if !bctx.Opts.SkipPrepopulate {
		prep, err := engine.Prepopulate(ctx, cfg, false)
		c.Set("prepopulate", prep)
		if err != nil {
			c.Fail("pprof prepopulate failed: " + err.Error())
			return
		}
	} else {
		cfg.AllowNilGet = true
	}

	var loadRes *engine.BenchmarkResult
	var loadErr error
	// 预检、TLS 握手和 AUTH 的耗时不计入相对延迟。只在负载真正开始后抓取。
	started, done := make(chan struct{}), make(chan struct{})
	cfg.OnWindowStart = sync.OnceFunc(func() { close(started) })
	go func() {
		defer close(done)
		loadRes, loadErr = engine.RunBenchmark(ctx, cfg)
	}()

	var cpuStatus int
	var cpuBody []byte
	var cpuErr error
	var cpuElapsed float64
	select {
	case <-started:
		select {
		case <-time.After(delay):
			cpuStart := time.Now()
			cpuStatus, cpuBody, cpuErr = bctx.Control.FetchPprof(adminAddr, fmt.Sprintf("/debug/pprof/profile?seconds=%d", window), time.Duration(window+60)*time.Second)
			cpuElapsed = time.Since(cpuStart).Seconds()
		case <-done:
		}
	case <-done:
	}
	<-done

	c.Set("load", loadRes)
	if loadErr != nil {
		c.Fail("load during pprof: " + loadErr.Error())
		return
	}
	if loadRes.Aborted != "" {
		c.Fail(loadRes.Aborted)
		return
	}
	if loadRes.AllInvalid {
		c.Blocked("invalid load window for pprof")
		return
	}
	if delay.Seconds()+cpuElapsed > loadRes.Samples[0].DurationSec {
		c.Blocked("cpu.pprof capture exceeded the measured load window")
		return
	}
	if cpuErr != nil || cpuStatus != 200 || len(cpuBody) < 100 {
		c.Fail(fmt.Sprintf("cpu.pprof capture failed: status=%d bytes=%d err=%v", cpuStatus, len(cpuBody), cpuErr))
		return
	}
	_ = os.MkdirAll(bctx.Opts.Workdir, 0o755)
	cpuPath := filepath.Join(bctx.Opts.Workdir, fmt.Sprintf("proxy-%d-cpu.pprof", idx))
	if err := os.WriteFile(cpuPath, cpuBody, 0o644); err != nil {
		c.Fail("write cpu.pprof failed: " + err.Error())
		return
	}
	c.Set("cpu_profile", map[string]any{
		"path":       cpuPath,
		"bytes":      len(cpuBody),
		"delay_sec":  delay.Seconds(),
		"window_sec": float64(int64(cpuElapsed*1000+0.5)) / 1000,
	})
	c.Step("cpu.pprof written", map[string]any{"path": cpuPath, "bytes": len(cpuBody)})

	allocStatus, allocBody, allocErr := bctx.Control.FetchPprof(adminAddr, "/debug/pprof/allocs", 60*time.Second)
	if allocErr != nil || allocStatus != 200 || len(allocBody) == 0 {
		c.Fail(fmt.Sprintf("allocs.pprof capture failed: status=%d bytes=%d err=%v", allocStatus, len(allocBody), allocErr))
		return
	}
	allocPath := filepath.Join(bctx.Opts.Workdir, fmt.Sprintf("proxy-%d-allocs.pprof", idx))
	if err := os.WriteFile(allocPath, allocBody, 0o644); err != nil {
		c.Fail("write allocs.pprof failed: " + err.Error())
		return
	}
	c.Set("allocs_profile", map[string]any{
		"path":  allocPath,
		"bytes": len(allocBody),
	})
	c.Step("allocs.pprof written", map[string]any{"path": allocPath, "bytes": len(allocBody)})

	proxyBin := sysinfo.BinaryPath(bctx.BinDir, "proxy")
	if _, err := os.Stat(proxyBin); err == nil {
		pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		c.Set("cpu_top", cluster.PprofTop(pctx, proxyBin, cpuPath, ""))
		c.Set("allocs_top", cluster.PprofTop(pctx, proxyBin, allocPath, "alloc_space"))
	}
	c.Set("summary_line", fmt.Sprintf("cpu.pprof=%dB allocs.pprof=%dB pid=%d admin=%s",
		len(cpuBody), len(allocBody), proxy.PID, adminAddr))
}

func safeRatio(num, den float64) float64 {
	if den <= 0 {
		return 0
	}
	return float64(int64((num/den)*10000+0.5)) / 10000
}

func meanGenCPU(samples []engine.SampleResult) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		sum += s.GeneratorCPU.UtilizationPct
	}
	return sum / float64(len(samples))
}

func floatFromMap(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	v, _ := m[key].(float64)
	return v
}
