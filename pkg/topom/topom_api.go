// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "net/http/pprof"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type apiServer struct {
	topom *Topom
}

// newApiServer builds the admin HTTP handler from Go 1.22+ http.ServeMux
// method/path patterns. Handlers are plain http.HandlerFuncs: path parameters
// come from Request.PathValue and responses use http.ResponseWriter.
func newApiServer(t *Topom) http.Handler {
	api := &apiServer{topom: t}

	r := httpx.NewRouter()
	r.Get(httpx.Root, api.RedirectToOverview)
	// martini's "/debug/**" did not match "/debug", so keep the 404 instead of
	// letting ServeMux redirect "/debug" to "/debug/".
	r.NotFound("/debug")
	r.Any("/debug/{rest...}", utils.ServeDebugHTTP)

	api.registerConsoleRoutes(r)
	return httpx.Chain(r,
		httpx.Recovery(),
		t.consoleAuth,
		httpx.AuditLog(t, t.XAuth),
		t.audit.Middleware(t.auditState),
		httpx.Gzip(),
		httpx.ContentType("application/json; charset=utf-8"),
	)
}

// 产品管理接口在同一处注册。权限契约测试用实际的 HTTP 方法和路径逐项核对身份。
type consoleRoutes interface {
	Get(string, http.HandlerFunc)
	Put(string, http.HandlerFunc)
	Post(string, http.HandlerFunc)
}

