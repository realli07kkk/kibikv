package topom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hdt3213/rdb/core"

	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func slotRDB(t *testing.T, gid, used int, now int64) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := core.NewEncoderValkey(&b)
	must := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	must(enc.WriteHeader())
	must(enc.WriteAux("ctime", strconv.FormatInt(now, 10)))
	must(enc.WriteAux("used-mem", strconv.Itoa(used)))
	must(enc.WriteDBHeader(0, 6, 0))
	seen := map[uint32]bool{}
	for i := 0; len(seen) < 6; i++ {
		key := fmt.Sprintf("db:%08d", i)
		sid := uint32(proxy.Hash([]byte(key)) % MaxSlotNum)
		if int(sid/512)+1 != gid || seen[sid] {
			continue
		}
		seen[sid] = true
		must(enc.WriteStringObject(key, []byte("value")))
	}
	must(enc.WriteEnd())
	return b.Bytes()
}
func TestBalanceCapacityExecute(t *testing.T) {
	s := openRemoteFetchTopom(t)
	defer s.Close()
	now := time.Now().Unix()
	st := &statsSnapshot{servers: map[string]*RedisStats{}}
	var addrs []string
	for gid := 1; gid <= 2; gid++ {
		used := map[int]int{1: 800, 2: 200}[gid]
		raw := slotRDB(t, gid, used, now-120)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/codis/rdb/latest" || r.Header.Get("X-Codis-RDB-Auth") != "secret" {
				w.WriteHeader(403)
				return
			}
			w.Write(raw)
		}))
		defer server.Close()
		addr := remoteFetchAddr(server)
		addrs = append(addrs, addr)
		seedGroupWithAddr(t, s, gid, addr)
		st.servers[addr] = &RedisStats{UnixTime: now, Stats: map[string]string{"run_id": addr, "loading": "0", "role": "master", "uptime_in_seconds": "7200", "db0": "keys=6,expires=0,avg_ttl=0", "used_memory": strconv.Itoa(used), "maxmemory": "1000", "used_memory_dataset": strconv.Itoa(used * 3 / 4)}}
	}
	mappings := append(slotRange(0, 511, 1), slotRange(512, MaxSlotNum-1, 2)...)
	if err := s.store.UpdateSlotMappings(mappings); err != nil {
		t.Fatal(err)
	}
	s.statsView.Store(st)
	api := newApiClient(s)
	preview := api.encodeURL("/api/topom/monitor/balance/%s", api.xauth) + "?mode=capacity&limit=4"
	confirm := api.encodeURL("/api/topom/slots/smart-balance/%s", api.xauth)
	get := func() balancePreview {
		t.Helper()
		var v balancePreview
		if e := rpc.ApiGetJson(preview, &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	if v := get(); v.Ticket != "" || v.Status != "sizes_required" {
		t.Fatal(v)
	}
	for _, addr := range addrs {
		id, e := api.StartRDBAnalysisRemoteFetch(addr, RDBAnalysisOptions{})
		if e != nil {
			t.Fatal(e)
		}
		j := waitRDBAnalysisJob(t, func() (*RDBAnalysisJob, error) { return api.GetRDBAnalysis(id) })
		if j.SnapshotAt != now-120 || j.ObjectsRead != 6 || j.SourceGroup == 0 || j.Status != RDBAnalysisStatusDone {
			t.Fatal(j)
		}
	}
	v := get()
	if v.Ticket == "" || v.Plan == nil || len(v.Plan.Moves) != 3 || v.Plan.Transfer != 300 {
		t.Fatal(v, v.Plan)
	}
	if _, e := s.executeBalance(v.Ticket, "another-user"); e == nil {
		t.Fatal("cross user acceptance")
	}
	if e := rpc.ApiPutJson(confirm, json.RawMessage(`{"ticket":"`+v.Ticket+`","moves":[]}`), nil); e == nil {
		t.Fatal("accepted injected plan")
	}
	st.servers[addrs[0]].Stats["used_memory"] = "300"
	if e := rpc.ApiPutJson(confirm, map[string]string{"ticket": v.Ticket}, nil); e == nil {
		t.Fatal("capacity change accepted")
	}
	st.servers[addrs[0]].Stats["used_memory"] = "800"
	if e := rpc.ApiPutJson(confirm, map[string]string{"ticket": v.Ticket}, nil); e == nil {
		t.Fatal("used ticket twice")
	}
	v = get()
	if e := rpc.ApiPutJson(confirm, map[string]string{"ticket": v.Ticket}, nil); e != nil {
		t.Fatal(e)
	}
	if e := rpc.ApiPutJson(confirm, map[string]string{"ticket": v.Ticket}, nil); e == nil {
		t.Fatal("replayed")
	}
	for i, move := range v.Plan.Moves {
		m := s.topo.Load().slots[move.ID]
		if m.GroupId != 1 || m.Action.Index != i+1 || m.Action.State != models.ActionPending || m.Action.TargetId != 2 {
			t.Fatal(m)
		}
	}
	if v := get(); v.Ticket != "" || v.Status != "topology" {
		t.Fatal(v)
	}
}
func TestBalanceEvidenceValidation(t *testing.T) {
	now := time.Now().Unix()
	snap := &topoSnapshot{slots: []*models.SlotMapping{{GroupId: 1}}}
	f := &rdbFootprint{at: now - 10, used: 500}
	f.slots[0] = 301
	x := balanceEvidence{ID: 1, Used: 500, SnapshotAt: f.at, total: 301, count: 2, footprint: f}
	data := new(balanceData)
	m := map[string]string{"uptime_in_seconds": "500", "db0": "keys=2,expires=1", "used_memory_dataset": "400"}
	if got := data.accept(snap, x, m, now); got != "ready" || data.bytes[0] != 400 {
		t.Fatal(got)
	}
	for key, bad := range map[string]string{"db0": "keys=1", "uptime_in_seconds": "1", "used_memory_dataset": "600"} {
		old := m[key]
		m[key] = bad
		if data.accept(snap, x, m, now) == "ready" {
			t.Fatal(key)
		}
		m[key] = old
	}
	if data.accept(snap, x, m, now+3601) != "age" {
		t.Fatal("expired")
	}
	snap.slots[0].GroupId = 2
	if data.accept(snap, x, m, now) != "ownership" {
		t.Fatal("foreign key")
	}
	a := &balancePreview{Plan: &balance.Result{HasCapacity: true, Moves: []balance.Step{{Slot: balance.Slot{ID: 10, From: 1}, To: 2}}}}
	b := &balancePreview{Plan: &balance.Result{HasCapacity: true, Moves: []balance.Step{{Slot: balance.Slot{ID: 11, From: 1}, To: 2}}}}
	if sameBalanceProposal(a, b) {
		t.Fatal("changed plan")
	}
}
