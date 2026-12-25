// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"bytes"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	redisutils "github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// deprecatedJodisSHA is the last commit that supported the jodis_* options of
// the proxy config; errors for those options point at it.
const deprecatedJodisSHA = "c635ade0424a1448fb251f32b88d64ca7cf9a555"

// deprecatedJodisOptions are the removed Jodis registration fields. They are
// only recognized so a TOML file that still carries one is rejected by name,
// even when its value is empty.
var deprecatedJodisOptions = []string{
	"jodis_name",
	"jodis_addr",
	"jodis_auth",
	"jodis_timeout",
	"jodis_compatible",
}

const DefaultConfig = `
##################################################
#                                                #
#                  KibiKV Proxy                  #
#                                                #
##################################################

# Set KibiKV Product Name/Auth.
# Omitted product_name keeps the legacy cluster identity. Keep your existing name on upgrades.
product_name = "kibikv-demo"
product_auth = ""

# Set auth for client session
#   1. product_auth is used for auth validation among kibikv-core,
#      kibikv-proxy and kibikv-server.
#   2. session_auth is different from product_auth, it requires clients
#      to issue AUTH <PASSWORD> before processing any other commands.
session_auth = ""

# 客户端名称与 ID 兼容。协议和管理端连接终止分别授权。
client_extensions_enabled = false
# RESET 清理当前会话。解除阻塞还需 CLIENT 扩展和阻塞或等待开关。
session_reset_enabled = false
client_unblock_enabled = false
client_kill_enabled = false
# 允许 CLIENT KILL 组合过滤与批量断连，依赖上述两个开关，始终跳过当前连接。
client_kill_filter_enabled = false
session_admin_kill_enabled = false

# 允许在稳定主库调用 FCALL_RO 和查看 FUNCTION LIST / STATS，不安装函数库。
function_read_enabled = false

# 额外允许在稳定主库显式调用 FCALL，包含只读调用和函数元数据查询。
function_call_enabled = false

# 启用 HELLO 2/3 协商，默认入站和共享连接继续使用 RESP2。
resp3_enabled = false
# 每个跟踪会话在各主库维持 RESP3 独享连接。BCAST 会广播键名，需显式允许。
client_tracking_enabled = false
client_tracking_bcast_enabled = false

# 在同一迁移单元、身份和 DB 内启用原生 WATCH / MULTI 事务。
transactions_enabled = false

# 开启频道发布、跨分片订阅与全局 PUBSUB 查询。普通和分片频道独立。
pubsub_enabled = false

# 仅允许同一迁移单元的 List、ZSet 和 Stream 阻塞命令，独占一条主库连接。
blocking_commands_enabled = false
# 任一确认开关开启后，写入会话按主库保留独享连接，受下方配额及空闲时间约束。
wait_enabled = false
waitaof_enabled = false

# 独享后端连接配额。只在显式启用的功能实际使用时建连。
dedicated_max_connections = 256
dedicated_max_per_user = 64
dedicated_max_per_node = 128
dedicated_idle_timeout = "2m"

# 仅不同迁移单元使用下列开关和限制。同 tag 命令继续由后端直接执行。
cross_slot_sets_enabled = false
cross_slot_zsets_enabled = false
cross_slot_lcs_enabled = false
cross_slot_touch_enabled = false
cross_slot_max_keys = 32
cross_slot_max_primaries = 8
cross_slot_max_results = 10000
cross_slot_max_bytes = "8mb"
cross_slot_timeout = "2s"
cross_slot_concurrency = 8

# 允许在稳定主库原子执行同 tag 的 RENAME、RENAMENX、MSETNX 和 BITOP。
same_tag_writes_enabled = false

# 允许在稳定主库 RESTORE 单键，序列化数据最多 16 MiB。
restore_enabled = false

# 允许 RESTORE 使用 REPLACE 覆盖已有键，需先开启 restore_enabled。
restore_replace_enabled = false

# 允许 SCRIPT EXISTS 查询脚本在所有主库的覆盖情况。
script_exists_enabled = false

# 允许客户端显式向所有稳定主库执行 SCRIPT LOAD，也开放 SCRIPT EXISTS。
script_load_enabled = false

# 允许按键查询 OBJECT ENCODING、REFCOUNT、IDLETIME、FREQ 和命令帮助。
object_enabled = false

# 允许 TIME，时间取自当前 Proxy 主机。
proxy_time_enabled = false

# 允许 MEMORY STATS 汇总、按主库查询 STATS / DOCTOR 和 HELP。原有 USAGE 不受影响。
memory_extensions_enabled = false

# 按当前 DB 的分片键数加权抽取 RANDOMKEY，要求全部主库支持 SLOTSINFO。
global_randomkey_enabled = false

# 允许 INFO AGGREGATE 按主库汇总白名单指标，原 INFO 与指定地址查询保持不变。
global_info_enabled = false

# 开启当前逻辑 DB 的 DBSIZE，按主库和实际 slot 归属统计。
global_dbsize_enabled = false

# 使用稳定主库的 SLOTSSCAN 逐 slot 遍历当前 DB，游标在本进程内有效。
global_scan_enabled = false

# Enable IP-based brute-force protection for session AUTH. Disabled by default.
session_auth_bruteforce_enabled = false
session_auth_bruteforce_max_failures = 5
session_auth_bruteforce_lock_duration = "60s"
# 额外允许管理接口查看来源 IP 明细并按当前锁定编号手动解锁。
session_auth_bruteforce_admin = false

# Enable KibiKV-managed Valkey ACL for client sessions. Disabled by default.
codis_acl_enabled = false

# ACL 业务用户共享连接。额度跨所有 DB、主副池和协议，0 为不限。
# 空闲期从最后一条回复起算，设为 0 关闭回收。
acl_backend_max_connections = 0
acl_backend_max_per_user = 0
acl_backend_max_per_node = 0
acl_backend_idle_timeout = "5m"

# Set backend service auth. Empty values keep using product_auth.
backend_auth_username = ""
backend_auth_password = ""

# 外连 Valkey，空值沿用 TCP。CA 为 PEM 文件或 system，双向认证再填写证书链和私钥。
backend_tls_ca_file = ""
backend_tls_cert_file = ""
backend_tls_key_file = ""
# Sentinel 管理与事件订阅独立配置，不复用后端的客户端证书。
sentinel_tls_ca_file = ""
sentinel_tls_cert_file = ""
sentinel_tls_key_file = ""

# Proxy 客户端入口。证书和私钥必须成对设置，额外配置客户端 CA 即要求双向认证。
tls_cert_file = ""
tls_key_file = ""
tls_client_ca_file = ""

# 管理端独立双向 TLS。三项留空时沿用 HTTP，启用时必须同时设置。
admin_tls_cert_file = ""
admin_tls_key_file = ""
admin_tls_client_ca_file = ""

# Set bind address for admin(rpc), tcp only.
admin_addr = "0.0.0.0:11080"

# Set bind address for proxy, proto_type can be "tcp", "tcp4", "tcp6", "unix" or "unixpacket".
proto_type = "tcp4"
proxy_addr = "0.0.0.0:19000"

# Data-plane engine. "legacy" is the default and keeps the per-session
# goroutine model; "reactor" is the experimental sharded per-core event-loop
# engine (doc/performance_10x_optimization_design_zh.md §4.2 P8). The reactor
# needs epoll, so any other platform logs a warning and falls back to legacy.
# It has never been validated on a real Linux machine: enabling it is a two-key
# operation, proxy_engine = "reactor" is rejected unless the opt-in below is
# true, and a prominent warning is logged at startup.
proxy_engine = "legacy"
proxy_engine_experimental = false

# 允许受控滚动升级临时拒绝新连接。默认不启用，既有会话不强制断开。
proxy_rollout_enabled = false

# 选填，沿用被替换实例的 32 位小写十六进制 token。每个入口必须唯一。
# 留空保持原有算法。必须先隔离原实例，禁止两台在线进程共用。
proxy_token = ""

# 默认保留未登记命令的历史兼容转发。reject 仅接受内置命令和下方显式登记的扩展。
# 扩展必须只有一个键且位于首个参数，其他参数不得为键。仍按可能写入和 @UNKNOWN 处理。
proxy_unknown_commands = "legacy"
proxy_single_key_extensions = []

# Enable limited CLUSTER NODES compatibility for cluster-mode SDK bootstrap.
# Allowed values: "disabled", "self", "all".
cluster_nodes_compat = "disabled"
cluster_nodes_refresh_period = "30s"

# 需 self 或 all。允许 CLUSTER SLOTS、SHARDS、INFO、KEYSLOT 及 READONLY、READWRITE 握手。
cluster_discovery_enabled = false
# 允许 SENTINEL get-master-addr-by-name <product_name> 发现当前 Proxy。
sentinel_discovery_enabled = false

# Enable online proxy registration/discovery through the coordinator.
#   1. Once the proxy is online it publishes an online record for its token.
#      The lease TTL is fixed at 30s and maintained by the registration
#      implementation, not by this config.
#   2. cluster_nodes_compat = "all" requires this to be enabled: it then polls
#      the online records of the same product to answer CLUSTER NODES.
#   3. Leaving it false with cluster_nodes_compat = "all" is rejected by
#      validation; a proxy without it never connects to the coordinator.
etcd_register_online = false

# Set datacenter of proxy.
proxy_datacenter = ""

# Set max number of alive sessions.
proxy_max_clients = 1000

# Set total accepted requests per second for this proxy process. 0 to disable.
proxy_qps_limit = 0

# Sample one request in N for a rolling latency breakdown. 0 disables it.
diagnostics_sample_every = 0
diagnostics_slow_us = 5000

# 本地异步审计，按集群和节点隔离。单文件 1 至 16 MiB。
audit_enabled = false
audit_directory = "data/audit"
audit_file_bytes = "4mb"
audit_keep_files = 8
audit_days = 7
audit_queue = 4096
# 常驻写请求审计，可选限定账号及键前缀。临时全量仅追加，不缩小此范围。
audit_writes = true
audit_write_user = ""
audit_write_prefix = ""

# Write ordinary single-key commands to the backend and back as raw RESP frames
# instead of decoding and re-encoding the AST. Falls back automatically for
# multi-key, locally handled, migrating and hot-key-cache/mirror paths.
proxy_raw_passthrough = true

# Aggregate MGET/MSET/DEL/EXISTS keys that share one stable backend into a
# single backend command instead of one sub-request per key. Only stable slots
# (not migrating, not locked) are aggregated; every other key keeps the
# ordinary per-key path (slotsmgrt while migrating). A single-backend MSET is
# then atomic on that shard and its backend error is passed through verbatim,
# which is exactly why this first version ships disabled: enable it only after
# grayscale checks of return values, actual writes, the migration fence and the
# mirror behavior.
proxy_multikey_aggregate = false

# legacy 使用下方的堆占位和堆外额度。runtime 关闭这两项，由 Go 管理连接缓冲。
# 两种模式均支持 proxy_memory_limit，未设置软限制时沿用 GOMEMLIMIT。
proxy_memory_mode = "legacy"

# Set max offheap memory size. (0 to disable)
proxy_max_offheap_size = "1024mb"

# Set heap placeholder to reduce GC frequency.
proxy_heap_placeholder = "256mb"

# Set a soft memory limit for the Go runtime (debug.SetMemoryLimit). (0 to disable, GOGC stays untouched)
proxy_memory_limit = "0"

# Proxy will ping backend redis (and clear 'MASTERDOWN' state) in a predefined interval. (0 to disable)
backend_ping_period = "5s"

# Set backend recv buffer size & timeout.
backend_recv_bufsize = "128kb"
backend_recv_timeout = "30s"

# Set backend send buffer & timeout.
backend_send_bufsize = "128kb"
backend_send_timeout = "30s"

# Set backend pipeline buffer size.
backend_max_pipeline = 20480

# Set backend never read replica groups, default is false
backend_primary_only = false

# Set backend parallel connections per server
backend_primary_parallel = 1
backend_replica_parallel = 1

# Set backend tcp keepalive period. (0 to disable)
backend_keepalive_period = "75s"

# Set number of databases of backend.
backend_number_databases = 16

# If there is no request from client for a long time, the connection will be closed. (0 to disable)
# Set session recv buffer size & timeout.
session_recv_bufsize = "128kb"
session_recv_timeout = "30m"

# Set session send buffer size & timeout.
session_send_bufsize = "64kb"
session_send_timeout = "30s"

# Make sure this is higher than the max number of requests for each pipeline request, or your client may be blocked.
# Set session pipeline buffer size.
session_max_pipeline = 10000

# 每个连接中待完成请求和回复的字节高水位。降至一半恢复读取。
# 在途回复超过两倍水位时隔离该客户端，允许单条大回复独占额度。
# Proxy 总额度还包括正在接收的请求。两项分别设为 0 可关闭对应限制。
session_pipeline_bytes = "16mb"
proxy_pipeline_bytes = "1gb"

# Set session tcp keepalive period. (0 to disable)
session_keepalive_period = "75s"

# Set session to be sensitive to failures. Default is false, instead of closing socket, proxy will send an error response to client.
session_break_on_failure = false

# Enable local short-TTL cache for configured string hot keys. Disabled by default.
# The cache is per proxy process. Writes through the same proxy invalidate local
# entries, while writes through other proxies or direct Redis connections converge
# after hot_key_cache_ttl unless best-effort broadcast invalidation is enabled.
hot_key_cache_enabled = false
hot_key_cache_ttl = "1s"
hot_key_cache_max_entries = 1024
# 静态和临时规则共用的驻留字节预算。0 表示仅按条目数和单值限制。
hot_key_cache_max_bytes = "0"
hot_key_cache_max_value_size = "64kb"
hot_key_cache_keys = []
hot_key_cache_broadcast_enabled = false
hot_key_cache_broadcast_timeout = "100ms"
hot_key_cache_broadcast_queue_size = 1024

# Mirror (shadow) client commands to a secondary Redis-compatible endpoint, fire-and-forget,
# in the spirit of Envoy's Redis request_mirror_policy. Disabled by default.
# This is command-level dual write, NOT replication: replies are discarded, failures only
# increment stats and never affect the client reply; each client command is mirrored once
# (original argv) over one pipelined connection per database.
mirror_enabled = false
# host:port of the mirror target: standalone Valkey/Redis, or another KibiKV proxy.
mirror_addr = ""
# Optional credentials for AUTH on the mirror connection (password-only AUTH if username is empty).
# Authenticated connections verify their effective DB with CLIENT INFO (requires +client|info).
mirror_username = ""
mirror_password = ""
# 独立的镜像信任与身份，不继承主库的证书。
mirror_tls_ca_file = ""
mirror_tls_cert_file = ""
mirror_tls_key_file = ""
# "write": mirror only commands that may write (OpFlag Write|MayWrite); "all": every routed command.
mirror_mode = "write"
# "success": submit when a non-error primary reply is processed, before client socket I/O.
# "dispatch": submit on forwarding. Incompatible with codis_acl_enabled.
# Each DB sends in mirror enqueue order. Concurrent sessions can differ from primary execution order.
mirror_trigger = "success"
# Bounded queue capacity per database and process-wide byte budget across all DB queues.
# Overflow is dropped without blocking clients and counted in stats.
mirror_queue_size = 1024
mirror_queue_max_bytes = "64mb"
# Max in-flight pipelined commands per mirror DB connection.
mirror_max_pipeline = 4096
# Dedicated dial/IO timeouts. Zero disables idle PING. Recovery after a long outage requires PING.
mirror_dial_timeout = "2s"
mirror_io_timeout = "5s"
mirror_ping_period = "5s"

# Set metrics server (such as http://localhost:28000), proxy will report json formatted metrics to specified server in a predefined period.
metrics_report_server = ""
metrics_report_period = "1s"

# Set influxdb server (such as http://localhost:8086), proxy will report metrics to influxdb.
metrics_report_influxdb_server = ""
metrics_report_influxdb_period = "1s"
metrics_report_influxdb_username = ""
metrics_report_influxdb_password = ""
metrics_report_influxdb_database = ""

# Set statsd server (such as localhost:8125), proxy will report metrics to statsd.
metrics_report_statsd_server = ""
metrics_report_statsd_period = "1s"
metrics_report_statsd_prefix = ""
`

