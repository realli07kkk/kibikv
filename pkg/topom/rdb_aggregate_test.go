package topom

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	rdbmodel "github.com/hdt3213/rdb/model"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestRDBProfile(t *testing.T) {
	now := time.Now()
	p := newRDBProfile(now)
	for i, d := range []time.Duration{-1, 0, time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour, 31 * 24 * time.Hour} {
		expiry := now.Add(d)
		o := &rdbmodel.StringObject{BaseObject: &rdbmodel.BaseObject{Expiration: &expiry, Key: "k", Size: 42}, Value: []byte("内容")}
		if i == 0 {
			o.Expiration = nil
		}
		p.add(o, newRDBAnalysisKeyEntry(o))
		if p.ttl[i].KeyCount != 1 || p.ttl[i].Size != 42 {
			t.Fatal(i, p.ttl)
		}
	}
	if p.longest["string"].Length != 6 {
		t.Fatal(p.longest)
	}
	for _, o := range []rdbmodel.RedisObject{
		&rdbmodel.ListObject{Values: [][]byte{[]byte("12345")}},
		&rdbmodel.HashObject{Hash: map[string][]byte{"name": []byte("12345")}},
		&rdbmodel.PathHashObject{Paths: map[string]map[string][]byte{"12345": {"k": {0}}}},
		&rdbmodel.SetObject{Members: [][]byte{{0, 1, 2, 3, 4}}},
		&rdbmodel.ZSetObject{Entries: []*rdbmodel.ZSetEntry{{Member: "12345"}}},
		&rdbmodel.StreamObject{Entries: []*rdbmodel.StreamEntry{{Msgs: []*rdbmodel.StreamMessage{
			{Fields: map[string]string{"12345": "v"}}, {Deleted: true, Fields: map[string]string{"k": "longer"}}}}}},
	} {
		if longestRDBElement(o) != 5 {
			t.Fatal(o.GetType())
		}
	}
}

