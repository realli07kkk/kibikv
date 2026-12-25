/* Package coreclient 只管理 Core 原生多地址接入，不参与选主。 */
package coreclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func Endpoints(raw string) ([]string, error) {
	var hosts []string
	for _, addr := range strings.Split(raw, ",") {
		host, port, err := net.SplitHostPort(addr)
		n, e := strconv.ParseUint(port, 10, 16)
		if err != nil || e != nil || n == 0 || host == "" || strings.ContainsAny(addr, " /\\@?#%\r\n\t") {
			return nil, fmt.Errorf("invalid Core endpoint")
		}
		if !slices.Contains(hosts, addr) {
			hosts = append(hosts, addr)
		}
	}
	if len(hosts) == 0 || len(hosts) > 32 {
		return nil, fmt.Errorf("expected 1 to 32 Core endpoints")
	}
	return hosts, nil
}

type Sign func(*http.Request) error
type leaderHint struct {
	addr     string
	epoch    int64
	deadline time.Time
}
type Transport struct {
	leaders  map[string]leaderHint
	Base     http.RoundTripper
	Hosts    []string
	Sign     Sign
	mu       sync.Mutex
	next     int
	cooldown map[string]time.Time
	lower    map[string]int64
}

func New(base http.RoundTripper, raw string, sign Sign) (*Transport, error) {
	hosts, err := Endpoints(raw)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &Transport{leaders: map[string]leaderHint{}, Base: base, Hosts: hosts, Sign: sign, next: rand.IntN(len(hosts)), cooldown: map[string]time.Time{}, lower: map[string]int64{}}, nil
}
func (t *Transport) order(name string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := append(slices.Clone(t.Hosts[t.next:]), t.Hosts[:t.next]...)
	t.next = (t.next + 1) % len(t.Hosts)
	now := time.Now()

	for k, until := range t.cooldown {
		if now.After(until) {
			delete(t.cooldown, k)
		}
	}
	hint := t.leaders[name]
	if !now.Before(hint.deadline) {
		delete(t.leaders, name)
		hint = leaderHint{}
	}
	slices.SortStableFunc(list, func(a, b string) int {
		if d := t.cooldown[a].Compare(t.cooldown[b]); d != 0 {
			return d
		}
		if a == b {
			return 0
		}
		if a == hint.addr {
			return -1
		}
		if b == hint.addr {
			return 1
		}
		return 0
	})
	return list[:min(len(list), 3)]
}

type signerKey struct{}

func WithSigner(r *http.Request, s Sign) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), signerKey{}, s))
}
func (t *Transport) signer(r *http.Request) Sign {
	if f, ok := r.Context().Value(signerKey{}).(Sign); ok {
		return f
	}
	return t.Sign
}

