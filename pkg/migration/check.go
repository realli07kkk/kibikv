package migration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/realli07kkk/kibikv/pkg/rdbdiff"
	"github.com/realli07kkk/kibikv/pkg/shake/client"
	"github.com/realli07kkk/kibikv/pkg/shake/client/proto"
	"github.com/realli07kkk/kibikv/pkg/shake/commands"
	"github.com/realli07kkk/kibikv/pkg/shake/config"
	"github.com/realli07kkk/kibikv/pkg/shake/filter"
	"github.com/realli07kkk/kibikv/pkg/shake/utils"
)

const maxCheckDump = 8 << 20

type CheckOptions struct {
	KeysPerSecond  int    `json:"keys_per_second"`
	TTLToleranceMS *int64 `json:"ttl_tolerance_ms,omitempty"`
}

func (o CheckOptions) Validate() error {
	if o.KeysPerSecond < 0 || o.KeysPerSecond > 20000 || o.TTLToleranceMS != nil && (*o.TTLToleranceMS < 0 || *o.TTLToleranceMS > 60000) {
		return fmt.Errorf("invalid verification rate or TTL tolerance")
	}
	return nil
}

type CheckInput struct {
	Spec    Spec         `json:"spec"`
	Options CheckOptions `json:"options"`
}
type CheckSide struct {
	Nodes          int      `json:"nodes"`
	Valkey         bool     `json:"valkey"`
	Scanned        int64    `json:"scanned"`
	Keys           int64    `json:"keys"`
	Misplaced      int64    `json:"misplaced"`
	Volatile       int64    `json:"volatile"`
	Estimated      int64    `json:"estimated_ttl"`
	Unknown        int64    `json:"unknown"`
	Required       []string `json:"required,omitempty"`
	Missing        []string `json:"missing,omitempty"`
	CommandUnknown bool     `json:"command_unknown,omitempty"`
}
type KeyDifference struct {
	DB         int      `json:"db"`
	Key        string   `json:"key"`
	Base64     bool     `json:"base64,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
	SourceType string   `json:"source_type,omitempty"`
	TargetType string   `json:"target_type,omitempty"`
	Issues     []string `json:"issues"`
}
type CheckResult struct {
	// 由 Dashboard 在启动校验时确认任务当时已经终止，避免二者结束于同一秒时误判。
	AfterFinish   bool            `json:"after_finish,omitempty"`
	State         string          `json:"state"`
	Phase         string          `json:"phase"`
	Started       int64           `json:"started"`
	Updated       int64           `json:"updated"`
	Error         string          `json:"error,omitempty"`
	Source        CheckSide       `json:"source"`
	Target        CheckSide       `json:"target"`
	Missing       int64           `json:"missing"`
	Extra         int64           `json:"extra"`
	Types         int64           `json:"types"`
	Content       int64           `json:"content"`
	TTL           int64           `json:"ttl"`
	Ambiguous     int64           `json:"ambiguous"`
	Equal         int64           `json:"equal"`
	Different     int64           `json:"different"`
	Uncertain     int64           `json:"uncertain"`
	Examples      []KeyDifference `json:"examples,omitempty"`
	Warnings      []string        `json:"warnings,omitempty"`
	KeysPerSecond int             `json:"keys_per_second"`
	Tolerance     int64           `json:"ttl_tolerance_ms"`
}

func (v *CheckResult) report(key rdbdiff.Entry, a, b string, issues []string) {
	if len(v.Examples) >= 100 {
		return
	}
	diff := KeyDifference{DB: key.DB, Key: key.Key, Truncated: key.Long, SourceType: a, TargetType: b, Issues: issues}
	if !utf8.ValidString(diff.Key) {
		diff.Base64 = true
		diff.Key = base64.StdEncoding.EncodeToString([]byte(diff.Key))
	}
	v.Examples = append(v.Examples, diff)
}

func (v *CheckResult) compare(a, b rdbdiff.Entry, duplicate bool, now int64) {
	key := a
	if a.Group == 0 {
		key = b
	}
	ta, da, oka := strings.Cut(a.Metadata, "\x00")
	tb, db, okb := strings.Cut(b.Metadata, "\x00")
	var issues []string
	uncertain := false
	switch {
	case duplicate:
		issues = append(issues, "duplicate")
		v.Ambiguous++
		uncertain = true
	case a.Number > 0 && a.Number <= now || b.Number > 0 && b.Number <= now:
		issues = append(issues, "expired")
		uncertain = true
	case a.Group == 0:
		issues = append(issues, "extra")
		v.Extra++
	case b.Group == 0:
		issues = append(issues, "missing")
		v.Missing++
	default:
		fieldTTLDiff := false
		switch {
		case !oka || !okb:
			issues = append(issues, "unsupported")
			uncertain = true
		case ta != tb:
			issues = append(issues, "type")
			v.Types++
		case da != db && ta == "hash":
			if same, ttl := compareHashDigest(da, db, v.Tolerance); !same {
				issues = append(issues, "content")
				v.Content++
			} else {
				fieldTTLDiff = !ttl
			}
		case da != db && ta == "stream":
			issues = append(issues, "stream")
			uncertain = true
		case da != db:
			issues = append(issues, "content")
			v.Content++
		}
		if fieldTTLDiff || (a.Number == 0) != (b.Number == 0) || max(a.Number, b.Number)-min(a.Number, b.Number) > v.Tolerance {
			issues = append(issues, "ttl")
			v.TTL++
		}
	}
	if len(issues) == 0 {
		v.Equal++
		return
	}
	if uncertain {
		v.Uncertain++
	} else {
		v.Different++
	}
	v.report(key, ta, tb, issues)
}

// 只请求 COMMAND INFO，不执行清单内的写命令。元数据可见也不能证明账号具备执行权限。
func commandSupport(ctx context.Context, s *Spec, ep Endpoint, n nodes, source bool, side *CheckSide) error {
	names := []string{"INFO", "PING"}
	if ep.Kind == EndpointCluster {
		names = append(names, "CLUSTER")
	}
	if source {
		if s.Mode == ModeScan {
			names = append(names, "SCAN", "DUMP", "PTTL")
		} else {
			names = append(names, "PSYNC", "REPLCONF")
		}
		if s.Mode == ModeSync && !s.Advanced.EmptyDBBeforeSync {
			names = append(names, "EXISTS")
		}
	} else {
		names = append(names, "RESTORE")
		if s.Advanced.EmptyDBBeforeSync {
			names = append(names, "FLUSHALL")
		} else if s.Mode == ModeSync {
			names = append(names, "SCAN")
		}
	}
	side.Required = names
	for _, addr := range n.addresses {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c := connect(ctx, ep, addr)
		if e := c.SetDeadline(time.Now().Add(8 * time.Second)); e != nil {
			c.Close()
			return e
		}
		c.SendStringsNoFlush(append([]string{"COMMAND", "INFO"}, names...))
		c.Flush()
		reply, e := c.Receive()
		c.Close()
		rows, ok := reply.([]any)
		if e != nil || !ok || len(rows) != len(names) {
			side.CommandUnknown = true
			continue
		}
		for i, row := range rows {
			if row == nil {
				if !slices.Contains(side.Missing, names[i]) {
					side.Missing = append(side.Missing, names[i])
				}
			} else if vals, ok := row.([]any); !ok || len(vals) == 0 {
				side.CommandUnknown = true
			}
		}
	}
	return nil
}

func (v *CheckResult) collect(ctx context.Context, s *Spec, ep Endpoint, n nodes, targetValkey bool, side *CheckSide, index *rdbdiff.Index, progress func()) error {
	for i, addr := range n.addresses {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c := connect(ctx, ep, addr)
		err := v.scanShard(ctx, s, c, n, ep, i, targetValkey, side, index, progress)
		c.Close()
		if err != nil {
			return err
		}
	}
	return index.Seal()
}

func (v *CheckResult) scanShard(ctx context.Context, s *Spec, c *client.Redis, n nodes, ep Endpoint, shard int, targetValkey bool, side *CheckSide, index *rdbdiff.Index, progress func()) error {
	if e := c.SetDeadline(time.Now().Add(10 * time.Second)); e != nil {
		return e
	}
	id := infoValue(c.DoWithStringReply("INFO", "server"), "run_id")
	if id == "" || id != n.identities[shard] || !confirmPrimary(c) {
		return fmt.Errorf("identity")
	}
	dbs := utils.ParseDBs(c.DoWithStringReply("INFO", "keyspace"))
	if len(dbs) == 0 {
		dbs = []int{0}
	}
	var assigned [16384]bool
	if ep.Kind == EndpointCluster {
		for _, slot := range n.slots[shard] {
			assigned[slot] = true
		}
	}
	next := time.Now()
	estimated := false
	for _, db := range dbs {
		if !s.includesDB(db) {
			continue
		}
		if ep.Kind != EndpointCluster {
			c.Do("SELECT", db)
		} else if db != 0 {
			return fmt.Errorf("cluster_db")
		}
		var cursor uint64
		for {
			if e := ctx.Err(); e != nil {
				return e
			}
			if e := c.SetDeadline(time.Now().Add(10 * time.Second)); e != nil {
				return e
			}
			var keys []string
			cursor, keys = c.Scan(cursor, 256)
			for _, key := range keys {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				side.Scanned++
				if !filter.KeyAllowed(key) {
					continue
				}
				if d := time.Until(next); d > 0 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(d):
					}
				}
				next = next.Add(time.Second / time.Duration(v.KeysPerSecond))
				if time.Until(next) < -time.Second/10 {
					next = time.Now()
				}
				if e := c.SetDeadline(time.Now().Add(10 * time.Second)); e != nil {
					return e
				}
				c.SendNoFlush("DUMP", key)
				before := time.Now().UnixMilli()
				if estimated {
					c.Send("PTTL", key)
				} else {
					c.Send("PEXPIRETIME", key)
				}
				raw, large, err := c.ReceiveBoundedBulk(maxCheckDump)
				deadline, e := c.Receive()
				if e != nil && !estimated && strings.Contains(strings.ToLower(e.Error()), "unknown command") {
					estimated = true
					before = time.Now().UnixMilli()
					c.Send("PTTL", key)
					deadline, e = c.Receive()
				}
				ttl, ok := deadline.(int64)
				if e != nil || !ok || ttl < -2 || err != nil && err != proto.Nil {
					return fmt.Errorf("read")
				}
				if ttl == -2 || err == proto.Nil {
					side.Volatile++
					v.report(rdbdiff.Entry{DB: db, Key: shortCheckKey(key), Long: len(key) > 1024}, "", "", []string{"expired"})
					continue
				}
				if estimated && ttl >= 0 {
					ttl += before + (time.Now().UnixMilli()-before)/2
					side.Estimated++
				}
				if ttl == 0 {
					side.Volatile++
					v.report(rdbdiff.Entry{DB: db, Key: shortCheckKey(key), Long: len(key) > 1024}, "", "", []string{"expired"})
					continue
				}
				side.Keys++
				metadata := ""
				if !large {
					if typ, digest, ok := dumpDigest(raw, targetValkey); ok {
						metadata = typ + "\x00" + digest
					}
				}
				if metadata == "" {
					side.Unknown++
				}
				if ep.Kind == EndpointStatic && len(ep.Shards[shard].Slots) > 0 && !ownsSlot(ep.Shards[shard].Slots, CodisSlot(key)) ||
					ep.Kind == EndpointCluster && !assigned[commands.CalcSlots([]string{key})[0]] {
					side.Misplaced++
					v.report(rdbdiff.Entry{DB: db, Key: shortCheckKey(key), Long: len(key) > 1024}, "", "", []string{v.Phase + "_slot"})
				}
				if e := index.Add(db, key, metadata, max(0, ttl)); e != nil {
					return e
				}
				progress()
			}
			progress()
			if cursor == 0 {
				break
			}
		}
	}
	return nil
}
func shortCheckKey(k string) string {
	if len(k) > 1024 {
		return k[:1021] + "…"
	}
	return k
}

func (v *CheckResult) warnings(s *Spec) {
	if s.Source.TLS && s.Source.Trust == nil || s.Target.TLS && s.Target.Trust == nil {
		v.Warnings = append(v.Warnings, "tls")
	}
	if s.Source.PreferReplica {
		v.Warnings = append(v.Warnings, "replica")
	}
	if s.Advanced.EmptyDBBeforeSync {
		v.Warnings = append(v.Warnings, "flush")
	}
	if s.Advanced.RestoreBehavior == RestoreSkip {
		v.Warnings = append(v.Warnings, "skip")
	}
	if len(s.Filter.AllowCommand)+len(s.Filter.BlockCommand) > 0 {
		v.Warnings = append(v.Warnings, "commands")
	}
	if s.Source.Kind == EndpointStatic {
		for _, shard := range s.Source.Shards {
			if len(shard.Slots) == 0 {
				v.Warnings = append(v.Warnings, "source_slots")
				break
			}
		}
	}
}

// Inspect 只在独立检查进程中执行。preflight 复用迁移拓扑与实例检查，不进入读写管线。
func Inspect(ctx context.Context, mode string, in CheckInput, emit func(CheckResult) error) error {
	s := &in.Spec
	if s.Validate() != nil || in.Options.Validate() != nil || mode != "verify" && mode != "preflight" {
		return fmt.Errorf("invalid inspection")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.ParentPID > 0 {
		go watchParent(ctx, cancel, s.ParentPID)
	}
	config.Opt = s.ShakeOptions()
	now := time.Now().Unix()
	v := CheckResult{State: "running", Phase: "preflight", Started: now, Updated: now, Tolerance: 1000, KeysPerSecond: in.Options.KeysPerSecond}
	if v.KeysPerSecond == 0 {
		v.KeysPerSecond = 500
	}
	if in.Options.TTLToleranceMS != nil {
		v.Tolerance = *in.Options.TTLToleranceMS
	}
	v.warnings(s)
	if mode == "verify" {
		s.Source.PreferReplica = false
	}
	finish := func(state, reason string) error {
		v.State = state
		v.Error = reason
		v.Updated = time.Now().Unix()
		return emit(v)
	}
	src, dst, e := preflight(ctx, s, mode == "verify")
	if e != nil {
		return finish("failed", "preflight")
	}
	v.Source.Nodes, v.Target.Nodes = len(src.addresses), len(dst.addresses)
	v.Source.Valkey, v.Target.Valkey = src.valkey, dst.valkey
	if src.valkey != dst.valkey {
		v.Warnings = append(v.Warnings, "mixed")
	}
	if mode == "preflight" {
		if commandSupport(ctx, s, s.Source, src, true, &v.Source) != nil || commandSupport(ctx, s, s.Target, dst, false, &v.Target) != nil {
			return finish("failed", "commands")
		}
		if len(v.Source.Missing)+len(v.Target.Missing) > 0 {
			return finish("failed", "commands")
		}
		if v.Source.CommandUnknown || v.Target.CommandUnknown {
			return finish("review", "commands")
		}
		return finish("passed", "")
	}
	progress := func() {
		if t := time.Now().Unix(); t > v.Updated {
			v.Updated = t
			if emit(v) != nil {
				cancel()
			}
		}
	}
	budget := &rdbdiff.Budget{Limit: 4 << 30}
	sides := make([][]rdbdiff.Source, 2)
	for i, item := range []struct {
		ep    Endpoint
		plan  nodes
		side  *CheckSide
		phase string
	}{{s.Source, src, &v.Source, "source"}, {s.Target, dst, &v.Target, "target"}} {
		v.Phase = item.phase
		index, e := rdbdiff.New(".", budget)
		if e != nil {
			return finish("failed", "index")
		}
		defer index.Close()
		if e = v.collect(ctx, s, item.ep, item.plan, dst.valkey, item.side, index, progress); e != nil {
			if e == rdbdiff.ErrLimit || e == rdbdiff.ErrIndex {
				return finish("failed", "index")
			}
			return finish("failed", "read")
		}
		sides[i] = []rdbdiff.Source{{Index: index, Group: 1}}
	}
	v.Phase = "compare"
	at := time.Now().UnixMilli()
	if e = rdbdiff.Walk(ctx, sides[0], sides[1], func(a, b rdbdiff.Entry, dup bool) { v.compare(a, b, dup, at) }); e != nil {
		return finish("failed", "index")
	}
	v.Phase = "finish"
	endSrc, endDst, e := preflight(ctx, s, true)
	if e != nil || !reflect.DeepEqual(src, endSrc) || !reflect.DeepEqual(dst, endDst) {
		return finish("review", "topology")
	}
	if v.Different > 0 || v.Types+v.Content+v.TTL > 0 || v.Source.Misplaced+v.Target.Misplaced > 0 {
		return finish("different", "")
	}
	if v.Uncertain > 0 || v.Source.Volatile+v.Target.Volatile+v.Source.Unknown+v.Target.Unknown > 0 || v.Source.Keys != v.Equal || v.Target.Keys != v.Equal {
		return finish("review", "incomplete")
	}
	if v.Equal == 0 {
		v.Warnings = append(v.Warnings, "empty")
	}
	return finish("equal", "")
}

// RunInspection 通过标准输入接收配置。校验没有 spec 文件路径，也不会运行迁移或写操作。
func RunInspection(ctx context.Context, mode string) error {
	var in CheckInput
	if e := json.NewDecoder(os.Stdin).Decode(&in); e != nil {
		return fmt.Errorf("invalid check request")
	}
	out := json.NewEncoder(os.Stdout)
	return Inspect(ctx, mode, in, func(v CheckResult) error { return out.Encode(v) })
}
