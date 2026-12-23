package engine

import (
	"context"
	"crypto/tls"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/stats"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/sysinfo"
)

// WorkloadKind specifies the Redis command mix executed during a benchmark.
type WorkloadKind string

const (
	WorkloadGet   WorkloadKind = "get"
	WorkloadSet   WorkloadKind = "set"
	WorkloadMixed WorkloadKind = "mixed"
	WorkloadMGet  WorkloadKind = "mget"
	WorkloadMSet  WorkloadKind = "mset"
)

// Config holds every runtime parameter of a benchmark run so it can be audited in evidence.
type Config struct {
	Targets              []string           `json:"targets"`
	Masters              []string           `json:"masters"`
	Workload             WorkloadKind       `json:"workload"`
	ReadWeight           int                `json:"read_weight"`
	WriteWeight          int                `json:"write_weight"`
	KeyPrefix            string             `json:"key_prefix"`
	Keyspace             uint64             `json:"keyspace"`
	KeyDist              keyspace.DistMode  `json:"key_dist"`
	ZipfS                float64            `json:"zipf_s"`
	ValueSize            int                `json:"value_size"`
	ValueMode            keyspace.ValueMode `json:"value_mode"`
	MultikeyBatch        int                `json:"multikey_batch"`
	Workers              int                `json:"workers"`
	ConnsPerWorker       int                `json:"conns_per_worker"`
	Pipeline             int                `json:"pipeline"`
	WarmupSec            float64            `json:"warmup_sec"`
	DurationSec          float64            `json:"duration_sec"`
	Requests             uint64             `json:"requests,omitempty"`
	Samples              int                `json:"samples"`
	MaxRetries           int                `json:"max_retries"`
	MaxExtraSamples      int                `json:"max_extra_samples"`
	MaxCV                float64            `json:"max_cv"`
	MaxGenCPU            float64            `json:"max_gen_cpu"`
	CalibratedCeilingRPS float64            `json:"calibrated_ceiling_rps,omitempty"`
	TargetRPS            float64            `json:"target_rps,omitempty"`
	EffectiveCores       int                `json:"effective_cores"`
	LatencySampleEvery   int                `json:"latency_sample_every"`
	Username             string             `json:"username,omitempty"`
	Password             string             `json:"-"`
	DB                   int                `json:"db"`
	AllowFlushAll        bool               `json:"allow_flushall"`
	AllowNilGet          bool               `json:"allow_nil_get"`
	CheckShardBalance    bool               `json:"check_shard_balance"`
	PersistenceMode      PersistenceMode    `json:"persistence_mode"`
	DialTimeoutSec       float64            `json:"dial_timeout_sec"`
	IOTimeoutSec         float64            `json:"io_timeout_sec"`
	InterferencePollSec  float64            `json:"interference_poll_sec"`

	OnWindowStart func()                                    `json:"-"`
	Observe       func([]string) (*cluster.Snapshot, error) `json:"-"`
	TLS           *tls.Config                               `json:"-"`
	Backend       *resp.Options                             `json:"-"`
	ShardMap      keyspace.ShardMap                         `json:"-"`
	directKeys    [][]uint64
}

// WithDefaults fills sensible defaults without altering explicit caller settings.
func (c Config) WithDefaults() Config {
	if c.KeyPrefix == "" {
		c.KeyPrefix = "cb:"
	}
	if c.Keyspace == 0 {
		c.Keyspace = 1_000_000
	}
	if c.KeyDist == "" {
		c.KeyDist = keyspace.DistUniform
	}
	if c.ZipfS <= 1.0 {
		c.ZipfS = 1.1
	}
	if c.ValueSize <= 0 {
		c.ValueSize = 32
	}
	if c.ValueMode == "" {
		c.ValueMode = keyspace.ValueModeFixed
	}
	if c.MultikeyBatch <= 0 {
		c.MultikeyBatch = 100
	}
	if c.Workers <= 0 {
		c.Workers = 8
	}
	if c.ConnsPerWorker <= 0 {
		c.ConnsPerWorker = 4
	}
	if c.Pipeline <= 0 {
		c.Pipeline = 16
	}
	if c.DurationSec <= 0 && c.Requests == 0 {
		c.DurationSec = 10
	}
	if c.Samples <= 0 {
		c.Samples = 5
	}
	if c.MaxCV <= 0 {
		c.MaxCV = 0.05
	}
	if c.MaxGenCPU <= 0 {
		c.MaxGenCPU = 0.80
	}
	if c.EffectiveCores <= 0 {
		c.EffectiveCores = runtime.GOMAXPROCS(0)
	}
	if c.LatencySampleEvery <= 0 {
		c.LatencySampleEvery = 1
	}
	if c.PersistenceMode == "" {
		c.PersistenceMode = PersistenceKeep
	}
	if c.DialTimeoutSec <= 0 {
		c.DialTimeoutSec = 5
	}
	if c.IOTimeoutSec <= 0 {
		c.IOTimeoutSec = 15
	}
	if c.InterferencePollSec <= 0 {
		c.InterferencePollSec = 1
	}
	if c.Workload == "" {
		c.Workload = WorkloadMixed
	}
	if c.Workload == WorkloadMixed && c.ReadWeight <= 0 && c.WriteWeight <= 0 {
		c.ReadWeight = 9
		c.WriteWeight = 1
	}
	if len(c.Masters) == 0 {
		c.Masters = append([]string(nil), c.Targets...)
	}
	if len(c.ShardMap.Shards) == 0 {
		shards := make([]keyspace.ShardInfo, len(c.Masters))
		for i, addr := range c.Masters {
			shards[i] = keyspace.ShardInfo{
				ID:     i + 1,
				Label:  fmt.Sprintf("shard-%d", i+1),
				Target: addr,
			}
		}
		c.ShardMap = keyspace.EqualShardMap(shards)
	}
	return c
}

func (c Config) TargetOptions() resp.Options {
	return resp.Options{
		DialTimeout:  time.Duration(c.DialTimeoutSec * float64(time.Second)),
		ReadTimeout:  time.Duration(c.IOTimeoutSec * float64(time.Second)),
		WriteTimeout: time.Duration(c.IOTimeoutSec * float64(time.Second)),
		TLS:          c.TLS,
		Username:     c.Username,
		Password:     c.Password,
		DB:           c.DB,
	}
}