func (api *apiServer) registerConsoleRoutes(r consoleRoutes) {
	r.Get("/topom", api.Overview)
	r.Get("/topom/model", api.Model)
	r.Get("/topom/stats", api.StatsNoXAuth)
	r.Get("/topom/slots", api.SlotsNoXAuth)

	r.Get("/api/topom/model", api.Model)
	r.Get("/api/topom/auth-guard/{xauth}", api.AuthGuard)
	r.Put("/api/topom/auth-guard/{xauth}", api.AuthGuard)
	r.Get("/api/topom/audit/{xauth}", api.Audit)
	r.Put("/api/topom/audit/{xauth}", api.Audit)
	r.Get("/api/topom/xping/{xauth}", api.XPing)
	r.Get("/api/topom/stats/{xauth}", api.Stats)
	r.Get("/api/topom/tasks/{xauth}", api.Tasks)
	r.Get("/api/topom/tasks/rollout/{xauth}", api.RolloutPreview)
	r.Put("/api/topom/tasks/{xauth}", api.Tasks)
	r.Get("/api/topom/alerts/{xauth}", api.Alerts)
	r.Put("/api/topom/alerts/{xauth}", api.Alerts)
	r.Get("/api/topom/monitor/balance/{xauth}", api.BalancePreview)
	r.Get("/api/topom/monitor/capacity/{xauth}", api.Capacity)
	r.Get("/api/topom/monitor/history/{xauth}", api.History)
	r.Get("/api/topom/monitor/snapshot/{xauth}", api.HistorySnapshot)
	r.Get("/api/topom/monitor/metrics/{xauth}", api.MonitorMetrics)
	r.Get("/api/topom/topology/{xauth}", api.Topology)
	r.Get("/api/topom/health/{xauth}", api.Health)
	r.Get("/api/topom/recovery/{xauth}", api.Recovery)
	r.Put("/api/topom/recovery/ack/{xauth}", api.AckRecovery)
	r.Get("/api/topom/slots/{xauth}", api.Slots)
	r.Put("/api/topom/reload/{xauth}", api.Reload)
	r.Put("/api/topom/shutdown/{xauth}", api.Shutdown)
	r.Put("/api/topom/loglevel/{xauth}/{value}", api.LogLevel)

	r.Get("/api/topom/rdb-analysis/backups/{xauth}", api.Backups)
	r.Put("/api/topom/rdb-analysis/backups/{xauth}", api.Backups)
	r.Get("/api/topom/rdb-analysis/backups/{xauth}/{id}", api.Backups)
	r.Get("/api/topom/rdb-analysis/backups/{xauth}/{id}/{gid}", api.Backups)
	r.Post("/api/topom/rdb-analysis/upload/{xauth}", api.RDBAnalysisUpload)
	r.Put("/api/topom/rdb-analysis/start/{xauth}", api.RDBAnalysisStart)
	r.Put("/api/topom/rdb-analysis/remote-fetch/{xauth}", api.RDBAnalysisRemoteFetch)
	r.Put("/api/topom/rdb-analysis/cancel/{xauth}/{id}", api.RDBAnalysisCancel)
	r.Put("/api/topom/rdb-analysis/remove/{xauth}/{id}", api.RDBAnalysisRemove)
	r.Get("/api/topom/rdb-analysis/catalog/{xauth}", api.RDBCatalog)
	r.Post("/api/topom/rdb-analysis/aggregate/{xauth}", api.RDBAggregate)
	r.Post("/api/topom/rdb-analysis/compare/{xauth}", api.RDBCompare)
	r.Get("/api/topom/rdb-analysis/{xauth}/{id}", api.RDBAnalysisGet)

	r.Put("/api/topom/pitr/create/{xauth}", api.PitrCreate)
	r.Get("/api/topom/pitr/jobs/{xauth}", api.PitrList)
	r.Get("/api/topom/pitr/{xauth}/{id}", api.PitrGet)
	r.Put("/api/topom/pitr/cancel/{xauth}/{id}", api.PitrCancel)
	r.Put("/api/topom/pitr/remove/{xauth}/{id}", api.PitrRemove)

	r.Get("/api/topom/data-migration/commands/{xauth}", api.DataMigrationCommands)
	r.Post("/api/topom/data-migration/preflight/{xauth}", api.DataMigrationPreflight)
	r.Get("/api/topom/data-migration/report/{xauth}/{id}", api.DataMigrationReport)
	r.Get("/api/topom/data-migration/check/{xauth}/{id}", api.DataMigrationCheck)
	r.Put("/api/topom/data-migration/check/{xauth}/{id}", api.DataMigrationCheck)
	r.Get("/api/topom/data-migration/jobs/{xauth}", api.DataMigrationJobs)
	r.Put("/api/topom/data-migration/create/{xauth}", api.DataMigrationCreate)
	r.Get("/api/topom/data-migration/get/{xauth}/{id}", api.DataMigrationGet)
	r.Put("/api/topom/data-migration/stop/{xauth}/{id}", api.DataMigrationStop)
	r.Put("/api/topom/data-migration/remove/{xauth}/{id}", api.DataMigrationRemove)
	r.Get("/api/topom/data-migration/log/{xauth}/{id}", api.DataMigrationLog)
	r.Get("/api/topom/data-migration/topology/codis/{xauth}", api.DataMigrationTopologyPreview)

	r.Get("/api/topom/acl/{xauth}", api.GetACL)
	r.Put("/api/topom/acl/{xauth}", api.SetACL)
	r.Put("/api/topom/acl/sync/{xauth}", api.SyncACL)
	r.Get("/api/topom/acl/inspect/{xauth}", api.InspectACL)
	r.Get("/api/topom/acl/log/{xauth}", api.ACLLog)
	r.Put("/api/topom/acl/repair/{xauth}", api.RepairACL)
	r.Get("/api/topom/proxy/cache-entries/{xauth}", api.CacheEntries)
	r.Get("/api/topom/proxy/cache-rules/{xauth}", api.CacheRules)
	r.Put("/api/topom/proxy/cache-rules/{xauth}", api.CacheRules)
	r.Get("/api/topom/diagnostics/report/{xauth}", api.HealthReport)
	r.Get("/api/topom/diagnostics/sessions/{xauth}", api.Sessions)
	r.Put("/api/topom/diagnostics/sessions/close/{xauth}", api.Disconnect)
	r.Get("/api/topom/diagnostics/trace/{xauth}", api.Trace)
	r.Put("/api/topom/diagnostics/trace/{xauth}", api.Trace)
	r.Get("/api/topom/diagnostics/traffic/{xauth}", api.Traffic)
	r.Put("/api/topom/diagnostics/traffic/memory/{xauth}", api.CheckMemory)
	r.Put("/api/topom/diagnostics/traffic/{xauth}", api.Traffic)
	r.Get("/api/topom/diagnostics/server-logs/{xauth}", api.ServerLogs)
	r.Get("/api/topom/diagnostics/valkey/{xauth}", api.EngineDiagnostics)
	r.Get("/api/topom/diagnostics/latency/{xauth}", api.Latency)
	r.Put("/api/topom/diagnostics/latency/{xauth}", api.Latency)
	r.Post("/api/topom/access-preview/{xauth}", api.AccessPreview)
	r.Get("/api/topom/parameters/{xauth}", api.Parameters)
	r.Put("/api/topom/parameters/{xauth}", api.Parameters)
	r.Get("/api/topom/parameters/tls/{xauth}", api.PeerTLS)
	r.Put("/api/topom/parameters/tls/{xauth}", api.PeerTLS)
	r.Get("/api/topom/parameters/functions/{xauth}", api.FunctionLibraries)
	r.Put("/api/topom/parameters/functions/{xauth}", api.FunctionLibraries)
	r.Get("/api/topom/parameters/valkey/{xauth}", api.ValkeyParameters)
	r.Put("/api/topom/parameters/valkey/{xauth}", api.ValkeyParameters)
	r.Get("/api/topom/policies/{xauth}/{kind}", api.Policies)
	r.Put("/api/topom/policies/{xauth}/{kind}", api.Policies)
	r.Get("/api/topom/proxy/qps-limit/{xauth}", api.GetProxyQPSLimit)
	r.Put("/api/topom/proxy/qps-limit/{xauth}", api.SetProxyQPSLimit)
	r.Put("/api/topom/hot-key-cache/invalidate/{xauth}", api.HotKeyCacheInvalidate)

	r.Put("/api/topom/proxy/create/{xauth}/{addr}", api.CreateProxy)
	r.Put("/api/topom/proxy/online/{xauth}/{addr}", api.OnlineProxy)
	r.Put("/api/topom/proxy/stopped/{xauth}", api.ProxyStopped)
	r.Put("/api/topom/proxy/reinit/{xauth}/{token}", api.ReinitProxy)
	r.Put("/api/topom/proxy/remove/{xauth}/{token}/{force}", api.RemoveProxy)

	r.Put("/api/topom/group/create/{xauth}/{gid}", api.CreateGroup)
	r.Put("/api/topom/group/remove/{xauth}/{gid}", api.RemoveGroup)
	r.Put("/api/topom/group/resync/{xauth}/{gid}", api.ResyncGroup)
	r.Put("/api/topom/group/resync-all/{xauth}", api.ResyncGroupAll)
	r.Put("/api/topom/group/add/{xauth}/{gid}/{addr}", api.GroupAddServer)
	r.Put("/api/topom/group/add/{xauth}/{gid}/{addr}/{datacenter}", api.GroupAddServer)
	r.Put("/api/topom/group/del/{xauth}/{gid}/{addr}", api.GroupDelServer)
	r.Put("/api/topom/group/promote/{xauth}/{gid}/{addr}", api.GroupPromoteServer)
	r.Put("/api/topom/group/failover/{xauth}", api.GroupFailover)
	r.Get("/api/topom/group/capabilities/{xauth}", api.GroupCapabilities)
	r.Put("/api/topom/group/replica-groups/{xauth}/{gid}/{addr}/{value}", api.EnableReplicaGroups)
	r.Put("/api/topom/group/replica-groups-all/{xauth}/{value}", api.EnableReplicaGroupsAll)
	r.Put("/api/topom/group/action/create/{xauth}/{addr}", api.SyncCreateAction)
	r.Put("/api/topom/group/action/remove/{xauth}/{addr}", api.SyncRemoveAction)
	r.Get("/api/topom/group/info/{addr}", api.cachedInfo(false, false))
	r.Get("/api/topom/group/info/{xauth}/{addr}", api.InfoServer)

	r.Put("/api/topom/slots/action/create/{xauth}/{sid}/{gid}", api.SlotCreateAction)
	r.Put("/api/topom/slots/action/create-some/{xauth}/{src}/{dst}/{num}", api.SlotCreateActionSome)
	r.Put("/api/topom/slots/action/create-range/{xauth}/{beg}/{end}/{gid}", api.SlotCreateActionRange)
	r.Put("/api/topom/slots/action/remove/{xauth}/{sid}", api.SlotRemoveAction)
	r.Get("/api/topom/monitor/balance-effect/{xauth}", api.BalanceEffect)
	r.Get("/api/topom/monitor/migration-pace/{xauth}", api.MigrationPace)
	r.Put("/api/topom/slots/migration-pace/{xauth}", api.MigrationPace)
	r.Put("/api/topom/slots/inspect/{xauth}", api.InspectSlots)
	r.Put("/api/topom/slots/async/{xauth}", api.ControlAsync)
	r.Put("/api/topom/slots/action/interval/{xauth}/{value}", api.SetSlotActionInterval)
	r.Put("/api/topom/slots/action/disabled/{xauth}/{value}", api.SetSlotActionDisabled)
	r.Put("/api/topom/slots/assign/{xauth}", api.SlotsAssignGroup)
	r.Put("/api/topom/slots/assign/{xauth}/offline", api.SlotsAssignOffline)
	r.Put("/api/topom/slots/smart-balance/{xauth}", api.BalanceExecute)
	r.Put("/api/topom/slots/rebalance/{xauth}/{confirm}", api.SlotsRebalance)

	r.Put("/api/topom/sentinels/add/{xauth}/{addr}", api.AddSentinel)
	r.Put("/api/topom/sentinels/del/{xauth}/{addr}/{force}", api.DelSentinel)
	r.Put("/api/topom/sentinels/resync-all/{xauth}", api.ResyncSentinels)
	r.Get("/api/topom/sentinels/info/{addr}", api.cachedInfo(true, false))
	r.Get("/api/topom/sentinels/info/{xauth}/{addr}", api.InfoSentinel)
	r.Get("/api/topom/sentinels/info/{addr}/monitored", api.cachedInfo(true, true))
	r.Get("/api/topom/sentinels/info/{xauth}/{addr}/monitored", api.InfoSentinelMonitored)
}