type Config struct {
	audit.Settings
	tlsconfig.Files
	tlsconfig.Outbound
	MirrorTLSCAFile      string `toml:"mirror_tls_ca_file" json:"-"`
	MirrorTLSCertFile    string `toml:"mirror_tls_cert_file" json:"-"`
	MirrorTLSKeyFile     string `toml:"mirror_tls_key_file" json:"-"`
	mirrorPeer           tlsconfig.Peer
	AdminTLSCertFile     string `toml:"admin_tls_cert_file" json:"-"`
	AdminTLSKeyFile      string `toml:"admin_tls_key_file" json:"-"`
	AdminTLSClientCAFile string `toml:"admin_tls_client_ca_file" json:"-"`
	AuditWrites          bool   `toml:"audit_writes" json:"audit_writes"`
	AuditWriteUser       string `toml:"audit_write_user" json:"-"`
	AuditWritePrefix     string `toml:"audit_write_prefix" json:"-"`
	ProtoType            string `toml:"proto_type" json:"proto_type"`
	ProxyAddr            string `toml:"proxy_addr" json:"proxy_addr"`
	AdminAddr            string `toml:"admin_addr" json:"admin_addr"`

	// ProxyEngine selects the client data-plane engine: EngineLegacy (the
	// default, one reader and one writer goroutine per session) or
	// EngineReactor (the sharded per-core event-loop engine, Linux only).
	ProxyEngine string `toml:"proxy_engine" json:"proxy_engine"`

	// ProxyEngineExperimental is the deliberate second switch required to run
	// the experimental reactor engine. proxy_engine = "reactor" is rejected by
	// Validate unless this is true, so the engine cannot be enabled by
	// accident or by copying a config that only flips one field.
	ProxyEngineExperimental  bool     `toml:"proxy_engine_experimental" json:"proxy_engine_experimental"`
	ProxyUnknownCommands     string   `toml:"proxy_unknown_commands" json:"proxy_unknown_commands,omitempty"`
	ProxySingleKeyExtensions []string `toml:"proxy_single_key_extensions" json:"proxy_single_key_extensions,omitempty"`
	ProxyToken               string   `toml:"proxy_token" json:"proxy_token,omitempty"`
	ProxyRolloutEnabled      bool     `toml:"proxy_rollout_enabled" json:"proxy_rollout_enabled"`

	HostProxy string `toml:"-" json:"-"`
	HostAdmin string `toml:"-" json:"-"`

	ClusterDiscoveryEnabled   bool              `toml:"cluster_discovery_enabled" json:"cluster_discovery_enabled"`
	SentinelDiscoveryEnabled  bool              `toml:"sentinel_discovery_enabled" json:"sentinel_discovery_enabled"`
	ClusterNodesCompat        string            `toml:"cluster_nodes_compat" json:"cluster_nodes_compat"`
	ClusterNodesRefreshPeriod timesize.Duration `toml:"cluster_nodes_refresh_period" json:"cluster_nodes_refresh_period"`
	EtcdRegisterOnline        bool              `toml:"etcd_register_online" json:"etcd_register_online"`

	ProductName             string `toml:"product_name" json:"product_name"`
	ProductAuth             string `toml:"product_auth" json:"-"`
	SessionAuth             string `toml:"session_auth" json:"-"`
	ClientExtensionsEnabled bool   `toml:"client_extensions_enabled" json:"client_extensions_enabled"`
	SessionResetEnabled     bool   `toml:"session_reset_enabled" json:"session_reset_enabled"`
	ClientUnblockEnabled    bool   `toml:"client_unblock_enabled" json:"client_unblock_enabled"`
	ClientKillEnabled       bool   `toml:"client_kill_enabled" json:"client_kill_enabled"`
	ClientKillFilterEnabled bool   `toml:"client_kill_filter_enabled" json:"client_kill_filter_enabled"`
	SessionAdminKillEnabled bool   `toml:"session_admin_kill_enabled" json:"session_admin_kill_enabled"`

	GlobalScanEnabled bool `toml:"global_scan_enabled" json:"global_scan_enabled"`

	GlobalDBSizeEnabled bool `toml:"global_dbsize_enabled" json:"global_dbsize_enabled"`

	GlobalInfoEnabled bool `toml:"global_info_enabled" json:"global_info_enabled"`

	GlobalRandomKeyEnabled bool `toml:"global_randomkey_enabled" json:"global_randomkey_enabled"`

	MemoryExtensionsEnabled bool `toml:"memory_extensions_enabled" json:"memory_extensions_enabled"`

	ProxyTimeEnabled bool `toml:"proxy_time_enabled" json:"proxy_time_enabled"`

	ObjectEnabled bool `toml:"object_enabled" json:"object_enabled"`

	ScriptLoadEnabled bool `toml:"script_load_enabled" json:"script_load_enabled"`

	ScriptExistsEnabled bool `toml:"script_exists_enabled" json:"script_exists_enabled"`

	RestoreReplaceEnabled bool `toml:"restore_replace_enabled" json:"restore_replace_enabled"`

	RestoreEnabled bool `toml:"restore_enabled" json:"restore_enabled"`

	SameTagWritesEnabled bool `toml:"same_tag_writes_enabled" json:"same_tag_writes_enabled"`

	DedicatedMaxConnections int               `toml:"dedicated_max_connections" json:"dedicated_max_connections"`
	DedicatedMaxPerUser     int               `toml:"dedicated_max_per_user" json:"dedicated_max_per_user"`
	DedicatedMaxPerNode     int               `toml:"dedicated_max_per_node" json:"dedicated_max_per_node"`
	DedicatedIdleTimeout    timesize.Duration `toml:"dedicated_idle_timeout" json:"dedicated_idle_timeout"`

	CrossSlotZSetsEnabled bool              `toml:"cross_slot_zsets_enabled" json:"cross_slot_zsets_enabled"`
	CrossSlotLCSEnabled   bool              `toml:"cross_slot_lcs_enabled" json:"cross_slot_lcs_enabled"`
	CrossSlotSetsEnabled  bool              `toml:"cross_slot_sets_enabled" json:"cross_slot_sets_enabled"`
	CrossSlotTouchEnabled bool              `toml:"cross_slot_touch_enabled" json:"cross_slot_touch_enabled"`
	CrossSlotMaxKeys      int               `toml:"cross_slot_max_keys" json:"cross_slot_max_keys"`
	CrossSlotMaxPrimaries int               `toml:"cross_slot_max_primaries" json:"cross_slot_max_primaries"`
	CrossSlotMaxResults   int               `toml:"cross_slot_max_results" json:"cross_slot_max_results"`
	CrossSlotMaxBytes     bytesize.Int64    `toml:"cross_slot_max_bytes" json:"cross_slot_max_bytes"`
	CrossSlotTimeout      timesize.Duration `toml:"cross_slot_timeout" json:"cross_slot_timeout"`
	CrossSlotConcurrency  int               `toml:"cross_slot_concurrency" json:"cross_slot_concurrency"`

	BlockingCommandsEnabled bool `toml:"blocking_commands_enabled" json:"blocking_commands_enabled"`
	WaitEnabled             bool `toml:"wait_enabled" json:"wait_enabled"`
	WaitAOFEnabled          bool `toml:"waitaof_enabled" json:"waitaof_enabled"`

	PubSubEnabled bool `toml:"pubsub_enabled" json:"pubsub_enabled"`

	TransactionsEnabled bool `toml:"transactions_enabled" json:"transactions_enabled"`

	RESP3Enabled               bool `toml:"resp3_enabled" json:"resp3_enabled"`
	ClientTrackingEnabled      bool `toml:"client_tracking_enabled" json:"client_tracking_enabled"`
	ClientTrackingBcastEnabled bool `toml:"client_tracking_bcast_enabled" json:"client_tracking_bcast_enabled"`

	FunctionCallEnabled bool `toml:"function_call_enabled" json:"function_call_enabled"`

	FunctionReadEnabled bool `toml:"function_read_enabled" json:"function_read_enabled"`

	SessionAuthBruteforceAdmin        bool              `toml:"session_auth_bruteforce_admin" json:"session_auth_bruteforce_admin"`
	SessionAuthBruteforceEnabled      bool              `toml:"session_auth_bruteforce_enabled" json:"session_auth_bruteforce_enabled"`
	SessionAuthBruteforceMaxFailures  int               `toml:"session_auth_bruteforce_max_failures" json:"session_auth_bruteforce_max_failures"`
	SessionAuthBruteforceLockDuration timesize.Duration `toml:"session_auth_bruteforce_lock_duration" json:"session_auth_bruteforce_lock_duration"`

	CodisACLEnabled          bool              `toml:"codis_acl_enabled" json:"codis_acl_enabled"`
	ACLBackendMaxConnections int               `toml:"acl_backend_max_connections" json:"acl_backend_max_connections"`
	ACLBackendMaxPerUser     int               `toml:"acl_backend_max_per_user" json:"acl_backend_max_per_user"`
	ACLBackendMaxPerNode     int               `toml:"acl_backend_max_per_node" json:"acl_backend_max_per_node"`
	ACLBackendIdleTimeout    timesize.Duration `toml:"acl_backend_idle_timeout" json:"acl_backend_idle_timeout"`
	BackendAuthUsername      string            `toml:"backend_auth_username" json:"backend_auth_username"`
	BackendAuthPassword      string            `toml:"backend_auth_password" json:"-"`

	ProxyDataCenter        string         `toml:"proxy_datacenter" json:"proxy_datacenter"`
	ProxyMaxClients        int            `toml:"proxy_max_clients" json:"proxy_max_clients"`
	DiagnosticsSampleEvery int            `toml:"diagnostics_sample_every" json:"diagnostics_sample_every"`
	DiagnosticsSlowUS      int64          `toml:"diagnostics_slow_us" json:"diagnostics_slow_us"`
	ProxyQPSLimit          int64          `toml:"proxy_qps_limit" json:"proxy_qps_limit"`
	ProxyRawPassthrough    bool           `toml:"proxy_raw_passthrough" json:"proxy_raw_passthrough"`
	ProxyMultiKeyAggregate bool           `toml:"proxy_multikey_aggregate" json:"proxy_multikey_aggregate"`
	ProxyMaxOffheapBytes   bytesize.Int64 `toml:"proxy_max_offheap_size" json:"proxy_max_offheap_size"`
	ProxyMemoryMode        string         `toml:"proxy_memory_mode" json:"proxy_memory_mode"`
	ProxyHeapPlaceholder   bytesize.Int64 `toml:"proxy_heap_placeholder" json:"proxy_heap_placeholder"`
	ProxyMemoryLimit       bytesize.Int64 `toml:"proxy_memory_limit" json:"proxy_memory_limit"`

	BackendPingPeriod      timesize.Duration `toml:"backend_ping_period" json:"backend_ping_period"`
	BackendRecvBufsize     bytesize.Int64    `toml:"backend_recv_bufsize" json:"backend_recv_bufsize"`
	BackendRecvTimeout     timesize.Duration `toml:"backend_recv_timeout" json:"backend_recv_timeout"`
	BackendSendBufsize     bytesize.Int64    `toml:"backend_send_bufsize" json:"backend_send_bufsize"`
	BackendSendTimeout     timesize.Duration `toml:"backend_send_timeout" json:"backend_send_timeout"`
	BackendMaxPipeline     int               `toml:"backend_max_pipeline" json:"backend_max_pipeline"`
	BackendPrimaryOnly     bool              `toml:"backend_primary_only" json:"backend_primary_only"`
	BackendPrimaryParallel int               `toml:"backend_primary_parallel" json:"backend_primary_parallel"`
	BackendReplicaParallel int               `toml:"backend_replica_parallel" json:"backend_replica_parallel"`
	BackendKeepAlivePeriod timesize.Duration `toml:"backend_keepalive_period" json:"backend_keepalive_period"`
	BackendNumberDatabases int32             `toml:"backend_number_databases" json:"backend_number_databases"`

	SessionRecvBufsize     bytesize.Int64    `toml:"session_recv_bufsize" json:"session_recv_bufsize"`
	SessionRecvTimeout     timesize.Duration `toml:"session_recv_timeout" json:"session_recv_timeout"`
	SessionSendBufsize     bytesize.Int64    `toml:"session_send_bufsize" json:"session_send_bufsize"`
	SessionSendTimeout     timesize.Duration `toml:"session_send_timeout" json:"session_send_timeout"`
	SessionMaxPipeline     int               `toml:"session_max_pipeline" json:"session_max_pipeline"`
	SessionPipelineBytes   bytesize.Int64    `toml:"session_pipeline_bytes" json:"session_pipeline_bytes"`
	ProxyPipelineBytes     bytesize.Int64    `toml:"proxy_pipeline_bytes" json:"proxy_pipeline_bytes"`
	SessionKeepAlivePeriod timesize.Duration `toml:"session_keepalive_period" json:"session_keepalive_period"`
	SessionBreakOnFailure  bool              `toml:"session_break_on_failure" json:"session_break_on_failure"`

	HotKeyCacheEnabled            bool              `toml:"hot_key_cache_enabled" json:"hot_key_cache_enabled"`
	HotKeyCacheTTL                timesize.Duration `toml:"hot_key_cache_ttl" json:"hot_key_cache_ttl"`
	HotKeyCacheMaxBytes           bytesize.Int64    `toml:"hot_key_cache_max_bytes" json:"hot_key_cache_max_bytes"`
	HotKeyCacheMaxEntries         int               `toml:"hot_key_cache_max_entries" json:"hot_key_cache_max_entries"`
	HotKeyCacheMaxValueSize       bytesize.Int64    `toml:"hot_key_cache_max_value_size" json:"hot_key_cache_max_value_size"`
	HotKeyCacheKeys               []string          `toml:"hot_key_cache_keys" json:"hot_key_cache_keys"`
	HotKeyCacheBroadcastEnabled   bool              `toml:"hot_key_cache_broadcast_enabled" json:"hot_key_cache_broadcast_enabled"`
	HotKeyCacheBroadcastTimeout   timesize.Duration `toml:"hot_key_cache_broadcast_timeout" json:"hot_key_cache_broadcast_timeout"`
	HotKeyCacheBroadcastQueueSize int               `toml:"hot_key_cache_broadcast_queue_size" json:"hot_key_cache_broadcast_queue_size"`

	MirrorEnabled       bool              `toml:"mirror_enabled" json:"mirror_enabled"`
	MirrorAddr          string            `toml:"mirror_addr" json:"mirror_addr"`
	MirrorUsername      string            `toml:"mirror_username" json:"mirror_username"`
	MirrorPassword      string            `toml:"mirror_password" json:"-"`
	MirrorMode          string            `toml:"mirror_mode" json:"mirror_mode"`
	MirrorTrigger       string            `toml:"mirror_trigger" json:"mirror_trigger"`
	MirrorQueueSize     int               `toml:"mirror_queue_size" json:"mirror_queue_size"`
	MirrorQueueMaxBytes bytesize.Int64    `toml:"mirror_queue_max_bytes" json:"mirror_queue_max_bytes"`
	MirrorMaxPipeline   int               `toml:"mirror_max_pipeline" json:"mirror_max_pipeline"`
	MirrorDialTimeout   timesize.Duration `toml:"mirror_dial_timeout" json:"mirror_dial_timeout"`
	MirrorIOTimeout     timesize.Duration `toml:"mirror_io_timeout" json:"mirror_io_timeout"`
	MirrorPingPeriod    timesize.Duration `toml:"mirror_ping_period" json:"mirror_ping_period"`

	MetricsReportServer           string            `toml:"metrics_report_server" json:"metrics_report_server"`
	MetricsReportPeriod           timesize.Duration `toml:"metrics_report_period" json:"metrics_report_period"`
	MetricsReportInfluxdbServer   string            `toml:"metrics_report_influxdb_server" json:"metrics_report_influxdb_server"`
	MetricsReportInfluxdbPeriod   timesize.Duration `toml:"metrics_report_influxdb_period" json:"metrics_report_influxdb_period"`
	MetricsReportInfluxdbUsername string            `toml:"metrics_report_influxdb_username" json:"metrics_report_influxdb_username"`
	MetricsReportInfluxdbPassword string            `toml:"metrics_report_influxdb_password" json:"-"`
	MetricsReportInfluxdbDatabase string            `toml:"metrics_report_influxdb_database" json:"metrics_report_influxdb_database"`
	MetricsReportStatsdServer     string            `toml:"metrics_report_statsd_server" json:"metrics_report_statsd_server"`
	MetricsReportStatsdPeriod     timesize.Duration `toml:"metrics_report_statsd_period" json:"metrics_report_statsd_period"`
	MetricsReportStatsdPrefix     string            `toml:"metrics_report_statsd_prefix" json:"metrics_report_statsd_prefix"`

	// deprecatedJodis lists the removed jodis_* options found in the TOML
	// file. LoadFromFile fills it; Validate rejects any occurrence.
	deprecatedJodis []string
}