func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	name, _ := consoleauth.SplitClusterPath(r.URL.Path)
	sign := t.signer(r)
	if sign == nil || (name == "" && r.URL.Path != "/api/v1/clusters") {
		return nil, fmt.Errorf("signed Core target required")
	}
	var data []byte
	if r.Body != nil {
		defer r.Body.Close()
		b, err := io.ReadAll(io.LimitReader(r.Body, (8<<20)+1))
		if err != nil || len(b) > 8<<20 {
			return nil, fmt.Errorf("invalid management body")
		}
		data = b
	}
	op := r.Header.Get(consoleauth.OperationHeader)
	if !read && op == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		op = id.String()
	}
	if op != "" {
		u, err := uuid.Parse(op)
		if err != nil || u.String() != op || u.Version() != 7 {
			return nil, fmt.Errorf("invalid operation id")
		}
	}
	digest := consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), data)
	list := t.order(name)
	deadline := time.Now().Add(10 * time.Second)
	if limit, ok := r.Context().Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	var last error
	unknown := false
	for i, addr := range list {
		if err := r.Context().Err(); err != nil {
			last = err
			break
		}
		left := time.Until(deadline)
		if left <= 0 {
			last = context.DeadlineExceeded
			break
		}
		// 超时不超过本轮剩余时间，给下一个地址保留连接预算。
		timeout := left
		if i+1 < len(list) {
			timeout = left / time.Duration(len(list)-i)
		}
		ctx, cancel := context.WithDeadline(r.Context(), deadline.Add(timeout-left))
		var connected atomic.Bool
		tr := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		out := r.Clone(httptrace.WithClientTrace(ctx, tr))
		out.URL.Host = addr
		out.Host = addr
		out.Header.Del(consoleauth.HopHeader)
		out.Header.Del("Idempotency-Key")
		out.Header.Del("X-Idempotency-Key")
		out.GetBody = nil
		out.Body = nil
		if unknown {
			out.Method = http.MethodGet
			out.URL.Path = "/clusters/" + name + "/api/v1/operations/" + op
			out.URL.RawPath, out.URL.RawQuery = "", ""
			out.ContentLength = 0
			out.Header.Del("Content-Length")
			out.Header.Del(consoleauth.OperationHeader)
		} else if !read {
			out.Header.Set(consoleauth.OperationHeader, op)
			out.Body = io.NopCloser(bytes.NewReader(data))
			out.ContentLength = int64(len(data))
		}
		t.mu.Lock()
		lower := t.lower[name]
		t.mu.Unlock()
		if lower > 0 && read && !out.URL.Query().Has("min_revision") && out.Header.Get(consoleauth.RevisionHeader) == "" {
			out.Header.Set(consoleauth.RevisionHeader, strconv.FormatInt(lower, 10))
		}
		if err := sign(out); err != nil {
			cancel()
			return nil, err
		}
		resp, err := t.Base.RoundTrip(out)
		if err != nil {
			cancel()
			last = err
			var certErr *tls.CertificateVerificationError
			if errors.As(err, &certErr) {
				if unknown {
					break
				}
				return nil, err
			}
			var ne *net.OpError
			_, standard := t.Base.(*http.Transport)
			dialFailed := errors.As(err, &ne) && ne.Op == "dial"
			beforeSend := !connected.Load() && (dialFailed || standard && errors.Is(err, context.DeadlineExceeded))
			if !read && !beforeSend {
				unknown = true
			}
			if beforeSend {
				t.mu.Lock()
				t.cooldown[addr] = time.Now().Add(2 * time.Second)
				t.mu.Unlock()
			}
			continue
		}
		// 只在预置池里短暂优先选择已确认的 Master，响应头永远不能扩展受信地址。
		if addr := resp.Header.Get("X-Kibikv-Leader"); name != "" && resp.StatusCode == 200 && slices.Contains(t.Hosts, addr) {
			epoch, _ := strconv.ParseInt(resp.Header.Get("X-Kibikv-Epoch"), 10, 64)
			t.mu.Lock()
			if epoch > 0 && epoch >= t.leaders[name].epoch {
				t.leaders[name] = leaderHint{addr, epoch, time.Now().Add(5 * time.Second)}
			}
			t.mu.Unlock()
		}
		if rev, _ := strconv.ParseInt(resp.Header.Get("X-Kibikv-Revision"), 10, 64); resp.StatusCode == 200 && rev > 0 {
			t.mu.Lock()
			t.lower[name] = max(t.lower[name], rev)
			t.mu.Unlock()
		}
		if unknown {
			var result models.OperationReceipt
			err = json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&result)
			resp.Body.Close()
			cancel()
			slotMove := r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/clusters/"+name+"/api/topom/slot-move/")
			valid := result.State == "committed"
			body := []byte(`"OK"`)
			if slotMove {
				// 在线迁移首次返回的是受理回执。连接中断后仍应返回原号和当前阶段。
				valid = result.Action == "slot-move" && result.State != ""
				body, _ = json.Marshal(result)
			}
			if resp.StatusCode == 200 && err == nil && valid && result.ID == op && result.Name == name && result.Digest == digest && result.Revision > 0 {
				resp.Body = io.NopCloser(bytes.NewReader(body))
				resp.ContentLength = int64(len(body))
				resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
				resp.Header.Set(consoleauth.OperationHeader, op)
				resp.Header.Set("X-Kibikv-Revision", strconv.FormatInt(result.Revision, 10))
				t.mu.Lock()
				t.lower[name] = max(t.lower[name], result.Revision)
				t.mu.Unlock()
				return resp, nil
			}
			continue
		}
		// 连接已发出后只允许按操作 ID 核对。即便收到成功响应头，截断的响应体也不能当作最终结果。
		if !read && resp.StatusCode == http.StatusOK && resp.Header.Get(consoleauth.OperationHeader) == op {
			b, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
			resp.Body.Close()
			cancel()
			if err != nil || len(b) > 65536 || !json.Valid(b) {
				unknown = true
				continue
			}
			resp.Body = io.NopCloser(bytes.NewReader(b))
			return resp, nil
		}
		if resp.StatusCode == 503 && (read && i+1 < len(list) || !read && resp.Header.Get("X-Kibikv-Outcome") == "unknown") {
			unknown = !read
			resp.Body.Close()
			cancel()
			continue
		}
		resp.Body = &responseBody{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}
	if unknown {
		// 让 Console 和命令行都能拿到原操作 ID，未查到不能当作未执行。
		b := fmt.Sprintf(`{"error":"outcome_unknown","operation_id":%q}`, op)
		h := make(http.Header)
		h.Set(consoleauth.OperationHeader, op)
		h.Set("X-Kibikv-Outcome", "unknown")
		h.Set("Content-Type", "application/json")
		return &http.Response{Request: r, StatusCode: 503, Status: "503 Service Unavailable", Header: h, Body: io.NopCloser(strings.NewReader(b)), ContentLength: int64(len(b))}, nil
	}
	if last == nil {
		last = fmt.Errorf("no available Core endpoint")
	}
	return nil, last
}

type responseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *responseBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }
