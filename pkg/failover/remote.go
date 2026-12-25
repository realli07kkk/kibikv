package failover

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

// 独立执行服务使用专用双向 TLS 信任域，每个入口只接受一个集群、一个部署版本。
// 外部调用者只能传递控制记录。目录、主机凭据、执行命令和进程对象均由执行端管理。
const authorityPath = "/v1/authority"
const maxEnvelope = 1 << 20
const authorityTimeout = 5 * time.Second

type platformRequest struct {
	RequestID string
	Action    string
	Deadline  int64
	Plan      *models.ControlPlan
	Resources []models.Resource
	Term      models.Term
	Record    *models.Failover
	// 原结构刻意不把 etcd 版本写入存储 JSON，传输时必须独立携带此字段。
	Revision int64
	Expected Proof
	Next     string
}

type platformResponse struct {
	RequestID string
	Digest    [32]byte
	Proof     Proof
}

type Remote struct {
	endpoint  string
	id        models.ClusterIdentity
	transport *http.Transport
}

var _ Platform = (*Remote)(nil)

func NewRemote(endpoint string, id models.ClusterIdentity, cfg *tls.Config) (*Remote, error) {
	u, err := url.Parse(endpoint)
	if err != nil || id.Validate() != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || endpoint != "https://"+u.Host ||
		cfg == nil || cfg.InsecureSkipVerify || cfg.RootCAs == nil || len(cfg.Certificates) == 0 || cfg.ServerName != "" && cfg.ServerName != u.Hostname() {
		return nil, ErrDenied
	}
	conf := cfg.Clone()
	conf.MinVersion = max(tls.VersionTLS12, conf.MinVersion)
	// 直接 RoundTrip，不走系统代理、跳转或自动重试。每次重新验证证书。
	return &Remote{endpoint: endpoint + authorityPath, id: id, transport: &http.Transport{TLSClientConfig: conf, DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192}}, nil
}

func strictPacket(r io.Reader, dst any) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxEnvelope+1))
	if err != nil || len(b) > maxEnvelope {
		return nil, ErrDenied
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return nil, ErrDenied
	}
	return b, nil
}