func NewDefaultConfig() *Config {
	c := &Config{}
	if _, err := toml.Decode(DefaultConfig, c); err != nil {
		log.PanicErrorf(err, "decode toml failed")
	}
	// 未显式配置集群名的存量进程仍须连接原集群。
	c.ProductName = compat.ImplicitProduct
	if err := c.Validate(); err != nil {
		log.PanicErrorf(err, "validate config failed")
	}
	return c
}

func (c *Config) LoadFromFile(path string) error {
	return c.loadFile(path, false)
}

// LoadStrict 供离线部署预检使用，拒绝未识别的字段。保留原启动路径对额外字段的兼容。
func (c *Config) LoadStrict(path string) error {
	return c.loadFile(path, true)
}

func (c *Config) loadFile(path string, strict bool) error {
	input := struct {
		*Config
		compat.ClusterAliases
	}{Config: c}
	md, err := toml.DecodeFile(path, &input)
	if err != nil {
		return errors.New("invalid proxy configuration file")
	}
	if err := input.ClusterAliases.Apply(md, &c.ProductName, &c.ProductAuth); err != nil {
		return err
	}
	c.deprecatedJodis = c.deprecatedJodis[:0]
	for _, name := range deprecatedJodisOptions {
		if md.IsDefined(name) {
			c.deprecatedJodis = append(c.deprecatedJodis, name)
		}
	}
	if strict && len(md.Undecoded()) > 0 {
		return errors.New("unrecognized configuration field")
	}
	return c.Validate()
}