func (s *apiServer) verifyXAuth(req *http.Request) error {
	if err := s.authenticate(req); err != nil {
		return err
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead && !s.topom.IsOnline() {
		return ErrNotOnline
	}
	return nil
}

// 等待锁时仍允许已认证的关闭请求。
func (s *apiServer) authenticate(req *http.Request) error {
	if s.topom.IsClosed() {
		return ErrClosedTopom
	}
	xauth := req.PathValue("xauth")
	if xauth == "" {
		return errors.New("missing xauth, please check product name & auth")
	}
	if !rpc.ConstantTimeCompareString(xauth, s.topom.XAuth()) {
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
	http.Redirect(w, req, "/topom", http.StatusFound)
}

func (s *apiServer) Overview(w http.ResponseWriter, req *http.Request) {
	o, err := s.topom.Overview()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, o)
}

func (s *apiServer) Model(w http.ResponseWriter, req *http.Request) {
	s.writeJSON(w, s.topom.Model())
}

func (s *apiServer) StatsNoXAuth(w http.ResponseWriter, req *http.Request) {
	stats, err := s.topom.Stats()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, stats)
}

func (s *apiServer) SlotsNoXAuth(w http.ResponseWriter, req *http.Request) {
	slots, err := s.topom.Slots()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, slots)
}

