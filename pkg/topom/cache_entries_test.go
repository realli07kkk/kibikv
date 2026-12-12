package topom

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestCacheEntryClusterAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	for range 2 {
		p, c := openProxy(t)
		defer c.Shutdown()
		contextCreateProxy(t, s, p)
	}
	c := newApiClient(s)
	before, e := s.CacheRules(nil)
	if e != nil || len(before.Proxies) != 2 {
		t.Fatal(e)
	}
	token := before.Proxies[0].Token
	path := c.encodeURL("/api/topom/proxy/cache-entries/%s", c.xauth)
	var page proxy.CachePage
	if e := rpc.ApiGetJson(path+"?target="+token+"&limit=5", &page); e != nil || page.Usage == nil || page.Revision != before.Proxies[0].Revision {
		t.Fatal(page, e)
	}
	if e := rpc.ApiGetJson(path+"?target=all", nil); e == nil {
		t.Fatal("unbounded query")
	}
	path = c.encodeURL("/api/topom/proxy/cache-rules/%s", c.xauth)
	u := CacheRuleUpdate{Target: "all", Operation: "clear_all", ExpectedRevision: before.Revision}
	if e := rpc.ApiPutJson(path, u, nil); e == nil {
		t.Fatal("implicit clear")
	}
	u.ConfirmClear = true
	var result ClusterCacheRules
	if e := rpc.ApiPutJson(path, u, &result); e != nil || result.Confirmed != 2 || result.Revision == before.Revision || result.Proxies[0].Cleared == nil {
		t.Fatal(result, e)
	}
	u.Operation = "clear_key"
	u.Key = []byte("hidden")
	u.ExpectedRevision = result.Revision
	if v, e := s.CacheRules(&u); e != nil || v.Confirmed != 2 {
		t.Fatal(v, e)
	}
}