// BackendOptions 在直连、预填充校验、持久化和监测中使用同一后端身份。
func (c Config) BackendOptions() resp.Options {
	opts := c.TargetOptions()
	if c.Backend != nil {
		opts.Username, opts.Password, opts.TLS = c.Backend.Username, c.Backend.Password, c.Backend.TLS
	}
	return opts
}

// PrepopulateReport records the deterministic state setup and post-fill verification (§5).
type PrepopulateReport struct {
	Flushed            bool                        `json:"flushed"`
	Keyspace           uint64                      `json:"keyspace"`
	KeyPrefix          string                      `json:"key_prefix"`
	ValueSize          int                         `json:"value_size"`
	ValueMode          keyspace.ValueMode          `json:"value_mode"`
	KeysWritten        uint64                      `json:"keys_written"`
	Errors             uint64                      `json:"errors"`
	ErrorTypes         map[string]uint64           `json:"error_types,omitempty"`
	DurationSec        float64                     `json:"duration_sec"`
	KeysPerSec         float64                     `json:"keys_per_sec"`
	MasterDBSizes      map[string]int64            `json:"master_dbsizes"`
	TotalDBSize        int64                       `json:"total_dbsize"`
	DBSizeMatched      bool                        `json:"dbsize_matched"`
	SlotsInfoAvailable bool                        `json:"slotsinfo_available"`
	KeySlotCoverage    keyspace.SlotCoverageReport `json:"key_slot_coverage"`
	SampleKeys         []string                    `json:"sample_keys"`
	PlaceholderCheckOK bool                        `json:"placeholder_check_ok"`
	VerifiedProbes     []string                    `json:"verified_probes"`
}

