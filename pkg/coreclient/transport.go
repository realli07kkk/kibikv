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
	cursors  map[string]*cursor
	bound    bool
	Base     http.RoundTripper
	Hosts    []string
	Sign     Sign
	mu       sync.Mutex
	next     int
	cooldown map[string]time.Time
}

func New(base http.RoundTripper, raw string, sign Sign) (*Transport, error) {
	hosts, err := Endpoints(raw)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &Transport{cursors: map[string]*cursor{}, Base: base, Hosts: hosts, Sign: sign, next: rand.IntN(len(hosts)), cooldown: map[string]time.Time{}}, nil
}
func (t *Transport) order(c *cursor) []string {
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
	hint := c.leader
	if !now.Before(hint.deadline) {
		c.leader = leaderHint{}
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
	name, path := consoleauth.SplitClusterPath(r.URL.Path)
	// 原号回执的版本属于历史操作，不能用当前拓扑的读取下界过滤。
	receiptID, receiptPath := strings.CutPrefix(path, "/api/v1/operations/")
	history := r.Method == http.MethodGet && receiptPath && receiptID != ""
	currentRead := read && name != "" && !history && !strings.HasPrefix(path, "/api/topom/leadership/")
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
	target := t.target(r, name)
	if target == nil {
		return staleRead(r), nil
	}
	list := t.order(target)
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
		lower, active := t.floor(target)
		if !active {
			cancel()
			if unknown {
				break
			}
			return staleRead(r), nil
		}
		if currentRead {
			lower = requireRevision(out, lower)
		}
		if err := sign(out); err != nil {
			if unknown {
				cancel()
				break
			}
			cancel()
			return nil, err
		}
		var probe, previous *legacyModel
		if !read && !unknown && target.identity.ID == "" {
			previous = t.modelAtWrite(target, addr)
		}
		if currentRead && r.Method == http.MethodGet && path == "/api/topom/model" && target.identity.ID == "" {
			probe = &legacyModel{addr: addr, until: time.Now().Add(5 * time.Second)}
			t.replaceModel(target, probe)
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
		if target.identity.ID == "" && (len(resp.Header.Values(consoleauth.ModeHeader)) != 0 || len(resp.Header.Values(consoleauth.OperationHeader)) != 0 || len(resp.Header.Values("X-Kibikv-Revision")) != 0) {
			t.replaceModel(target, nil)
			probe = nil
		}
		rev, revErr := strconv.ParseInt(resp.Header.Get("X-Kibikv-Revision"), 10, 64)
		current, active := t.floor(target)
		if !active || resp.StatusCode == 200 && (!target.matches(resp.Header) ||
			len(resp.Header.Values("X-Kibikv-Revision")) > 1 ||
			resp.Header.Get("X-Kibikv-Revision") != "" && (revErr != nil || rev <= 0) ||
			currentRead && rev < max(current, lower)) {
			resp.Body.Close()
			cancel()
			if !read {
				unknown = true
				continue
			}
			if active && i+1 < len(list) {
				continue
			}
			return staleRead(r), nil
		}
		if unknown || history && resp.StatusCode == http.StatusOK {
			var result models.OperationReceipt
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32769))
			if readErr == nil && len(raw) <= 32768 {
				readErr = json.Unmarshal(raw, &result)
			}
			resp.Body.Close()
			cancel()
			verified := resp.StatusCode == http.StatusOK && readErr == nil && len(raw) <= 32768 && (target.identity.ID == "" || result.ClusterIdentity == target.identity) && result.Name == name && result.Revision > 0 && (rev == 0 || rev == result.Revision)
			if history {
				if !verified || result.ID != receiptID {
					if i+1 < len(list) {
						continue
					}
					return staleRead(r), nil
				}
				// 未知阶段原样返回，由调用方按自身协议解释，绝不推断成功。
				resp.Body = io.NopCloser(bytes.NewReader(raw))
				t.confirm(target, result.Revision, resp.Header)
				return resp, nil
			}
			slotMove := r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/clusters/"+name+"/api/topom/slot-move/")
			valid := result.State == "committed"
			body := []byte(`"OK"`)
			if strings.HasPrefix(path, "/api/topom/tasks/") {
				valid = taskProof(data, result)
				body = raw
			} else if slotMove {
				// 在线迁移首次返回的是受理回执。连接中断后仍应返回原号和当前阶段。
				valid = result.Action == "slot-move" && result.State != ""
				body, _ = json.Marshal(result)
			}
			if verified && valid && result.ID == op && result.Digest == digest {
				resp.Body = io.NopCloser(bytes.NewReader(body))
				resp.ContentLength = int64(len(body))
				resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
				resp.Header.Set(consoleauth.OperationHeader, op)
				resp.Header.Set("X-Kibikv-Revision", strconv.FormatInt(result.Revision, 10))
				t.confirm(target, result.Revision, resp.Header)
				return resp, nil
			}
			continue
		}
		// 连接已发出后只允许按操作 ID 核对。即便收到成功响应头，截断的响应体也不能当作最终结果。
		if !read && resp.StatusCode == http.StatusOK && !t.persistent(target, previous, resp.Header) {
			b, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
			resp.Body.Close()
			cancel()
			if err != nil || len(b) > 65536 || !target.writeProof(path, op, digest, rev, resp.Header, b, data) {
				unknown = true
				continue
			}
			t.confirm(target, rev, resp.Header)
			resp.Body = io.NopCloser(bytes.NewReader(b))
			return resp, nil
		}
		if resp.StatusCode == 503 && (read && i+1 < len(list) || !read && resp.Header.Get("X-Kibikv-Outcome") == "unknown") {
			unknown = !read
			resp.Body.Close()
			cancel()
			continue
		}
		if currentRead && resp.StatusCode == 200 && resp.ContentLength != 0 && r.Method != http.MethodHead && resp.ContentLength <= 1<<20 {
			if rev > 0 {
				h := resp.Header.Clone()
				resp.Body = &observedBody{ReadCloser: resp.Body, expected: resp.ContentLength, confirm: func([]byte) { t.confirm(target, rev, h) }}
			} else if probe != nil {
				resp.Body = &observedBody{ReadCloser: resp.Body, expected: resp.ContentLength, confirm: func(b []byte) { t.observeModel(target, probe, b) }}
			}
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
