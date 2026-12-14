package topom

import (
	stdcontext "context"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
)

func TestCoordinatedWindowAndCancellation(t *testing.T) {
	for _, mode := range []string{"expired", "canceled", "duplicate"} {
		ctx, cancel := stdcontext.WithCancel(t.Context())
		g := &snapshotGate{pause: 25 * time.Millisecond, ready: make(chan string)}
		for i := range g.proceed {
			g.proceed[i] = make(chan struct{})
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if mode == "canceled" {
				cancel()
				return
			}
			if mode == "duplicate" {
				g.ready <- "node"
				g.ready <- "node"
				return
			}
			g.arrive(ctx, snapshotPrepared, "node")
		}()
		n := 1
		if mode == "duplicate" {
			n = 2
		}
		if w := g.coordinate(ctx, n, func() bool { return true }); w != nil {
			t.Fatal(mode, w)
		}
		cancel()
		<-done
	}
}

func TestCoordinatedFailureValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	b := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--rename-command", "BGSAVE", "")
	s := newEngineTestTopom(t, a.addr, b.addr)
	s.config.BackupCoordinatedEnabled = true
	s.config.BackupCoordinatedPause.Set(time.Second)
	top, err := s.backupTopology()
	if err != nil {
		t.Fatal(err)
	}
	run := func() []backup.Persistence {
		t.Helper()
		ctx, cancel := stdcontext.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		results, window, status := s.coordinatedSnapshot(ctx, top, time.Second, func() bool { return true })
		if window != nil || status != "coordination" || len(results) != 2 {
			t.Fatal(results, window, status)
		}
		return results
	}
	// 禁止覆盖别的维护任务，即便一个主节点已准备好也不能先向它发送暂停。
	b.do("CLIENT", "PAUSE", 2400, "WRITE")
	run()
	mi, _ := a.c.Info()
	other, _ := b.c.Info()
	if mi["paused_actions"] != "none" || other["paused_actions"] != "write" || persistenceNumber(mi, "rdb_saves") != 0 {
		t.Fatal("another pause replaced")
	}
	waitMigrationCheck(t, func() bool { v, _ := b.c.Info(); return v["paused_actions"] == "none" })
	if rows := run(); rows[1].Status != "rejected" {
		t.Fatal(rows)
	}
	waitMigrationCheck(t, func() bool {
		x, _ := a.c.Info()
		y, _ := b.c.Info()
		return x["paused_actions"] == "none" && y["paused_actions"] == "none"
	})
	a.do("SET", "after", "ok")
	if e := s.CreateGroup(3); e != nil {
		t.Fatal("leaked topology lock", e)
	}
}