// Mirror modes and trigger timings. See doc/proxy_mirror_design_zh.md.
const (
	// MirrorModeWrite mirrors only commands that may write (OpFlag
	// FlagWrite|FlagMayWrite).
	MirrorModeWrite = "write"
	// MirrorModeAll mirrors every command that was routed to a backend.
	MirrorModeAll = "all"

	// MirrorTriggerSuccess mirrors after the primary returned a non-error
	// reply is processed in session order.
	MirrorTriggerSuccess = "success"
	// MirrorTriggerDispatch mirrors as soon as the command was forwarded to
	// the primary, without waiting for its reply.
	MirrorTriggerDispatch = "dispatch"
)

// Client data-plane engines, selected by proxy_engine.
const (
	// EngineLegacy is the default: one reader goroutine and one writer
	// goroutine per client session, with one goroutine per backend
	// connection. It is byte-for-byte the pre-M4 behavior.
	EngineLegacy = "legacy"
	// EngineReactor is the sharded per-core event-loop engine described by
	// doc/performance_10x_optimization_design_zh.md §4.2 P8. It needs epoll
	// and therefore only runs on Linux; everywhere else the proxy logs a
	// warning and falls back to EngineLegacy.
	EngineReactor = "reactor"
)

// mirror limits shared by validation and the mirror sink.
const (
	MaxMirrorQueueSize   = 65536
	MaxMirrorMaxPipeline = 65536
)