// Prepopulate resets masters (if AllowFlushAll), writes keyspace keys deterministically,
// and verifies DBSIZE, slot distribution, and absence of placeholder keys (§5.1–§5.4).
func Prepopulate(ctx context.Context, cfg Config, directByShard bool) (*PrepopulateReport, error) {
	cfg = cfg.WithDefaults()
	rep := &PrepopulateReport{
		Keyspace:      cfg.Keyspace,
		KeyPrefix:     cfg.KeyPrefix,
		ValueSize:     cfg.ValueSize,
		ValueMode:     cfg.ValueMode,
		ErrorTypes:    map[string]uint64{},
		MasterDBSizes: map[string]int64{},
	}

	if directByShard && len(cfg.directKeys) == 0 {
		var err error
		cfg, err = DirectConfig(ctx, cfg, cfg.ShardMap)
		if err != nil {
			return rep, err
		}
	}
	if _, err := cfg.planConnections(); err != nil {
		return rep, err
	}
	if err := keyspace.ValidateKeys([]string{keyspace.KeyString(cfg.KeyPrefix, 0)}); err != nil {
		return rep, err
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if cfg.Observe != nil {
		if _, err := cfg.Observe(cfg.Targets); err != nil {
			return rep, err
		}
	}
	if cfg.AllowFlushAll {
		for _, m := range cfg.Masters {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			cli, err := resp.Dial(m, cfg.BackendOptions())
			if err != nil {
				return rep, fmt.Errorf("flushall dial %s: %w", m, err)
			}
			err = cli.FlushAll()
			if err == nil {
				var sz int64
				sz, err = cli.DBSize()
				if err == nil && sz != 0 {
					err = fmt.Errorf("dbsize after FLUSHALL on %s is %d, expected 0", m, sz)
				}
			}
			_ = cli.Close()
			if err != nil {
				return rep, fmt.Errorf("flushall %s: %w", m, err)
			}
		}
		rep.Flushed = true
	}

	started := time.Now()
	err := cfg.populate(ctx, rep)
	elapsed := time.Since(started).Seconds()
	rep.DurationSec = round3(elapsed)
	if elapsed > 0 {
		rep.KeysPerSec = round3(float64(rep.KeysWritten) / elapsed)
	}
	if err != nil {
		return rep, err
	}

	// Post-prepopulate verification: DBSIZE + SLOTSINFO + SCAN sample + EXISTS probes.
	var totalDB int64
	var slotCounts [keyspace.MaxSlotNum]uint64
	slotsInfoOK := true
	var scanned []string
	probes := cfg.probeKeys()
	for _, m := range cfg.Masters {
		cli, err := resp.Dial(m, cfg.BackendOptions())
		if err != nil {
			return rep, fmt.Errorf("verify dial %s: %w", m, err)
		}
		sz, err := cli.DBSize()
		if err != nil {
			_ = cli.Close()
			return rep, fmt.Errorf("verify DBSIZE %s: %w", m, err)
		}
		rep.MasterDBSizes[m] = sz
		totalDB += sz

		si, err := cli.SlotsInfo(0, keyspace.MaxSlotNum)
		if err != nil {
			slotsInfoOK = false
			if cfg.Observe != nil {
				cli.Close()
				return rep, fmt.Errorf("verify SLOTSINFO %s: %w", m, err)
			}
		} else {
			var counted int64
			for sl, cnt := range si {
				if cnt == 0 {
					continue
				}
				owner := cfg.ShardMap.SlotToShard[sl]
				if (cfg.Observe != nil || len(cfg.directKeys) > 0) && (owner < 0 || cfg.ShardMap.Shards[owner].Target != m) {
					cli.Close()
					return rep, fmt.Errorf("master %s has %d keys in unowned slot %d", m, cnt, sl)
				}
				counted += cnt
				slotCounts[sl] += uint64(cnt)
			}
			if counted != sz {
				cli.Close()
				return rep, fmt.Errorf("master %s SLOTSINFO total %d differs from DBSIZE %d", m, counted, sz)
			}
		}
		for _, key := range probes[m] {
			exists, err := cli.Exists(key)
			if err == nil && exists {
				rep.VerifiedProbes = append(rep.VerifiedProbes, key)
			} else if cfg.Observe != nil {
				cli.Close()
				return rep, fmt.Errorf("missing or unverifiable probe key %s on %s (error=%v)", key, m, err)
			}
		}
		if len(scanned) < 20 {
			if ks, err := cli.ScanSample(20 - len(scanned)); err == nil {
				scanned = append(scanned, ks...)
			}
		}
		_ = cli.Close()
	}

	rep.TotalDBSize = totalDB
	rep.SlotsInfoAvailable = slotsInfoOK
	if !slotsInfoOK {
		// Fall back to computing deterministic slot counts for the written keys
		// (for plain Redis servers without KibiKV SLOTSINFO).
		var kbuf [64]byte
		clear(slotCounts[:])
		for id := uint64(0); id < cfg.Keyspace; id++ {
			index := id
			if len(cfg.directKeys) == 1 {
				index = cfg.keyID(0, id)
			}
			sl := keyspace.Slot(keyspace.FormatKey(kbuf[:0], cfg.KeyPrefix, index))
			slotCounts[sl]++
		}
	}
	rep.KeySlotCoverage = keyspace.AnalyzeSlotCoverage(slotCounts, cfg.ShardMap)
	if len(scanned) == 0 {
		scanned = rep.VerifiedProbes
	}
	rep.SampleKeys = scanned
	if err := keyspace.ValidateKeys(scanned); err != nil {
		return rep, fmt.Errorf("key placeholder check failed: %w", err)
	}
	rep.PlaceholderCheckOK = true

	if rep.Flushed {
		rep.DBSizeMatched = (uint64(totalDB) == cfg.Keyspace)
		if !rep.DBSizeMatched {
			return rep, fmt.Errorf("post-prepopulate dbsize mismatch: got %d across masters, expected %d", totalDB, cfg.Keyspace)
		}
	} else {
		rep.DBSizeMatched = (uint64(totalDB) >= cfg.Keyspace)
		if !rep.DBSizeMatched {
			return rep, fmt.Errorf("post-prepopulate dbsize %d < keyspace %d", totalDB, cfg.Keyspace)
		}
	}
	if cfg.CheckShardBalance && cfg.Keyspace >= uint64(len(cfg.ShardMap.Shards))*16 && !rep.KeySlotCoverage.Balanced {
		return rep, fmt.Errorf("post-prepopulate key slot distribution imbalanced: %s", rep.KeySlotCoverage.ImbalanceReason)
	}
	return rep, nil
}

// TargetResult 按实际连接地址记录成功数和失败数，与按键哈希推算的 slot 覆盖分开。
type TargetResult struct {
	Addr        string  `json:"addr"`
	Connections int     `json:"connections"`
	TotalOps    uint64  `json:"total_ops"`
	Errors      uint64  `json:"errors"`
	RPS         float64 `json:"rps"`
}

// SampleResult captures one measured execution attempt (kept in evidence even if invalid).
type SampleResult struct {
	ReadMisses   uint64                        `json:"read_misses"`
	ServerErrors map[string]uint64             `json:"server_errors,omitempty"`
	Before       *cluster.Snapshot             `json:"proxy_before,omitempty"`
	Deltas       map[string]cluster.ProxyDelta `json:"proxy_deltas,omitempty"`

	Targets                 []TargetResult              `json:"per_target"`
	Attempt                 int                         `json:"attempt"`
	SampleIndex             int                         `json:"sample_index"`
	ExtraSample             bool                        `json:"extra_sample,omitempty"`
	Valid                   bool                        `json:"valid"`
	InvalidReasons          []string                    `json:"invalid_reasons,omitempty"`
	GeneratorLimited        bool                        `json:"generator_limited"`
	GeneratorLimitReasons   []string                    `json:"generator_limit_reasons,omitempty"`
	DurationSec             float64                     `json:"duration_sec"`
	TotalOps                uint64                      `json:"total_ops"`
	ReadOps                 uint64                      `json:"read_ops"`
	WriteOps                uint64                      `json:"write_ops"`
	KeysProcessed           uint64                      `json:"keys_processed"`
	RPS                     float64                     `json:"rps"`
	KeysPerSec              float64                     `json:"keys_per_sec"`
	Errors                  uint64                      `json:"errors"`
	ErrorTypes              map[string]uint64           `json:"error_types,omitempty"`
	Latency                 stats.LatencySummary        `json:"latency"`
	SlotCoverage            keyspace.SlotCoverageReport `json:"slot_coverage"`
	AvgUniqueShardsPerBatch float64                     `json:"avg_unique_shards_per_batch,omitempty"`
	AvgUniqueSlotsPerBatch  float64                     `json:"avg_unique_slots_per_batch,omitempty"`
	GeneratorCPU            sysinfo.CPUUsage            `json:"generator_cpu"`
	Interference            InterferenceReport          `json:"interference"`
	KeySample               []string                    `json:"key_sample"`
}

// BenchmarkResult aggregates all attempts (valid + invalid) of one benchmark run.
type BenchmarkResult struct {
	Aborted               string                      `json:"aborted,omitempty"`
	Config                Config                      `json:"config"`
	WarmupSec             float64                     `json:"warmup_sec"`
	ValidSamples          int                         `json:"valid_samples"`
	InvalidSamples        int                         `json:"invalid_samples"`
	TotalAttempts         int                         `json:"total_attempts"`
	AllInvalid            bool                        `json:"all_invalid"`
	RPS                   stats.Dispersion            `json:"rps"`
	KeysPerSec            stats.Dispersion            `json:"keys_per_sec"`
	Latency               stats.LatencySummary        `json:"latency"`
	Noisy                 bool                        `json:"noisy"`
	GeneratorLimited      bool                        `json:"generator_limited"`
	GeneratorLimitReasons []string                    `json:"generator_limit_reasons,omitempty"`
	Verdict               string                      `json:"verdict"`
	TotalErrors           uint64                      `json:"total_errors"`
	ErrorTypes            map[string]uint64           `json:"error_types,omitempty"`
	SlotCoverage          keyspace.SlotCoverageReport `json:"slot_coverage"`
	Samples               []SampleResult              `json:"samples"`
}

// RunBenchmark runs warmup + repeated samples with automatic retry on invalid
// samples and automatic extra samples on high CV (§3, §4, §6).
func RunBenchmark(ctx context.Context, cfg Config) (*BenchmarkResult, error) {
	cfg = cfg.WithDefaults()
	plans, err := cfg.planConnections()
	if err != nil {
		return nil, err
	}

	valPool := keyspace.NewValuePool(cfg.ValueSize, cfg.ValueMode)
	var mkTable *keyspace.CrossSlotTable
	if cfg.Workload == WorkloadMGet || cfg.Workload == WorkloadMSet {
		mkTable = keyspace.BuildCrossSlotTable(cfg.KeyPrefix, cfg.Keyspace)
		if err := mkTable.Arrange(cfg.ShardMap, cfg.MultikeyBatch); err != nil {
			return nil, err
		}
	}

	// Warmup phase (not counted in stats, §4).
	var warmupActual float64
	var previous *cluster.Snapshot
	if cfg.WarmupSec > 0 {
		if cfg.Observe != nil {
			previous, err = cfg.Observe(cfg.Targets)
			if err != nil {
				return nil, err
			}
		}
		wCfg := cfg
		wCfg.DurationSec = cfg.WarmupSec
		wCfg.Requests = 0
		wStart := time.Now()
		_, _, _, _ = runOneWindow(ctx, wCfg, plans, valPool, mkTable, 1000, false)
		warmupActual = round3(time.Since(wStart).Seconds())
	}

	res := &BenchmarkResult{
		Config:     cfg,
		WarmupSec:  warmupActual,
		ErrorTypes: map[string]uint64{},
		Samples:    []SampleResult{},
	}

	mergedHist := stats.NewHistogram()
	var mergedSlots [keyspace.MaxSlotNum]uint64
	var validRPS []float64
	var validKPS []float64
	genLimReasonSet := map[string]struct{}{}
	attempt := 0
	var previousMasters []MasterInfoSnapshot

	runAttempt := func(sampleIdx int, isExtra bool) SampleResult {
		attempt++
		var before *cluster.Snapshot
		abort := func(err error, report InterferenceReport) SampleResult {
			res.Aborted = err.Error()
			sr := SampleResult{Attempt: attempt, SampleIndex: sampleIdx, ExtraSample: isExtra, Before: before,
				Interference: report, InvalidReasons: []string{"preflight: " + err.Error()}}
			res.Samples = append(res.Samples, sr)
			res.InvalidSamples++
			res.TotalAttempts++
			return sr
		}
		if cfg.Observe != nil {
			var err error
			before, err = cfg.Observe(cfg.Targets)
			if err == nil && previous != nil {
				_, err = before.Delta(previous)
			}
			if err != nil {
				return abort(err, InterferenceReport{})
			}
		}
		mon := StartInterferenceMonitor(cfg.Masters, cfg.BackendOptions(), cfg.PersistenceMode, time.Duration(cfg.InterferencePollSec*float64(time.Second)))
		if cfg.Observe != nil {
			for i, m := range mon.before {
				if err := checkMasterIdentity(m, previousMasters, i); err != nil {
					return abort(err, mon.Stop())
				}
			}
		}
		cpuBefore := sysinfo.TakeCPUSnapshot()
		raw, hist, slotCounts, keySample := runOneWindow(ctx, cfg, plans, valPool, mkTable, int64(attempt)*10007, true)
		cpuAfter := sysinfo.TakeCPUSnapshot()
		interf := mon.Stop()
		previousMasters = interf.After
		cpuUsage := sysinfo.ComputeCPUUsage(cpuBefore, cpuAfter, cfg.EffectiveCores)
		cov := keyspace.AnalyzeSlotCoverage(slotCounts, cfg.ShardMap)

		sr := SampleResult{
			ReadMisses:              raw.readMisses,
			ServerErrors:            raw.serverErrors,
			Targets:                 raw.targets,
			Attempt:                 attempt,
			SampleIndex:             sampleIdx,
			ExtraSample:             isExtra,
			Valid:                   true,
			DurationSec:             round3(raw.wallSec),
			TotalOps:                raw.totalOps,
			ReadOps:                 raw.readOps,
			WriteOps:                raw.writeOps,
			KeysProcessed:           raw.keysProcessed,
			RPS:                     round3(raw.rps),
			KeysPerSec:              round3(raw.keysPerSec),
			Errors:                  raw.errors,
			ErrorTypes:              raw.errorTypes,
			Latency:                 hist.Summary(),
			SlotCoverage:            cov,
			AvgUniqueShardsPerBatch: round3(raw.avgUniqueShards),
			AvgUniqueSlotsPerBatch:  round3(raw.avgUniqueSlots),
			GeneratorCPU:            cpuUsage,
			Interference:            interf,
			KeySample:               keySample,
		}

		if cfg.Observe != nil {
			sr.Before = before
			after, err := cfg.Observe(cfg.Targets)
			if err == nil {
				sr.Deltas, err = after.Delta(before)
				previous = after
			}
			if err != nil {
				sr.Valid = false
				res.Aborted = err.Error()
				sr.InvalidReasons = append(sr.InvalidReasons, "topology: "+err.Error())
			}
			if len(interf.ProbeErrors) > 0 {
				sr.Valid = false
				sr.InvalidReasons = append(sr.InvalidReasons, interf.ProbeErrors...)
				res.Aborted = interf.ProbeErrors[0]
			}
		}
		// Validity rules (§3, §4).
		if raw.errors > 0 {
			sr.Valid = false
			sr.InvalidReasons = append(sr.InvalidReasons, fmt.Sprintf("errors_nonzero (%d)", raw.errors))
		}
		if ctx.Err() != nil || (cfg.Requests > 0 && raw.totalOps+raw.errors != cfg.Requests) {
			sr.Valid = false
			sr.InvalidReasons = append(sr.InvalidReasons, "incomplete_window")
		}
		for _, t := range raw.targets {
			if t.TotalOps == 0 {
				sr.Valid = false
				sr.InvalidReasons = append(sr.InvalidReasons, "idle_target: "+t.Addr)
			}
		}
		if raw.totalOps == 0 {
			sr.Valid = false
			sr.InvalidReasons = append(sr.InvalidReasons, "zero_ops")
		}
		if interf.Detected {
			sr.Valid = false
			for _, r := range interf.Reasons {
				sr.InvalidReasons = append(sr.InvalidReasons, "interference: "+r)
			}
		}
		if cfg.CheckShardBalance && len(cfg.ShardMap.Shards) > 1 && !cov.Balanced {
			sr.Valid = false
			sr.InvalidReasons = append(sr.InvalidReasons, "shard_imbalance: "+cov.ImbalanceReason)
		}
		if err := keyspace.ValidateKeys(keySample); err != nil {
			sr.Valid = false
			sr.InvalidReasons = append(sr.InvalidReasons, "key_validation: "+err.Error())
		}

		// Generator saturation check (§4, §6.3, §6.6).
		if cpuUsage.UtilizationRatio > cfg.MaxGenCPU {
			sr.GeneratorLimited = true
			sr.GeneratorLimitReasons = append(sr.GeneratorLimitReasons,
				fmt.Sprintf("generator_cpu_%.1fpct_gt_%.0fpct", cpuUsage.UtilizationPct, cfg.MaxGenCPU*100))
		}
		if cfg.CalibratedCeilingRPS > 0 && raw.rps > 0.70*cfg.CalibratedCeilingRPS {
			sr.GeneratorLimited = true
			sr.GeneratorLimitReasons = append(sr.GeneratorLimitReasons,
				fmt.Sprintf("rps_%.0f_gt_70pct_calibrated_%.0f", raw.rps, cfg.CalibratedCeilingRPS))
		}
		if cfg.TargetRPS > 0 && raw.rps < cfg.TargetRPS && sr.GeneratorLimited {
			sr.GeneratorLimitReasons = append(sr.GeneratorLimitReasons,
				fmt.Sprintf("below_target_rps_%.0f_due_to_generator_saturation", cfg.TargetRPS))
		}

		res.Samples = append(res.Samples, sr)
		res.TotalAttempts++
		res.TotalErrors += raw.errors
		for k, v := range raw.errorTypes {
			res.ErrorTypes[k] += v
		}
		if sr.Valid {
			res.ValidSamples++
			validRPS = append(validRPS, sr.RPS)
			validKPS = append(validKPS, sr.KeysPerSec)
			mergedHist.Merge(hist)
			for i := 0; i < keyspace.MaxSlotNum; i++ {
				mergedSlots[i] += slotCounts[i]
			}
			if sr.GeneratorLimited {
				res.GeneratorLimited = true
				for _, r := range sr.GeneratorLimitReasons {
					genLimReasonSet[r] = struct{}{}
				}
			}
		} else {
			res.InvalidSamples++
		}
		return sr
	}

	// Collect N valid samples, retrying invalidated attempts up to MaxRetries each.
	for i := 0; i < cfg.Samples; i++ {
		if ctx.Err() != nil || res.Aborted != "" {
			break
		}
		for retry := 0; retry <= cfg.MaxRetries; retry++ {
			if ctx.Err() != nil || res.Aborted != "" {
				break
			}
			sr := runAttempt(i+1, false)
			if sr.Valid {
				break
			}
		}
	}

	// Noise check + automatic extra sampling (§4).
	res.RPS = stats.ComputeDispersion(validRPS, cfg.MaxCV)
	extra := 0
	for res.Aborted == "" && res.RPS.Noisy && extra < cfg.MaxExtraSamples && ctx.Err() == nil {
		extra++
		sr := runAttempt(cfg.Samples+extra, true)
		if sr.Valid {
			res.RPS = stats.ComputeDispersion(validRPS, cfg.MaxCV)
		}
	}

	res.KeysPerSec = stats.ComputeDispersion(validKPS, cfg.MaxCV)
	res.Latency = mergedHist.Summary()
	res.Noisy = res.RPS.Noisy
	res.AllInvalid = (res.ValidSamples == 0)
	res.SlotCoverage = keyspace.AnalyzeSlotCoverage(mergedSlots, cfg.ShardMap)
	for r := range genLimReasonSet {
		res.GeneratorLimitReasons = append(res.GeneratorLimitReasons, r)
	}

	if err := ctx.Err(); err != nil {
		res.Aborted = err.Error()
	}
	switch {
	case res.Aborted != "":
		res.Verdict = "aborted"
	case res.AllInvalid:
		res.Verdict = "all_invalid"
	case res.ValidSamples < cfg.Samples:
		res.Verdict = "insufficient_samples"
	case res.Noisy:
		res.Verdict = "noisy"
	case res.GeneratorLimited:
		res.Verdict = "generator_limited"
	default:
		res.Verdict = "valid"
	}
	return res, nil
}

type windowRaw struct {
	readMisses      uint64
	serverErrors    map[string]uint64
	targets         []TargetResult
	wallSec         float64
	totalOps        uint64
	readOps         uint64
	writeOps        uint64
	keysProcessed   uint64
	rps             float64
	keysPerSec      float64
	errors          uint64
	errorTypes      map[string]uint64
	avgUniqueShards float64
	avgUniqueSlots  float64
}

func runOneWindow(
	ctx context.Context,
	cfg Config,
	plans []connectionPlan,
	valPool *keyspace.ValuePool,
	mkTable *keyspace.CrossSlotTable,
	baseSeed int64,
	recordMetrics bool,
) (windowRaw, *stats.Histogram, [keyspace.MaxSlotNum]uint64, []string) {
	totalConns := len(plans)
	opts := cfg.TargetOptions()

	type workerOut struct {
		readMisses      uint64
		serverErrors    map[string]uint64
		totalOps        uint64
		readOps         uint64
		writeOps        uint64
		keysProcessed   uint64
		errors          uint64
		errorTypes      map[string]uint64
		hist            *stats.Histogram
		slots           [keyspace.MaxSlotNum]uint64
		keySample       []string
		uniqueShardsSum uint64
		uniqueSlotsSum  uint64
		batches         uint64
	}

	outs := make([]workerOut, totalConns)
	// Pre-connect all clients before starting the measurement clock so dial
	// time never pollutes throughput or latency.
	clients := make([]*resp.Client, totalConns)
	dialErrs := make([]error, totalConns)
	var dialWG sync.WaitGroup
	for i := 0; i < totalConns; i++ {
		dialWG.Add(1)
		go func(idx int) {
			defer dialWG.Done()
			target := cfg.Targets[plans[idx].target]
			c, err := resp.Dial(target, opts)
			if err != nil {
				dialErrs[idx] = err
				return
			}
			clients[idx] = c
		}(i)
	}
	dialWG.Wait()
	defer func() {
		for _, c := range clients {
			if c != nil {
				_ = c.Close()
			}
		}
	}()

	var winCtx context.Context
	var cancel context.CancelFunc
	if cfg.Requests > 0 {
		winCtx, cancel = context.WithCancel(ctx)
	} else {
		winCtx, cancel = context.WithTimeout(ctx, time.Duration(cfg.DurationSec*float64(time.Second)))
	}
	defer cancel()

	startWall := time.Now()
	if recordMetrics && cfg.OnWindowStart != nil {
		cfg.OnWindowStart()
	}
	var wg sync.WaitGroup
	for i := 0; i < totalConns; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out := &outs[idx]
			out.errorTypes = map[string]uint64{}
			out.hist = stats.NewHistogram()
			recordServerError := func(err error) {
				if code := resp.ServerClass(err); code != "" {
					if out.serverErrors == nil {
						out.serverErrors = map[string]uint64{}
					}
					out.serverErrors[code]++
				}
			}
			if dialErrs[idx] != nil {
				out.errors++
				out.errorTypes[string(resp.KindOf(dialErrs[idx]))]++
				recordServerError(dialErrs[idx])
				return
			}
			cli := clients[idx]
			plan := plans[idx]
			remaining := plan.requests
			size := cfg.Keyspace
			if len(cfg.directKeys) > 0 {
				size = uint64(len(cfg.directKeys[plan.target]))
			}
			sel, err := keyspace.NewSelector(size, cfg.KeyDist, cfg.ZipfS, baseSeed+int64(idx)*31+1)
			if err != nil {
				out.errors++
				out.errorTypes["config"]++
				return
			}
			opRng := rand.New(rand.NewSource(baseSeed + int64(idx)*97 + 7))
			pipe := cfg.Pipeline
			isMultikey := (cfg.Workload == WorkloadMGet || cfg.Workload == WorkloadMSet)
			batchOps := make([]byte, pipe) // 0 = read, 1 = write
			var keyBuf [64]byte
			var lastSeen []uint64
			var mkIDs []uint64
			var mkKeys [][]byte
			var mkKeyBufs [][]byte
			if isMultikey {
				lastSeen = make([]uint64, len(cfg.ShardMap.Shards))
				mkIDs = make([]uint64, cfg.MultikeyBatch)
				mkKeys = make([][]byte, cfg.MultikeyBatch)
				mkKeyBufs = make([][]byte, cfg.MultikeyBatch)
				for j := range mkKeyBufs {
					mkKeyBufs[j] = make([]byte, 0, 64)
				}
			}

			totalWeight := cfg.ReadWeight + cfg.WriteWeight
			if totalWeight <= 0 {
				totalWeight = 1
			}
			sampleEvery := uint64(cfg.LatencySampleEvery)
			var batchNum uint64
			slotCursor := idx * 17

			for {
				if winCtx.Err() != nil {
					return
				}
				nThis := pipe
				if cfg.Requests > 0 {
					if remaining == 0 {
						return
					}
					nThis = int(min(uint64(pipe), remaining))
					remaining -= uint64(nThis)
				}

				cli.ResetWriteBuf()
				for p := 0; p < nThis; p++ {
					switch cfg.Workload {
					case WorkloadGet, WorkloadSet, WorkloadMixed:
						id := cfg.keyID(plan.target, sel.Next())
						k := keyspace.FormatKey(keyBuf[:0], cfg.KeyPrefix, id)
						if cfg.Workload == WorkloadGet || (cfg.Workload == WorkloadMixed && opRng.Intn(totalWeight) < cfg.ReadWeight) {
							batchOps[p] = 0
							cli.AppendGet(k)
						} else {
							batchOps[p] = 1
							cli.AppendSet(k, valPool.Get(id))
						}
						if recordMetrics {
							out.slots[keyspace.Slot(k)]++
							if len(out.keySample) < 4 {
								out.keySample = append(out.keySample, string(k))
							}
						}
					case WorkloadMGet, WorkloadMSet:
						uniq := mkTable.FillBatch(mkIDs, slotCursor, batchNum+uint64(p))
						slotCursor++
						for j, id := range mkIDs {
							mkKeyBufs[j] = keyspace.FormatKey(mkKeyBufs[j][:0], cfg.KeyPrefix, id)
							mkKeys[j] = mkKeyBufs[j]
							if recordMetrics {
								slot := keyspace.Slot(mkKeys[j])
								out.slots[slot]++
								shard := cfg.ShardMap.SlotToShard[slot]
								if lastSeen[shard] != out.batches+1 {
									out.uniqueShardsSum++
									lastSeen[shard] = out.batches + 1
								}
								if len(out.keySample) < 4 {
									out.keySample = append(out.keySample, string(mkKeys[j]))
								}
							}
						}
						if recordMetrics {
							out.uniqueSlotsSum += uint64(uniq)
							out.batches++
						}
						if cfg.Workload == WorkloadMGet {
							batchOps[p] = 0
							cli.AppendMGet(mkKeys)
						} else {
							batchOps[p] = 1
							cli.AppendMSet(mkKeys, valPool.Get(batchNum))
						}
					}
				}

				batchNum++
				measureLat := recordMetrics && ((batchNum-1)%sampleEvery == 0)
				var t0 time.Time
				if measureLat {
					t0 = time.Now()
				}
				if err := cli.Flush(); err != nil {
					out.errors += uint64(nThis)
					out.errorTypes[string(resp.KindOf(err))] += uint64(nThis)
					return
				}
				cli.SetReadDeadline()
				for p := 0; p < nThis; p++ {
					var rerr error
					switch {
					case batchOps[p] == 1:
						rerr = cli.ReadExpectOK()
					case isMultikey:
						var misses uint64
						misses, rerr = cli.ReadArrayBulk(cfg.MultikeyBatch, cfg.AllowNilGet)
						out.readMisses += misses
					default:
						var size int
						size, rerr = cli.ReadExpectBulk(cfg.AllowNilGet)
						if size == -1 {
							out.readMisses++
						}
					}
					if rerr != nil {
						out.errors++
						kind := resp.KindOf(rerr)
						out.errorTypes[string(kind)]++
						if kind == resp.ErrKindServer {
							recordServerError(rerr)
						}
						// Connection-level IO/timeout/protocol error: stream may be desynced; abort this conn.
						if kind == resp.ErrKindIO || kind == resp.ErrKindTimeout || kind == resp.ErrKindProtocol {
							return
						}
						continue
					}
					out.totalOps++
					if batchOps[p] == 0 {
						out.readOps++
					} else {
						out.writeOps++
					}
					if isMultikey {
						out.keysProcessed += uint64(cfg.MultikeyBatch)
					} else {
						out.keysProcessed++
					}
				}
				if measureLat {
					out.hist.Record(time.Since(t0))
				}
			}
		}(i)
	}
	wg.Wait()
	wallSec := time.Since(startWall).Seconds()
	if wallSec <= 0 {
		wallSec = 1e-9
	}

	raw := windowRaw{
		wallSec:    wallSec,
		errorTypes: map[string]uint64{},
	}
	mergedHist := stats.NewHistogram()
	var mergedSlots [keyspace.MaxSlotNum]uint64
	var keySample []string
	var uniqSum, groupSum, batchSum uint64
	raw.targets = make([]TargetResult, len(cfg.Targets))
	for i := range outs {
		o := &outs[i]
		t := &raw.targets[plans[i].target]
		t.Addr = cfg.Targets[plans[i].target]
		t.Connections++
		t.TotalOps += o.totalOps
		t.Errors += o.errors
		raw.totalOps += o.totalOps
		raw.readOps += o.readOps
		raw.readMisses += o.readMisses
		for code, count := range o.serverErrors {
			if raw.serverErrors == nil {
				raw.serverErrors = map[string]uint64{}
			}
			raw.serverErrors[code] += count
		}
		raw.writeOps += o.writeOps
		raw.keysProcessed += o.keysProcessed
		raw.errors += o.errors
		for k, v := range o.errorTypes {
			raw.errorTypes[k] += v
		}
		mergedHist.Merge(o.hist)
		for sl := 0; sl < keyspace.MaxSlotNum; sl++ {
			mergedSlots[sl] += o.slots[sl]
		}
		for _, ks := range o.keySample {
			if len(keySample) < 16 {
				keySample = append(keySample, ks)
			}
		}
		groupSum += o.uniqueShardsSum
		uniqSum += o.uniqueSlotsSum
		batchSum += o.batches
	}
	for i := range raw.targets {
		raw.targets[i].RPS = round3(float64(raw.targets[i].TotalOps) / wallSec)
	}
	raw.rps = float64(raw.totalOps) / wallSec
	raw.keysPerSec = float64(raw.keysProcessed) / wallSec
	if batchSum > 0 {
		raw.avgUniqueShards = float64(groupSum) / float64(batchSum)
		raw.avgUniqueSlots = float64(uniqSum) / float64(batchSum)
	}
	return raw, mergedHist, mergedSlots, keySample
}

