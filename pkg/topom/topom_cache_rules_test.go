package topom

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/CodisLabs/codis/pkg/models"
	"github.com/CodisLabs/codis/pkg/proxy"
	"github.com/CodisLabs/codis/pkg/utils/rpc"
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
	if partial, err := s.CacheRules(&u); err != nil || partial.Confirmed != 1 || partial.Targeted != 2 {
		t.Fatal("partial apply not reported", err, partial)
	}
	state, err := s.CacheRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	var off ClusterCacheRules
	revoke := CacheRuleUpdate{Operation: "revoke", Target: "all", ID: applied.RuleID, ExpectedRevision: state.Revision}
	if err := rpc.ApiPutJson(path, revoke, &off); err != nil || off.Confirmed != 2 || len(off.Proxies[0].Rules) != 0 || len(off.Proxies[1].Rules) != 1 || len(off.Proxies[0].History) != 1 {
		t.Fatal(err, off)
	}
	if err := rpc.ApiGetJson(c.encodeURL("/api/topom/proxy/cache-rules/wrong"), nil); err == nil {
		t.Fatal("missing xauth")
	}
}