const redactedSecret = "<redacted>"

func redactSecret(s string) string {
	if s == "" {
		return ""
	}
	return redactedSecret
}

// Redacted returns a copy of the config with credentials replaced by a
// placeholder. It is intended for logs and API responses.
func (c *Config) Redacted() *Config {
	if c == nil {
		return nil
	}
	x := *c
	x.Outbound = tlsconfig.Outbound{}
	x.ProductAuth = redactSecret(x.ProductAuth)
	x.SessionAuth = redactSecret(x.SessionAuth)
	x.BackendAuthPassword = redactSecret(x.BackendAuthPassword)
	x.MetricsReportInfluxdbPassword = redactSecret(x.MetricsReportInfluxdbPassword)
	x.MirrorPassword = redactSecret(x.MirrorPassword)
	x.MirrorTLSCAFile, x.MirrorTLSCertFile, x.MirrorTLSKeyFile = "", "", ""
	x.mirrorPeer = tlsconfig.Peer{}
	x.AuditWritePrefix = redactSecret(x.AuditWritePrefix)
	x.AuditWriteUser = redactSecret(x.AuditWriteUser)
	x.AdminTLSKeyFile = redactSecret(x.AdminTLSKeyFile)
	return &x
}

// String renders the config for logs. Credentials are always redacted.
func (c *Config) String() string {
	if c == nil {
		return "<nil>"
	}
	return c.Redacted().encode()
}

