package proxy

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const ParameterPolicy = "parameters"

// 只接受下列可运行时调整的标量。启动配置和业务账号凭据不经版本接口传递。
type ParameterRange struct {
	Component   string `json:"component"`
	Min         int64  `json:"min"`
	Max         int64  `json:"max"`
	Unit        string `json:"unit"`
	Description string `json:"description"`
}

func ParameterLimits() map[string]ParameterRange {
	return map[string]ParameterRange{
		"proxy_max_clients":        {"proxy", 1, 1000000, "连接", "新连接准入上限。调低不会断开已有连接。"},
		"session_max_pipeline":     {"proxy", 1, 1000000, "请求", "新会话允许积压的请求上限，过小可能导致客户端连接关闭。"},
		"session_recv_timeout":     {"proxy", 0, 86400000, "ms", "新会话的空闲读取超时。0 表示不设置超时。"},
		"session_send_timeout":     {"proxy", 0, 86400000, "ms", "新会话的响应写入超时。0 表示不设置超时。"},
		"proxy_raw_passthrough":    {"proxy", 0, 1, "0/1", "新连接的普通单键帧直通开关。特殊请求仍会回到解析路径。"},
		"migration_parallel_slots": {"dashboard", 1, 1024, "slot", "下批 slot 迁移并发上限。仍受源组和目标组互斥限制。"},
		"migration_async_numkeys":  {"dashboard", 1, 1000000, "键", "半异步 slot 迁移每轮尝试迁移的键数。"},
		"migration_async_maxbytes": {"dashboard", 1024, 512 << 20, "B", "半异步 slot 迁移每轮最大传输字节数。"},
		"migration_async_maxbulks": {"dashboard", 1, 1000000, "片段", "半异步 slot 迁移每轮最大片段数。"},
	}
}

type ParameterSet struct {
	ID        string           `json:"id"`
	Component string           `json:"component"`
	Template  bool             `json:"template,omitempty"`
	Targets   []string         `json:"targets,omitempty"`
	Values    map[string]int64 `json:"values"`
}

type runtimeParameters struct {
	clients, pipeline int
	recv, send        time.Duration
	raw               bool
}

type parameterPolicy struct{ sets []ParameterSet }

func compileParameters(data json.RawMessage) (*parameterPolicy, error) {
	var sets []ParameterSet
	if err := httpx.DecodeStrictJSON(data, &sets); err != nil {
		return nil, err
	}
	if len(sets) > 64 {
		return nil, fmt.Errorf("最多保存 64 个参数组和模板")
	}
	limits := ParameterLimits()
	seen := map[string]bool{}
	for i, s := range sets {
		if seen[s.ID] || !ruleName.MatchString(s.ID) {
			return nil, fmt.Errorf("参数组名称无效或重复")
		}
		seen[s.ID] = true
		if len(s.Values) == 0 || len(s.Targets) > 256 || (s.Template || s.Component != "proxy") && len(s.Targets) > 0 {
			return nil, fmt.Errorf("参数组内容或节点范围无效")
		}
		for k, n := range s.Values {
			l, ok := limits[k]
			if !ok || l.Component != s.Component || n < l.Min || n > l.Max {
				return nil, fmt.Errorf("参数 %s 不支持在线修改或值超出范围", k)
			}
		}
		for j, t := range s.Targets {
			if !ruleName.MatchString(t) || slices.Contains(s.Targets[:j], t) {
				return nil, fmt.Errorf("目标节点标识无效或重复")
			}
		}
		if s.Template {
			continue
		}
		for _, v := range sets[:i] {
			if v.Template || s.Component != v.Component {
				continue
			}
			overlap := len(v.Targets) == 0 || len(s.Targets) == 0
			for _, token := range s.Targets {
				if slices.Contains(v.Targets, token) {
					overlap = true
					break
				}
			}
			if !overlap {
				continue
			}
			for key := range s.Values {
				if _, ok := v.Values[key]; ok {
					return nil, fmt.Errorf("参数 %s 的发布范围重叠", key)
				}
			}
		}
	}
	return &parameterPolicy{sets}, nil
}

