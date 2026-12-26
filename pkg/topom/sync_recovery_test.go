package topom

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

// 仅在指定复制状态首次写入时失败，可模拟落盘前失败或写入后的回执丢失。
type syncFaultStore struct {
	*modelstest.Client
	state     string
	committed bool
}

func (c *syncFaultStore) Update(path string, data []byte) error {
	if c.state != "" && path == models.GroupPath(config.ProductName, 1) {
		var g models.Group
		if err := json.Unmarshal(data, &g); err != nil {
			return err
		}
		if g.Servers[0].Action.State == c.state {
			c.state = ""
			if c.committed {
				if err := c.Client.Update(path, data); err != nil {
					return err
				}
			}
			return stdcontext.DeadlineExceeded
		}
	}
	return c.Client.Update(path, data)
}

func newSyncServer(t *testing.T, calls *atomic.Int32) *fakeServer {
	t.Helper()
	server := newFakeServerWithHandler(t, func(args []string) *redis.Resp {
		switch strings.ToUpper(args[0]) {
		case "SLAVEOF":
			calls.Add(1)
		case "INFO":
			return redis.NewBulkBytes([]byte("# Replication\r\nrole:master\r\n"))
		}
		return nil
	})
	t.Cleanup(func() { server.Close() })
	return server
}

func TestSyncRecoveryRetriesMetadataOnly(t *testing.T) {
	for _, tc := range []struct {
		name, fault, terminal string
		committed             bool
		wantCalls             int32
	}{
		{"before-completion", "synced", "synced", false, 1},
		{"after-completion", "synced", "synced", true, 1},
		{"after-prepare", models.ActionSyncing, "synced_failed", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			node := newSyncServer(t, &calls)
			c := &syncFaultStore{Client: newDiskClient(t), committed: tc.committed}
			s := openTopomOn(t, c)
			contextCreateGroup(t, s, statsTestGroup(1, node.Addr))
			assert.MustNoError(t, s.SyncCreateAction(node.Addr))
			c.state = tc.fault
			if err := s.ProcessSyncAction(); !errors.Is(err, stdcontext.DeadlineExceeded) {
				t.Fatalf("未上报复制状态写失败 %v", err)
			}
			assert.MustNoError(t, s.ProcessSyncAction())
			assert.MustNoError(t, s.ProcessSyncAction())
			g, err := s.store.LoadGroup(1, true)
			assert.MustNoError(t, err)
			if g.Servers[0].Action.State != tc.terminal || calls.Load() != tc.wantCalls {
				t.Fatalf("结果未收敛或重复发送复制命令 state=%s calls=%d", g.Servers[0].Action.State, calls.Load())
			}
		})
	}
}

func TestSyncRecoveryKeepsActionAcrossSiblingEnqueue(t *testing.T) {
	var calls atomic.Int32
	node := newSyncServer(t, &calls)
	s := openTopom(t)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, node.Addr, "replica:6379"))
	assert.MustNoError(t, s.SyncCreateAction(node.Addr))
	var generation syncGeneration
	addr, err := s.prepareSyncAction(&generation)
	assert.MustNoError(t, err)
	exec, err := s.syncExecutor(addr, &generation)
	assert.MustNoError(t, err)
	// 与真机顺序相同，主库从 pending 转入 syncing 后，副本入队。
	assert.MustNoError(t, s.SyncCreateAction("replica:6379"))
	assert.MustNoError(t, exec())
	assert.MustNoError(t, s.ResyncGroupAll())
	assert.MustNoError(t, s.completeSyncAction(addr, false, &generation))
	g := getGroup(t, s, 1)
	if calls.Load() != 1 || g.Servers[0].Action.State != "synced" || g.Servers[1].Action.State != models.ActionPending {
		t.Fatalf("同组排队干扰了原动作: %s, calls=%d", g.Encode(), calls.Load())
	}
}