func (r *Remote) call(ctx context.Context, in platformRequest) (Proof, error) {
	var empty Proof
	if in.Action == "admit" {
		if in.Plan == nil || in.Plan.ClusterIdentity != r.id {
			return empty, ErrDenied
		}
	} else {
		if in.Record == nil || in.Record.ClusterIdentity != r.id || in.Term.ClusterIdentity != r.id {
			return empty, ErrDenied
		}
		in.Revision = in.Record.Revision
	}
	ctx, cancel := context.WithTimeout(ctx, authorityTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	in.Deadline = deadline.UnixMilli()
	in.RequestID = uuid.NewString()
	b, err := json.Marshal(in)
	if err != nil || len(b) > maxEnvelope {
		return empty, ErrDenied
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(b))
	if err != nil {
		return empty, ErrDenied
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	res, err := r.transport.RoundTrip(req)
	if err != nil {
		return empty, models.ErrResultUnknown
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return empty, ErrDenied
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		return empty, models.ErrResultUnknown
	}
	var out platformResponse
	if _, err = strictPacket(res.Body, &out); err != nil || out.RequestID != in.RequestID || out.Digest != sha256.Sum256(b) || ctx.Err() != nil {
		return empty, models.ErrResultUnknown
	}
	switch in.Action {
	case "admit", "preflight", "promote":
		if out.Proof != empty {
			return empty, ErrDenied
		}
	default:
		p := out.Proof
		if !p.Matches(in.Record) || p.Epoch <= 0 || p.Epoch > in.Term.Epoch || p.FenceGeneration <= 0 || p.Revision <= 0 {
			return empty, ErrDenied
		}
		if in.Action != "query" && p.Epoch != in.Term.Epoch {
			return empty, ErrDenied
		}
		if in.Action == "restore" && (p.State != in.Next || p.Revision != in.Expected.Revision+1 || p.FenceGeneration != in.Expected.FenceGeneration) {
			return empty, ErrDenied
		}
	}
	return out.Proof, nil
}
func (r *Remote) Admit(p models.ControlPlan, resources []models.Resource) error {
	_, err := r.call(context.Background(), platformRequest{Action: "admit", Plan: &p, Resources: resources})
	return err
}
func (r *Remote) PreFenceCheck(ctx context.Context, t models.Term, f *models.Failover) error {
	_, err := r.call(ctx, platformRequest{Action: "preflight", Term: t, Record: f})
	return err
}
func (r *Remote) ExecuteFence(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return r.call(ctx, platformRequest{Action: "fence", Term: t, Record: f})
}
func (r *Remote) Query(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return r.call(ctx, platformRequest{Action: "query", Term: t, Record: f})
}
func (r *Remote) Reclaim(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return r.call(ctx, platformRequest{Action: "reclaim", Term: t, Record: f})
}
func (r *Remote) Promote(ctx context.Context, t models.Term, f *models.Failover) error {
	_, err := r.call(ctx, platformRequest{Action: "promote", Term: t, Record: f})
	return err
}
func (r *Remote) Restore(ctx context.Context, t models.Term, f *models.Failover, p Proof, next string) (Proof, error) {
	return r.call(ctx, platformRequest{Action: "restore", Term: t, Record: f, Expected: p, Next: next})
}

// AuthorityHandler 只能挂载在要求验证客户端证书的专用监听器。对端叶证书还须匹配已审批的指纹。
// 不允许客户端扩大部署范围，也不允许它决定执行平台使用的资源映射。
func AuthorityHandler(id models.ClusterIdentity, client [32]byte, a *Authority) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deny := func() { w.WriteHeader(http.StatusForbidden) }
		w.Header().Set("Cache-Control", "no-store")
		if id.Validate() != nil || a == nil || a.Reader == nil || a.Host == nil || a.Dir == "" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 || sha256.Sum256(r.TLS.PeerCertificates[0].Raw) != client ||
			r.Method != http.MethodPost || r.URL.RequestURI() != authorityPath || r.Header.Get("Content-Type") != "application/json" {
			deny()
			return
		}
		var in platformRequest
		raw, err := strictPacket(r.Body, &in)
		until := time.UnixMilli(in.Deadline)
		if err != nil || uuid.Validate(in.RequestID) != nil || time.Until(until) <= 0 || time.Until(until) > authorityTimeout+time.Second {
			deny()
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), until)
		defer cancel()
		var proof Proof
		if in.Action == "admit" {
			if in.Plan == nil || in.Plan.ClusterIdentity != id || in.Plan.ValidatePlan() != nil || in.Record != nil {
				deny()
				return
			}
			err = a.Admit(*in.Plan, in.Resources)
		} else {
			f, t := in.Record, in.Term
			if in.Plan != nil || in.Resources != nil || t.ClusterIdentity != id || f == nil || f.ClusterIdentity != id || t.Epoch <= 0 || f.Epoch <= 0 || in.Action != "preflight" && in.Revision <= 0 {
				deny()
				return
			}
			f.Revision = in.Revision
			switch in.Action {
			case "preflight":
				err = a.PreFenceCheck(ctx, t, f)
			case "fence":
				proof, err = a.ExecuteFence(ctx, t, f)
			case "query":
				proof, err = a.Query(ctx, t, f)
			case "promote":
				err = a.Promote(ctx, t, f)
			case "reclaim":
				proof, err = a.Reclaim(ctx, t, f)
			case "restore":
				proof, err = a.Restore(ctx, t, f, in.Expected, in.Next)
			default:
				deny()
				return
			}
		}
		// 已调用执行端后失败，不能向调用方保证外部动作未发生。
		if err != nil || ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(platformResponse{RequestID: in.RequestID, Digest: sha256.Sum256(raw), Proof: proof})
	})
}
