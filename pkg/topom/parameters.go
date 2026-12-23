package topom

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type migrationTuning struct{ parallel, bulks, bytes, keys int }

func dashboardOverrides(book policyBook) map[string]int64 {
	h := book[proxy.ParameterPolicy]
	if h == nil || h.Revision == 0 {
		return nil
	}
	var sets []proxy.ParameterSet
	if json.Unmarshal(h.Rules, &sets) != nil {
		return nil
	}
	return proxy.ParameterTarget(sets, "dashboard", "")
}
func (s *Topom) migrationParameters() migrationTuning {
	c := s.config
	v := migrationTuning{c.MigrationParallelSlots, c.MigrationAsyncMaxBulks, c.MigrationAsyncMaxBytes.AsInt(), c.MigrationAsyncNumKeys}
	if snap := s.topo.Load(); snap != nil {
		p := snap.dashboardParameters
		if n, ok := p["migration_parallel_slots"]; ok {
			v.parallel = int(n)
		}
		if n, ok := p["migration_async_maxbulks"]; ok {
			v.bulks = int(n)
		}
		if n, ok := p["migration_async_maxbytes"]; ok {
			v.bytes = int(n)
		}
		if n, ok := p["migration_async_numkeys"]; ok {
			v.keys = int(n)
		}
	}
	return v
}

type ParameterDefinition struct {
	proxy.ParameterRange
	Name       string `json:"name"`
	Category   string `json:"category"`
	Activation string `json:"activation"`
	Default    string `json:"default"`
}
type ParameterNode struct {
	Component string            `json:"component"`
	Address   string            `json:"address"`
	Token     string            `json:"token,omitempty"`
	Revision  int64             `json:"revision"`
	Status    string            `json:"status"`
	Startup   map[string]string `json:"startup,omitempty"`
	Current   map[string]string `json:"current,omitempty"`
	Target    map[string]string `json:"target,omitempty"`
	Drift     []string          `json:"drift,omitempty"`
}

type ParametersView struct {
	*models.PolicyHistory
	Definitions  []ParameterDefinition `json:"definitions"`
	Nodes        []ParameterNode       `json:"nodes"`
	Inconsistent []string              `json:"inconsistent"`
}

// 显式列举可展示的启动参数，不经反射导出路径、密钥和业务前缀。
func dashboardStartup(c *Config) map[string]string {
	values := map[string]any{
		"migration_parallel_slots": c.MigrationParallelSlots, "migration_async_maxbulks": c.MigrationAsyncMaxBulks,
		"migration_async_maxbytes": c.MigrationAsyncMaxBytes.Int64(), "migration_async_numkeys": c.MigrationAsyncNumKeys,
		"migration_method": c.MigrationMethod, "migration_timeout": c.MigrationTimeout.Duration().Milliseconds(),
		"stats_refresh_period": c.StatsRefreshPeriod.Duration().Milliseconds(), "history_enabled": c.HistoryEnabled,
		"history_period": c.HistoryPeriod.Duration().Milliseconds(), "history_retention_days": c.HistoryRetentionDays,
		"history_max_bytes": c.HistoryMaxBytes.Int64(), "alerts_enabled": c.AlertsEnabled, "audit_enabled": c.AuditEnabled,
		"rdb_analysis_max_upload_size": c.RDBAnalysisMaxUploadSize.Int64(), "rdb_analysis_max_concurrent_jobs": c.RDBAnalysisMaxConcurrentJobs,
		"pitr_max_concurrent_jobs": c.PitrMaxConcurrentJobs, "data_migration_max_concurrent_jobs": c.DataMigrationMaxConcurrentJobs,
		"sentinel_quorum": c.SentinelQuorum,
	}
	out := make(map[string]string)
	for k, v := range values {
		out[k] = fmt.Sprint(v)
	}
	return out
}

