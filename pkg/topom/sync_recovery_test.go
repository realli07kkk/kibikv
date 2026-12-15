package topom

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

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

func TestSyncRecoveryOnDashboardStart(t *testing.T) {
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
		t.Fatalf("未妥善收尾上个任期的动作 %s calls=%d", g.Encode(), calls.Load())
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