// SoakProxy 按入口保存管理端上报的资源数据。本机进程信息另列，避免混用远端 PID。
type SoakProxy struct {
	cluster.ProxyResources
	PID     int                   `json:"pid"`
	Process *sysinfo.ProcessStats `json:"process,omitempty"`
}

// SoakIntervalPoint captures one periodic snapshot during a soak run (§7).
type SoakIntervalPoint struct {
	Proxies         map[string]SoakProxy          `json:"proxies,omitempty"`
	ReadMisses      uint64                        `json:"read_misses"`
	ServerErrors    map[string]uint64             `json:"server_errors,omitempty"`
	Targets         []TargetResult                `json:"per_target"`
	Deltas          map[string]cluster.ProxyDelta `json:"proxy_deltas,omitempty"`
	Index           int                           `json:"index"`
	Timestamp       string                        `json:"timestamp"`
	ElapsedSec      float64                       `json:"elapsed_sec"`
	RPS             float64                       `json:"rps"`
	Errors          uint64                        `json:"errors"`
	Latency         stats.LatencySummary          `json:"latency"`
	GeneratorCPU    sysinfo.CPUUsage              `json:"generator_cpu"`
	ProxyProc       *sysinfo.ProcessStats         `json:"proxy_proc,omitempty"`
	ProxyGoroutines int                           `json:"proxy_goroutines,omitempty"`
	ProxySessions   int                           `json:"proxy_sessions,omitempty"`
	MasterInfos     []MasterInfoSnapshot          `json:"master_infos,omitempty"`
}