var parameterNotes = map[string][3]string{
	"proxy_engine":                       {"引擎", "", "进程实际使用的请求处理引擎。"},
	"proxy_memory_limit":                 {"内存", "B", "Go 运行时软内存上限，0 表示未指定。"},
	"proxy_qps_limit":                    {"流量", "请求/秒", "由 Proxy 限流页面单独管理，0 表示不限制。"},
	"proxy_multikey_aggregate":           {"路由", "", "同后端多键请求聚合。"},
	"backend_primary_only":               {"路由", "", "只从主节点读取。"},
	"backend_primary_parallel":           {"路由", "连接", "单后端主节点连接并行度。"},
	"backend_replica_parallel":           {"路由", "连接", "单后端副本连接并行度。"},
	"backend_number_databases":           {"路由", "DB", "可选数据库数量。"},
	"backend_recv_timeout":               {"路由", "ms", "接收后端响应的超时。"},
	"backend_send_timeout":               {"路由", "ms", "向后端发送请求的超时。"},
	"session_recv_bufsize":               {"连接", "B", "每个客户端的读缓冲区。"},
	"session_send_bufsize":               {"连接", "B", "每个客户端的写缓冲区。"},
	"session_keepalive_period":           {"连接", "ms", "TCP 保活周期。"},
	"session_break_on_failure":           {"连接", "", "后端执行失败时关闭会话。"},
	"hot_key_cache_enabled":              {"缓存", "", "静态精确键缓存开关。"},
	"hot_key_cache_max_entries":          {"缓存", "条", "静态与临时缓存共用的驻留条数。"},
	"hot_key_cache_max_bytes":            {"缓存", "B", "缓存驻留计费预算，0 表示不单独限制字节数。"},
	"hot_key_cache_max_value_size":       {"缓存", "B", "单个缓存值大小上限。"},
	"hot_key_cache_ttl":                  {"缓存", "ms", "静态缓存值有效期。"},
	"hot_key_cache_broadcast_enabled":    {"缓存", "", "启用跨代理写后失效广播。"},
	"audit_enabled":                      {"安全", "", "本地审计开关。"},
	"client_extensions_enabled":          {"协议", "", "客户端标识与名称扩展。"},
	"codis_acl_enabled":                  {"安全", "", "允许接收统一 ACL。"},
	"session_auth_bruteforce_enabled":    {"安全", "", "客户端 AUTH 暴力破解防护。"},
	"etcd_register_online":               {"发现", "", "登记已上线的 Proxy。"},
	"migration_method":                   {"slot 迁移", "", "slot 迁移转发方式。"},
	"migration_timeout":                  {"slot 迁移", "ms", "slot 迁移后端操作超时。"},
	"stats_refresh_period":               {"监控", "ms", "节点状态刷新周期。"},
	"history_enabled":                    {"监控", "", "采集并保存历史指标。"},
	"history_period":                     {"监控", "ms", "历史与告警采集周期。"},
	"history_retention_days":             {"监控", "天", "最长保留天数。"},
	"history_max_bytes":                  {"监控", "B", "历史存储容量上限。"},
	"alerts_enabled":                     {"监控", "", "告警引擎开关。"},
	"rdb_analysis_max_upload_size":       {"数据", "B", "单个上传文件大小上限。"},
	"rdb_analysis_max_concurrent_jobs":   {"数据", "任务", "并发 RDB 分析数。"},
	"pitr_max_concurrent_jobs":           {"数据", "任务", "并发闪回数。"},
	"data_migration_max_concurrent_jobs": {"数据", "任务", "并发迁移数。"},
	"sentinel_quorum":                    {"高可用", "节点", "Sentinel 判断故障的法定数量。"},
}

