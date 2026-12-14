package topom

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestActivePersistenceValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	args := []string{"--codis-enabled", "yes", "--codis-rdb-export-enabled", "yes", "--codis-rdb-export-auth", "snapshot-test"}
	a := startMigrationRedis(t, bin, append(args, "--appendonly", "yes")...)
	b := startMigrationRedis(t, bin, args...)
	cfg := NewDefaultConfig()
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.ProductName = "persist_test"
	cfg.ProductAuth = ""
	cfg.BackupEnabled = true
	cfg.BackupSnapshotEnabled = true
	cfg.BackupRewriteEnabled = true
	cfg.BackupMaintenanceParallel = 2
	cfg.BackupDirectory = t.TempDir()
	cfg.RDBAnalysisRemoteFetchEnabled = true
	cfg.RDBAnalysisRemoteFetchAuth = "snapshot-test"
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, a.addr))
	contextCreateGroup(t, s, statsTestGroup(2, b.addr))
	a.do("SET", "k", "v")
	b.do("SET", "x", "v")
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
	var v backup.View
	if e := rpc.ApiGetJson(path, &v); e != nil || !v.SnapshotEnabled || !v.RewriteEnabled || len(v.Targets) != 2 {
		t.Fatal(v, e)
	}
	call := func(action, confirm string, gid int) *backup.Set {
		t.Helper()
		var out backup.Summary
		if e := rpc.ApiPutJson(path, map[string]any{"action": action, "confirm": confirm, "topology_digest": v.Topology, "group": gid}, &out); e != nil {
			t.Fatal(e)
		}
		waitMigrationCheck(t, func() bool { return s.backups.Load().View(time.Now().Unix()).Active == "" })
		item, e := s.backups.Load().Detail(out.ID)
		if e != nil {
			t.Fatal(e)
		}
		return item
	}
	for _, q := range []map[string]any{
		{"action": "snapshot"}, {"action": "snapshot", "confirm": "SNAPSHOT", "topology_digest": "stale"},
		{"action": "rewrite", "confirm": "REWRITE", "topology_digest": v.Topology},
		{"action": "bgsave", "confirm": "BGSAVE", "topology_digest": v.Topology, "group": 99},
	} {
		if rpc.ApiPutJson(path, q, nil) == nil {
			t.Fatal(q)
		}
	}
	fresh := call("snapshot", "SNAPSHOT", 0)
	if fresh.State != "done" || fresh.Collected != 2 || fresh.Completed != 2 || !fresh.Fresh {
		t.Fatalf("snapshot %s %+v %+v", fresh.State, fresh.Files[0], fresh.Files[0].Persistence)
	}
	for _, f := range fresh.Files {
		p := f.Persistence
		if p == nil || !p.Accepted || p.After != p.Before+1 || p.LastSave <= p.PreviousSave || f.Snapshot < p.Start || f.Keys != 1 {
			t.Fatal(f, p)
		}
	}
	rew := call("rewrite", "REWRITE", 1)
	if rew.State != "done" || !rew.Files[0].Persistence.Accepted || rew.Files[1].Persistence != nil || rew.Collected != 0 {
		t.Fatal(rew, rew.Files[0].Persistence)
	}
	if item := call("rewrite", "REWRITE", 2); item.State != "failed" || item.Files[1].Persistence.Status != "aof_disabled" {
		t.Fatal(item)
	}
	only := call("bgsave", "BGSAVE", 2)
	if only.State != "done" || only.Collected != 0 || only.Completed != 1 || only.Files[0].Persistence != nil {
		t.Fatal(only)
	}
	if s.confirmFreshSnapshot(t.Context(), fresh.Topology.Groups[1], fresh.Files[1].Persistence) {
		t.Fatal("later save must invalidate older generation")
	}
	if _, e := s.backups.Load().Run("verify", only.ID, only.Revision); e == nil {
		t.Fatal("unexpected archive")
	}
}