func (pt *SoakIntervalPoint) recordProxies(s *cluster.Snapshot, first string) {
	pt.Proxies = make(map[string]SoakProxy, len(s.Proxies))
	for addr, view := range s.Proxies {
		p := SoakProxy{PID: view.Model.PID, ProxyResources: view.Stats.ProxyResources}
		if view.LocalProcess {
			p.Process = sysinfo.ReadProcessStats(p.PID)
		}
		pt.Proxies[addr] = p
		// 保留原有的第一个入口统计，不把多个进程的资源误加到一起。
		if addr == first {
			pt.ProxyProc = p.Process
			pt.ProxySessions = int(p.Sessions.Alive)
			if p.Runtime != nil {
				pt.ProxyGoroutines = p.Runtime.Goroutines
			}
		}
	}
}

// SoakResult summarizes a long-running soak test (§7).
type SoakResult struct {
	Config             Config               `json:"config"`
	Aborted            string               `json:"aborted,omitempty"`
	DurationSec        float64              `json:"duration_sec"`
	IntervalSec        float64              `json:"interval_sec"`
	TotalOps           uint64               `json:"total_ops"`
	TotalErrors        uint64               `json:"total_errors"`
	ErrorRate          float64              `json:"error_rate"`
	RPSStability       stats.Dispersion     `json:"rps_stability"`
	Latency            stats.LatencySummary `json:"latency"`
	ProxyRSSStartKB    int64                `json:"proxy_rss_start_kb,omitempty"`
	ProxyRSSEndKB      int64                `json:"proxy_rss_end_kb,omitempty"`
	ProxyRSSGrowthKB   int64                `json:"proxy_rss_growth_kb,omitempty"`
	ProxyFDStart       int                  `json:"proxy_fd_start,omitempty"`
	ProxyFDEnd         int                  `json:"proxy_fd_end,omitempty"`
	ProxyFDDelta       int                  `json:"proxy_fd_delta,omitempty"`
	ProxyGoroutineDiff int                  `json:"proxy_goroutine_delta,omitempty"`
	Intervals          []SoakIntervalPoint  `json:"intervals"`
}