func (c *Config) encode() string {
	var b bytes.Buffer
	e := toml.NewEncoder(&b)
	e.Indent = "    "
	e.Encode(c)
	return b.String()
}

func (c *Config) BackendAuthIdentity() redisutils.RedisAuthIdentity {
	if c.BackendAuthUsername != "" || c.BackendAuthPassword != "" {
		return redisutils.RedisAuthIdentity{
			TLS:      c.BackendTLS(),
			Username: c.BackendAuthUsername,
			Password: c.BackendAuthPassword,
		}
	}
	return redisutils.RedisAuthIdentity{Password: c.ProductAuth, TLS: c.BackendTLS()}
}

func (c *Config) mirrorTLS() tlsconfig.Peer {
	return tlsconfig.NewPeer(c.MirrorTLSCAFile, c.MirrorTLSCertFile, c.MirrorTLSKeyFile).UsePrepared(c.mirrorPeer)
}

func (c *Config) adminTLSFiles() tlsconfig.Files {
	return tlsconfig.Files{CertFile: c.AdminTLSCertFile, KeyFile: c.AdminTLSKeyFile, ClientCAFile: c.AdminTLSClientCAFile}
}

func (c *Config) Validate() error {
	if _, err := c.extensionTable(); err != nil {
		return err
	}
	if token := c.ProxyToken; token != "" {
		if len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" {
			return errors.New("proxy_token must be 32 lowercase hexadecimal digits")
		}
	}
	if c.ClientTrackingEnabled && !c.RESP3Enabled {
		return errors.New("client_tracking_enabled requires resp3_enabled")
	}
	if c.ClientTrackingBcastEnabled && !c.ClientTrackingEnabled {
		return errors.New("client_tracking_bcast_enabled requires client_tracking_enabled")
	}
	if c.ClientUnblockEnabled && (!c.ClientExtensionsEnabled || !c.BlockingCommandsEnabled && !c.writeBarriers()) {
		return errors.New("client_unblock_enabled requires client extensions and blocking or wait commands")
	}
	if err := c.mirrorTLS().Validate(); err != nil {
		return err
	}
	if a := c.adminTLSFiles(); a.Enabled() && (a.Validate() != nil || a.ClientCAFile == "") {
		return errors.New("proxy admin TLS requires a certificate, private key and client CA")
	}
	if err := c.ValidateOutbound(); err != nil {
		return err
	}
	if err := c.Files.Validate(); err != nil {
		return err
	}
	if c.Files.Enabled() && c.ProtoType != "tcp" && c.ProtoType != "tcp4" && c.ProtoType != "tcp6" {
		return errors.New("proxy TLS requires TCP")
	}
	if err := c.ValidateAudit(); err != nil {
		return err
	}
	if c.AuditEnabled && (len(c.AuditWritePrefix) > 1024 || len(c.AuditWriteUser) > 256) {
		return errors.New("invalid audit filter")
	}
	if c.ProtoType == "" {
		return errors.New("invalid proto_type")
	}
	if c.ProxyAddr == "" {
		return errors.New("invalid proxy_addr")
	}
	if c.AdminAddr == "" {
		return errors.New("invalid admin_addr")
	}
	if c.ProxyEngine == "" {
		c.ProxyEngine = EngineLegacy
	}
	switch c.ProxyEngine {
	default:
		return errors.New("invalid proxy_engine")
	case EngineLegacy:
	case EngineReactor:
		if !c.ProxyEngineExperimental {
			return errors.New("proxy_engine = \"reactor\" is experimental and has not been validated on Linux; set proxy_engine_experimental = true to opt in")
		}
	}
	if len(c.deprecatedJodis) > 0 {
		return errors.Errorf("jodis_* options are no longer supported; Jodis registration was last supported at %s, use etcd_register_online (found: %s)",
			deprecatedJodisSHA, strings.Join(c.deprecatedJodis, ", "))
	}
	if c.ClusterNodesCompat == "" {
		c.ClusterNodesCompat = ClusterNodesCompatDisabled
	}
	switch c.ClusterNodesCompat {
	default:
		return errors.New("invalid cluster_nodes_compat")
	case ClusterNodesCompatDisabled, ClusterNodesCompatSelf, ClusterNodesCompatAll:
	}
	// 旧文件也可能直接解码到零值 Config。
	if c.ACLBackendMaxConnections < 0 || c.ACLBackendMaxPerUser < 0 || c.ACLBackendMaxPerNode < 0 {
		return errors.New("invalid acl_backend connection limit")
	}
	if timeout := c.ACLBackendIdleTimeout.Duration(); timeout < 0 || timeout > 0 && timeout < time.Second {
		return errors.New("invalid acl_backend_idle_timeout")
	}
	if c.DedicatedMaxConnections == 0 && c.DedicatedMaxPerUser == 0 && c.DedicatedMaxPerNode == 0 && c.DedicatedIdleTimeout == 0 {
		c.DedicatedMaxConnections, c.DedicatedMaxPerUser, c.DedicatedMaxPerNode = 256, 64, 128
		c.DedicatedIdleTimeout.Set(2 * time.Minute)
	}
	if c.DedicatedMaxConnections < 1 || c.DedicatedMaxConnections > 16384 || c.DedicatedMaxPerUser < 1 || c.DedicatedMaxPerUser > 16384 || c.DedicatedMaxPerNode < 1 || c.DedicatedMaxPerNode > 16384 || c.DedicatedIdleTimeout.Duration() < time.Second || c.DedicatedIdleTimeout.Duration() > 24*time.Hour {
		return errors.New("invalid dedicated connection limits")
	}
	if c.CrossSlotTouchEnabled || c.CrossSlotSetsEnabled || c.CrossSlotZSetsEnabled || c.CrossSlotLCSEnabled {
		if c.CrossSlotMaxKeys < 2 || c.CrossSlotMaxKeys > 64 || c.CrossSlotMaxPrimaries < 1 || c.CrossSlotMaxPrimaries > 16 ||
			c.CrossSlotMaxResults < 1 || c.CrossSlotMaxResults > 32768 || c.CrossSlotMaxBytes < 64<<10 || c.CrossSlotMaxBytes > 16<<20 ||
			c.CrossSlotTimeout.Duration() < time.Millisecond || c.CrossSlotTimeout.Duration() > 10*time.Second || c.CrossSlotConcurrency < 1 || c.CrossSlotConcurrency > 16 {
			return errors.New("invalid cross_slot limits")
		}
	}
	if c.RestoreReplaceEnabled && !c.RestoreEnabled {
		return errors.New("restore_replace_enabled requires restore_enabled")
	}
	if c.ClusterDiscoveryEnabled && c.ClusterNodesCompat == ClusterNodesCompatDisabled {
		return errors.New("cluster_discovery_enabled requires cluster_nodes_compat=self or all")
	}
	if (c.ClusterDiscoveryEnabled || c.SentinelDiscoveryEnabled) && c.ProtoType != "tcp" && c.ProtoType != "tcp4" && c.ProtoType != "tcp6" {
		return errors.New("proxy discovery requires TCP")
	}
	if c.ClusterNodesRefreshPeriod < 0 {
		return errors.New("invalid cluster_nodes_refresh_period")
	}
	if c.ClusterNodesCompat == ClusterNodesCompatAll {
		if !c.EtcdRegisterOnline {
			return errors.New("invalid cluster_nodes_compat, all mode requires etcd_register_online to be enabled")
		}
		if c.ClusterNodesRefreshPeriod <= 0 {
			return errors.New("invalid cluster_nodes_refresh_period")
		}
	}
	if c.ProductName == "" {
		return errors.New("invalid product_name")
	}
	if c.BackendAuthUsername != "" && c.BackendAuthPassword == "" {
		return errors.New("invalid backend_auth_password")
	}
	if c.SessionAuthBruteforceEnabled {
		if c.SessionAuthBruteforceMaxFailures <= 0 {
			return errors.New("invalid session_auth_bruteforce_max_failures")
		}
		if c.SessionAuthBruteforceLockDuration <= 0 {
			return errors.New("invalid session_auth_bruteforce_lock_duration")
		}
	}
	if c.ProxyMaxClients < 0 {
		return errors.New("invalid proxy_max_clients")
	}
	if c.DiagnosticsSampleEvery < 0 || c.DiagnosticsSampleEvery > 1000000 || c.DiagnosticsSlowUS < 0 || c.DiagnosticsSlowUS > 60000000 || (c.DiagnosticsSampleEvery > 0 && c.DiagnosticsSlowUS == 0) {
		return errors.New("invalid diagnostics_sample_every or diagnostics_slow_us")
	}
	if c.ProxyQPSLimit < 0 {
		return errors.New("invalid proxy_qps_limit")
	}

	const MaxInt = bytesize.Int64(math.MaxInt)

	if c.ProxyMemoryMode != "" && c.ProxyMemoryMode != "legacy" && c.ProxyMemoryMode != "runtime" {
		return errors.New("invalid proxy_memory_mode")
	}
	if d := c.ProxyMaxOffheapBytes; d < 0 || d > MaxInt {
		return errors.New("invalid proxy_max_offheap_size")
	}
	if d := c.ProxyHeapPlaceholder; d < 0 || d > MaxInt {
		return errors.New("invalid proxy_heap_placeholder")
	}
	if d := c.ProxyMemoryLimit; d < 0 || d > MaxInt {
		return errors.New("invalid proxy_memory_limit")
	}
	if c.BackendPingPeriod < 0 {
		return errors.New("invalid backend_ping_period")
	}

	if d := c.BackendRecvBufsize; d < 0 || d > MaxInt {
		return errors.New("invalid backend_recv_bufsize")
	}
	if c.BackendRecvTimeout < 0 {
		return errors.New("invalid backend_recv_timeout")
	}
	if d := c.BackendSendBufsize; d < 0 || d > MaxInt {
		return errors.New("invalid backend_send_bufsize")
	}
	if c.BackendSendTimeout < 0 {
		return errors.New("invalid backend_send_timeout")
	}
	if c.BackendMaxPipeline < 0 {
		return errors.New("invalid backend_max_pipeline")
	}
	if c.BackendPrimaryParallel < 0 {
		return errors.New("invalid backend_primary_parallel")
	}
	if c.BackendReplicaParallel < 0 {
		return errors.New("invalid backend_replica_parallel")
	}
	if c.BackendKeepAlivePeriod < 0 {
		return errors.New("invalid backend_keepalive_period")
	}
	if c.BackendNumberDatabases < 1 {
		return errors.New("invalid backend_number_databases")
	}

	if d := c.SessionRecvBufsize; d < 0 || d > MaxInt {
		return errors.New("invalid session_recv_bufsize")
	}
	if c.SessionRecvTimeout < 0 {
		return errors.New("invalid session_recv_timeout")
	}
	if d := c.SessionSendBufsize; d < 0 || d > MaxInt {
		return errors.New("invalid session_send_bufsize")
	}
	if c.SessionSendTimeout < 0 {
		return errors.New("invalid session_send_timeout")
	}
	if c.SessionPipelineBytes < 0 || c.SessionPipelineBytes > 1<<60 {
		return errors.New("invalid session_pipeline_bytes")
	}
	if c.ProxyPipelineBytes < 0 || c.ProxyPipelineBytes > 1<<60 {
		return errors.New("invalid proxy_pipeline_bytes")
	}
	if c.SessionMaxPipeline < 0 {
		return errors.New("invalid session_max_pipeline")
	}
	if c.SessionKeepAlivePeriod < 0 {
		return errors.New("invalid session_keepalive_period")
	}

	if c.HotKeyCacheTTL < 0 {
		return errors.New("invalid hot_key_cache_ttl")
	}
	if c.HotKeyCacheMaxBytes < 0 {
		return errors.New("invalid hot_key_cache_max_bytes")
	}
	if c.HotKeyCacheMaxEntries < 0 {
		return errors.New("invalid hot_key_cache_max_entries")
	}
	if d := c.HotKeyCacheMaxValueSize; d < 0 || d > MaxInt {
		return errors.New("invalid hot_key_cache_max_value_size")
	}
	if c.HotKeyCacheEnabled {
		if c.HotKeyCacheTTL <= 0 {
			return errors.New("invalid hot_key_cache_ttl")
		}
		if c.HotKeyCacheMaxEntries == 0 {
			return errors.New("invalid hot_key_cache_max_entries")
		}
	}
	if c.HotKeyCacheBroadcastTimeout < 0 {
		return errors.New("invalid hot_key_cache_broadcast_timeout")
	}
	if c.HotKeyCacheBroadcastQueueSize < 0 {
		return errors.New("invalid hot_key_cache_broadcast_queue_size")
	}
	if c.HotKeyCacheBroadcastEnabled && c.HotKeyCacheBroadcastTimeout <= 0 {
		return errors.New("invalid hot_key_cache_broadcast_timeout")
	}
	if c.HotKeyCacheBroadcastEnabled && c.HotKeyCacheBroadcastQueueSize == 0 {
		return errors.New("invalid hot_key_cache_broadcast_queue_size")
	}

	if err := c.validateMirror(); err != nil {
		return err
	}

	if c.MetricsReportPeriod < 0 {
		return errors.New("invalid metrics_report_period")
	}
	if c.MetricsReportInfluxdbPeriod < 0 {
		return errors.New("invalid metrics_report_influxdb_period")
	}
	if c.MetricsReportStatsdPeriod < 0 {
		return errors.New("invalid metrics_report_statsd_period")
	}
	return nil
}