func (s *apiServer) XPing(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) GetACL(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	view, err := s.topom.GetACL()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, view)
}

func (s *apiServer) SetACL(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var request ACLUpdateRequest
	if err := httpx.DecodeACLJSON(http.MaxBytesReader(w, req.Body, 8<<20), &request); err != nil {
		s.writeError(w, err)
		return
	}
	view, err := s.topom.UpdateACL(&request)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, view)
}

func (s *apiServer) SyncACL(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	view, err := s.topom.SyncACL()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, view)
}

func (s *apiServer) CacheEntries(w http.ResponseWriter, req *http.Request) {
	if e := s.verifyXAuth(req); e != nil {
		s.writeError(w, e)
		return
	}
	q := req.URL.Query()
	query, e := proxy.ParseCachePage(q)
	if e != nil {
		s.writeError(w, e)
		return
	}
	snap, e := s.topom.readTopoSnapshot()
	if e != nil {
		s.writeError(w, e)
		return
	}
	p := snap.proxy[q.Get("target")]
	if p == nil || len(q["target"]) != 1 {
		s.writeError(w, fmt.Errorf("请选择一个已注册的 Proxy"))
		return
	}
	c := s.topom.newProxyClient(p)
	c.SetTimeout(3 * time.Second)
	page, e := c.CacheEntries(query)
	if e != nil {
		s.writeError(w, fmt.Errorf("无法读取缓存条目，请检查节点状态和版本"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, page)
}

func (s *apiServer) CacheRules(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var action *CacheRuleUpdate
	if req.Method == http.MethodPut {
		action = new(CacheRuleUpdate)
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), action, "operation", "expected_revision", "target", "db", "accept_stale"); err != nil {
			s.writeError(w, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	v, err := s.topom.CacheRules(action)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if action != nil {
		s.topom.recordEvent("cache", "cache/"+v.RuleID, fmt.Sprintf("%s %d/%d", action.Operation, v.Confirmed, v.Targeted))
	}
	s.writeJSON(w, v)
}

func (s *apiServer) Traffic(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	window, err := proxy.TrafficWindow(req.URL.Query().Get("window"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var policy *proxy.TrafficPolicy
	if req.Method == http.MethodPut {
		policy = new(proxy.TrafficPolicy)
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), policy, "sample_every", "seconds"); err != nil {
			s.writeError(w, err)
			return
		}
	}
	v, err := s.topom.Traffic(policy, window)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if policy != nil {
		s.topom.recordEvent("diagnostics", "traffic", fmt.Sprintf("sample_every=%d", policy.SampleEvery))
	}
	s.writeJSON(w, v)
}

func (s *apiServer) Latency(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var policy *proxy.LatencyPolicy
	if req.Method == http.MethodPut {
		policy = new(proxy.LatencyPolicy)
		if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), policy, "sample_every", "slow_us", "seconds"); err != nil {
			s.writeError(w, err)
			return
		}
	}
	view, err := s.topom.Latency(policy)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if policy != nil {
		s.topom.recordEvent("diagnostics", "latency", fmt.Sprintf("sample_every=%d", policy.SampleEvery))
	}
	s.writeJSON(w, view)
}

func (s *apiServer) GetProxyQPSLimit(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	view, err := s.topom.GetProxyQPSLimit()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, view)
}

func (s *apiServer) SetProxyQPSLimit(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var request ProxyQPSLimitUpdateRequest
	if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 8192), &request, "limit"); err != nil {
		s.writeError(w, err)
		return
	}
	view, err := s.topom.UpdateProxyQPSLimit(&request)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, view)
}

func (s *apiServer) Stats(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	stats, err := s.topom.Stats()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, stats)
}

// Topology is the lightweight topology view behind kibikv-admin's --list-group
// and --list-proxy. Its two arrays are exactly Stats().Group.Models and
// Stats().Proxy.Models (same types, same models.SortGroup / models.SortProxy
// order), so a caller that only prints the topology pulls far less: no 1024
// slot array and none of the group / proxy / sentinel stats maps.
type Topology struct {
	Group []*models.Group `json:"group"`
	Proxy []*models.Proxy `json:"proxy"`
}

// Topology serves the compact topology view. It reads the published immutable
// snapshot, so it is lock-free and returns the same closed / not-online errors
// as Stats().
func (s *apiServer) Topology(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	snap, err := s.topom.readTopoSnapshot()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, &Topology{
		Group: models.SortGroup(snap.group),
		Proxy: models.SortProxy(snap.proxy),
	})
}

// Health serves the compact liveness view kibikv-ha uses for sub-second
// failover. Query parameters:
//
//	probe=1     re-check the targeted groups right now (200ms budget)
//	gid=N       group to probe; repeatable and/or comma separated. Omitted
//	            means every group.
//
// The response carries the proxy online state, the per-server
// role/master_addr/master_link_status/master_link_down_since_seconds/error/
// timeout/missing fields, plus the compact ordered group and proxy topology
// (with each proxy's liveness class) the failover decision needs. It stays far
// smaller than Stats() because it never renders the 1024 slots or the full
// stats maps.
func (s *apiServer) Health(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gids, err := parseHealthGIDs(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	h, err := s.topom.health(req.Context(), gids, req.URL.Query().Get("probe") == "1")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, h)
}