func TestSyncRecoveryKeepsActionAcrossReadPolicyChange(t *testing.T) {
	for _, stage := range []string{"prepared", "before-exec", "retry-single", "retry-all"} {
		t.Run(stage, func(t *testing.T) {
			var calls atomic.Int32
			node := newSyncServer(t, &calls)
			c := &syncFaultStore{Client: newDiskClient(t)}
			s := openTopomOn(t, c)
			contextCreateGroup(t, s, statsTestGroup(1, node.Addr, "replica:6379"))
			contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: 76, GroupId: 1})
			assert.MustNoError(t, s.SyncCreateAction(node.Addr))

			switch stage {
			case "prepared", "before-exec":
				var gen syncGeneration
				addr, err := s.prepareSyncAction(&gen)
				assert.MustNoError(t, err)
				if stage == "prepared" {
					assert.MustNoError(t, s.EnableReplicaGroups(1, addr, true))
				}
				exec, err := s.syncExecutor(addr, &gen)
				assert.MustNoError(t, err)
				if stage == "before-exec" {
					assert.MustNoError(t, s.EnableReplicaGroupsAll(true))
				}
				assert.MustNoError(t, exec())
				assert.MustNoError(t, s.completeSyncAction(addr, false, &gen))
			case "retry-single", "retry-all":
				// 复制命令已经成功，故意让终态写入失败，再修改副本读策略。
				c.state = "synced"
				if err := s.ProcessSyncAction(); !errors.Is(err, stdcontext.DeadlineExceeded) {
					t.Fatalf("未注入终态写失败 %v", err)
				}
				if stage == "retry-single" {
					assert.MustNoError(t, s.EnableReplicaGroups(1, node.Addr, true))
				} else {
					assert.MustNoError(t, s.EnableReplicaGroupsAll(true))
				}
			}

			assert.MustNoError(t, s.ProcessSyncAction())
			assert.MustNoError(t, s.ProcessSyncAction())
			g, err := s.store.LoadGroup(1, true)
			assert.MustNoError(t, err)
			if calls.Load() != 1 || g.Servers[0].Action.State != "synced" || !g.Servers[0].ReplicaGroup ||
				!g.OutOfSync || s.syncWorker.pending != nil {
				t.Fatalf("同步未收敛、命令重放或读策略丢失 group=%s calls=%d", g.Encode(), calls.Load())
			}
		})
	}
}

func TestSyncRecoveryDoesNotCompleteReplacement(t *testing.T) {
	var calls atomic.Int32
	node := newSyncServer(t, &calls)
	c := &syncFaultStore{Client: newDiskClient(t)}
	s := openTopomOn(t, c)
	contextCreateGroup(t, s, statsTestGroup(1, node.Addr))
	assert.MustNoError(t, s.SyncCreateAction(node.Addr))
	c.state = "synced"
	if err := s.ProcessSyncAction(); !errors.Is(err, stdcontext.DeadlineExceeded) {
		t.Fatalf("未注入终态写失败 %v", err)
	}
	assert.MustNoError(t, s.SyncRemoveAction(node.Addr))
	assert.MustNoError(t, s.SyncCreateAction(node.Addr))
	addr, err := s.SyncActionPrepare()
	assert.MustNoError(t, err)
	if addr != node.Addr {
		t.Fatal("未准备替代动作")
	}
	assert.MustNoError(t, s.ProcessSyncAction())
	if got := getGroup(t, s, 1).Servers[0].Action.State; got != models.ActionSyncing || calls.Load() != 1 {
		t.Fatalf("旧结果覆盖了同地址新动作 state=%q calls=%d", got, calls.Load())
	}
}

func TestSyncRecoveryStartupFailureReleasesLock(t *testing.T) {
	c := &syncFaultStore{Client: newDiskClient(t)}
	store := models.NewStore(newForkClient(t, c.Client), config.ProductName)
	defer store.Close()
	group := statsTestGroup(1, "master:6379", "replica:6379")
	group.Servers[0].Action.State = models.ActionSyncing
	group.Servers[1].Action.State = models.ActionPending
	group.Servers[1].Action.Index = 42
	assert.MustNoError(t, store.UpdateGroup(group))
	s, err := New(c, config)
	assert.MustNoError(t, err)
	defer s.Close()
	c.state = "synced_failed"
	if err := s.Start(true); !errors.Is(err, ErrInitialization) || s.IsOnline() || s.topo.Load() != nil {
		t.Fatalf("未保存中断动作状态就上线 %v", err)
	}
	lock, err := store.AcquireLock(&models.Topom{})
	assert.MustNoError(t, err)
	assert.MustNoError(t, store.ReleaseLock(lock))
	assert.MustNoError(t, s.Start(true))
	g, err := store.LoadGroup(1, true)
	assert.MustNoError(t, err)
	if g.Servers[0].Action.State != "synced_failed" || g.Servers[1].Action.State != models.ActionPending || g.Servers[1].Action.Index != 42 {
		t.Fatalf("恢复后未保留原队列 %s", g.Encode())
	}
}

