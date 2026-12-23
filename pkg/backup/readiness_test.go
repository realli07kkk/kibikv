package backup

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestReadinessDistinguishesFilesSetAndVerification(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	for gid := 1; gid <= 2; gid++ {
		backupGroupFile(t, c.BackupSourceDirectory, gid, backupRDB(t, gid, now-10*int64(gid)))
	}
	m := managerFixture(t, c, h)
	if d := m.View(now).Readiness; d.Point != nil || d.Fresh != 0 || !d.TopologyStable {
		t.Fatal(d)
	}
	s := collectBackup(t, m)
	d := m.View(now).Readiness
	if d.Fresh != 2 || d.Point == nil || d.Point.Readback != 0 || s.Verified == 0 || d.Point.Age != 20 || d.Point.Skew != 10 || d.Point.Coordinated || d.Point.Remote {
		t.Fatal(d, d.Point)
	}
	if _, e := m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	s = waitBackup(t, m, s.ID)
	if q := m.View(s.Verified).Readiness.Point; q == nil || q.Readback != s.Verified || q.Readback == 0 {
		t.Fatal(q)
	}
	if d = m.View(now + 86401).Readiness; d.Fresh != 0 || d.Point == nil || d.Point.Age != 86421 {
		t.Fatal(d, d.Point)
	}
	if d = m.View(now - 120).Readiness; d.Fresh != 0 || d.Point != nil {
		t.Fatal("future snapshot presented as current")
	}
	// 逐组最新文件齐全，但没有一套完整集。
	a, b := s.clone(), s.clone()
	b.ID = uuid.NewString()
	a.Files[0].Error = "corrupt"
	b.Files[1].Error = "corrupt"
	a.recalc()
	b.recalc()
	m.sets = map[string]*Set{a.ID: a, b.ID: b}
	if d = m.View(now).Readiness; d.Fresh != 2 || d.Point != nil {
		t.Fatal("mixed two incomplete sets")
	}
	m.sets = map[string]*Set{s.ID: s}
	s.Topology.Slots[0] = 2
	if d = m.View(now).Readiness; d.Point != nil {
		t.Fatal("drifted topology")
	}
	s.Topology.Slots[0] = 1
	s.Coordinated = true
	if d = m.View(now).Readiness; d.Point != nil {
		t.Fatal("missing coordination evidence")
	}
}

func TestRestoreHistoryIsolationAndDurability(t *testing.T) {
	cfg, h := settingsFixture(t)
	m := managerFixture(t, cfg, h)
	m.cfg.BackupRestoreSourceProduct = "source"
	m.cfg.BackupRestoreEnabled = true
	now := time.Now().Unix()
	j := RestoreJob{ID: uuid.NewString(), SetID: uuid.NewString(), Created: now - 11, Operation: "restore", State: "done", Groups: 2, Completed: 2, Verified: 23}
	// 旧格式能加载，但来源未知，不挪作本产品的成功记录。
	b, _ := json.Marshal(j)
	if e := m.saveFile(restoreRecord, b); e != nil {
		t.Fatal(e)
	}
	if err := m.loadRestore(); err != nil || m.restore.ID != j.ID || len(m.history) != 0 {
		t.Fatal(err)
	}
	for i := range maxRestoreHistory + 2 {
		j.ID = uuid.NewString()
		if i == maxRestoreHistory+1 {
			j.State = "failed"
			j.Completed = 1
		}
		if !m.publishRestore(j) {
			t.Fatal("restore write")
		}
	}
	if !m.publishRestore(j) || len(m.history) != maxRestoreHistory || m.history[0].ID != j.ID || m.history[1].ID == j.ID {
		t.Fatal("duplicate or unbounded history")
	}
	j.Operation, j.State, j.ID = "preflight", "done", uuid.NewString()
	if !m.publishRestore(j) {
		t.Fatal("preflight")
	}
	if err := m.loadRestore(); err != nil || m.restore.State != "review" {
		t.Fatal(err)
	}
	d := m.View(now + 10).Readiness
	if age, ok := d.LastDrillAge(); !ok || age <= 0 || d.Drills[0].State != "failed" || d.Drills[1].Duration < 11 || len(d.Drills) != maxRestoreHistory {
		t.Fatal(d)
	}
	d.Drills[0].State = "done"
	if m.history[0].State != "failed" {
		t.Fatal("mutated history")
	}
	b, err := m.root.ReadFile(restoreRecord)
	var old RestoreJob
	if err != nil || json.Unmarshal(b, &old) != nil || old.ID != j.ID {
		t.Fatal("old reader compatibility")
	}
	m.cfg.BackupRestoreSourceProduct = "other"
	if err := m.loadRestore(); err != nil || len(m.history) != 0 || m.restore != nil {
		t.Fatal("reused another source")
	}
	j.Operation, j.State = "restore", "running"
	if !m.publishRestore(j) || m.loadRestore() != nil || len(m.history) != 1 || m.history[0].State != "review" {
		t.Fatal("interrupted state")
	}
	if _, ok := m.View(now + 10).Readiness.LastDrillAge(); ok {
		t.Fatal("interrupted restore counted as done")
	}
	m.broken = true
	j.State, j.Completed = "done", 2
	if m.publishRestore(j) || m.history[0].State != "review" || m.restore.State != "review" {
		t.Fatal("storage failure credited as success")
	}
}
