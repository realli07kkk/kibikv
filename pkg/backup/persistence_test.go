package backup

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

func TestPersistenceWindowAndGuard(t *testing.T) {
	c, h := settingsFixture(t)
	topo, _ := h.Topology()
	m := managerFixture(t, c, h)
	if _, e := m.StartPersistence("snapshot", 0, topo.digest(), "SNAPSHOT"); e == nil {
		t.Fatal("not enabled")
	}
	c.BackupScheduledSnapshot = true
	c.BackupInterval = timesize.Duration(time.Hour)
	if c.Validate() == nil {
		t.Fatal("implicit snapshot permission")
	}
	c.BackupSnapshotEnabled = true
	c.BackupMaintenanceParallel = 1
	c.BackupMaintenanceTimeout = timesize.Duration(10 * time.Second)
	for _, w := range []string{"24:00-05:00", "12:30-12:30", "x", "1:00-3:59"} {
		c.BackupMaintenanceWindow = w
		if c.Validate() == nil {
			t.Fatal(w)
		}
	}
	c.BackupMaintenanceWindow = "23:30-04:00"
	for clock, want := range map[string]bool{"23:29": false, "23:30": true, "00:00": true, "03:59": true, "04:00": false} {
		v, _ := time.ParseInLocation("15:04", clock, maintenanceZone)
		if c.inWindow(v) != want {
			t.Fatal(clock)
		}
	}
}

func TestPersistenceScheduledAndStaleExport(t *testing.T) {
	c, h := settingsFixture(t)
	c.BackupSnapshotEnabled = true
	c.BackupScheduledSnapshot = true
	c.BackupMaintenanceParallel = 2
	c.BackupMaintenanceTimeout = timesize.Duration(10 * time.Second)
	c.BackupInterval = timesize.Duration(time.Hour)
	now := time.Now().Unix()
	backupGroupFile(t, c.BackupSourceDirectory, 1, backupRDB(t, 1, now))
	backupGroupFile(t, c.BackupSourceDirectory, 2, backupRDB(t, 2, now-300))
	var count atomic.Int32
	start := make(chan bool)
	h.Persist = func(ctx context.Context, op string, g Group, current func() bool) Persistence {
		if !current() || op != "snapshot" {
			t.Error("unexpected operation")
		}
		if count.Add(1) == 2 {
			close(start)
		}
		select {
		case <-start:
		case <-ctx.Done():
			t.Error("no parallelism")
		}
		return Persistence{Status: "ok", Accepted: true, PreviousSave: now - 1, LastSave: now, Start: now}
	}
	m := managerFixture(t, c, h)
	m.Tick(now)
	s := waitBackup(t, m, "")
	if s.State != "partial" || s.Completed != 2 || s.Collected != 1 || s.Files[1].Error != "stale_export" || s.Files[1].SHA256 != "" {
		t.Fatal(s)
	}
	m.Tick(now + 1)
	if count.Load() != 2 || len(m.View(now).Sets) != 1 {
		t.Fatal("extra dispatch")
	}
	if _, e := m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	waitBackup(t, m, s.ID)
	if count.Load() != 2 {
		t.Fatal("verification must not trigger BGSAVE")
	}
}
func TestPersistenceCancelBeforeNextGroup(t *testing.T) {
	cfg, h := settingsFixture(t)
	cfg.BackupSnapshotEnabled = true
	cfg.BackupMaintenanceParallel = 1
	cfg.BackupMaintenanceTimeout = timesize.Duration(10 * time.Second)
	started := make(chan struct{})
	var count atomic.Int32
	h.Persist = func(ctx context.Context, op string, g Group, current func() bool) Persistence {
		if count.Add(1) == 1 {
			close(started)
		}
		<-ctx.Done()
		return Persistence{Status: "unknown", Accepted: true}
	}
	m := managerFixture(t, cfg, h)
	v := m.View(time.Now().Unix())
	pending, e := m.StartPersistence("snapshot", 0, v.Topology, "SNAPSHOT")
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	if _, e := m.Collect(false); e == nil {
		t.Fatal("concurrent operation")
	}
	s, _ := m.Detail(pending.ID)
	if _, e = m.Run("cancel", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	s = waitBackup(t, m, s.ID)
	if s.State != "canceled" || !s.Files[0].Persistence.Accepted || s.Files[1].Persistence != nil || count.Load() != 1 {
		t.Fatal(s)
	}
}
