// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"time"

	_ "net/http/pprof"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type apiServer struct {
	proxy *Proxy
}

// newApiServer builds the admin HTTP handler from Go 1.22+ http.ServeMux
// method/path patterns. Handlers are plain http.HandlerFuncs: path parameters
// come from Request.PathValue and responses use http.ResponseWriter.
func newApiServer(p *Proxy) http.Handler {
	api := &apiServer{proxy: p}

	r := httpx.NewRouter()
	r.Get(httpx.Root, api.RedirectToOverview)
	// martini's "/debug/**" did not match "/debug", so keep the 404 instead of
	// letting ServeMux redirect "/debug" to "/debug/".
	r.NotFound("/debug")
	r.Any("/debug/{rest...}", utils.ServeDebugHTTP)

	api.registerProxyRoutes(r)
	return httpx.Chain(r,
		httpx.Recovery(),
		p.controlRequests,
		httpx.AuditLog(p, p.XAuth),
		p.auditLog().Middleware(p.auditState),
		httpx.Gzip(),
		httpx.ContentType("application/json; charset=utf-8"),
	)
}

type proxyRoutes interface {
	Get(string, http.HandlerFunc)
	Put(string, http.HandlerFunc)
}

func (api *apiServer) registerProxyRoutes(r proxyRoutes) {
	r.Get("/proxy", api.Overview)
	r.Get("/proxy/model", api.Model)
	r.Get("/proxy/stats", api.StatsNoXAuth)
	r.Get("/proxy/slots", api.SlotsNoXAuth)

	r.Get("/api/proxy/model", api.Model)
	r.Get("/api/proxy/auth-guard/{xauth}", api.AuthGuard)
	r.Put("/api/proxy/auth-guard/{xauth}", api.AuthGuard)
	r.Get("/api/proxy/audit/{xauth}", api.Audit)
	r.Put("/api/proxy/audit/{xauth}", api.Audit)
	r.Get("/api/proxy/xping/{xauth}", api.XPing)
	r.Get("/api/proxy/peer-tls/{xauth}", api.PeerTLS)
	r.Put("/api/proxy/peer-tls/{xauth}", api.PeerTLS)
	r.Get("/api/proxy/rollout/{xauth}", api.Rollout)
	r.Put("/api/proxy/rollout/{xauth}", api.Rollout)
	r.Get("/api/proxy/stats/{xauth}", api.Stats)
	r.Get("/api/proxy/stats/{xauth}/{flags}", api.Stats)
	r.Get("/api/proxy/slots/{xauth}", api.Slots)
	r.Put("/api/proxy/start/{xauth}", api.Start)
	r.Put("/api/proxy/stats/reset/{xauth}", api.ResetStats)
	r.Put("/api/proxy/forcegc/{xauth}", api.ForceGC)
	r.Put("/api/proxy/shutdown/{xauth}", api.Shutdown)
	r.Put("/api/proxy/loglevel/{xauth}/{value}", api.LogLevel)
	r.Put("/api/proxy/fillslots/{xauth}", api.FillSlots)
	r.Put("/api/proxy/sentinels/{xauth}", api.SetSentinels)
	r.Put("/api/proxy/sentinels/{xauth}/rewatch", api.RewatchSentinels)
	r.Put("/api/proxy/acl/{xauth}", api.SetACL)
	r.Put("/api/proxy/qps-limit/{xauth}", api.SetQPSLimit)
	r.Get("/api/proxy/policies/{xauth}/{kind}", api.Policy)
	r.Put("/api/proxy/policies/{xauth}/{kind}", api.Policy)
	r.Put("/api/proxy/read-routing/samples/{xauth}", api.ReplicaSamples)
	r.Put("/api/proxy/auto-cache/lease/{xauth}", api.AutoCacheLease)
	r.Get("/api/proxy/cache-entries/{xauth}", api.CacheEntries)
	r.Get("/api/proxy/cache-rules/{xauth}", api.CacheRules)
	r.Put("/api/proxy/cache-rules/{xauth}", api.CacheRules)
	r.Get("/api/proxy/sessions/{xauth}", api.Sessions)
	r.Put("/api/proxy/sessions/close/{xauth}", api.Disconnect)
	r.Get("/api/proxy/monitor/{xauth}", api.Monitor)
	r.Get("/api/proxy/trace/{xauth}", api.Trace)
	r.Put("/api/proxy/trace/{xauth}", api.Trace)
	r.Get("/api/proxy/traffic/{xauth}", api.Traffic)
	r.Put("/api/proxy/traffic/memory/{xauth}", api.CheckMemory)
	r.Put("/api/proxy/traffic/{xauth}", api.Traffic)
	r.Get("/api/proxy/latency/{xauth}", api.Latency)
	r.Put("/api/proxy/latency/{xauth}", api.Latency)
	r.Put("/api/proxy/hot-key-cache/invalidate/{xauth}", api.HotKeyCacheInvalidate)
}