// validateMirror checks the mirror_* options. The enums and ranges are
// validated even when the mirror is disabled, so a broken option cannot lie
// dormant in a config file until the mirror is switched on. The target
// requirement and the ACL/dispatch exclusion apply when mirroring is enabled.
func (c *Config) validateMirror() error {
	if c.MirrorAddr == "" {
		if c.MirrorEnabled {
			return errors.New("invalid mirror_addr, it is required when mirror_enabled is true")
		}
	} else {
		host, port, err := net.SplitHostPort(c.MirrorAddr)
		if err != nil || host == "" {
			return errors.New("invalid mirror_addr")
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("invalid mirror_addr")
		}
	}
	switch c.MirrorMode {
	case MirrorModeWrite, MirrorModeAll:
	default:
		return errors.New("invalid mirror_mode")
	}
	switch c.MirrorTrigger {
	case MirrorTriggerSuccess, MirrorTriggerDispatch:
	default:
		return errors.New("invalid mirror_trigger")
	}
	if c.MirrorEnabled && c.CodisACLEnabled && c.MirrorTrigger == MirrorTriggerDispatch {
		return errors.New("codis_acl_enabled requires mirror_trigger=success when mirror_enabled")
	}
	if c.MirrorUsername != "" && c.MirrorPassword == "" {
		return errors.New("invalid mirror_password")
	}
	if n := c.MirrorQueueSize; n < 1 || n > MaxMirrorQueueSize {
		return errors.New("invalid mirror_queue_size")
	}
	const MaxInt = bytesize.Int64(math.MaxInt)
	if d := c.MirrorQueueMaxBytes; d <= 0 || d > MaxInt {
		return errors.New("invalid mirror_queue_max_bytes")
	}
	if n := c.MirrorMaxPipeline; n < 1 || n > MaxMirrorMaxPipeline {
		return errors.New("invalid mirror_max_pipeline")
	}
	if c.MirrorDialTimeout <= 0 {
		return errors.New("invalid mirror_dial_timeout")
	}
	if c.MirrorIOTimeout <= 0 {
		return errors.New("invalid mirror_io_timeout")
	}
	if c.MirrorPingPeriod < 0 {
		return errors.New("invalid mirror_ping_period")
	}
	return nil
}
