package proxy

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestObjectMemoryControls(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp { return redistest.Int("123") })
	d := newTestRouterWith(t, be.Addr(), func(c *Config) {})
	s := &Session{config: d.config}
	rules, e := compileCommandPolicy([]byte(`[{"id":"reject","action":"deny","mode":"enforce","commands":["DBSIZE","SCAN","OBJECT|IDLETIME","TIME","RANDOMKEY","MEMORY|DOCTOR","INFO|AGGREGATE"]}]`))
	if e != nil {
		t.Fatal(e)
	}
	rules.install(d, "")
	for _, cmd := range []string{"TIME", "DBSIZE", "SCAN", "OBJECT", "RANDOMKEY"} {
		if err := tracePolicy(RequestMatch{Command: cmd}).Validate(); err != nil {
			t.Fatal(cmd, err)
		}
		if e := s.handleRequest(&Request{Multi: queryArgs(cmd)}, d); e == nil {
			t.Fatal(cmd)
		}
	}
	if v := streamCall(t, s, d, "MEMORY", "USAGE", "x"); string(v.Value) != "123" {
		t.Fatal(v)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "MEMORY", "STATS"), "only MEMORY USAGE")
	d.config.GlobalDBSizeEnabled = true
	d.config.GlobalScanEnabled = true
	d.config.ObjectEnabled = true
	d.config.ProxyTimeEnabled = true
	d.config.GlobalRandomKeyEnabled = true
	d.config.MemoryExtensionsEnabled = true
	for _, a := range [][]string{{"TIME"}, {"DBSIZE"}, {"SCAN", "0"}, {"object", "idletime", "a"}, {"RANDOMKEY"}, {"memory", "doctor", be.Addr()}, {"info", "aggregate"}} {
		streamRespErrorContains(t, streamCall(t, s, d, a...), "NOPERM")
	}
	d.commands.Store(nil)
	for _, a := range [][]string{{"TIME", "x"}, {"RANDOMKEY", "extra"}, {"OBJECT", "IDLETIME"}, {"OBJECT", "HELP", "key"}, {"OBJECT", "other", "key"}, {"MEMORY", "DOCTOR"}, {"MEMORY", "STATS", "unknown"}, {"MEMORY", "PURGE"}, {"MEMORY", "MALLOC-STATS"}} {
		streamRespErrorContains(t, streamCall(t, s, d, a...), "ERR")
	}
	for _, cmd := range []string{"OBJECT", "MEMORY"} {
		if v := streamCall(t, s, d, cmd, "HELP"); !v.IsArray() || len(v.Array) < 3 {
			t.Fatal(v)
		}
	}
	if be.CountCommand("OBJECT") != 0 || be.CountCommand("MEMORY") != 1 || be.CountCommand("TIME") != 0 || be.CountCommand("SLOTSINFO") != 0 {
		t.Fatal(be.Commands())
	}
	r := &Request{OpStr: "OBJECT", Multi: queryArgs("OBJECT", "REFCOUNT", "k\x00")}
	if k := r.keysForPolicy(); k.n != 1 || string(k.at(0)) != "k\x00" || string(getHashKey(r.Multi, r.OpStr)) != "k\x00" {
		t.Fatal(k)
	}
}

func TestObjectMemoryReactor(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "SLOTSINFO":
			return redistest.Array(slotSize("3", "5"))
		case "RANDOMKEY":
			return redistest.Bulk("q")
		case "OBJECT":
			return redistest.Bulk("listpack")
		case "MEMORY":
			return redistest.Int("101")
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, be.Addr(), func(c *Config) {
		c.ProxyRawPassthrough = true
		c.ObjectEnabled = true
		c.ProxyTimeEnabled = true
		c.GlobalRandomKeyEnabled = true
	})
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	start := time.Now().UnixMicro()
	c.send("time")
	c.send("OBJECT", "ENCODING", "a")
	c.send("RANDOMKEY")
	c.send("MEMORY", "USAGE", "q")
	v := c.reply()
	if !v.IsArray() || len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || !v.Array[1].IsBulkBytes() {
		t.Fatal(v)
	}
	sec, e := strconv.ParseInt(string(v.Array[0].Value), 10, 64)
	us, e2 := strconv.ParseInt(string(v.Array[1].Value), 10, 64)
	if e != nil || e2 != nil || us < 0 || us >= 1e6 || sec*1e6+us < start || sec*1e6+us > time.Now().UnixMicro() {
		t.Fatal(sec, us)
	}
	for _, want := range []string{"listpack", "q", "101"} {
		if got := c.replyValue(); got != want {
			t.Fatal(got)
		}
	}
}

func TestMemoryAggregateInvalid(t *testing.T) {
	v := redis.NewArray([]*redis.Resp{})
	for _, k := range memoryFields {
		v.Array = append(v.Array, redistest.Bulk(k), intReply(100))
	}
	var sample memorySample
	if !sample.parse(v) {
		t.Fatal("invalid valid reply")
	}
	x := sumMemory([]memorySample{sample, sample})
	if !x.IsArray() || string(x.Array[3].Value) != "200" || string(x.Array[len(x.Array)-1].Value) != "1" {
		t.Fatal(x)
	}
	sample[0] = math.MaxInt64
	if !sumMemory([]memorySample{sample, sample}).IsError() {
		t.Fatal("accepted overflow")
	}
	for _, bad := range []*redis.Resp{redistest.Bulk("bad"), redis.NewArray(v.Array[2:]), redis.NewArray(v.Array[1:]), redis.NewArray(append(v.Array, v.Array[:2]...)), redistest.Array(redistest.Bulk("keys.count"), intReply(-1))} {
		if sample.parse(bad) {
			t.Fatal(bad)
		}
	}
}

func TestRandomKeyOwnershipAndACL(t *testing.T) {
	key := "private:key"
	slot := int(Hash([]byte(key)) % MaxSlotNum)
	a := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "SLOTSINFO":
			return redistest.Array(slotSize(strconv.Itoa((slot+1)%MaxSlotNum), "9"))
		case "RANDOMKEY":
			return redistest.Bulk(key)
		case "ACL":
			if len(a) > 4 && a[3] == "TYPE" && a[4] == key {
				return redistest.Bulk(key)
			}
		}
		return redistest.OK()
	})
	b := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SLOTSINFO" {
			return redistest.Array(slotSize(strconv.Itoa((slot+1)%MaxSlotNum), "20"))
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, a.Addr(), func(c *Config) { c.GlobalRandomKeyEnabled = true; c.CodisACLEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	v := streamCall(t, s, d, "RANDOMKEY")
	if !v.IsError() || string(v.Value) != "NOPERM sampled key not accessible" {
		t.Fatal(v)
	}
	if e := d.FillSlot(&models.Slot{Id: slot, BackendAddr: b.Addr()}); e != nil {
		t.Fatal(e)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "RANDOMKEY"), "TRYAGAIN")
	if a.CountCommand("RANDOMKEY") != 5 || b.CountCommand("RANDOMKEY") != 0 {
		t.Fatal(a.Commands(), b.Commands())
	}
}