func parseHealthGIDs(req *http.Request) ([]int, error) {
	var gids []int
	for _, value := range req.URL.Query()["gid"] {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			gid, err := strconv.Atoi(item)
			if err != nil {
				return nil, errors.New("invalid gid")
			}
			gids = append(gids, gid)
		}
	}
	return gids, nil
}

func (s *apiServer) Slots(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	slots, err := s.topom.Slots()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, slots)
}

func (s *apiServer) Reload(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.Reload(); err != nil {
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
	var request proxy.HotKeyCacheBroadcastRequest
	httpx.BindJSON(req, &request)
	result, err := s.topom.HotKeyCacheInvalidate(&request)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, result)
}

func (s *apiServer) parseAddr(req *http.Request) (string, error) {
	addr := req.PathValue("addr")
	if addr == "" {
		return "", errors.New("missing addr")
	}
	return addr, nil
}

func (s *apiServer) parseToken(req *http.Request) (string, error) {
	token := req.PathValue("token")
	if token == "" {
		return "", errors.New("missing token")
	}
	return token, nil
}

func (s *apiServer) parseInteger(req *http.Request, entry string) (int, error) {
	text := req.PathValue(entry)
	if text == "" {
		return 0, fmt.Errorf("missing %s", entry)
	}
	v, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("invalid %s", entry)
	}
	return v, nil
}

