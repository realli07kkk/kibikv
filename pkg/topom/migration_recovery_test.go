package topom

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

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
		t.Fatal("迁槽未进入暂停点")
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.action.executor.Int64() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("暂停后仍持有迁槽执行器")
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
		t.Fatalf("新主迁槽访问 DB %s, want 0,3", got)
	}
	if m := getSlotMapping(t, s, 100); m.GroupId != 300 || m.Action.State != models.ActionNothing {
		t.Fatalf("迁槽未收尾 %s", m.Encode())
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
			// 分组记录损坏时无法构建完整上下文，直接回读持久化的槽状态。
			got, readErr := s.store.LoadSlotMapping(100, true)
			if readErr != nil || got == nil || got.Id != 100 {
				t.Fatalf("无法核对持久化槽记录 %v, err = %v", got, readErr)
			}
			if err == nil || got.Action.State != tc.state || got.GroupId != 200 || node.batchRPCs.Load() != 0 {
				t.Fatalf("主库不完整时推进了迁槽 %s, err = %v", got.Encode(), err)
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
				t.Fatalf("迁槽未收尾 %s", m.Encode())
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
