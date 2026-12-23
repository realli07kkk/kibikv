package topom

import (
	stdcontext "context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func seedMigrationAction(t *testing.T, s *Topom, sid, from, to, index int, state string) {
	t.Helper()
	m := &models.SlotMapping{Id: sid, GroupId: from}
	m.Action.State, m.Action.TargetId, m.Action.Index = state, to, index
	contextUpdateSlotMapping(t, s, m)
}

func TestSlotBatchIsolatesAdmissionFailure(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		alreadyMigrating, missingTarget bool
		parallel                        int
	}{
		{"late-failure", true, false, 3},
		{"first-failure", false, false, 3},
		{"missing-target", false, true, 3},
		{"serial-budget", false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newStatsTestConfig()
			cfg.MigrationParallelSlots = tc.parallel
			s := openTopomWithConfig(t, cfg)
			defer s.Close()
			var nodes []*admissionFakeServer
			for _, id := range []string{"A", "B", "C", "D", "E"} {
				node := newAdmissionFakeServer(t, "valkey", id)
				defer node.Close()
				nodes = append(nodes, node)
				if id != "D" || !tc.missingTarget {
					contextCreateGroup(t, s, statsTestGroup(len(nodes), node.Addr))
				}
			}
			nodes[3].setIdentity("redis", "D")
			good := models.ActionPending
			if tc.alreadyMigrating {
				good = models.ActionMigrating
			}
			// 第二个动作共用失败动作的源组，同一轮只有独立的 1 -> 2 可以执行。
			seedMigrationAction(t, s, 20, 3, 4, 1, models.ActionPending)
			seedMigrationAction(t, s, 21, 3, 5, 2, models.ActionPending)
			seedMigrationAction(t, s, 10, 1, 2, 3, good)
			err := s.ProcessSlotAction()
			if err == nil || !strings.Contains(err.Error(), "slot-[20]") {
				t.Fatalf("准入错误丢失 %v", err)
			}
			m := getSlotMapping(t, s, 10)
			if tc.parallel == 1 {
				if m.Action.State != models.ActionPending || nodes[0].infoRPCs.Load() != 0 || nodes[0].batchRPCs.Load() != 0 {
					t.Fatalf("超出本轮并发上限 %s", m.Encode())
				}
			} else if m.GroupId != 2 || m.Action.State != models.ActionNothing || nodes[0].batchRPCs.Load() != 1 {
				t.Fatalf("独立动作被阻塞 %s", m.Encode())
			}
			for _, sid := range []int{20, 21} {
				if m := getSlotMapping(t, s, sid); m.Action.State != models.ActionPending || m.GroupId != 3 || nodes[2].batchRPCs.Load() != 0 {
					t.Fatalf("失败动作或共享组动作被推进 %s", m.Encode())
				}
			}
			if status := s.action.progress.status.Load().(string); !strings.Contains(status, "[ERROR]") || !strings.Contains(status, "slot-[20]") {
				t.Fatalf("成功动作掩盖准入失败 %q", status)
			}
			nodes[3].setIdentity("valkey", "D")
			if tc.missingTarget {
				contextCreateGroup(t, s, statsTestGroup(4, nodes[3].Addr))
			}
			if err := s.ProcessSlotAction(); err != nil {
				t.Fatal(err)
			}
			if getSlotMapping(t, s, 10).GroupId != 2 || getSlotMapping(t, s, 20).GroupId != 4 || getSlotMapping(t, s, 21).GroupId != 5 ||
				nodes[2].batchRPCs.Load() != 2 || s.action.progress.status.Load() != "" {
				t.Fatal("节点恢复后未继续原动作或未清除错误")
			}
		})
	}
}

func TestSlotBatchStopsOnUnconfirmedStoreWrite(t *testing.T) {
	c := &interruptedStore{Client: newDiskClient(t)}
	s := openTopomOn(t, c)
	var nodes []*admissionFakeServer
	for _, id := range []string{"A", "B", "C", "D"} {
		node := newAdmissionFakeServer(t, "valkey", id)
		defer node.Close()
		nodes = append(nodes, node)
		contextCreateGroup(t, s, statsTestGroup(len(nodes), node.Addr))
	}
	seedMigrationAction(t, s, 10, 1, 2, 1, models.ActionMigrating)
	seedMigrationAction(t, s, 20, 3, 4, 2, models.ActionPending)
	c.lostReply = s.store.SlotPath(20)
	if err := s.ProcessSlotAction(); !errors.Is(err, stdcontext.DeadlineExceeded) {
		t.Fatalf("未上报协调存储应答丢失 %v", err)
	}
	if nodes[0].batchRPCs.Load() != 0 || nodes[2].batchRPCs.Load() != 0 ||
		getSlotMapping(t, s, 10).Action.State != models.ActionMigrating || getSlotMapping(t, s, 20).Action.State != models.ActionPreparing {
		t.Fatal("写入结果不明时继续了本轮搬迁")
	}
	if err := s.ProcessSlotAction(); err != nil {
		t.Fatal(err)
	}
	if getSlotMapping(t, s, 10).GroupId != 2 || getSlotMapping(t, s, 20).GroupId != 4 {
		t.Fatal("重新读取已提交状态后未续跑完成")
	}
}

