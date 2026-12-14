package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

type restoreTarget struct {
	run       string
	dbs       int
	evictions int64
}

func matchLibraries(c *redis.Client, want []string) bool {
	v, e := c.Do("FUNCTION", "LIST", "WITHCODE")
	libs, ok := v.([]any)
	if e != nil || !ok || len(libs) != len(want) {
		return false
	}
	var got []string
	for _, v := range libs {
		f, ok := engineReplyFields(v)
		code, valid := f["library_code"].(string)
		if !ok || !valid {
			return false
		}
		got = append(got, fmt.Sprintf("%x", sha256.Sum256([]byte(code))))
	}
	slices.Sort(got)
	return slices.Equal(got, want)
}

func inspectRestoreTarget(c *redis.Client, info map[string]string, empty bool) (restoreTarget, string) {
	var t restoreTarget
	if !persistenceIdle(info) || info["connected_slaves"] != "0" || info["cluster_enabled"] != "0" || info["valkey_version"] != embeddedValkeyVersion {
		return t, "target_not_idle"
	}
	t.run = info["run_id"]
	t.evictions = persistenceNumber(info, "evicted_keys")
	diff := time.Now().UnixMilli() - persistenceNumber(info, "server_time_usec")/1000
	if diff < -2000 || diff > 2000 || t.evictions < 0 {
		return t, "clock"
	}
	v, e := c.Do("CONFIG", "GET", "databases", "codis-enabled", "maxmemory-policy", "forkless-policy")
	fields, ok := engineReplyFields(v)
	dbs, _ := fields["databases"].(string)
	t.dbs, _ = strconv.Atoi(dbs)
	if e != nil || !ok || t.dbs < 1 || t.dbs > 1024 || fields["codis-enabled"] != "yes" || fields["maxmemory-policy"] != "noeviction" || fields["forkless-policy"] != "require-fork" {
		return t, "target_config"
	}
	if pending, e := c.AsyncMigrationStatus(); e != nil || pending != nil {
		return t, "migration"
	}
	if empty && !matchLibraries(c, nil) {
		return t, "libraries"
	}
	for db := range t.dbs {
		if c.Select(db) != nil {
			return t, "database"
		}
		if empty {
			if count, err := c.Do("DBSIZE"); err != nil || count != int64(0) {
				return t, "not_empty"
			}
		}
		if reply, err := c.Do("SLOTSCHECK"); err != nil || reply != "OK" {
			return t, "index"
		}
	}
	return t, ""
}

// 所有文件和节点通过后才能写第一条。预检不占用拓扑写锁，执行时阻止并发接入 Proxy 和重新分配。
func (s *Topom) restoreArchive(ctx stdcontext.Context, a *backup.Archive, j *backup.RestoreJob, progress func() bool) string {
	if j.Operation == "restore" {
		if !s.topoWriteMu.TryLock() {
			return "topology_busy"
		}
		defer s.topoWriteMu.Unlock()
	}
	current := func() bool {
		snap, e := s.readTopoSnapshot()
		if e != nil || len(snap.proxy) > 0 || snap.sentinel != nil && len(snap.sentinel.Servers) > 0 || ctx.Err() != nil {
			return false
		}
		t, e := s.backupTopology()
		return e == nil && a.Matches(t)
	}
	if !current() {
		return "isolation"
	}
	gen := sha256.New()
	var libraries []string
	targets := make([]restoreTarget, len(a.Target.Groups))
	seen := map[string]bool{}
	for i, g := range a.Target.Groups {
		c, info, status := s.openEngineNode(ctx, engineNode{Group: g.ID, Address: g.Primary, Role: "primary"})
		if c == nil {
			return status
		}
		target, problem := inspectRestoreTarget(c, info, true)
		c.Close()
		if problem != "" {
			return problem
		}
		if seen[target.run] {
			return "isolation"
		}
		seen[target.run] = true
		targets[i] = target
		fmt.Fprintf(gen, "%d/%s/%d/%d\n", g.ID, target.run, target.dbs, target.evictions)
		var hashes []string
		if err := a.Walk(ctx, i, target.dbs, func(item backup.Entry) string {
			if item.Library != "" {
				hashes = append(hashes, fmt.Sprintf("%x", sha256.Sum256([]byte(item.Library))))
			} else {
				j.Keys++
			}
			return ""
		}); err != "" {
			return err
		}
		slices.Sort(hashes)
		if i == 0 {
			libraries = hashes
			j.Libraries = len(libraries)
		} else if !slices.Equal(libraries, hashes) {
			return "library_drift"
		}
		j.Checked++
		if !progress() {
			return "storage"
		}
	}
	generation := fmt.Sprintf("%x", gen.Sum(nil))
	if !current() {
		return "isolation"
	}
	if j.Operation == "preflight" {
		j.Generation = generation
		return ""
	}
	if j.Generation != generation {
		return "generation"
	}
	for i, g := range a.Target.Groups {
		if !current() {
			return "isolation"
		}
		if !s.config.Options.InRestoreWindow(time.Now()) {
			return "window"
		}
		if err := s.restoreGroup(ctx, a, j, i, targets[i], libraries); err != "" {
			return err
		}
		p := s.runPersistence(ctx, "bgsave", g, current)
		if p.Status != "ok" || !s.confirmFreshSnapshot(ctx, g, &p) {
			return "save"
		}
		j.Completed++
		if !progress() {
			return "storage"
		}
	}
	// 后面分组写入期间，前面分组仍可能重启。只在全批身份和计数回读一致后报告完成。
	for i, g := range a.Target.Groups {
		c, info, status := s.openEngineNode(ctx, engineNode{Group: g.ID, Address: g.Primary, Role: "primary"})
		if c == nil {
			return status
		}
		target, issue := inspectRestoreTarget(c, info, false)
		valid := issue == "" && targets[i] == target && matchLibraries(c, libraries)
		if valid {
			issue = verifyRestoreGroup(ctx, c, a, j, i, target.dbs)
		}
		c.Close()
		if !valid {
			return "generation"
		}
		if issue != "" {
			return issue
		}
		if !progress() {
			return "storage"
		}
	}
	if !current() {
		return "isolation"
	}
	return ""
}

