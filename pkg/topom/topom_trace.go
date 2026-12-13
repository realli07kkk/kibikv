package topom

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type traceControl struct {
	mu                sync.Mutex
	capture, topology string
}
type traceTarget struct {
	proxy.TracePolicy
	Token string `json:"token,omitempty"`
}
type traceSource struct {
	proxy.TraceSnapshot
	Token   string `json:"token"`
	Address string `json:"address"`
	Status  string `json:"status"`
}
type clusterTrace struct {
	proxy.TraceRecord
	Proxy     string `json:"proxy"`
	CaptureID string `json:"capture_id"`
}
type traceView struct {
	At         int64          `json:"at"`
	Responded  int            `json:"responded"`
	Active     int            `json:"active"`
	Comparable bool           `json:"comparable"`
	CaptureID  string         `json:"capture_id,omitempty"`
	Proxies    []traceSource  `json:"proxies"`
	Records    []clusterTrace `json:"records"`
	Truncated  int            `json:"truncated"`
}

func (s *Topom) requestTrace(p *traceTarget) (*traceView, error) {
	if p != nil {
		if err := p.Validate(); err != nil {
			return nil, err
		}
	}
	// 仅串行化临时采集的管理操作，不持有拓扑锁。
	if !s.trace.mu.TryLock() {
		return nil, fmt.Errorf("trace collection busy")
	}
	defer s.trace.mu.Unlock()
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	digest := topologyDigest(snap)
	var capture *proxy.TraceCapture
	if p != nil {
		if p.Token != "" && snap.proxy[p.Token] == nil {
			return nil, fmt.Errorf("unknown trace proxy")
		}
		capture = &proxy.TraceCapture{TracePolicy: p.TracePolicy}
		if p.Operation == "start" {
			var salt [32]byte
			if _, err = rand.Read(salt[:]); err != nil {
				return nil, err
			}
			capture.Salt = hex.EncodeToString(salt[:])
			s.trace.capture = proxy.TrafficFingerprint(salt, nil)
			s.trace.topology = digest
		}
	}
	v := &traceView{At: time.Now().UnixMilli(), CaptureID: s.trace.capture, Comparable: len(tokens) > 0 && digest == s.trace.topology}
	var recordsMu sync.Mutex
	results := collectDiagnostic(tokens, func(token string, timeout time.Duration) *traceSource {
		node := snap.proxy[token]
		cli := s.newProxyClient(node)
		cli.SetTimeout(timeout)
		action := capture
		if p != nil && p.Token != "" && p.Token != token {
			action = nil
		}
		row := &traceSource{Address: node.ProxyAddr, Token: token, Status: "unavailable"}
		x, err := cli.Trace(action)
		if err != nil || len(x.Records) > proxy.MaxTraceRecords {
			return row
		}
		row.TraceSnapshot = *x
		row.Records = nil
		switch {
		case x.CaptureID == "":
			row.Status = "disabled"
		case !x.Active:
			row.Status = "expired"
		case x.CaptureID != v.CaptureID:
			row.Status = "different_capture"
		default:
			row.Status = "active"
		}
		recordsMu.Lock()
		defer recordsMu.Unlock()
		for _, r := range x.Records {
			v.Records = append(v.Records, clusterTrace{r, node.ProxyAddr, x.CaptureID})
		}
		slices.SortFunc(v.Records, func(a, b clusterTrace) int {
			return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(a.Proxy, b.Proxy), cmp.Compare(b.Sequence, a.Sequence))
		})
		if len(v.Records) > proxy.MaxTraceRecords {
			v.Truncated += len(v.Records) - proxy.MaxTraceRecords
			clear(v.Records[proxy.MaxTraceRecords:])
			v.Records = v.Records[:proxy.MaxTraceRecords]
		}
		return row
	})
	var first *traceSource
	var starts sampleTimeRange
	for _, token := range tokens {
		row := results[token]
		if row == nil {
			row = &traceSource{Token: token, Address: snap.proxy[token].ProxyAddr, Status: "timeout"}
		}
		v.Proxies = append(v.Proxies, *row)
		if row.Status != "timeout" && row.Status != "unavailable" {
			v.Responded++
		}
		if row.Active {
			v.Active++
		}
		if first == nil {
			first = row
		}
		starts.add(row.StartedAt)
		if row.Status != "active" || row.TopologyChanged || row.Dropped != 0 || row.Overwritten != 0 || row.TrafficPolicy != first.TrafficPolicy {
			v.Comparable = false
		}
	}
	if v.Truncated > 0 || !starts.aligned(3000) {
		v.Comparable = false
	}
	if p != nil {
		s.recordEvent("diagnostics", clusterResource, "trace "+p.Operation)
		if p.Operation == "stop" && p.Token == "" && v.Active == 0 && v.Responded == len(tokens) {
			s.trace.capture = ""
			v.CaptureID = ""
		}
	}
	return v, nil
}
func (s *apiServer) Trace(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var action *traceTarget
	if req.Method == http.MethodPut {
		b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 8192))
		action = new(traceTarget)
		if err != nil || httpx.DecodeStrictJSON(b, action) != nil {
			s.writeError(w, fmt.Errorf("invalid trace policy"))
			return
		}
	}
	v, err := s.topom.requestTrace(action)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, v)
}
