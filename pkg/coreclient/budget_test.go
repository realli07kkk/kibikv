package coreclient

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestShortStopReceiptBudget(t *testing.T) {
	for _, tc := range []struct {
		name, hosts string
		early       bool
		want        int
	}{
		{"slow", "a:1,b:2", false, 2}, {"refused", "a:1,b:2", true, 2}, {"alone", "a:1", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			end, _ := ctx.Deadline()
			calls := 0
			var id string
			base := transportFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				dl, ok := r.Context().Deadline()
				if !ok || dl.After(end) || r.Method != "PUT" {
					t.Fatal("invalid attempt", r.Method, dl)
				}
				if calls == 1 {
					id = r.Header.Get("X-Kibikv-Operation")
					if tc.want == 1 && !dl.Equal(end) {
						t.Fatal("single address budget shortened")
					}
					if !tc.early {
						<-r.Context().Done()
					}
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
				}
				if time.Until(dl) < 100*time.Millisecond || id == "" || id != r.Header.Get("X-Kibikv-Operation") {
					t.Fatal("no real budget or changed operation")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"X-Kibikv-Operation": {id}, "X-Kibikv-Revision": {"123"}}, Body: io.NopCloser(strings.NewReader(`"OK"`))}, nil
			})
			tr, err := New(base, tc.hosts, func(*http.Request) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			r, _ := http.NewRequestWithContext(ctx, "PUT", "http://a:1/clusters/orders/api/topom/proxy/stopped/test", nil)
			res, err := tr.RoundTrip(r)
			if res != nil {
				res.Body.Close()
			}
			if calls != tc.want || tc.want == 2 && (err != nil || res.StatusCode != 200) || tc.want == 1 && err == nil {
				t.Fatalf("calls %d err %v", calls, err)
			}
		})
	}
}

// 标准 HTTP 传输在等待连接期间超时，可能只返回 context.DeadlineExceeded。
func TestShortBudgetStandardTransport(t *testing.T) {
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" {
			t.Error("write became query")
		}
		writes.Add(1)
		w.Header().Set("X-Kibikv-Operation", r.Header.Get("X-Kibikv-Operation"))
		w.Header().Set("X-Kibikv-Revision", "123")
		w.WriteHeader(200)
		io.WriteString(w, `"OK"`)
	}))
	defer srv.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	base.Proxy = nil
	done := make(chan struct{})
	defer close(done)
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "127.0.0.1:1" {
			select {
			case <-done:
			case <-ctx.Done():
			}
			return nil, context.DeadlineExceeded
		}
		return new(net.Dialer).DialContext(ctx, network, addr)
	}
	tr, err := New(base, "127.0.0.1:1,"+srv.Listener.Addr().String(), func(*http.Request) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	tr.next = 0
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "PUT", srv.URL+"/clusters/orders/api/topom/proxy/stopped/auth", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || writes.Load() != 1 {
		t.Fatal(resp.StatusCode, writes.Load())
	}
}