func TestSlotBatchCloseInterruptsDelay(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	src := newAdmissionFakeServer(t, "valkey", "src")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "dst")
	defer dst.Close()
	s.SetSlotActionInterval(1_000_000)
	src.setBatch(func(n int64) *redis.Resp {
		return redis.NewArray([]*redis.Resp{redis.NewInt([]byte("1")), redis.NewInt([]byte("1"))})
	})
	done := migratingSlot(t, s, src, dst)()
	deadline := time.Now().Add(3 * time.Second)
	for s.action.progress.status.Load() == "" {
		if time.Now().After(deadline) {
			t.Fatal("未进入批次间隔")
		}
		time.Sleep(time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := waitDone(t, done, 600*time.Millisecond); err != nil || src.batchRPCs.Load() != 1 || s.action.executor.Int64() != 0 {
		t.Fatalf("关闭后仍有 slot 迁移执行器或重发了批次 %v", err)
	}
}

func TestMigrationResumesAtDBZeroAfterSourceSwitch(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	src := newAdmissionFakeServer(t, "valkey", "before")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "target")
	defer dst.Close()
	var mu sync.Mutex
	var visited []string
	db := "0"
	replacement := newFakeServerWithHandler(t, func(args []string) *redis.Resp {
		mu.Lock()
		defer mu.Unlock()
		switch strings.ToUpper(args[0]) {
		case "SELECT":
			db = args[1]
		case "SLOTSMGRTTAGSLOT-ASYNC", "SLOTSMGRTTAGSLOT":
			visited = append(visited, db)
			return redis.NewArray([]*redis.Resp{redis.NewInt([]byte("0")), redis.NewInt([]byte("0"))})
		case "INFO":
			if len(args) == 2 && strings.EqualFold(args[1], "keyspace") {
				return redis.NewBulkBytes([]byte("# Keyspace\r\ndb3:keys=1\r\n"))
			}
		}
		return nil
	})
	defer replacement.Close()
	// 旧主声明下一个非空库为 DB 3。暂停后切主，旧主的游标不再能证明新主 DB 0 为空。
	paused := make(chan struct{})
	src.setKeyspace(func(n int64) *redis.Resp {
		s.SetSlotActionDisabled(true)
		close(paused)
		return redis.NewBulkBytes([]byte("# Keyspace\r\ndb3:keys=1\r\n"))
	})
	start := migratingSlot(t, s, src, dst)
	contextUpdateGroup(t, s, statsTestGroup(200, src.Addr, replacement.Addr))
	done := start()
	select {
	case <-paused:
	case <-time.After(3 * time.Second):
		t.Fatal("slot 迁移未进入暂停点")
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.action.executor.Int64() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("暂停后仍持有 slot 迁移执行器")
		}
		time.Sleep(time.Millisecond)
	}
	if err := s.SwitchMasters(map[int]string{200: replacement.Addr}); err != nil {
		t.Fatal(err)
	}
	s.SetSlotActionDisabled(false)
	if err := waitDone(t, done, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(visited, ","); got != "0,3" {
		t.Fatalf("新主 slot 迁移访问 DB %s, want 0,3", got)
	}
	if m := getSlotMapping(t, s, 100); m.GroupId != 300 || m.Action.State != models.ActionNothing {
		t.Fatalf("slot 迁移未收尾 %s", m.Encode())
	}
}