func (s *apiServer) CreateProxy(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.CreateProxy(addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) OnlineProxy(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.OnlineProxy(addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ProxyStopped(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var receipt proxy.StopReceipt
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1024))
	if err != nil || httpx.DecodeStrictJSON(body, &receipt) != nil || !s.topom.recordProxyStop(receipt) {
		s.writeError(w, errors.New("invalid or stale proxy shutdown receipt"))
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ReinitProxy(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	token, err := s.parseToken(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.ReinitProxy(token); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) RemoveProxy(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	token, err := s.parseToken(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	force, err := s.parseInteger(req, "force")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.RemoveProxy(token, force != 0); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) CreateGroup(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.CreateGroup(gid); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) RemoveGroup(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.RemoveGroup(gid); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ResyncGroup(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.ResyncGroup(gid); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ResyncGroupAll(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.ResyncGroupAll(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) GroupAddServer(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	dc := req.PathValue("datacenter")
	// GroupAddServer runs the shared Valkey kibikv-server admission check, so the
	// REST entry needs no second, separately implemented probe here.
	if err := s.topom.GroupAddServer(gid, dc, addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) GroupDelServer(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.GroupDelServer(gid, addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) GroupPromoteServer(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var guard *promotionGuard
	if q := req.URL.Query(); q.Has("expected_master") {
		n, err := strconv.Atoi(q.Get("max_down"))
		if err != nil || n <= 0 || q.Get("run_id") == "" || q.Get("repl_id") == "" || q.Get("expected_master") == "" {
			s.writeError(w, errors.New("invalid automatic promotion conditions"))
			return
		}
		guard = &promotionGuard{master: q.Get("expected_master"), runID: q.Get("run_id"), replID: q.Get("repl_id"), maxDown: n}
	}
	if err := s.topom.promoteServer(gid, addr, "", guard); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) EnableReplicaGroups(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	n, err := s.parseInteger(req, "value")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.EnableReplicaGroups(gid, addr, n != 0); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) EnableReplicaGroupsAll(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	n, err := s.parseInteger(req, "value")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.EnableReplicaGroupsAll(n != 0); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) AddSentinel(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.AddSentinel(addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) DelSentinel(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	force, err := s.parseInteger(req, "force")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.DelSentinel(addr, force != 0); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) ResyncSentinels(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.ResyncSentinels(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

// 只向当前产品中角色相符的地址发起查询，不能把业务凭据发给 Sentinel。
func (s *apiServer) infoTarget(req *http.Request, sentinel bool) (string, error) {
	addr, err := s.parseAddr(req)
	if err != nil {
		return "", err
	}
	snap, err := s.topom.readTopoSnapshot()
	if err != nil {
		return "", err
	}
	if sentinel {
		if snap.sentinel != nil && slices.Contains(snap.sentinel.Servers, addr) {
			return addr, nil
		}
	} else if snap.members[addr] != nil {
		return addr, nil
	}
	return "", errors.New("info target not in current product")
}

// 保留旧链接和响应结构。无 xauth 的入口只读取已有采样，绝不按请求地址拨号。
func (s *apiServer) cachedInfo(sentinel, monitored bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		addr, err := s.infoTarget(req, sentinel)
		if err != nil {
			s.writeError(w, err)
			return
		}
		v := s.topom.readStatsView().servers[addr]
		if v == nil || v.Stats == nil || monitored && v.Sentinel == nil {
			s.writeError(w, errors.New("info sample unavailable"))
			return
		}
		if monitored {
			s.writeJSON(w, v.Sentinel)
		} else {
			s.writeJSON(w, v.Stats)
		}
	}
}

func (s *apiServer) InfoServer(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.infoTarget(req, false)
	if err != nil {
		s.writeError(w, err)
		return
	}
	c, err := redis.NewClientWithAuthIdentity(addr, s.topom.Config().BackendAuthIdentity(), time.Second)
	if err != nil {
		log.WarnErrorf(err, "create redis client to %s failed", addr)
		s.writeError(w, err)
		return
	}
	defer c.Close()
	info, err := c.InfoFull()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, info)
}

func (s *apiServer) InfoSentinel(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.infoTarget(req, true)
	if err != nil {
		s.writeError(w, err)
		return
	}
	c, err := redis.NewClientWithAuthIdentity(addr, redis.RedisAuthIdentity{TLS: s.topom.Config().SentinelTLS()}, time.Second)
	if err != nil {
		log.WarnErrorf(err, "create redis client to %s failed", addr)
		s.writeError(w, err)
		return
	}
	defer c.Close()
	info, err := c.Info()
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, info)
}

func (s *apiServer) InfoSentinelMonitored(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.infoTarget(req, true)
	if err != nil {
		s.writeError(w, err)
		return
	}
	sentinel := redis.NewSentinel(s.topom.Config().ProductName, "").WithTLS(s.topom.Config().SentinelTLS())
	defer sentinel.Cancel()
	info, err := sentinel.MastersAndSlaves(addr, s.topom.Config().SentinelClientTimeout.Duration())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, info)
}

func (s *apiServer) SyncCreateAction(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SyncCreateAction(addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SyncRemoveAction(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	addr, err := s.parseAddr(req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SyncRemoveAction(addr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotCreateAction(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	sid, err := s.parseInteger(req, "sid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SlotCreateAction(sid, gid); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotCreateActionSome(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	groupFrom, err := s.parseInteger(req, "src")
	if err != nil {
		s.writeError(w, err)
		return
	}
	groupTo, err := s.parseInteger(req, "dst")
	if err != nil {
		s.writeError(w, err)
		return
	}
	numSlots, err := s.parseInteger(req, "num")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SlotCreateActionSome(groupFrom, groupTo, numSlots); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotCreateActionRange(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	beg, err := s.parseInteger(req, "beg")
	if err != nil {
		s.writeError(w, err)
		return
	}
	end, err := s.parseInteger(req, "end")
	if err != nil {
		s.writeError(w, err)
		return
	}
	gid, err := s.parseInteger(req, "gid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SlotCreateActionRange(beg, end, gid, true); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotRemoveAction(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	sid, err := s.parseInteger(req, "sid")
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.topom.SlotRemoveAction(sid); err != nil {
		s.writeError(w, err)
		return
	}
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
	if err := s.authenticate(req); err != nil {
		s.writeError(w, err)
		return
	}
	s.topom.audit.AcceptedShutdown(req)
	if err := s.topom.Close(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SetSlotActionInterval(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	value, err := s.parseInteger(req, "value")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.topom.SetSlotActionInterval(value)
	s.writeJSON(w, "OK")
}

func (s *apiServer) SetSlotActionDisabled(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	value, err := s.parseInteger(req, "value")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.topom.SetSlotActionDisabled(value != 0)
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotsAssignGroup(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var slots []*models.SlotMapping
	httpx.BindJSON(req, &slots)
	if err := s.topom.SlotsAssignGroup(slots); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotsAssignOffline(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var slots []*models.SlotMapping
	httpx.BindJSON(req, &slots)
	if err := s.topom.SlotsAssignOffline(slots); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, "OK")
}

func (s *apiServer) SlotsRebalance(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	confirm, err := s.parseInteger(req, "confirm")
	if err != nil {
		s.writeError(w, err)
		return
	}
	plans, err := s.topom.slotsRebalance(confirm != 0, req.URL.Query().Get("expected_plan"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if confirm != 0 {
		s.topom.recordRebalance(len(plans))
	}
	m := make(map[string]int)
	for sid, gid := range plans {
		m[strconv.Itoa(sid)] = gid
	}
	s.writeJSON(w, m)
}

type ApiClient struct {
	addr  string
	xauth string
}

func NewApiClient(addr string) *ApiClient {
	return &ApiClient{addr: addr}
}

func (c *ApiClient) SetXAuth(name string) {
	c.xauth = rpc.NewXAuth(name)
}

func (c *ApiClient) encodeURL(format string, args ...any) string {
	return rpc.EncodeURL(c.addr, format, args...)
}

func (c *ApiClient) Overview() (*Overview, error) {
	url := c.encodeURL("/topom")
	var o = &Overview{}
	if err := rpc.ApiGetJson(url, o); err != nil {
		return nil, err
	}
	return o, nil
}

func (c *ApiClient) Model() (*models.Topom, error) {
	url := c.encodeURL("/api/topom/model")
	model := &models.Topom{}
	if err := rpc.ApiGetJsonWithTimeout(url, model, 3*time.Second); err != nil {
		return nil, err
	}
	return model, nil
}

func (c *ApiClient) XPing() error {
	url := c.encodeURL("/api/topom/xping/%s", c.xauth)
	return rpc.ApiGetJson(url, nil)
}

func (c *ApiClient) Stats() (*Stats, error) {
	url := c.encodeURL("/api/topom/stats/%s", c.xauth)
	stats := &Stats{}
	if err := rpc.ApiGetJson(url, stats); err != nil {
		return nil, err
	}
	return stats, nil
}

// Topology fetches the compact group / proxy topology, which is what
// kibikv-admin's --list-group and --list-proxy print. It avoids Stats() and
// therefore the 1024 slot array and the stats maps.
func (c *ApiClient) Topology() (*Topology, error) {
	url := c.encodeURL("/api/topom/topology/%s", c.xauth)
	topology := &Topology{}
	if err := rpc.ApiGetJson(url, topology); err != nil {
		return nil, err
	}
	return topology, nil
}

// Health fetches the compact liveness view. With probe set it asks the
// dashboard to re-check the given groups right now; an empty gids slice probes
// every group.
func (c *ApiClient) Health(gids []int, probe bool) (*Health, error) {
	url := c.encodeURL("/api/topom/health/%s", c.xauth)
	var args []string
	if probe {
		args = append(args, "probe=1")
	}
	if len(gids) != 0 {
		values := make([]string, 0, len(gids))
		for _, gid := range gids {
			values = append(values, strconv.Itoa(gid))
		}
		args = append(args, "gid="+strings.Join(values, ","))
	}
	if len(args) != 0 {
		url += "?" + strings.Join(args, "&")
	}
	h := &Health{}
	if err := rpc.ApiGetJsonWithTimeout(url, h, 3*time.Second); err != nil {
		return nil, err
	}
	return h, nil
}

func (c *ApiClient) Slots() ([]*models.Slot, error) {
	url := c.encodeURL("/api/topom/slots/%s", c.xauth)
	slots := []*models.Slot{}
	if err := rpc.ApiGetJson(url, &slots); err != nil {
		return nil, err
	}
	return slots, nil
}

func (c *ApiClient) GetACL() (*ACLView, error) {
	url := c.encodeURL("/api/topom/acl/%s", c.xauth)
	view := &ACLView{}
	if err := rpc.ApiGetJson(url, view); err != nil {
		return nil, err
	}
	return view, nil
}

func (c *ApiClient) SetACL(req *ACLUpdateRequest) (*ACLView, error) {
	if req != nil && req.Users == nil {
		cp := *req
		cp.Users = []*ACLUserUpdate{}
		req = &cp
	}
	url := c.encodeURL("/api/topom/acl/%s", c.xauth)
	view := &ACLView{}
	if err := rpc.ApiPutJson(url, req, view); err != nil {
		return nil, err
	}
	return view, nil
}

func (c *ApiClient) SyncACL() (*ACLView, error) {
	url := c.encodeURL("/api/topom/acl/sync/%s", c.xauth)
	view := &ACLView{}
	if err := rpc.ApiPutJson(url, nil, view); err != nil {
		return nil, err
	}
	return view, nil
}

func (c *ApiClient) GetProxyQPSLimit() (*ProxyQPSLimitView, error) {
	url := c.encodeURL("/api/topom/proxy/qps-limit/%s", c.xauth)
	view := &ProxyQPSLimitView{}
	if err := rpc.ApiGetJson(url, view); err != nil {
		return nil, err
	}
	return view, nil
}

func (c *ApiClient) SetProxyQPSLimit(limit int64) (*ProxyQPSLimitView, error) {
	url := c.encodeURL("/api/topom/proxy/qps-limit/%s", c.xauth)
	view := &ProxyQPSLimitView{}
	req := &ProxyQPSLimitUpdateRequest{Limit: limit}
	if err := rpc.ApiPutJson(url, req, view); err != nil {
		return nil, err
	}
	return view, nil
}

func (c *ApiClient) Reload() error {
	url := c.encodeURL("/api/topom/reload/%s", c.xauth)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) LogLevel(level log.LogLevel) error {
	url := c.encodeURL("/api/topom/loglevel/%s/%s", c.xauth, level)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) Shutdown() error {
	url := c.encodeURL("/api/topom/shutdown/%s", c.xauth)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) InvalidateHotKeyCache(req *proxy.HotKeyCacheBroadcastRequest) (*proxy.HotKeyCacheBroadcastResult, error) {
	url := c.encodeURL("/api/topom/hot-key-cache/invalidate/%s", c.xauth)
	result := &proxy.HotKeyCacheBroadcastResult{}
	if err := rpc.ApiPutJson(url, req, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *ApiClient) CreateProxy(addr string) error {
	url := c.encodeURL("/api/topom/proxy/create/%s/%s", c.xauth, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) OnlineProxy(addr string) error {
	url := c.encodeURL("/api/topom/proxy/online/%s/%s", c.xauth, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) ReinitProxy(token string) error {
	url := c.encodeURL("/api/topom/proxy/reinit/%s/%s", c.xauth, token)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) RemoveProxy(token string, force bool) error {
	var value int
	if force {
		value = 1
	}
	url := c.encodeURL("/api/topom/proxy/remove/%s/%s/%d", c.xauth, token, value)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) CreateGroup(gid int) error {
	url := c.encodeURL("/api/topom/group/create/%s/%d", c.xauth, gid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) RemoveGroup(gid int) error {
	url := c.encodeURL("/api/topom/group/remove/%s/%d", c.xauth, gid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) ResyncGroup(gid int) error {
	url := c.encodeURL("/api/topom/group/resync/%s/%d", c.xauth, gid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) ResyncGroupAll() error {
	url := c.encodeURL("/api/topom/group/resync-all/%s", c.xauth)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) GroupAddServer(gid int, dc, addr string) error {
	var url string
	if dc != "" {
		url = c.encodeURL("/api/topom/group/add/%s/%d/%s/%s", c.xauth, gid, addr, dc)
	} else {
		url = c.encodeURL("/api/topom/group/add/%s/%d/%s", c.xauth, gid, addr)
	}
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) GroupDelServer(gid int, addr string) error {
	url := c.encodeURL("/api/topom/group/del/%s/%d/%s", c.xauth, gid, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) PromoteReplica(gid int, addr, master string, candidate *ServerHealth, maxDown int) error {
	u := c.encodeURL("/api/topom/group/promote/%s/%d/%s", c.xauth, gid, addr)
	q := url.Values{"expected_master": {master}, "run_id": {candidate.RunID}, "repl_id": {candidate.ReplID}, "max_down": {strconv.Itoa(maxDown)}}
	return rpc.ApiPutJsonWithTimeout(u+"?"+q.Encode(), nil, nil, 5*time.Second)
}

func (c *ApiClient) GroupPromoteServer(gid int, addr string) error {
	url := c.encodeURL("/api/topom/group/promote/%s/%d/%s", c.xauth, gid, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) EnableReplicaGroups(gid int, addr string, value bool) error {
	var n int
	if value {
		n = 1
	}
	url := c.encodeURL("/api/topom/group/replica-groups/%s/%d/%s/%d", c.xauth, gid, addr, n)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) EnableReplicaGroupsAll(value bool) error {
	var n int
	if value {
		n = 1
	}
	url := c.encodeURL("/api/topom/group/replica-groups-all/%s/%d", c.xauth, n)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) AddSentinel(addr string) error {
	url := c.encodeURL("/api/topom/sentinels/add/%s/%s", c.xauth, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) DelSentinel(addr string, force bool) error {
	var value int
	if force {
		value = 1
	}
	url := c.encodeURL("/api/topom/sentinels/del/%s/%s/%d", c.xauth, addr, value)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) ResyncSentinels() error {
	url := c.encodeURL("/api/topom/sentinels/resync-all/%s", c.xauth)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SyncCreateAction(addr string) error {
	url := c.encodeURL("/api/topom/group/action/create/%s/%s", c.xauth, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SyncRemoveAction(addr string) error {
	url := c.encodeURL("/api/topom/group/action/remove/%s/%s", c.xauth, addr)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SlotCreateAction(sid int, gid int) error {
	url := c.encodeURL("/api/topom/slots/action/create/%s/%d/%d", c.xauth, sid, gid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SlotCreateActionSome(groupFrom, groupTo int, numSlots int) error {
	url := c.encodeURL("/api/topom/slots/action/create-some/%s/%d/%d/%d", c.xauth, groupFrom, groupTo, numSlots)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SlotCreateActionRange(beg, end int, gid int) error {
	url := c.encodeURL("/api/topom/slots/action/create-range/%s/%d/%d/%d", c.xauth, beg, end, gid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SlotRemoveAction(sid int) error {
	url := c.encodeURL("/api/topom/slots/action/remove/%s/%d", c.xauth, sid)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SetSlotActionInterval(usecs int) error {
	url := c.encodeURL("/api/topom/slots/action/interval/%s/%d", c.xauth, usecs)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SetSlotActionDisabled(disabled bool) error {
	var value int
	if disabled {
		value = 1
	}
	url := c.encodeURL("/api/topom/slots/action/disabled/%s/%d", c.xauth, value)
	return rpc.ApiPutJson(url, nil, nil)
}

func (c *ApiClient) SlotsAssignGroup(slots []*models.SlotMapping) error {
	url := c.encodeURL("/api/topom/slots/assign/%s", c.xauth)
	return rpc.ApiPutJson(url, slots, nil)
}

func (c *ApiClient) SlotsAssignOffline(slots []*models.SlotMapping) error {
	url := c.encodeURL("/api/topom/slots/assign/%s/offline", c.xauth)
	return rpc.ApiPutJson(url, slots, nil)
}

func (c *ApiClient) SlotsRebalance(confirm bool) (map[int]int, error) {
	var value int
	if confirm {
		value = 1
	}
	url := c.encodeURL("/api/topom/slots/rebalance/%s/%d", c.xauth, value)
	var plans = make(map[string]int)
	if err := rpc.ApiPutJson(url, nil, &plans); err != nil {
		return nil, err
	} else {
		var m = make(map[int]int)
		for sid, gid := range plans {
			n, err := strconv.Atoi(sid)
			if err != nil {
				return nil, errors.Trace(err)
			}
			m[n] = gid
		}
		return m, nil
	}
}