// RunSoak executes consecutive interval windows totaling totalDur and tracks
// throughput stability, error rate, and target memory/connection/FD growth.
func RunSoak(
	ctx context.Context,
	cfg Config,
	totalDur, interval time.Duration,
) (*SoakResult, error) {
	cfg = cfg.WithDefaults()
	cfg.Requests, cfg.WarmupSec = 0, 0
	plans, err := cfg.planConnections()
	if err != nil {
		return nil, err
	}
	if totalDur <= 0 {
		totalDur = 30 * time.Minute
	}
	if interval <= 0 || interval > totalDur {
		interval = 30 * time.Second
		if interval > totalDur {
			interval = totalDur
		}
	}
	valPool := keyspace.NewValuePool(cfg.ValueSize, cfg.ValueMode)
	var mkTable *keyspace.CrossSlotTable
	if cfg.Workload == WorkloadMGet || cfg.Workload == WorkloadMSet {
		mkTable = keyspace.BuildCrossSlotTable(cfg.KeyPrefix, cfg.Keyspace)
		if err := mkTable.Arrange(cfg.ShardMap, cfg.MultikeyBatch); err != nil {
			return nil, err
		}
	}

	cfg.DurationSec = totalDur.Seconds()
	res := &SoakResult{
		Config:      cfg,
		IntervalSec: interval.Seconds(),
		Intervals:   []SoakIntervalPoint{},
	}
	mergedHist := stats.NewHistogram()
	var rpsSeries []float64
	started := time.Now()
	deadline := started.Add(totalDur)
	idx := 0
	var previous *cluster.Snapshot
	var previousMasters []MasterInfoSnapshot

	for time.Now().Before(deadline) && ctx.Err() == nil {
		idx++
		rem := time.Until(deadline)
		stepDur := interval
		if rem < stepDur {
			stepDur = rem
		}
		if stepDur < 100*time.Millisecond {
			break
		}
		stepCfg := cfg
		stepCfg.DurationSec = stepDur.Seconds()

		var before *cluster.Snapshot
		if cfg.Observe != nil {
			before, err = cfg.Observe(cfg.Targets)
			if err == nil && previous != nil {
				_, err = before.Delta(previous)
			}
			if err != nil {
				res.Aborted = err.Error()
				break
			}
		}
		cpuBefore := sysinfo.TakeCPUSnapshot()
		raw, hist, _, _ := runOneWindow(ctx, stepCfg, plans, valPool, mkTable, int64(idx)*7919, true)
		cpuAfter := sysinfo.TakeCPUSnapshot()
		cpuUsage := sysinfo.ComputeCPUUsage(cpuBefore, cpuAfter, cfg.EffectiveCores)

		res.TotalOps += raw.totalOps
		res.TotalErrors += raw.errors
		mergedHist.Merge(hist)
		rpsSeries = append(rpsSeries, round3(raw.rps))

		pt := SoakIntervalPoint{
			ReadMisses:   raw.readMisses,
			ServerErrors: raw.serverErrors,
			Targets:      raw.targets,
			Index:        idx,
			Timestamp:    time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
			ElapsedSec:   round3(time.Since(started).Seconds()),
			RPS:          round3(raw.rps),
			Errors:       raw.errors,
			Latency:      hist.Summary(),
			GeneratorCPU: cpuUsage,
		}
		for i, m := range cfg.Masters {
			info := ProbeMasterInfo(m, cfg.BackendOptions())
			pt.MasterInfos = append(pt.MasterInfos, info)
			if cfg.Observe != nil {
				if err := checkMasterIdentity(info, previousMasters, i); err != nil {
					res.Aborted = err.Error()
				}
			}
		}
		previousMasters = pt.MasterInfos
		if cfg.Observe != nil {
			after, err := cfg.Observe(cfg.Targets)
			if err == nil {
				pt.Deltas, err = after.Delta(before)
				pt.recordProxies(after, cfg.Targets[0])
				previous = after
			}
			if err != nil {
				res.Aborted = err.Error()
			}
		}
		res.Intervals = append(res.Intervals, pt)
		if res.Aborted != "" {
			break
		}
	}

	if ctx.Err() != nil {
		res.Aborted = ctx.Err().Error()
	}
	res.DurationSec = round3(time.Since(started).Seconds())
	if res.TotalOps+res.TotalErrors > 0 {
		res.ErrorRate = math.Round(float64(res.TotalErrors)/float64(res.TotalOps+res.TotalErrors)*1e6) / 1e6
	}
	res.RPSStability = stats.ComputeDispersion(rpsSeries, cfg.MaxCV)
	res.Latency = mergedHist.Summary()
	if len(res.Intervals) > 0 {
		first := res.Intervals[0]
		last := res.Intervals[len(res.Intervals)-1]
		if first.ProxyProc != nil && last.ProxyProc != nil {
			res.ProxyRSSStartKB = first.ProxyProc.RSSKB
			res.ProxyRSSEndKB = last.ProxyProc.RSSKB
			res.ProxyRSSGrowthKB = last.ProxyProc.RSSKB - first.ProxyProc.RSSKB
			res.ProxyFDStart = first.ProxyProc.FDs
			res.ProxyFDEnd = last.ProxyProc.FDs
			res.ProxyFDDelta = last.ProxyProc.FDs - first.ProxyProc.FDs
		}
		res.ProxyGoroutineDiff = last.ProxyGoroutines - first.ProxyGoroutines
	}
	return res, nil
}
