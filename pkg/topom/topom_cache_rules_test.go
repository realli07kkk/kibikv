package topom

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestCacheRulesCanaryAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	key := []byte("cache-rule-secret\x00\xff")
	slot := int(proxy.Hash(key) % models.MaxSlotNum)
	addr := "127.0.0.1:0"
	contextCreateGroup(t, s, &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: addr}}})
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: slot, GroupId: 1})
	for range 2 {
		p, c := openProxy(t)
		defer c.Shutdown()
		if err := c.FillSlots(&models.Slot{Id: slot, BackendAddr: addr, BackendAddrGroupId: 1, ForwardMethod: models.ForwardSync}); err != nil {
			t.Fatal(err)
		}
		contextCreateProxy(t, s, p)
	}
	c := newApiClient(s)
	path := c.encodeURL("/api/topom/proxy/cache-rules/%s", c.xauth)
	var before ClusterCacheRules
	if err := rpc.ApiGetJson(path, &before); err != nil || len(before.Proxies) != 2 {
		t.Fatal(before, err)
	}
	u := CacheRuleUpdate{Target: before.Proxies[0].Token, Operation: "add", ExpectedRevision: before.Revision, Key: key, TTLMS: 100, Seconds: 60}
	if err := rpc.ApiPutJson(path, u, nil); err == nil {
		t.Fatal("must opt into stale reads")
	}
	u.AcceptStale = true
	var applied ClusterCacheRules
	if err := rpc.ApiPutJson(path, u, &applied); err != nil || applied.Confirmed != 1 || applied.Targeted != 1 || len(applied.Proxies[1].Rules) != 0 || len(applied.Proxies[0].Rules) != 1 {
		t.Fatal(err, applied)
	}
	if payload, _ := json.Marshal(applied); bytes.Contains(payload, []byte("cache-rule-secret")) || bytes.Contains(payload, []byte("key_base64")) {
		t.Fatal("key leak")
	}
	if err := rpc.ApiPutJson(path, u, nil); err == nil {
		t.Fatal("stale revision")
	}
	u.ExpectedRevision = applied.Revision
	u.Target = "all"
	expanded, err := s.CacheRules(&u)
	if err != nil || expanded.Confirmed != 2 || expanded.Targeted != 2 || expanded.Unchanged != 1 || expanded.RuleID != applied.RuleID ||
		len(expanded.Batches) != 1 || expanded.Batches[0].Nodes != 2 || expanded.Proxies[0].Revision != applied.Proxies[0].Revision ||
		expanded.Proxies[1].Rules[0].ExpiresMS != applied.Proxies[0].Rules[0].ExpiresMS {
		t.Fatal("canary expansion must preserve ID and deadline", err, expanded)
	}
	state, err := s.CacheRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	var off ClusterCacheRules
	revoke := CacheRuleUpdate{Operation: "revoke", Target: "all", ID: applied.RuleID, ExpectedRevision: state.Revision}
	if err := rpc.ApiPutJson(path, revoke, &off); err != nil || off.Confirmed != 2 || len(off.Proxies[0].Rules) != 0 || len(off.Proxies[1].Rules) != 0 || len(off.Proxies[0].History) != 1 || len(off.Proxies[1].History) != 1 || len(off.Batches) != 0 {
		t.Fatal(err, off)
	}
	if err := rpc.ApiGetJson(c.encodeURL("/api/topom/proxy/cache-rules/wrong"), nil); err == nil {
		t.Fatal("missing xauth")
	}
}