func (s *apiServer) verifyXAuth(req *http.Request) error {
	if s.proxy.IsClosed() {
		return ErrClosedProxy
	}
	xauth := req.PathValue("xauth")
	if xauth == "" {
		return errors.New("missing xauth, please check product name & auth")
	}
	if !rpc.ConstantTimeCompareString(xauth, s.proxy.XAuth()) {
		return errors.New("invalid xauth, please check product name & auth")
	}
	return nil
}

// writeError writes the legacy 800 response used by the codis admin API.
func (s *apiServer) writeError(w http.ResponseWriter, err error) {
	status, body := rpc.ApiResponseError(err)
	httpx.WriteResponse(w, status, body)
}

func (s *apiServer) writeJSON(w http.ResponseWriter, v any) {
	status, body := rpc.ApiResponseJson(v)
	httpx.WriteResponse(w, status, body)
}

func (s *apiServer) RedirectToOverview(w http.ResponseWriter, req *http.Request) {
	http.Redirect(w, req, "/proxy", http.StatusFound)
}

func (s *apiServer) Overview(w http.ResponseWriter, req *http.Request) {
	s.writeJSON(w, s.proxy.Overview(StatsFull))
}

func (s *apiServer) Model(w http.ResponseWriter, req *http.Request) {
	s.writeJSON(w, s.proxy.Model())
}

func (s *apiServer) StatsNoXAuth(w http.ResponseWriter, req *http.Request) {
	s.writeJSON(w, s.proxy.Stats(StatsFull))
}

func (s *apiServer) SlotsNoXAuth(w http.ResponseWriter, req *http.Request) {
	s.writeJSON(w, s.proxy.Slots())
}

func (s *apiServer) XPing(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) Stats(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var flags StatsFlags
	if v := req.PathValue("flags"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			s.writeError(w, err)
			return
		}
		flags = StatsFlags(n)
	}
	s.writeJSON(w, s.proxy.Stats(flags))
}

func (s *apiServer) Slots(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, s.proxy.Slots())
}

func (s *apiServer) Start(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if addr := req.URL.Query().Get("dashboard"); addr != "" {
		s.proxy.SetTopomAdminAddr(addr)
	}
	if err := s.proxy.Start(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ResetStats(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.proxy.ResetStats()
	s.writeJSON(w, "OK")
}

func (s *apiServer) ForceGC(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	runtime.GC()
	s.writeJSON(w, "OK")
}

func (s *apiServer) LogLevel(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	v := req.PathValue("value")
	if v == "" {
		s.writeError(w, errors.New("missing loglevel"))
		return
	}
	if !log.SetLevelString(v) {
		s.writeError(w, errors.New("invalid loglevel"))
		return
	}
	log.Warnf("set loglevel to %s", v)
	s.writeJSON(w, "OK")
}

func (s *apiServer) Shutdown(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.proxy.router.audit.log.AcceptedShutdown(req)
	if err := s.proxy.Close(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) FillSlots(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var slots []*models.Slot
	httpx.BindJSON(req, &slots)
	if err := s.proxy.FillSlots(slots); err != nil {
		s.writeError(w, err)
		return
	}
	if req.URL.Query().Get("receipt") == "1" && len(slots) > 0 {
		receipt, err := s.proxy.router.routeReceipt(slots)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, receipt)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SetSentinels(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var sentinel models.Sentinel
	httpx.BindJSON(req, &sentinel)
	if err := s.proxy.SetSentinels(sentinel.Servers); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) RewatchSentinels(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.proxy.RewatchSentinels(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SetACL(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var acl models.ACL
	if err := httpx.DecodeACLJSON(http.MaxBytesReader(w, req.Body, 8<<20), &acl, "revision"); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.proxy.SetACL(&acl); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) CacheRules(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var u *CacheRuleChange
	if req.Method == http.MethodPut {
		u = new(CacheRuleChange)
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), u, "operation", "expected_revision", "id", "db", "accept_stale"); err != nil {
			s.writeError(w, err)
			return
		}
	}
	var salt *[32]byte
	if text := req.URL.Query().Get("challenge"); text != "" {
		b, e := hex.DecodeString(text)
		if e != nil || len(b) != 32 {
			s.writeError(w, fmt.Errorf("invalid challenge"))
			return
		}
		salt = (*[32]byte)(b)
	}
	w.Header().Set("Cache-Control", "no-store")
	v, err := s.proxy.router.cacheRulesWithProof(u, salt)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, v)
}

func (s *apiServer) Traffic(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	window, err := TrafficWindow(req.URL.Query().Get("window"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if req.Method == http.MethodPut {
		var policy TrafficCapture
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), &policy, "sample_every", "seconds", "salt"); err != nil {
			s.writeError(w, err)
			return
		}
		if err := policy.Validate(); err != nil {
			s.writeError(w, err)
			return
		}
		s.proxy.router.configureTraffic(policy, time.Now())
	}
	s.writeJSON(w, s.proxy.router.trafficSnapshot(time.Now(), window))
}

func (s *apiServer) Latency(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if req.Method == http.MethodPut {
		var policy LatencyPolicy
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), &policy, "sample_every", "slow_us", "seconds"); err != nil {
			s.writeError(w, err)
			return
		}
		if err := policy.Validate(); err != nil {
			s.writeError(w, err)
			return
		}
		s.proxy.router.latency.configure(policy, time.Now())
	}
	s.writeJSON(w, s.proxy.router.latency.snapshot(time.Now()))
}

func (s *apiServer) SetQPSLimit(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var config QPSLimitConfig
	if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), &config, "revision", "limit"); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.proxy.SetQPSLimit(&config); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) HotKeyCacheInvalidate(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var request HotKeyCacheInvalidationRequest
	httpx.BindJSON(req, &request)
	if len(request.Keys) > HotKeyCacheBroadcastMaxKeys {
		s.writeError(w, errors.Errorf("too many hot key cache invalidation keys: %d", len(request.Keys)))
		return
	}
	n, err := s.proxy.InvalidateHotKeyCache(request.Database, request.Keys)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, &HotKeyCacheInvalidationResult{
		TotalKeys:   len(request.Keys),
		Invalidated: n,
	})
}