func TestMigrationRejectsMissingOrSameMaster(t *testing.T) {
	for _, tc := range []struct{ name, state string }{
		{"missing_source", models.ActionMigrating},
		{"empty_source", models.ActionMigrating},
		{"null_source", models.ActionMigrating},
		{"missing_target", models.ActionPending},
		{"same_master", models.ActionPrepared},
		{"finished_without_target", models.ActionFinished},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTopom(t)
			defer s.Close()
			node := newAdmissionFakeServer(t, "valkey", "one")
			defer node.Close()
			if tc.name == "empty_source" {
				contextCreateGroup(t, s, &models.Group{Id: 200})
			} else if tc.name == "null_source" {
				contextCreateGroup(t, s, &models.Group{Id: 200, Servers: []*models.GroupServer{nil}})
			} else if tc.name != "missing_source" {
				contextCreateGroup(t, s, statsTestGroup(200, node.Addr))
			}
			if tc.name == "missing_source" || tc.name == "empty_source" || tc.name == "null_source" || tc.name == "same_master" {
				contextCreateGroup(t, s, statsTestGroup(300, node.Addr))
			}
			m := &models.SlotMapping{Id: 100, GroupId: 200}
			m.Action.TargetId, m.Action.State = 300, tc.state
			contextUpdateSlotMapping(t, s, m)
			var err error
			if tc.state == models.ActionMigrating || tc.state == models.ActionFinished {
				err = s.processSlotAction(100)
			} else {
				_, _, err = s.SlotActionPrepare()
			}
			// 分组记录损坏时无法构建完整上下文，直接回读持久化的 slot 状态。
			got, readErr := s.store.LoadSlotMapping(100, true)
			if readErr != nil || got == nil || got.Id != 100 {
				t.Fatalf("无法核对持久化 slot 记录 %v, err = %v", got, readErr)
			}
			if err == nil || got.Action.State != tc.state || got.GroupId != 200 || node.batchRPCs.Load() != 0 {
				t.Fatalf("主库不完整时推进了 slot 迁移 %s, err = %v", got.Encode(), err)
			}
		})
	}
}

func TestMigrationBadKeyspacePreservesAction(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	src := newAdmissionFakeServer(t, "valkey", "src")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "dst")
	defer dst.Close()
	src.setKeyspace(func(n int64) *redis.Resp {
		return redis.NewBulkBytes([]byte("# Keyspace\r\ndb3\r\n"))
	})
	start := migratingSlot(t, s, src, dst)
	err := waitDone(t, start(), 5*time.Second)
	m := getSlotMapping(t, s, 100)
	if err == nil || m.Action.State != models.ActionMigrating || m.GroupId != 200 || s.action.executor.Int64() != 0 {
		t.Fatalf("错误的 DB 列表导致提前提交或执行器泄漏 %s, err = %v", m.Encode(), err)
	}
	src.setKeyspace(nil)
	if err := waitDone(t, start(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if m := getSlotMapping(t, s, 100); m.GroupId != 300 || m.Action.State != models.ActionNothing {
		t.Fatalf("恢复后未完成 %s", m.Encode())
	}
}

func TestMigrationSameProcessViaDistinctAddresses(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	src := newAdmissionFakeServer(t, "valkey", "same-run-id")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "same-run-id")
	defer dst.Close()
	migratingSlot(t, s, src, dst)
	for _, force := range []bool{true, false} {
		if err := s.checkSlotActionServers(100, src.Addr, dst.Addr, force); err == nil {
			t.Errorf("两个地址指向同一进程仍通过准入，force=%v", force)
		}
	}
}

func TestMigrationValkeyMultipleDatabases(t *testing.T) {
	for _, method := range []string{"sync", "semi-async"} {
		t.Run(method, func(t *testing.T) {
			src, dst := reviewServer(t), reviewServer(t)
			cfg := newStatsTestConfig()
			cfg.MigrationMethod = method
			s := openTopomWithConfig(t, cfg)
			defer s.Close()
			contextCreateGroup(t, s, statsTestGroup(1, src.Addr))
			contextCreateGroup(t, s, statsTestGroup(2, dst.Addr))
			const key = "{db-walk}:same"
			sid := int(proxy.Hash([]byte(key)) % MaxSlotNum)
			contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: sid, GroupId: 1})
			dbs := []int{0, 3, 15}
			for _, db := range dbs {
				if err := src.Select(db); err != nil {
					t.Fatal(err)
				}
				reviewDo(t, src, "SET", key, strconv.Itoa(db))
			}
			if err := s.SlotCreateAction(sid, 2); err != nil {
				t.Fatal(err)
			}
			if err := s.ProcessSlotAction(); err != nil {
				t.Fatal(err)
			}
			m := getSlotMapping(t, s, sid)
			if m.GroupId != 2 || m.Action.State != models.ActionNothing {
				t.Fatalf("slot 迁移未收尾 %s", m.Encode())
			}
			for _, db := range dbs {
				if err := src.Select(db); err != nil {
					t.Fatal(err)
				}
				if err := dst.Select(db); err != nil {
					t.Fatal(err)
				}
				srcVal, dstVal := reviewDo(t, src, "GET", key), reviewDo(t, dst, "GET", key)
				if srcVal != nil || dstVal != strconv.Itoa(db) {
					t.Fatalf("DB %d 源=%v 目标=%v", db, srcVal, dstVal)
				}
			}
		})
	}
}