func parameterDefinitions() []ParameterDefinition {
	limits := proxy.ParameterLimits()
	var defs []ParameterDefinition
	for component, base := range map[string]map[string]string{"proxy": proxy.ParameterStartup(proxy.NewDefaultConfig()), "dashboard": dashboardStartup(NewDefaultConfig())} {
		for name, v := range base {
			note := parameterNotes[name]
			d := ParameterDefinition{Name: name, Default: v, Activation: "restart", Category: note[0],
				ParameterRange: proxy.ParameterRange{Component: component, Unit: note[1], Description: note[2]}}
			if limit, ok := limits[name]; ok {
				d.ParameterRange = limit
				d.Activation = "new_session"
				d.Category = "连接"
				if component == "dashboard" {
					d.Activation = "new_batch"
					d.Category = "slot 迁移"
				}
			}
			if name == "proxy_qps_limit" {
				d.Activation = "managed"
			}
			defs = append(defs, d)
		}
	}
	for _, k := range []struct{ name, unit, desc string }{
		{"maxmemory", "B", "INFO 返回的内存上限。"}, {"maxclients", "连接", "INFO 返回的最大客户端连接数。"},
		{"maxmemory_policy", "", "INFO 返回的内存淘汰策略。"}, {"aof_enabled", "0/1", "INFO 返回的 AOF 启用状态。"},
	} {
		defs = append(defs, ParameterDefinition{Name: k.name, Activation: "readonly", Category: "引擎", ParameterRange: proxy.ParameterRange{Component: "valkey", Unit: k.unit, Description: k.desc}})
	}
	slices.SortFunc(defs, func(a, b ParameterDefinition) int {
		if n := cmp.Compare(a.Component, b.Component); n != 0 {
			return n
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return defs
}

func parameterServerNode(addr string, st *RedisStats, now time.Time, fresh time.Duration) ParameterNode {
	node := ParameterNode{Address: addr, Component: "valkey", Status: "missing", Current: map[string]string{}}
	if st == nil || st.Error != nil || st.Timeout || st.Stats == nil {
		return node
	}
	if st.UnixTime <= 0 || now.Unix()-st.UnixTime > int64(fresh.Seconds()) || st.UnixTime > now.Unix()+1 {
		node.Status = "stale"
		return node
	}
	for _, k := range []string{"maxmemory", "maxclients", "aof_enabled"} {
		if n, e := strconv.ParseUint(st.Stats[k], 10, 64); e == nil {
			node.Current[k] = strconv.FormatUint(n, 10)
		}
	}
	switch v := st.Stats["maxmemory_policy"]; v {
	case "noeviction", "allkeys-lru", "allkeys-lfu", "allkeys-random", "volatile-lru", "volatile-lfu", "volatile-random", "volatile-ttl":
		node.Current["maxmemory_policy"] = v
	}
	if len(node.Current) > 0 {
		node.Status = "ready"
	}
	return node
}

func (s *Topom) parameterView(u *PolicyUpdate) (*ParametersView, error) {
	view, e := s.policyView(proxy.ParameterPolicy, u)
	if e != nil {
		return nil, e
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	var sets []proxy.ParameterSet
	if e = json.Unmarshal(view.Rules, &sets); e != nil {
		return nil, e
	}
	defs := parameterDefinitions()
	v := &ParametersView{PolicyHistory: view.PolicyHistory, Definitions: defs, Inconsistent: []string{}}
	base := dashboardStartup(s.config)
	dash := ParameterNode{Address: s.model.AdminAddr, Component: "dashboard", Status: "ready", Startup: base, Current: maps.Clone(base), Target: maps.Clone(base), Revision: view.Revision}
	for k, n := range snap.dashboardParameters {
		dash.Current[k] = strconv.FormatInt(n, 10)
	}
	for k, n := range proxy.ParameterTarget(sets, "dashboard", "") {
		dash.Target[k] = strconv.FormatInt(n, 10)
	}
	if h := snap.policies[proxy.ParameterPolicy]; h != nil && h.Revision != view.Revision {
		dash.Revision = h.Revision
		dash.Status = "conflict"
	}
	v.Nodes = append(v.Nodes, dash)
	unique := make(map[string]string)
	drift := make(map[string]bool)
	for _, p := range view.Proxies {
		node := ParameterNode{Component: "proxy", Token: p.Token, Address: p.Address, Status: p.Status, Target: map[string]string{}}
		if p.PolicyStatus != nil {
			node.Revision = p.Revision
			if x := p.Parameters; x != nil {
				node.Startup = map[string]string{}
				node.Current = map[string]string{}
				for _, d := range defs {
					if d.Component != "proxy" {
						continue
					}
					if s, ok := x.Startup[d.Name]; ok {
						node.Startup[d.Name] = s
					}
					if val, ok := x.Current[d.Name]; ok {
						node.Current[d.Name] = val
						if a, exists := unique[d.Name]; exists && a != val {
							drift[d.Name] = true
						}
						unique[d.Name] = val
					}
				}
				node.Target = maps.Clone(node.Startup)
			} else {
				node.Status = "unsupported"
			}
		}
		for k, n := range proxy.ParameterTarget(sets, "proxy", p.Token) {
			node.Target[k] = strconv.FormatInt(n, 10)
		}
		if q := snap.proxyQPSLimit; shouldSyncProxyQPSLimit(q) {
			node.Target["proxy_qps_limit"] = strconv.FormatInt(q.Limit, 10)
		}
		for k, target := range node.Target {
			if cur, ok := node.Current[k]; ok && cur != target {
				node.Drift = append(node.Drift, k)
			}
		}
		slices.Sort(node.Drift)
		v.Nodes = append(v.Nodes, node)
	}
	v.Inconsistent = slices.Sorted(maps.Keys(drift))
	st := s.readStatsView()
	now := time.Now()
	for _, g := range models.SortGroup(snap.group) {
		for _, member := range g.Servers {
			v.Nodes = append(v.Nodes, parameterServerNode(member.Addr, st.servers[member.Addr], now, max(3*s.statsRefreshPeriod(), 10*time.Second)))
		}
	}
	return v, nil
}

func (s *apiServer) Parameters(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	var u *PolicyUpdate
	if r.Method == http.MethodPut {
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*models.MaxPolicyBytes))
		u = &PolicyUpdate{}
		if e != nil || httpx.DecodeStrictJSON(data, u) != nil || u.Expected == nil {
			s.writeError(w, fmt.Errorf("invalid parameter request"))
			return
		}
	}
	v, e := s.topom.parameterView(u)
	if e != nil {
		s.writeError(w, e)
		return
	}
	if u != nil {
		s.topom.recordEvent("policy", "policy/parameters", fmt.Sprintf("revision=%d", v.Revision))
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}
