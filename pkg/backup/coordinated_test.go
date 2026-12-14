package backup

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

func TestCoordinatedEvidence(t *testing.T) {
	cfg, h := settingsFixture(t)
	topo, _ := h.Topology()
	cfg.BackupCoordinatedEnabled = true
	if cfg.Validate() == nil {
		t.Fatal("snapshot permission required")
	}
	cfg.BackupSnapshotEnabled = true
	cfg.BackupMaintenanceParallel = 1
	cfg.BackupMaintenanceTimeout = timesize.Duration(15 * time.Second)
	cfg.BackupCoordinatedMaxGroups = 2
	for _, d := range []time.Duration{time.Millisecond, 32 * time.Second, 15 * time.Second, time.Second + 1} {
		cfg.BackupCoordinatedPause = timesize.Duration(d)
		if cfg.Validate() == nil {
			t.Fatal(d)
		}
	}
	cfg.BackupCoordinatedPause = timesize.Duration(2 * time.Second)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, cfg.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	h.Persist = func(context.Context, string, Group, func() bool) Persistence {
		t.Error("individual save")
		return Persistence{}
	}
	h.ConfirmFresh = func(context.Context, Group, *Persistence) bool { return true }
	h.Coordinate = func(_ context.Context, top Topology, pause time.Duration, current func() bool) ([]Persistence, *SnapshotWindow, string) {
		if !current() || top.digest() != topo.digest() {
			t.Error("stale topology")
		}
		var values []Persistence
		for _, g := range top.Groups {
			values = append(values, Persistence{Generation: g.Primary, Status: "ok", Accepted: true, Start: now, PreviousSave: now - 1, LastSave: now,
				Before: 1, After: 2, PauseRemainingMS: 1500, PausedOffset: "0"})
		}
		return values, &SnapshotWindow{StartMS: time.Now().UnixMilli(), PauseMS: pause.Milliseconds(), ElapsedMS: 10}, ""
	}
	m := managerFixture(t, cfg, h)
	for _, bad := range []string{"", "COORDINATED", "SNAPSHOT"} {
		if _, e := m.StartPersistence("coordinated", 0, topo.digest(), bad); e == nil {
			t.Fatal("missing pause consent")
		}
	}
	if e := m.validatePersistence("coordinated", 0, topo.digest(), true, topo); e == nil {
		t.Fatal("automatic pause")
	}
	if _, e := m.StartPersistence("coordinated", 1, topo.digest(), "PAUSE-WRITES"); e == nil {
		t.Fatal("partial group")
	}
	v, e := m.StartPersistence("coordinated", 0, topo.digest(), "PAUSE-WRITES")
	if e != nil {
		t.Fatal(e)
	}
	s := waitBackup(t, m, v.ID)
	if s.State != "done" || !s.validCoordination() {
		t.Fatalf("%+v", s)
	}
	body, e := s.manifest()
	if e != nil || !bytes.Contains(body, []byte("snapshot_window")) {
		t.Fatal(e)
	}
	if _, e := m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	again := waitBackup(t, m, v.ID)
	same, _ := again.manifest()
	if again.State != "done" || !again.validCoordination() || !bytes.Equal(body, same) {
		t.Fatal("proof changed")
	}
	for i, change := range []func(*Set){
		func(x *Set) { x.SnapshotWindow = nil },
		func(x *Set) { x.SnapshotWindow.ElapsedMS = x.SnapshotWindow.PauseMS },
		func(x *Set) { x.SnapshotWindow.Topology = "different" },
		func(x *Set) { x.Files[0].Persistence = nil },
		func(x *Set) { x.Files[0].Persistence.PauseRemainingMS = 0 },
		func(x *Set) { x.Files[0].Persistence.Generation = x.Files[1].Persistence.Generation },
		func(x *Set) { x.Files[1].Persistence.After++ },
		func(x *Set) { x.Files[1].Snapshot-- },
		func(x *Set) { x.Files[1].OffSlot++ },
		func(x *Set) { x.Changed = true },
	} {
		bad := s.clone()
		change(bad)
		if bad.validCoordination() {
			t.Fatal("invalid evidence", i)
		}
	}
}