type ApiClient struct {
	rpc.ProxyTransport
	addr    string
	xauth   string
	timeout time.Duration
}

func NewApiClient(addr string) *ApiClient {
	return &ApiClient{addr: addr}
}

func (c *ApiClient) SetXAuth(name, auth string, token string) {
	c.xauth = rpc.NewXAuth(name, auth, token)
}

func (c *ApiClient) SetTimeout(timeout time.Duration) {
	c.timeout = timeout
}

func (c *ApiClient) encodeURL(format string, args ...any) string {
	return rpc.EncodeURL(c.addr, format, args...)
}

func (c *ApiClient) Overview() (*Overview, error) {
	url := c.encodeURL("/proxy")
	var o = &Overview{}
	if err := c.ApiGetJson(url, o); err != nil {
		return nil, err
	}
	return o, nil
}

func (c *ApiClient) Model() (*models.Proxy, error) {
	url := c.encodeURL("/api/proxy/model")
	model := &models.Proxy{}
	if err := c.ApiGetJsonWithTimeout(url, model, c.timeout); err != nil {
		return nil, err
	}
	return model, nil
}

// ModelContext 用调用方剩余的操作时限核对目标进程。
func (c *ApiClient) ModelContext(ctx context.Context) (*models.Proxy, error) {
	var current models.Proxy
	if err := c.ApiGetJsonWithContext(ctx, c.encodeURL("/api/proxy/model"), &current); err != nil {
		return nil, err
	}
	return &current, nil
}

func (c *ApiClient) XPing() error {
	url := c.encodeURL("/api/proxy/xping/%s", c.xauth)
	return c.ApiGetJsonWithTimeout(url, nil, c.timeout)
}

func (c *ApiClient) StatsSimple() (*Stats, error) {
	url := c.encodeURL("/api/proxy/stats/%s", c.xauth)
	stats := &Stats{}
	if err := c.ApiGetJsonWithTimeout(url, stats, c.timeout); err != nil {
		return nil, err
	}
	return stats, nil
}

func (c *ApiClient) Stats(flags StatsFlags) (*Stats, error) {
	url := c.encodeURL("/api/proxy/stats/%s/%d", c.xauth, flags)
	stats := &Stats{}
	if err := c.ApiGetJsonWithTimeout(url, stats, c.timeout); err != nil {
		return nil, err
	}
	return stats, nil
}

func (c *ApiClient) Slots() ([]*models.Slot, error) {
	url := c.encodeURL("/api/proxy/slots/%s", c.xauth)
	slots := []*models.Slot{}
	if err := c.ApiGetJsonWithTimeout(url, &slots, c.timeout); err != nil {
		return nil, err
	}
	return slots, nil
}

func (c *ApiClient) ResetStats() error {
	url := c.encodeURL("/api/proxy/stats/reset/%s", c.xauth)
	return c.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) ForceGC() error {
	url := c.encodeURL("/api/proxy/forcegc/%s", c.xauth)
	return c.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) Start() error {
	return c.StartWithCore("")
}