func TestSyncRecoveryOnCoreStart(t *testing.T) {
	var calls atomic.Int32
	node := newSyncServer(t, &calls)
	c := newDiskClient(t)
	s, err := New(c, config)
	assert.MustNoError(t, err)
	defer s.Close()
	group := statsTestGroup(1, node.Addr, "previous:6379")
	group.Servers[0].Action.State = models.ActionSyncing
	group.Servers[0].Action.PreviousMaster = "before:6379"
	group.Servers[1].Action.State = "synced"
	assert.MustNoError(t, s.store.UpdateGroup(group))
	assert.MustNoError(t, s.Start(true))
	g, err := s.store.LoadGroup(1, true)
	assert.MustNoError(t, err)
	if g.Servers[0].Action.State != "synced_failed" || g.Servers[0].Action.PreviousMaster != "before:6379" ||
		g.Servers[1].Action.State != "synced" || calls.Load() != 0 || s.topo.Load().group[1].Servers[0].Action.State != "synced_failed" {
		t.Fatalf("未妥善收尾接管前的操作 %s calls=%d", g.Encode(), calls.Load())
	}
}

func TestSyncRecoverySkipsBusyGroup(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, "busy:6379"))
	contextCreateGroup(t, s, statsTestGroup(2, "ready:6379"))
	assert.MustNoError(t, s.SyncCreateAction("busy:6379"))
	assert.MustNoError(t, s.SyncCreateAction("ready:6379"))
	s.groupOps[1].migrating.Add(1)
	addr, err := s.SyncActionPrepare()
	s.groupOps[1].migrating.Add(-1)
	if err != nil || addr != "ready:6379" || getGroup(t, s, 1).Servers[0].Action.State != models.ActionPending {
		t.Fatalf("队首组占用阻塞了可执行组 %q %v", addr, err)
	}
	if addr, err := s.SyncActionPrepare(); err != nil || addr != "busy:6379" {
		t.Fatalf("释放后未按原顺序继续 %q %v", addr, err)
	}
}

// 先让条件建锁成功，再延迟返回。停止开始后不得修改遗留复制状态或启动调度。
type holdInitialLock struct {
	*modelstest.Client
	acquired, resume chan struct{}
}

func (c *holdInitialLock) CreateWithRevision(path string, data []byte) (bool, int64, error) {
	ok, rev, err := c.Client.CreateWithRevision(path, data)
	if ok && err == nil {
		close(c.acquired)
		<-c.resume
	}
	return ok, rev, err
}

func TestSharedShutdownDuringPersistentStart(t *testing.T) {
	client := &holdInitialLock{Client: newDiskClient(t), acquired: make(chan struct{}), resume: make(chan struct{})}
	observer := models.NewStore(newForkClient(t, client.Client), config.ProductName)
	defer observer.Close()
	group := statsTestGroup(1, "old-primary:6379")
	group.Servers[0].Action.State = models.ActionSyncing
	assert.MustNoError(t, observer.UpdateGroup(group))
	s, err := New(client, config)
	assert.MustNoError(t, err)
	defer s.Close()
	started := make(chan error, 1)
	go func() { started <- s.Start(true) }()
	select {
	case <-client.acquired:
	case <-time.After(3 * time.Second):
		close(client.resume)
		t.Fatal("never acquired lock")
	}
	s.BeginShutdown()
	close(client.resume)
	err = <-started
	if !errors.Is(err, ErrClosedTopom) || s.IsOnline() || s.onlineFlag.Load() || s.tasks.Load() != nil {
		t.Errorf("shutdown was ignored %v", err)
	}
	g, err := observer.LoadGroup(1, true)
	assert.MustNoError(t, err)
	if g.Servers[0].Action.State != models.ActionSyncing {
		t.Fatal("startup wrote after shutdown", g.Servers[0].Action.State)
	}
	lock, err := observer.AcquireLock(&models.Topom{})
	assert.MustNoError(t, err)
	assert.MustNoError(t, observer.ReleaseLock(lock))
}
