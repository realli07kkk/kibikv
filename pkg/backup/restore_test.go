package backup

import (
	"context"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

func TestRestoreRequiresCurrentApprovalAndStops(t *testing.T) {
	c, h := settingsFixture(t)
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, time.Now().Unix()))
	}
	source := managerFixture(t, c, h)
	out, err := source.Collect(false)
	if err != nil {
		t.Fatal(err)
	}
	set := waitBackup(t, source, out.ID)
	if set.State != "done" {
		t.Fatal(set)
	}
	c.BackupRestoreEnabled = true
	if c.Validate() == nil {
		t.Fatal("missing permissions")
	}
	c.BackupRestoreSourceDirectory, c.BackupDirectory = c.BackupDirectory, t.TempDir()
	c.BackupRestoreSourceProduct = "demo"
	c.BackupSnapshotEnabled = true
	c.BackupMaintenanceTimeout = timesize.Duration(time.Minute)
	c.BackupMaintenanceParallel = 1
	topology := h.Topology
	h.Topology = func() (Topology, error) {
		t, e := topology()
		t.Groups[0].Primary, t.Groups[1].Primary = "b:1", "b:2"
		return t, e
	}
	started := make(chan struct{})
	h.Restore = func(ctx context.Context, a *Archive, j *RestoreJob, notify func() bool) string {
		for i := range a.Target.Groups {
			if err := a.Walk(ctx, i, 16, func(e Entry) string {
				if e.Object == nil || len(e.Dump) < 11 {
					return "invalid"
				}
				return ""
			}); err != "" {
				return err
			}
		}
		j.Generation = "checked"
		if j.Operation == "restore" {
			close(started)
			<-ctx.Done()
		}
		return ""
	}
	if _, err := Open(c, "demo", h); err == nil {
		t.Fatal("same product")
	}
	m, e := Open(c, "target", h)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	topo := m.View(time.Now().Unix()).Topology
	wait := func() *RestoreJob {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if v := m.View(time.Now().Unix()); v.Active == "" && v.Restore != nil {
				return v.Restore
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timeout")
		return nil
	}
	check := func() *RestoreJob {
		if _, e := m.StartRestore("preflight", set.ID, topo, ""); e != nil {
			t.Fatal(e)
		}
		p := wait()
		if p.State != "done" {
			t.Fatal(p)
		}
		return p
	}
	p := check()
	m.mu.Lock()
	m.restore.Updated -= 601
	m.mu.Unlock()
	if _, e := m.StartRestore("restore", p.ID, topo, "target"); e == nil {
		t.Fatal("expired preflight")
	}
	p = check()
	job, e := m.StartRestore("restore", p.ID, topo, "target")
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("restore never started")
	}
	if _, e := m.Collect(false); e == nil {
		t.Fatal("concurrent archive")
	}
	if _, e := m.StartRestore("stop_restore", p.ID, "", ""); e == nil {
		t.Fatal("wrong id")
	}
	if _, e := m.StartRestore("stop_restore", job.ID, "", ""); e != nil {
		t.Fatal(e)
	}
	if j := wait(); j.State != "review" || j.Error != "interrupted" {
		t.Fatal(j)
	}
	check()
	m.mu.Lock()
	err = m.loadRestore()
	m.mu.Unlock()
	if err != nil || wait().State != "review" {
		t.Fatal(err)
	}
}
