package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

var errProxyDraining = errors.New("proxy draining")
var leaseID = regexp.MustCompile("^[a-zA-Z0-9_-]{20,64}$")

type drainLease struct {
	id    string
	until time.Time
}

func (l drainLease) active(now time.Time) bool { return l.id != "" && now.Before(l.until) }

type Drain struct {
	Boot    string `json:"boot"`
	Lease   string `json:"lease"`
	Release bool   `json:"release,omitempty"`
}

type RolloutStatus struct {
	Token       string                   `json:"token"`
	Boot        string                   `json:"boot"`
	Start       string                   `json:"start"`
	Artifact    string                   `json:"artifact"`
	Version     string                   `json:"version"`
	Routes      string                   `json:"routes"`
	Ready       bool                     `json:"ready"`
	PrimaryOnly bool                     `json:"primary_only"`
	Registered  bool                     `json:"registered"`
	ACLEnabled  bool                     `json:"acl_enabled"`
	ACLRevision int64                    `json:"acl_revision"`
	QPS         *QPSLimitStats           `json:"qps,omitempty"`
	Policies    map[string]PolicyVersion `json:"policies,omitempty"`
	Clients     int                      `json:"clients"`
	InFlight    int64                    `json:"in_flight"`
	Draining    bool                     `json:"draining"`
	Expires     int64                    `json:"expires,omitempty"`
}

// 只在启用升级的进程启动时计算一次。运行时磁盘上的路径可能已指向下一版本。
func executableSHA() (string, error) {
	path, e := os.Executable()
	if e != nil {
		return "", e
	}
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RouteDigest 对比实际生效的路由。每轮下发的水位不参与摘要。
func RouteDigest(slots []*models.Slot, primaryOnly bool) string {
	if len(slots) != MaxSlotNum {
		return ""
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	for i, s := range slots {
		if s == nil || s.Id != i || s.Locked || s.MigrateFrom != "" || s.BackendAddr == "" || s.BackendAddrGroupId <= 0 {
			return ""
		}
		v := *s
		v.DispatchEpoch = 0
		v.DispatchSeq = 0
		if primaryOnly {
			v.ReplicaGroups = nil
		}
		if enc.Encode(v) != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (p *Proxy) drain(d *Drain, now time.Time) (RolloutStatus, error) {
	m := &p.router.sessions
	v := RolloutStatus{Token: p.model.Token, Boot: m.boot, Start: p.model.StartTime, Artifact: p.artifactSHA, Version: utils.Version}
	clientSessions.Lock()
	defer clientSessions.Unlock()
	if d != nil {
		if v.Artifact == "" || d.Boot != m.boot || !leaseID.MatchString(d.Lease) ||
			m.drain.active(now) && m.drain.id != d.Lease {
			return v, errors.New("unsupported, changed or busy proxy")
		}
		if d.Release {
			m.drain = drainLease{}
		} else {
			// 编排中断时不永久封住入口。负载均衡的摘流仍由部署程序单独管理。
			m.drain = drainLease{d.Lease, now.Add(3 * time.Minute)}
		}
	}
	if m.drain.active(now) {
		v.Draining = true
		v.Expires = m.drain.until.Unix()
	}
	for _, s := range clientSessions.sessions {
		if s.owner == p.router {
			v.Clients++
		}
	}
	return v, nil
}

func (a *apiServer) Rollout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := a.verifyXAuth(r); err != nil {
		a.writeError(w, err)
		return
	}
	var d *Drain
	if r.Method == http.MethodPut {
		d = new(Drain)
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if e != nil || httpx.DecodeStrictJSON(data, d) != nil {
			a.writeError(w, errors.New("invalid drain request"))
			return
		}
	}
	p := a.proxy
	v, err := p.drain(d, time.Now())
	if err != nil {
		a.writeError(w, err)
		return
	}
	stats := p.Stats(0)
	v.Registered = p.config.EtcdRegisterOnline
	v.Ready = stats.Online && !stats.Closed && !stats.Sentinels.Switched &&
		(!v.Registered || stats.Registration != nil && stats.Registration.Registered && stats.Registration.EstimatedTTL > 0)
	v.PrimaryOnly = stats.Backend.PrimaryOnly
	v.Routes = RouteDigest(p.Slots(), v.PrimaryOnly)
	v.ACLRevision = *stats.ACLRevision
	v.ACLEnabled = *stats.ACLAuthEnabled
	v.Policies = stats.Policies
	v.QPS = stats.QPSLimit
	for i := range p.router.slots {
		v.InFlight += p.router.slots[i].inflightTotal()
	}
	a.writeJSON(w, v)
}

func (c *ApiClient) Rollout(d *Drain) (*RolloutStatus, error) {
	url := c.encodeURL("/api/proxy/rollout/%s", c.xauth)
	v := new(RolloutStatus)
	if d != nil {
		return v, rpc.ApiPutJsonWithTimeout(url, d, v, c.timeout)
	}
	return v, rpc.ApiGetJsonWithTimeout(url, v, c.timeout)
}
