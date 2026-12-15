package models_test

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
)

func TestStoreRejectsNullSettingsAndLock(t *testing.T) {
	s, c := newPrefixStore(t, modelstest.NewState(), prefixProduct)
	for _, path := range []string{s.LockPath(), s.SentinelPath(), s.ACLPath(), s.ProxyQPSLimitPath()} {
		if err := c.Update(path, []byte(" \nnull\t")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.LoadTopom(false); err == nil {
		t.Error("接受了 null Dashboard")
	}
	if _, err := s.ShowLock(); err == nil {
		t.Error("接受了 null 锁")
	}
	if _, err := s.LoadACL(false); err == nil {
		t.Error("将 null ACL 当作空配置")
	}
	if _, err := s.LoadSentinel(false); err == nil {
		t.Error("将 null Sentinel 当作空配置")
	}
	if _, err := s.LoadProxyQPSLimit(false); err == nil {
		t.Error("将 null QPS 限制当作空配置")
	}
}

func TestStoreRejectsCorruptTopology(t *testing.T) {
	for _, tc := range []struct{ kind, name, raw string }{
		{"slot", "empty", ""},
		{"slot", "null", "null"},
		{"slot", "missing-id", `{"group_id":1}`},
		{"slot", "missing-group", `{"id":0}`},
		{"slot", "wrong-id", `{"id":1,"group_id":1}`},
		{"slot", "invalid-group", `{"id":0,"group_id":10000}`},
		{"slot", "unknown-action", `{"id":0,"group_id":1,"action":{"state":"broken"}}`},
		{"slot", "invalid-target", `{"id":0,"group_id":1,"action":{"state":"migrating","target_id":-1}}`},
		{"slot", "missing-active-target", `{"id":0,"group_id":1,"action":{"state":"prepared"}}`},
		{"group", "empty", ""},
		{"group", "null", "null"},
		{"group", "wrong-id", `{"id":2}`},
		{"group", "null-server", `{"id":1,"servers":[null]}`},
		{"group", "missing-address", `{"id":1,"servers":[{}]}`},
		{"group", "unknown-master-source", `{"id":1,"master_evidence":{"source":"other","epoch":1}}`},
		{"group", "negative-epoch", `{"id":1,"master_evidence":{"source":"sentinel","epoch":-1}}`},
		{"group", "missing-generation", `{"id":1,"master_evidence":{"source":"promotion"}}`},
		{"group", "no-master-to-confirm", `{"id":1,"master_sync_pending":true}`},
		{"group", "unknown-candidate", `{"id":1,"servers":[{"server":"m"}],"pending_election":{"address":"r","evidence":{"source":"sentinel","epoch":1}}}`},
		{"group", "stale-election", `{"id":1,"servers":[{"server":"m"},{"server":"r"}],"master_evidence":{"source":"sentinel","epoch":7},"pending_election":{"address":"r","evidence":{"source":"sentinel","epoch":6}}}`},
		{"group", "unknown-promotion", `{"id":1,"promoting":{"state":"broken"}}`},
		{"proxy", "empty", ""},
		{"proxy", "null", "null"},
		{"proxy", "wrong-token", `{"token":"p2"}`},
	} {
		t.Run(tc.kind+"/"+tc.name, func(t *testing.T) {
			state := modelstest.NewState()
			store, client := newPrefixStore(t, state, prefixProduct)
			path := map[string]string{"slot": store.SlotPath(0), "group": store.GroupPath(1), "proxy": store.ProxyPath("p1")}[tc.kind]
			if err := client.Update(path, []byte(tc.raw)); err != nil {
				t.Fatal(err)
			}
			for name, s := range map[string]*models.Store{"prefix": store, "serial": newPlainStore(t, state, prefixProduct)} {
				var full, dirty, individual error
				switch tc.kind {
				case "slot":
					_, full = s.SlotMappings()
					dirty = s.LoadSlotMappingsInto(emptySlotCache())
					_, individual = s.LoadSlotMapping(0, false)
				case "group":
					_, full = s.ListGroup()
					dirty = s.LoadGroupsInto(map[int]*models.Group{1: nil})
					_, individual = s.LoadGroup(1, false)
				case "proxy":
					_, full = s.ListProxy()
					dirty = s.LoadProxiesInto(map[string]*models.Proxy{"p1": nil})
					_, individual = s.LoadProxy("p1", false)
				}
				if full == nil || dirty == nil || individual == nil {
					t.Errorf("%s 接受了损坏记录，全量=%v 局部=%v 单键=%v", name, full, dirty, individual)
				}
			}
		})
	}
}