func TestCacheBatchRepairAndRenew(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	key := []byte("sensitive-rollout")
	slot := int(proxy.Hash(key) % models.MaxSlotNum)
	addr := "127.0.0.1:0"
	contextCreateGroup(t, s, &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: addr}}})
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: slot, GroupId: 1})
	fill := func(c *proxy.ApiClient) {
		if e := c.FillSlots(&models.Slot{Id: slot, BackendAddr: addr, BackendAddrGroupId: 1, ForwardMethod: models.ForwardSync}); e != nil {
			t.Fatal(e)
		}
	}
	var clients []*proxy.ApiClient
	var first string
	for i := range 3 {
		p, c := openProxy(t)
		clients = append(clients, c)
		defer c.Shutdown()
		if i == 0 {
			first = p.Token
		}
		if i < 2 {
			fill(c)
		}
		contextCreateProxy(t, s, p)
	}
	before, e := s.CacheRules(nil)
	if e != nil {
		t.Fatal(e)
	}
	u := CacheRuleUpdate{Operation: "add", Target: first, Key: key, Seconds: 300, TTLMS: 500, AcceptStale: true, ExpectedRevision: before.Revision}
	run := func() *ClusterCacheRules {
		t.Helper()
		v, e := s.CacheRules(&u)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(v)
		for _, x := range []string{"ticket", "proofs", "key_base64", "sensitive-rollout"} {
			if strings.Contains(string(b), x) {
				t.Fatal("private details exposed")
			}
		}
		u.ExpectedRevision = v.Revision
		return v
	}
	canary := run()
	u.TTLMS = 400
	if _, e := s.CacheRules(&u); e == nil {
		t.Fatal("conflicting TTL")
	}
	u.ID = canary.RuleID
	u.Operation, u.Target, u.Key = "expand", "all", nil
	u.AcceptStale = false
	if _, e := s.CacheRules(&u); e == nil {
		t.Fatal("no consent")
	}
	u.AcceptStale = true
	partial := run()
	if partial.Confirmed != 2 || partial.Targeted != 3 || partial.Unchanged != 1 || partial.Batches[0].TTLMS != 500 {
		t.Fatal("missing partial result", partial)
	}
	fill(clients[2])
	fixed := run()
	if fixed.Confirmed != 3 || fixed.Unchanged != 2 || fixed.Batches[0].Nodes != 3 || fixed.Batches[0].ExpiresMS != canary.Batches[0].ExpiresMS {
		t.Fatal(fixed)
	}
	u.Operation, u.TTLMS, u.Seconds = "renew", 200, 450
	renewed := run()
	if renewed.Confirmed != 3 || renewed.Batches[0].Diverged || renewed.Batches[0].TTLMS != 200 || renewed.Batches[0].ExpiresMS <= fixed.Batches[0].ExpiresMS {
		t.Fatal(renewed)
	}
	u.Operation, u.Target = "revoke", first
	run()
	s.cacheTicketKey = [32]byte{}
	u.Operation, u.Target = "expand", "all"
	if _, e := s.CacheRules(&u); e == nil {
		t.Fatal("lost dashboard process secret must require input")
	}
	u.Key = []byte("mismatch")
	if _, e := s.CacheRules(&u); e == nil {
		t.Fatal("wrong key")
	}
	u.Key = key
	if v := run(); v.Confirmed != 3 || v.Batches[0].NeedsKey {
		t.Fatal(v)
	}
	u.Operation, u.AcceptStale, u.Key = "revoke_batch", false, nil
	if v := run(); len(v.Batches) != 0 || v.Confirmed != 3 {
		t.Fatal(v)
	}

	// 模拟旧 Dashboard 留下的不同 ID。必须按本次挑战核对同一 DB + 键才能批量撤销。
	for i, c := range clients[:2] {
		v, e := c.CacheRules(nil)
		if e != nil {
			t.Fatal(e)
		}
		_, e = c.CacheRules(&proxy.CacheRuleChange{Operation: "add", ExpectedRevision: v.Revision, ID: strings.Repeat([]string{"a", "b"}[i], 32), Key: key,
			AcceptStale: true, TTLMS: 100, ExpiresMS: time.Now().Add(time.Minute).UnixMilli()})
		if e != nil {
			t.Fatal(e)
		}
	}
	conflict, e := s.CacheRules(nil)
	if e != nil || len(conflict.Batches) != 2 || len(conflict.Batches[0].Aliases) != 2 {
		t.Fatal(e, conflict)
	}
	u.ExpectedRevision = conflict.Revision
	u.ID = conflict.Batches[0].ID
	if v := run(); len(v.Batches) != 0 || v.Confirmed != 3 {
		t.Fatal(v)
	}
}
