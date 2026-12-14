package tlsconfig

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

type Profile struct {
	Scope      string  `json:"scope"`
	Enabled    bool    `json:"enabled"`
	Trust      string  `json:"trust,omitempty"`
	Generation string  `json:"generation,omitempty"`
	Client     *Status `json:"client,omitempty"`
}

func (z *loadedPeer) profile(scope string) Profile {
	if z == nil {
		return Profile{Scope: scope}
	}
	return Profile{Scope: scope, Enabled: true, Trust: z.trust, Generation: z.generation, Client: certificateStatus(z.cfg)}
}

type Peers map[string]Peer

type Rotation struct {
	Action  string `json:"action"`
	Scope   string `json:"scope"`
	Before  string `json:"before"`
	Checked int64  `json:"checked_at,omitempty"`
	Proof   string `json:"proof,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}
type Probe struct {
	Address  string  `json:"address"`
	Status   string  `json:"status"`
	Protocol string  `json:"protocol,omitempty"`
	Server   *Status `json:"server,omitempty"`
}
type RotationResult struct {
	Profiles  []Profile `json:"profiles"`
	Candidate *Profile  `json:"candidate,omitempty"`
	Probes    []Probe   `json:"probes,omitempty"`
	Ready     bool      `json:"ready"`
	Applied   bool      `json:"applied"`
	Checked   int64     `json:"checked_at,omitempty"`
	Proof     string    `json:"proof,omitempty"`
}

func (o Outbound) Peers() Peers { return Peers{"backend": o.BackendTLS(), "sentinel": o.SentinelTLS()} }
func (ps Peers) report() []Profile {
	var list []Profile
	for _, name := range slices.Sorted(maps.Keys(ps)) {
		p := ps[name]
		var active *loadedPeer
		if p.current != nil {
			active = p.current.Load()
		}
		list = append(list, active.profile(name))
	}
	return list
}
func distinct(addrs []string) []string {
	values := slices.Clone(addrs)
	slices.Sort(values)
	return slices.DeleteFunc(slices.Compact(values), func(s string) bool { return s == "" })
}

// Rotate 仅接受已配置的域和由进程实时解析的目标。重新握手且证书、地址和
// 文件摘要与预检相同才更新单个域，旧连接仍持有自己的配置。
func (ps Peers) Rotate(ctx context.Context, q *Rotation, targets func(string) []string) (*RotationResult, error) {
	v := &RotationResult{Profiles: ps.report()}
	if q == nil {
		return v, nil
	}
	p, ok := ps[q.Scope]
	if !ok || p.current == nil {
		return nil, fmt.Errorf("outbound TLS scope unavailable")
	}
	previous := p.current.Load()
	now := time.Now().Unix()
	if q.Before != previous.generation {
		return nil, fmt.Errorf("TLS profile changed, refresh first")
	}
	switch q.Action {
	case "probe":
		if q.Checked != 0 || q.Proof != "" || q.Confirm != "" {
			return nil, fmt.Errorf("invalid probe request")
		}
		v.Checked = now
	case "reload":
		if q.Confirm != "RELOAD" || len(q.Proof) != 64 || q.Checked > now || now-q.Checked > 300 {
			return nil, fmt.Errorf("fresh TLS probe and confirmation required")
		}
		v.Checked = q.Checked
	default:
		return nil, fmt.Errorf("invalid TLS operation")
	}
	candidate, e := p.Ready()
	if e != nil {
		return nil, e
	}
	next := candidate.current.Load()
	profile := next.profile(q.Scope)
	v.Candidate = &profile
	addrs := distinct(targets(q.Scope))
	if len(addrs) == 0 || len(addrs) > 512 {
		return nil, fmt.Errorf("TLS verification requires 1 to 512 configured endpoints")
	}
	v.Probes = make([]Probe, len(addrs))
	var wg sync.WaitGroup
	work := make(chan int, len(addrs))
	for i := range addrs {
		work <- i
	}
	close(work)
	for range min(8, len(addrs)) {
		wg.Go(func() {
			for i := range work {
				if ctx.Err() != nil {
					return
				}
				v.Probes[i] = candidate.probe(ctx, addrs[i])
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil || !slices.Equal(addrs, distinct(targets(q.Scope))) || previous != p.current.Load() {
		return nil, fmt.Errorf("TLS probe timed out or targets changed")
	}
	for _, probe := range v.Probes {
		if probe.Status != "ok" {
			return v, nil
		}
	}
	b, _ := json.Marshal([]any{q.Scope, previous.generation, next.generation, v.Checked, v.Probes})
	digest := sha256.Sum256(b)
	v.Proof = hex.EncodeToString(digest[:])
	v.Ready = true
	if q.Action == "probe" {
		return v, nil
	}
	if v.Proof != q.Proof || !p.current.CompareAndSwap(previous, next) {
		return nil, fmt.Errorf("TLS files or endpoints changed, probe again")
	}
	v.Applied = true
	v.Profiles = ps.report()
	return v, nil
}

// 发送无凭据 PING，确认服务端已接受 TLS 1.3 客户端身份。禁止发送密码或返回原始错误文本。
func (p Peer) probe(parent context.Context, addr string) Probe {
	v := Probe{Address: addr, Status: "unreachable"}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	sock, e := p.Dial(ctx, &net.Dialer{Timeout: 3 * time.Second}, "tcp", addr)
	if e != nil {
		var verify *tls.CertificateVerificationError
		var host x509.HostnameError
		if errors.As(e, &host) {
			v.Status = "hostname"
		} else if errors.As(e, &verify) {
			v.Status = "untrusted"
		}
		return v
	}
	defer sock.Close()
	stop := context.AfterFunc(ctx, func() { _ = sock.Close() })
	defer stop()
	state := sock.(*tls.Conn).ConnectionState()
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return v
	}
	cert := state.PeerCertificates[0]
	sum := sha256.Sum256(cert.Raw)
	v.Protocol = tls.VersionName(state.Version)
	v.Server = &Status{ExpiresAt: cert.NotAfter.UnixMilli(), Fingerprint: hex.EncodeToString(sum[:])}
	v.Status = "protocol"
	if _, e = io.WriteString(sock, "*1\r\n$4\r\nPING\r\n"); e != nil {
		return v
	}
	line, e := bufio.NewReaderSize(sock, 1024).ReadSlice('\n')
	if e == nil && (string(line) == "+PONG\r\n" || strings.HasPrefix(string(line), "-NOAUTH ") || strings.HasPrefix(string(line), "-NOPERM ")) {
		v.Status = "ok"
	}
	return v
}
