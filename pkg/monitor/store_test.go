package monitor

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRetentionAndReporting(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1900000200, 0)
	open := func(product string) *Store {
		s, e := Open(dir, product, 30, 2<<20, now)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	s := open("one")
	for i, delta := range []int64{-31 * 86400, -29 * 86400, -86400, -86380, -86360, -3600, -3590, -5, 0} {
		f := NewFrame(now.Unix() + delta)
		f.Set("proxy/a", "qps", float64(i))
		f.Set("proxy/b", "qps", float64(i+10))
		f.Set("proxy/=unsafe", "qps", -1)
		if delta == -86360 || delta == -3590 {
			f.Event("unavailable", "server/one", "probe")
		}
		if e := s.Append(f); e != nil {
			t.Fatal(e)
		}
	}
	if open("two").Status().Frames != 0 {
		t.Fatal("cross product")
	}
	s = open("one")
	if st := s.Status(); st.Frames != 7 || st.Oldest != now.Unix()-29*86400 {
		t.Fatal(st, s.files)
	}
	f, e := s.Snapshot(now.Unix() - 4)
	if e != nil || f.At != now.Unix()-5 {
		t.Fatal(f, e)
	}
	if s.Append(f) == nil {
		t.Fatal("non increasing")
	}
	var out bytes.Buffer
	f.Prometheus(&out, "test")
	if !strings.Contains(out.String(), `codis_qps{product="test",scope="proxy",resource="a"} 7`) {
		t.Fatal(out.String())
	}
	q, e := Parse(url.Values{"range": {"1h"}, "scope": {"proxy"}, "compare": {"day"}, "top": {"1"}}, now)
	if e != nil {
		t.Fatal(e)
	}
	v, e := s.Query(t.Context(), q)
	if e != nil || len(v.Rows) != 1 || v.Rows[0].Name != "b" || v.Rows[0].Peak != 18 || len(v.Rows[0].Compare) != 1 ||
		v.Rows[0].Compare[0][1] != 12 || len(v.Events) != 1 {
		t.Fatal(v, e)
	}
	q.Names = []string{"=unsafe", "a"}
	v, e = s.Query(t.Context(), q)
	if e != nil || len(v.Rows) != 2 {
		t.Fatal(v, e)
	}
	out.Reset()
	if e := v.CSV(&out); e != nil || !strings.Contains(out.String(), "'=unsafe") || !strings.Contains(out.String(), "compare") {
		t.Fatal(out.String(), e)
	}
	if e := os.WriteFile(s.files[len(s.files)-1].path, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	v, e = s.Query(t.Context(), q)
	if e != nil || v.Missing == 0 || len(v.Rows) == 0 {
		t.Fatal(v, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := s.Query(ctx, q); e == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestStorageLimits(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	s, e := Open(dir, "x", 1, 1<<20, now)
	if e != nil {
		t.Fatal(e)
	}
	other := filepath.Join(s.dir, "unrelated")
	if e := os.WriteFile(other, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	for i := range 3 {
		if e := os.WriteFile(filepath.Join(s.dir, fileName(now.Unix()-int64(i), 1)), make([]byte, 500000), 0600); e != nil {
			t.Fatal(e)
		}
	}
	s, e = Open(dir, "x", 1, 1<<20, now)
	if e != nil || s.Status().Frames != 2 || s.Status().Bytes > 1<<20 {
		t.Fatal(s, e)
	}
	if _, e := os.Stat(other); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"range=2y", "from=1&to=10&points=-1", "from=11&to=1", "metric=a/b", "compare=unknown", "top=200", "scope=../a"} {
		v, _ := url.ParseQuery(bad)
		if _, e := Parse(v, now); e == nil {
			t.Fatal(bad)
		}
	}
	for span := range ranges {
		q, e := Parse(url.Values{"range": {span}}, now)
		if e != nil || q.To-q.From != ranges[span] {
			t.Fatal(span, e)
		}
	}
}

func TestConcurrentAppend(t *testing.T) {
	now := time.Now()
	s, e := Open(t.TempDir(), "x", 30, 2<<20, now)
	if e != nil {
		t.Fatal(e)
	}
	q, _ := Parse(nil, now)
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; i < 12; i++ {
			f := NewFrame(now.Unix() - 30 + int64(i))
			f.Set("cluster/total", "qps", float64(i))
			if err := s.Append(f); err != nil {
				t.Error(err)
			}
		}
	})
	for range 2 {
		wg.Go(func() {
			for range 15 {
				if _, e := s.Query(t.Context(), q); e != nil {
					t.Error(e)
				}
			}
		})
	}
	wg.Wait()
}

func TestVisitRecentDuringPrune(t *testing.T) {
	now := time.Now()
	s, err := Open(t.TempDir(), "test", 1, 2<<20, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int64{30, 20, 10} {
		if err := s.Append(NewFrame(now.Unix() - delta)); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	err = s.VisitRecent(t.Context(), now.Unix()-60, now.Unix(), 12, func(*Frame) bool {
		n++
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.prune(now.Unix() + 86400); err != nil {
			t.Fatal(err)
		}
		return true
	})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
