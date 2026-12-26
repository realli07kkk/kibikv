package topom

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestIsolatedRestoreValkey(t *testing.T) { testIsolatedRestore(t, false) }

func TestCoordinatedRestoreValkey(t *testing.T) { testIsolatedRestore(t, true) }

func testIsolatedRestore(t *testing.T, coordinated bool) {
	testArchiveExchange(t, coordinated, nil)
}

type archiveReference struct {
	ID, Ordinary string
	Expires      int64
}

// 版本联调在真实归档完成后交换来源。默认回归仍在同一进程完成采集、预检、恢复和业务读回。
func testArchiveExchange(t *testing.T, coordinated bool, exchange func(string, archiveReference) (string, archiveReference, bool)) {
	bin := migrationServerBinary(t)
	archive := t.TempDir()
	source := func() *migrationRedis {
		return startMigrationRedis(t, bin, "--codis-enabled", "yes", "--codis-rdb-export-enabled", "yes", "--codis-rdb-export-auth", "archive-test")
	}
	target := func() *migrationRedis { return startMigrationRedis(t, bin, "--codis-enabled", "yes") }
	a, b, c, d := source(), source(), target(), target()
	product := func(name string, x, y *migrationRedis) *Topom {
		cfg := NewDefaultConfig()
		cfg.ProductName, cfg.ProductAuth, cfg.AdminAddr = name, "", "127.0.0.1:0"
		cfg.BackupEnabled, cfg.BackupSnapshotEnabled = true, true
		if name == "origin" {
			cfg.BackupDirectory = archive
			cfg.BackupCoordinatedEnabled = coordinated
			cfg.BackupCoordinatedPause.Set(1500 * time.Millisecond)
			cfg.RDBAnalysisRemoteFetchEnabled = true
			cfg.RDBAnalysisRemoteFetchAuth = "archive-test"
		} else {
			cfg.BackupDirectory = t.TempDir()
			cfg.BackupRestoreEnabled = true
			cfg.BackupRestoreRequireCoordinated = coordinated
			cfg.BackupRestoreSourceProduct = "origin"
			cfg.BackupRestoreSourceDirectory = archive
			if strings.Contains(cfg.String(), archive) {
				t.Fatal("archive path leaked")
			}
		}
		s := openTopomWithConfig(t, cfg)
		t.Cleanup(func() { s.Close() })
		contextCreateGroup(t, s, statsTestGroup(1, x.addr))
		contextCreateGroup(t, s, statsTestGroup(2, y.addr))
		slots := make([]*models.SlotMapping, MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		slots[int(proxy.Hash([]byte("nested"))%MaxSlotNum)].GroupId = 2
		if e := s.store.UpdateSlotMappings(slots); e != nil {
			t.Fatal(e)
		}
		s.dirtyCacheAll()
		return s
	}
	origin := product("origin", a, b)
	at := time.Now().Add(time.Hour).UnixMilli()
	a.do("SET", "{a}binary\x00", "data\xff", "PXAT", at)
	a.do("XADD", "{a}events", "*", "field", "value")
	a.do("XGROUP", "CREATE", "{a}events", "workers", "0")
	a.do("SADD", "{a}set", "aa", "bb")
	a.do("HSET", "{a}hash", "field", "value")
	a.do("HPEXPIREAT", "{a}hash", at, "FIELDS", 1, "field")
	if e := a.c.Select(2); e != nil {
		t.Fatal(e)
	}
	a.do("LPUSH", "{a}list", "first", "second")
	b.do("PHSET", "nested", "/a", "FIELDS", 1, "x", "y")
	lib := "#!lua name=restored\nredis.register_function('ping_test',function(keys,args) return 9 end)"
	for _, r := range []*migrationRedis{a, b} {
		r.do("FUNCTION", "LOAD", lib)
	}
	manager := origin.backups.Load()
	out, e := manager.StartPersistence("snapshot", 0, manager.View(time.Now().Unix()).Topology, "SNAPSHOT")
	if e != nil {
		t.Fatal(e)
	}
	waitMigrationCheck(t, func() bool { return manager.View(time.Now().Unix()).Active == "" })
	ordinary := out.ID
	if coordinated {
		v := manager.View(time.Now().Unix())
		if !v.CoordinatedEnabled || v.PauseMS != 1500 {
			t.Fatal(v)
		}
		api := newApiClient(origin)
		path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
		body := map[string]string{"action": "coordinated", "confirm": "PAUSE-WRITES", "topology_digest": v.Topology}
		if e := rpc.ApiPutJson(path, body, &out); e != nil {
			t.Fatal(e)
		}
		var left int64
		waitMigrationCheck(t, func() bool {
			i, _ := a.c.Info()
			j, _ := b.c.Info()
			left = persistenceNumber(i, "paused_timeout_milliseconds")
			return i["paused_actions"] == "write" && j["paused_actions"] == "write" || manager.View(time.Now().Unix()).Active == ""
		})
		if left <= 0 {
			s, _ := manager.Detail(out.ID)
			data, _ := json.Marshal(s.Files)
			t.Fatalf("pause not observed %s %s", s.Error, data)
		}
		started := time.Now()
		a.do("SET", "{a}after", "excluded")
		if time.Since(started).Milliseconds()+100 < left {
			t.Fatal("write passed active pause")
		}
		waitMigrationCheck(t, func() bool { return manager.View(time.Now().Unix()).Active == "" })
	}
	set, e := manager.Detail(out.ID)
	if coordinated && (e != nil || set.SnapshotWindow == nil || set.State != "done") {
		if e != nil {
			t.Fatal(e)
		}
		data, _ := json.Marshal(set.Files)
		t.Fatalf("missing coordination %s %s", set.Error, data)
	}
	if e != nil || set.State != "done" || set.Files[0].OffSlot+set.Files[1].OffSlot != 0 {
		t.Fatal(e, set)
	}
	originView := manager.View(time.Now().Unix())
	if d := originView.Readiness; d == nil || d.Point == nil || d.Point.ID != out.ID || d.Point.Coordinated != coordinated || d.Point.Remote || d.Point.Readback != 0 || d.Fresh != 2 {
		t.Fatalf("incorrect source readiness %+v", d)
	}
	if exchange != nil {
		dir, ref, read := exchange(archive, archiveReference{out.ID, ordinary, at})
		if !read {
			return
		}
		archive, out.ID, ordinary, at = dir, ref.ID, ref.Ordinary, ref.Expires
	}
	fresh := product("recovery", c, d)
	api := newApiClient(fresh)
	path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
	var view backup.View
	if e := rpc.ApiGetJson(path, &view); e != nil || !view.RestoreEnabled || view.TargetProduct != "recovery" || view.RestoreProduct != "origin" {
		t.Fatal(e, view)
	}
	req := func(action, id, confirm string, want bool) *backup.RestoreJob {
		t.Helper()
		body := map[string]string{"action": action, "id": id, "confirm": confirm, "topology_digest": view.Topology}
		var job backup.RestoreJob
		err := rpc.ApiPutJson(path, body, &job)
		if !want {
			if err == nil {
				t.Fatal("unexpected acceptance", action)
			}
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		waitMigrationCheck(t, func() bool { return fresh.backups.Load().View(time.Now().Unix()).Active == "" })
		v := fresh.backups.Load().View(time.Now().Unix())
		if v.Restore == nil || v.Restore.ID != job.ID {
			t.Fatal(v.Restore)
		}
		buf, _ := json.Marshal(v)
		for _, bad := range []string{archive, "register_function", "{a}binary", "archive-test"} {
			if strings.Contains(string(buf), bad) {
				t.Fatal("leak")
			}
		}
		return v.Restore
	}
	if coordinated {
		if !view.RequireCoordinated {
			t.Fatal(view)
		}
		if j := req("preflight", ordinary, "", true); j.Error != "coordination" {
			t.Fatal("ordinary backup accepted", j)
		}
	}
	req("restore", out.ID, "recovery", false)
	req("preflight", "../../dump.rdb", "", false)
	check := func() *backup.RestoreJob { return req("preflight", out.ID, "", true) }
	d.do("SET", "taken", "unrelated")
	if j := check(); j.Error != "not_empty" || c.do("DBSIZE") != int64(0) {
		t.Fatal(j)
	}
	d.do("DEL", "taken")
	p := check()
	if p.State != "done" || p.Checked != 2 || p.Keys != 6 || p.Libraries != 1 || c.do("DBSIZE") != int64(0) {
		t.Fatal(p)
	}
	req("restore", p.ID, "origin", false)
	// 预检后破坏第二个文件，要在写入第一个组前拒绝。
	file := filepath.Join(archive, fmt.Sprintf("%x", sha256.Sum256([]byte("origin"))), out.ID+"-group-2.rdb")
	raw, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	modified := append([]byte(nil), raw...)
	modified[16] ^= 1
	if err := os.WriteFile(file, modified, 0600); err != nil {
		t.Fatal(err)
	}
	if j := req("restore", p.ID, "recovery", true); j.Error != "checksum" || c.do("DBSIZE") != int64(0) {
		t.Fatal(j)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	req("restore", p.ID, "recovery", false)
	p = check()
	if p.State != "done" {
		t.Fatal(p)
	}
	result := req("restore", p.ID, "recovery", true)
	if result.Coordinated != coordinated || result.State != "done" || result.Completed != 2 || result.Restored != 6 || result.Verified != 6 {
		t.Fatal(result)
	}
	// 被破坏的文件与实际成功恢复各记一次，拒绝的请求与只读预检均不能伪造演练成功。
	var verified backup.View
	if err := rpc.ApiGetJson(path, &verified); err != nil {
		t.Fatal(err)
	}
	if verified.Readiness == nil || len(verified.Readiness.Drills) != 2 {
		t.Fatalf("unexpected history: %+v", verified.Readiness)
	}
	drills := verified.Readiness.Drills
	if drills[0].ID != result.ID || drills[0].State != "done" || drills[0].Verified != 6 || drills[0].Completed != 2 || drills[0].Coordinated != coordinated || drills[1].State != "failed" {
		t.Fatal(drills)
	}
	f := fresh.history.frame(time.Now())
	f.backupMetrics(fresh)
	if age, ok := f.Values[clusterResource]["restore_age_seconds"]; !ok || age < 0 || f.Values[clusterResource]["restore_last_success"] != 1 {
		t.Fatal(f.Values)
	}
	if c.get("{a}binary\x00") != "data\xff" || c.do("PEXPIRETIME", "{a}binary\x00") != at || c.do("FCALL", "ping_test", 0) != int64(9) || d.do("DBSIZE") != int64(1) {
		t.Fatal("data mismatch")
	}
	if e := c.c.Select(2); e != nil || c.do("LLEN", "{a}list") != int64(2) {
		t.Fatal("wrong DB", e)
	}
	if coordinated && (c.do("EXISTS", "{a}after") != int64(0) || a.get("{a}after") != "excluded") {
		t.Fatal("pause boundary mismatch")
	}
	if j := check(); j.Error != "libraries" && j.Error != "not_empty" {
		t.Fatal(j)
	}
}