func ParameterTarget(sets []ParameterSet, component, token string) map[string]int64 {
	v := make(map[string]int64)
	for _, s := range sets {
		if !s.Template && s.Component == component && (len(s.Targets) == 0 || slices.Contains(s.Targets, token)) {
			maps.Copy(v, s.Values)
		}
	}
	return v
}
func (p *parameterPolicy) counters() []RuleCounters { return nil }
func (p *parameterPolicy) install(d *Router, token string) {
	values := ParameterTarget(p.sets, "proxy", token)
	if len(values) == 0 {
		d.parameters.Store(nil)
		return
	}
	v := startupParameters(d.config)
	if n, ok := values["proxy_max_clients"]; ok {
		v.clients = int(n)
	}
	if n, ok := values["session_max_pipeline"]; ok {
		v.pipeline = int(n)
	}
	if n, ok := values["session_recv_timeout"]; ok {
		v.recv = time.Duration(n) * time.Millisecond
	}
	if n, ok := values["session_send_timeout"]; ok {
		v.send = time.Duration(n) * time.Millisecond
	}
	if n, ok := values["proxy_raw_passthrough"]; ok {
		v.raw = n == 1
	}
	d.parameters.Store(&v)
}
func startupParameters(c *Config) runtimeParameters {
	return runtimeParameters{clients: c.ProxyMaxClients, pipeline: c.SessionMaxPipeline, recv: c.SessionRecvTimeout.Duration(), send: c.SessionSendTimeout.Duration(), raw: c.ProxyRawPassthrough}
}
func (s *Session) useRaw() bool {
	if s.params != nil {
		return s.params.raw
	}
	return s.config.ProxyRawPassthrough
}
func (s *Session) pipelineLimit() int {
	if s.params != nil {
		return s.params.pipeline
	}
	return s.config.SessionMaxPipeline
}
func (s *Session) maxClients() int {
	if s.params != nil {
		return s.params.clients
	}
	return s.config.ProxyMaxClients
}

// ParameterSnapshot 限定脱敏字段。只上报该节点启动值及当前新连接采用的值。
type ParameterSnapshot struct {
	Startup map[string]string `json:"startup"`
	Current map[string]string `json:"current"`
}

func (v runtimeParameters) values() map[string]string {
	raw := "0"
	if v.raw {
		raw = "1"
	}
	return map[string]string{
		"proxy_max_clients": strconv.Itoa(v.clients), "session_max_pipeline": strconv.Itoa(v.pipeline),
		"session_recv_timeout": strconv.FormatInt(v.recv.Milliseconds(), 10), "session_send_timeout": strconv.FormatInt(v.send.Milliseconds(), 10),
		"proxy_raw_passthrough": raw}
}

func ParameterStartup(c *Config) map[string]string {
	v := startupParameters(c).values()
	fields := map[string]any{
		"proxy_engine": c.ProxyEngine, "proxy_memory_limit": c.ProxyMemoryLimit.Int64(),
		"proxy_qps_limit": c.ProxyQPSLimit, "proxy_multikey_aggregate": c.ProxyMultiKeyAggregate,
		"backend_primary_only": c.BackendPrimaryOnly, "backend_primary_parallel": c.BackendPrimaryParallel,
		"backend_replica_parallel": c.BackendReplicaParallel, "backend_number_databases": c.BackendNumberDatabases,
		"backend_recv_timeout": c.BackendRecvTimeout.Duration().Milliseconds(), "backend_send_timeout": c.BackendSendTimeout.Duration().Milliseconds(),
		"session_recv_bufsize": c.SessionRecvBufsize.Int64(), "session_send_bufsize": c.SessionSendBufsize.Int64(),
		"session_keepalive_period": c.SessionKeepAlivePeriod.Duration().Milliseconds(), "session_break_on_failure": c.SessionBreakOnFailure,
		"hot_key_cache_enabled": c.HotKeyCacheEnabled, "hot_key_cache_max_entries": c.HotKeyCacheMaxEntries,
		"hot_key_cache_max_bytes": c.HotKeyCacheMaxBytes.Int64(), "hot_key_cache_max_value_size": c.HotKeyCacheMaxValueSize.Int64(),
		"hot_key_cache_ttl": c.HotKeyCacheTTL.Duration().Milliseconds(), "hot_key_cache_broadcast_enabled": c.HotKeyCacheBroadcastEnabled,
		"audit_enabled": c.AuditEnabled, "client_extensions_enabled": c.ClientExtensionsEnabled, "codis_acl_enabled": c.CodisACLEnabled,
		"session_auth_bruteforce_enabled": c.SessionAuthBruteforceEnabled, "etcd_register_online": c.EtcdRegisterOnline,
	}
	for k, x := range fields {
		v[k] = fmt.Sprint(x)
	}
	return v
}

func (d *Router) parameterSnapshot() *ParameterSnapshot {
	base := ParameterStartup(d.config)
	cur := maps.Clone(base)
	if p := d.parameters.Load(); p != nil {
		maps.Copy(cur, p.values())
	}
	if q := d.qpsLimiter.Stats(); q.Visible() {
		cur["proxy_qps_limit"] = strconv.FormatInt(q.Limit, 10)
	}
	if d.config.ProxyEngine == EngineReactor && !d.reactorActive.Load() {
		cur["proxy_engine"] = EngineLegacy
	}
	return &ParameterSnapshot{Startup: base, Current: cur}
}
