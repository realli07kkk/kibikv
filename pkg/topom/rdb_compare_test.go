package topom

import (
	"bytes"
	"strconv"
	"testing"
	"time"

	"github.com/hdt3213/rdb/core"
)

func diffRDB(t *testing.T, when int64, n int, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := core.NewEncoderValkey(&buf)
	check := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	check(enc.WriteHeader())
	if when > 0 {
		check(enc.WriteAux("ctime", strconv.FormatInt(when, 10)))
	}
	check(enc.WriteDBHeader(0, 3, 0))
	check(enc.WriteStringObject("top:unchanged", bytes.Repeat([]byte{42}, 4096)))
	check(enc.WriteStringObject(name, []byte("hidden")))
	check(enc.WriteStringObject("growing:key", bytes.Repeat([]byte{1}, n)))
	check(enc.WriteEnd())
	return buf.Bytes()
}

func analyzeDiff(t *testing.T, m *RDBAnalysisManager, raw []byte, compare bool) *RDBAnalysisJob {
	t.Helper()
	j, e := m.startUploadStream("sample.rdb", bytes.NewReader(raw), RDBAnalysisOptions{Compare: compare, TopN: 1})
	if e != nil {
		t.Fatal(e)
	}
	v := waitRDBAnalysisJob(t, func() (*RDBAnalysisJob, error) { return m.Get(j.ID) })
	if v.Status != "done" || v.index != nil || len(v.TopBigKeys) != 1 || v.TopBigKeys[0].Key != "top:unchanged" {
		t.Fatal(v)
	}
	return v
}

func TestRDBCompareAPI(t *testing.T) {
	s := openRemoteFetchTopom(t)
	defer s.Close()
	m := s.rdbAnalysis
	api := newApiClient(s)
	url := api.encodeURL("/api/topom/rdb-analysis/compare/%s", api.xauth)
	now := time.Now().Unix()
	q := rdbCompareRequest{Limit: 2}
	for i, name := range []string{"old", "old", "new"} {
		v := analyzeDiff(t, m, diffRDB(t, now-86400*int64(2-i), 8+i*128, name), true)
		if v.IndexStatus != "ready" {
			t.Fatal(v)
		}
		q.Series = append(q.Series, []rdbChoice{{1, v.ID}})
	}
	var v rdbComparison
	postRDBReport(t, url, q, &v)
	if !v.Ordered || len(v.Points) != 3 || v.Points[1].PerDay == nil || *v.Points[1].PerDay != float64(v.Points[1].Change) || v.Change <= 0 || v.KeyChange != 0 || v.Diff == nil {
		t.Fatal(v)
	}
	if v.Diff.Growth.Count != 1 || v.Diff.Growth.Top[0].Key != "growing:key" || v.Diff.Added.Top[0].Key != "new" || v.Diff.Removed.Top[0].Key != "old" {
		t.Fatal(v.Diff)
	}
	postRDBReport(t, url, rdbCompareRequest{Series: q.Series[:1]}, nil)
	postRDBReport(t, url, rdbCompareRequest{Series: [][]rdbChoice{q.Series[0], q.Series[0]}}, nil)
	q.Series[1][0].Group = 2
	postRDBReport(t, url, q, nil)
	q.Series[1][0].Group = 1
	legacy := analyzeDiff(t, m, diffRDB(t, 0, 30, "manual"), false)
	q.Series = append(q.Series, []rdbChoice{{1, legacy.ID}})
	var mixed rdbComparison
	postRDBReport(t, url, q, &mixed)
	if mixed.Diff != nil || mixed.Ordered || mixed.Reason != "index_required" || mixed.Points[3].PerDay != nil {
		t.Fatal(mixed)
	}
	if m.budget.Used() <= 0 {
		t.Fatal("no index")
	}
	for _, row := range q.Series {
		if e := m.Remove(row[0].Job); e != nil {
			t.Fatal(e)
		}
	}
	if m.budget.Used() != 0 {
		t.Fatal("leaked index", m.budget.Used())
	}
}

func TestRDBCompareBudgetAndPrune(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.RDBAnalysisWorkspace = t.TempDir()
	cfg.RDBAnalysisMaxJobsRetained = 1
	cfg.RDBAnalysisCompareMaxSize = -1
	if cfg.Validate() == nil {
		t.Fatal("invalid limit")
	}
	cfg.RDBAnalysisCompareMaxSize = 1024
	m := NewRDBAnalysisManager(cfg)
	defer m.Close()
	data := diffRDB(t, 0, 16, "x")
	a := analyzeDiff(t, m, data, true)
	if a.IndexStatus != "ready" || m.budget.Used() == 0 {
		t.Fatal(a)
	}
	b := analyzeDiff(t, m, data, false)
	if b.IndexStatus != "" || m.budget.Used() != 0 {
		t.Fatal(b)
	}
	m.budget.Limit = 1
	if c := analyzeDiff(t, m, data, true); c.IndexStatus != "limit" || m.budget.Used() != 0 {
		t.Fatal(c)
	}
	m.budget.Limit = 0
	if c := analyzeDiff(t, m, data, true); c.IndexStatus != "disabled" {
		t.Fatal(c)
	}
	m.budget.Limit = 1024
	_ = analyzeDiff(t, m, data, true)
	m.Close()
	if m.budget.Used() != 0 {
		t.Fatal("close leaked space")
	}
}