func (c *ApiClient) StartWithCore(addr string) error {
	u := c.encodeURL("/api/proxy/start/%s", c.xauth)
	if addr != "" {
		u += "?dashboard=" + url.QueryEscape(addr)
	}
	return c.ApiPutJsonWithTimeout(u, nil, nil, c.timeout)
}

func (c *ApiClient) LogLevel(level log.LogLevel) error {
	url := c.encodeURL("/api/proxy/loglevel/%s/%s", c.xauth, level)
	return c.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) Shutdown() error {
	url := c.encodeURL("/api/proxy/shutdown/%s", c.xauth)
	return c.ApiPutJsonWithTimeout(url, nil, nil, c.timeout)
}

func (c *ApiClient) FillSlots(slots ...*models.Slot) error {
	url := c.encodeURL("/api/proxy/fillslots/%s", c.xauth)
	return c.ApiPutJsonWithTimeout(url, slots, nil, c.timeout)
}

// ApplySlots 请求带选主版本与实际路由摘要的回执。旧 Proxy 原有的 "OK" 可明确识别。
func (c *ApiClient) ApplySlots(slots []*models.Slot) (*route.Receipt, error) {
	u := c.encodeURL("/api/proxy/fillslots/%s", c.xauth) + "?receipt=1"
	var receipt route.Receipt
	if err := c.ApiPutJsonWithTimeout(u, slots, &receipt, c.timeout); err != nil {
		return nil, err
	}
	return &receipt, receipt.Check(slots)
}

func (c *ApiClient) SetSentinels(sentinel *models.Sentinel) error {
	url := c.encodeURL("/api/proxy/sentinels/%s", c.xauth)
	return c.ApiPutJsonWithTimeout(url, sentinel, nil, c.timeout)
}

func (c *ApiClient) RewatchSentinels() error {
	url := c.encodeURL("/api/proxy/sentinels/%s/rewatch", c.xauth)
	return c.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SetACL(acl *models.ACL) error {
	if acl != nil && acl.Users == nil {
		cp := *acl
		cp.Users = []*models.ACLUser{}
		acl = &cp
	}
	url := c.encodeURL("/api/proxy/acl/%s", c.xauth)
	return c.ApiPutJsonWithTimeout(url, acl, nil, c.timeout)
}

func (c *ApiClient) CacheRules(change *CacheRuleChange) (*CacheRulesView, error) {
	return c.CacheRulesWithChallenge(change, "")
}

func (c *ApiClient) CacheRulesWithChallenge(change *CacheRuleChange, challenge string) (*CacheRulesView, error) {
	path := c.encodeURL("/api/proxy/cache-rules/%s", c.xauth)
	if challenge != "" {
		path += "?challenge=" + challenge
	}
	v := new(CacheRulesView)
	if change != nil {
		return v, c.ApiPutJsonWithTimeout(path, change, v, c.timeout)
	}
	return v, c.ApiGetJsonWithTimeout(path, v, c.timeout)
}

func (c *ApiClient) Traffic(policy *TrafficCapture, window int) (*TrafficSnapshot, error) {
	path := c.encodeURL("/api/proxy/traffic/%s", c.xauth) + "?window=" + strconv.Itoa(window)
	v := new(TrafficSnapshot)
	if policy != nil {
		return v, c.ApiPutJsonWithTimeout(path, policy, v, c.timeout)
	}
	return v, c.ApiGetJsonWithTimeout(path, v, c.timeout)
}

func (c *ApiClient) Latency(policy *LatencyPolicy) (*LatencySnapshot, error) {
	path := c.encodeURL("/api/proxy/latency/%s", c.xauth)
	v := new(LatencySnapshot)
	if policy != nil {
		return v, c.ApiPutJsonWithTimeout(path, policy, v, c.timeout)
	}
	return v, c.ApiGetJsonWithTimeout(path, v, c.timeout)
}

func (c *ApiClient) SetQPSLimit(revision, limit int64) error {
	url := c.encodeURL("/api/proxy/qps-limit/%s", c.xauth)
	return c.ApiPutJsonWithTimeout(url, &QPSLimitConfig{Revision: revision, Limit: limit}, nil, c.timeout)
}

func (c *ApiClient) InvalidateHotKeyCache(req *HotKeyCacheInvalidationRequest) (*HotKeyCacheInvalidationResult, error) {
	url := c.encodeURL("/api/proxy/hot-key-cache/invalidate/%s", c.xauth)
	result := &HotKeyCacheInvalidationResult{}
	if err := c.ApiPutJsonWithTimeout(url, req, result, c.timeout); err != nil {
		return nil, err
	}
	return result, nil
}

// Deprecated: use StartWithCore.
func (c *ApiClient) StartWithDashboard(addr string) error { return c.StartWithCore(addr) }