func (s *Topom) restoreGroup(ctx stdcontext.Context, a *backup.Archive, j *backup.RestoreJob, i int, t restoreTarget, libraries []string) string {
	g := a.Target.Groups[i]
	c, info, status := s.openEngineNode(ctx, engineNode{Group: g.ID, Address: g.Primary, Role: "primary"})
	if c == nil {
		return status
	}
	defer c.Close()
	actual, problem := inspectRestoreTarget(c, info, true)
	if problem != "" {
		return problem
	}
	if actual != t {
		return "generation"
	}
	failure := a.Walk(ctx, i, t.dbs, func(item backup.Entry) string {
		if item.Library != "" {
			if _, err := c.Do("FUNCTION", "LOAD", item.Library); err != nil {
				return "library_load"
			}
			return ""
		}
		if item.ExpireAt > 0 && item.ExpireAt <= time.Now().UnixMilli() {
			j.Expired++
			return ""
		}
		if c.Select(item.Object.GetDBIndex()) != nil {
			return "database"
		}
		if v, e := c.Do("RESTORE", item.Object.GetKey(), item.ExpireAt, item.Dump, "ABSTTL"); e != nil || v != "OK" {
			return "write"
		}
		j.Restored++
		return ""
	})
	if failure != "" {
		return failure
	}
	if !matchLibraries(c, libraries) {
		return "library_drift"
	}
	return ""
}

func verifyRestoreGroup(ctx stdcontext.Context, c *redis.Client, a *backup.Archive, j *backup.RestoreJob, i, dbs int) string {
	counts := make([]int64, dbs)
	issue := a.Walk(ctx, i, dbs, func(item backup.Entry) string {
		if item.Library != "" {
			return ""
		}
		db, key := item.Object.GetDBIndex(), item.Object.GetKey()
		if c.Select(db) != nil {
			return "database"
		}
		value, e := c.Do("DUMP", key)
		if e != nil {
			return "verify"
		}
		at, e := c.Do("PEXPIRETIME", key)
		now := time.Now().UnixMilli()
		if e != nil {
			return "verify"
		}
		if at == int64(-2) && (item.ExpireAt > 0 && item.ExpireAt <= now+2000 || migration.MatchRestoredValue(item.Object, item.Dump, "", now)) {
			return ""
		}
		want := item.ExpireAt
		if want == 0 {
			want = -1
		}
		raw, ok := value.(string)
		if !ok || at != want || !migration.MatchRestoredValue(item.Object, item.Dump, raw, now) {
			return "verify"
		}
		counts[db]++
		j.Verified++
		return ""
	})
	if issue != "" {
		return issue
	}
	for db, n := range counts {
		if c.Select(db) != nil {
			return "database"
		}
		v, e := c.Do("DBSIZE")
		if e != nil || v != n {
			return "count"
		}
	}
	return ""
}