func TestRDBAggregateGlobalPrefix(t *testing.T) {
	m := NewRDBAnalysisManager(NewDefaultConfig())
	defer m.Close()
	snap := &topoSnapshot{group: map[int]*models.Group{1: {Id: 1}, 2: {Id: 2}, 3: {Id: 3}}}
	var choices []rdbChoice
	for i, key := range []string{"b:k", "a:k"} {
		opts := m.normalizeOptions(RDBAnalysisOptions{TopN: 1})
		p, e := newRDBAnalysisSnapshot(opts)
		if e != nil {
			t.Fatal(e)
		}
		p.add(&rdbmodel.StringObject{BaseObject: &rdbmodel.BaseObject{Key: key, Size: 61}, Value: []byte("hidden")}, 0)
		p.add(&rdbmodel.StringObject{BaseObject: &rdbmodel.BaseObject{Key: "common:k", Size: 60}}, 0)
		j := &RDBAnalysisJob{mu: &sync.Mutex{}, ID: key, Status: RDBAnalysisStatusDone, Options: opts}
		j.updateSnapshot(p)
		if len(j.PrefixSummary) != 1 || j.PrefixSummary[0].Name == "db0:common:*" || j.Snapshot().profile != nil {
			t.Fatal(j)
		}
		m.jobs[j.ID] = j
		choices = append(choices, rdbChoice{Group: i + 1, Job: key})
	}
	rows, e := m.selectRDB(choices)
	if e != nil {
		t.Fatal(e)
	}
	v := aggregateRDB(rows, snap)
	if v.AllPrimaries || !slices.Equal(v.Missing, []int{3}) || v.Skew != nil || v.Size != 242 || v.Keys != 4 || len(v.BigKeys) != 1 || v.BigKeys[0].Group != 2 || v.Groups[0].Origin != "manual" || v.Longest[0].Length != 6 || v.TTL[0].KeyCount != 4 || v.Types[0].Size != 242 {
		t.Fatal(v)
	}
	if len(v.Prefixes) != 1 || v.Prefixes[0].Name != "db0:common:*" || v.Prefixes[0].Size != 120 {
		t.Fatal(v.Prefixes)
	}
	for _, bad := range [][]rdbChoice{nil, {{1, "unknown"}}, {{1, "a:k"}, {2, "a:k"}}, {{2, "a:k"}, {2, "b:k"}}, {{0, "a:k"}}} {
		if _, e = m.selectRDB(bad); e == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	m.jobs["b:k"].Options.IncludeExpired = true
	if _, e = m.selectRDB(choices); e == nil {
		t.Fatal("merged different filters")
	}
	m.jobs["b:k"].Status = RDBAnalysisStatusError
	if _, e = m.selectRDB(choices[:1]); e == nil {
		t.Fatal("accepted failed result")
	}
}

// 通过正式 HTTP 入口覆盖鉴权、严格 JSON、结果序列化与缓存策略。
func postRDBReport(t *testing.T, url string, q, reply any) {
	t.Helper()
	b, e := json.Marshal(q)
	if e != nil {
		t.Fatal(e)
	}
	resp, e := http.Post(url, "application/json", bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	data, e := io.ReadAll(resp.Body)
	if e != nil {
		t.Fatal(e)
	}
	if reply == nil {
		if resp.StatusCode == 200 {
			t.Fatal("unexpected success", string(data))
		}
		return
	}
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(data), "secret") || strings.Contains(string(data), "hidden") {
		t.Fatal(resp.Status, string(data))
	}
	if e = json.Unmarshal(data, reply); e != nil {
		t.Fatal(e)
	}
}

func TestRDBAggregateRemote(t *testing.T) {
	s := openRemoteFetchTopom(t)
	defer s.Close()
	api := newApiClient(s)
	now := time.Now().Unix()
	var addrs []string
	for gid := 1; gid <= 2; gid++ {
		raw := slotRDB(t, gid, 200, now-int64(gid)*30)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/codis/rdb/latest" || r.Header.Get("X-Codis-RDB-Auth") != "secret" {
				w.WriteHeader(403)
				return
			}
			w.Write(raw)
		}))
		defer server.Close()
		addr := remoteFetchAddr(server)
		addrs = append(addrs, addr)
		seedGroupWithAddr(t, s, gid, addr)
	}
	var jobs []rdbChoice
	for i, addr := range addrs {
		id, e := api.StartRDBAnalysisRemoteFetch(addr, RDBAnalysisOptions{})
		if e != nil {
			t.Fatal(e)
		}
		j := waitRDBAnalysisJob(t, func() (*RDBAnalysisJob, error) { return api.GetRDBAnalysis(id) })
		if j.Status != "done" {
			t.Fatal(j)
		}
		jobs = append(jobs, rdbChoice{i + 1, id})
	}
	var cat rdbCatalog
	if e := rpc.ApiGetJson(api.encodeURL("/api/topom/rdb-analysis/catalog/%s", api.xauth), &cat); e != nil || !cat.Remote || len(cat.Groups) != 2 || len(cat.Jobs) != 2 || cat.Jobs[0].Origin != "primary" || cat.Jobs[0].Persistent != 6 {
		t.Fatal(e, cat)
	}
	var v rdbAggregateReport
	url := api.encodeURL("/api/topom/rdb-analysis/aggregate/%s", api.xauth)
	q := map[string]any{"jobs": jobs}
	postRDBReport(t, url, q, &v)
	if v.Skew == nil || *v.Skew != 30 || !v.AllPrimaries || v.Keys != 12 || len(v.BigKeys) != 12 || v.Prefixes[0].KeyCount != 12 || v.Longest[0].Length != 5 {
		t.Fatal(v)
	}
	postRDBReport(t, api.encodeURL("/api/topom/rdb-analysis/aggregate/bad"), q, nil)
	postRDBReport(t, url, map[string]any{"jobs": jobs, "extra": true}, nil)
	postRDBReport(t, url, map[string]any{"jobs": []rdbChoice{{2, jobs[0].Job}}}, nil)
	seedGroupWithAddr(t, s, 3, "localhost:1234")
	postRDBReport(t, url, q, &v)
	if v.AllPrimaries || v.Groups[0].Origin != "changed" || len(v.Missing) != 1 {
		t.Fatal(v)
	}
	if e := api.RemoveRDBAnalysis(jobs[0].Job); e != nil {
		t.Fatal(e)
	}
	postRDBReport(t, url, q, nil)
}
