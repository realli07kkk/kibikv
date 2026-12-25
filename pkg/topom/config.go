// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"bytes"
	stderrors "errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/alert"
	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	redisutils "github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// CoordinatorNameEtcd is the only accepted coordinator_name.
const CoordinatorNameEtcd = "etcd"

// deprecatedCoordinatorSHA is the last commit that supported the zookeeper,
// filesystem and consul coordinators; configuration errors point at it.
const deprecatedCoordinatorSHA = "c635ade0424a1448fb251f32b88d64ca7cf9a555"

const DefaultConfig = `
##################################################
#                                                #
#                  KibiKV Core                   #
#                                                #
##################################################

# Set Coordinator. etcd is the only supported coordinator.
# Endpoints come from, in order: --etcd, the endpoints field of the
# --etcd-config file, this coordinator_addr, then http://127.0.0.1:2379.
# Credentials and TLS material belong in the --etcd-config file.
coordinator_name = "etcd"
coordinator_addr = "http://127.0.0.1:2379"

# Set KibiKV Product Name/Auth.
# Omitted product_name keeps the legacy cluster identity. Keep your existing name on upgrades.
product_name = "kibikv-demo"
product_auth = ""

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

# Core 管理入口。证书和私钥必须成对设置，额外配置客户端 CA 即要求双向认证。
tls_cert_file = ""
tls_key_file = ""
tls_client_ca_file = ""

# Set bind address for admin(rpc), tcp only.
admin_addr = "0.0.0.0:18080"

# 开启控制台角色授权时填写 gateway.key 的路径。留空兼容原有管理接口。
console_gateway_key_file = ""

# Set how often the core refreshes redis/proxy stats. Lower it together
# with kibikv-ha's --interval for sub-second failover; 250ms-500ms is the
# practical range. One collection never times out sooner than 1s.
stats_refresh_period = "1s"

# 可选的本地监控历史。关闭时不创建目录，启用时按集群隔离。
# 最近 6 小时保留原采集粒度，之后每 5 分钟保留一个样本及事件时刻。
history_enabled = false
history_directory = "data/history"
history_period = "15s"
history_retention_days = 30
history_max_bytes = "256mb"

# 仅由持有管理锁的 Core 调度。单机和持久模式使用本地队列，租约模式还需 core_ha.shared_tasks。
tasks_enabled = false
tasks_directory = "data/tasks"
tasks_parallel = 2
# 仅受控部署启用，指向本机管理员维护的 JSON 发布清单。需要任务中心及控制台分权。
proxy_rollout_file = ""

# 仅受信管理员管理 Valkey Lua 库。补齐只面向新组的首个主库，不替换冲突库。
function_management_enabled = false
function_backfill_enabled = false

# 可独立启用本地告警，复用 history_period 采集周期。
alerts_enabled = false
alert_directory = "data/alerts"

# 可选的用户站、管理控制台和 Grafana 根地址，支持子路径。请勿包含凭据。
# 用户站填写当前版本的站点根地址，不含末尾的 /docs/。
docs_base_url = ""
console_base_url = ""
grafana_base_url = ""

# 本地异步审计，按集群和节点隔离。单文件 1 至 16 MiB。
audit_enabled = false
audit_directory = "data/audit"
audit_file_bytes = "4mb"
audit_keep_files = 8
audit_days = 7
audit_queue = 4096

# Set configs for RDB analysis jobs.
rdb_analysis_workspace = "/tmp/codis-rdb-analysis"
rdb_analysis_max_upload_size = "1gb"
rdb_analysis_max_concurrent_jobs = 1
rdb_analysis_max_jobs_retained = 16
rdb_analysis_max_top_n = 100
# 仅在分析任务主动请求 compare 时建立临时索引。所有保留任务共用磁盘预算，0 禁用。
rdb_analysis_compare_max_size = "2gb"
rdb_analysis_remote_fetch_enabled = false
rdb_analysis_remote_fetch_auth = ""
rdb_analysis_remote_fetch_timeout = "30m"
rdb_analysis_remote_fetch_max_concurrent = 1

# 单机按 <组号>/dump.rdb 读已有文件或使用远端 RDB 导出。共享任务只读绝对源目录下 <集群ID>/<部署版本号>/<组号>/dump.rdb。
backup_enabled = false
backup_directory = "data/backups"
backup_source_directory = ""
# 独立的 0600 JSON 配置。留空只在本地归档，配置后自动上传并从 S3 读回核验。
backup_s3_config_file = ""
# 0 表示仅手工采集。非零时最小 5 分钟，每个集群同时只运行一个备份操作。
backup_interval = "0"
# 主动生成 RDB 和重写 AOF 独立授权。仅 scheduled_snapshot 开启时定时归档才先生成快照。
backup_snapshot_enabled = false
backup_scheduled_snapshot = false
# 仅手工确认后短暂停写并发起全部组 BGSAVE。并发主库总数另设上限。
backup_coordinated_enabled = false
backup_coordinated_max_groups = 8
backup_coordinated_pause = "3s"
# 可要求隔离恢复只使用通过停写窗口校验的备份集。
backup_restore_require_coordinated = false
backup_rewrite_enabled = false
# On the isolated target only. Mount a trusted archive root read-only.
# Requires backup_enabled, backup_snapshot_enabled and a different source product.
backup_restore_enabled = false
backup_restore_source_product = ""
backup_restore_source_directory = ""
# 只限制新发起的持久化任务。窗口用 UTC+8，例如 23:00-04:00，空值表示全天。
backup_maintenance_parallel = 1
backup_maintenance_timeout = "30m"
backup_maintenance_window = ""
backup_stale_after = "36h"
backup_retention_days = 7
backup_max_file_bytes = "64gb"
backup_max_bytes = "512gb"
# 未启用分权时默认禁止下载原始 RDB。仅在受隔离和鉴权保护的旧管理网中按需放开。
backup_allow_legacy_download = false

# Set configs for PITR (point-in-time recovery) jobs.
# pitr_enabled default false; enable only on a core that shares a
# filesystem with the target Valkey 9.2 KibiKV Servers and can run valkey-check-aof.
pitr_enabled = false
pitr_redis_check_aof_bin = "bin/valkey-check-aof"
pitr_max_concurrent_jobs = 1
pitr_job_timeout = "30m"
pitr_restart_command = ""

# Set configs for the data integration console (data migration driven by the
# embedded RedisShake kernel). Each task runs as one kibikv-shake worker process
# started by this core; the binary must be executable on the core host
# and must be able to reach the source and target Redis servers directly.
# data_migration_workspace holds spec.json, shake.log and console.log per task.
data_migration_enabled = true
data_migration_workspace = "/tmp/codis-data-migration"
data_migration_shake_bin = "bin/kibikv-shake"
data_migration_max_concurrent_jobs = 2
data_migration_max_jobs_retained = 50
# 外部端点勾选 TLS 时用此 PEM 文件或 system 验证服务端，留空延续旧行为。
# 仅用于手填的单机、Cluster 和 KibiKV 分片，不向外部发送集群客户端证书。
data_migration_external_tls_ca_file = ""

# Set arguments for data migration (only accept 'sync' & 'semi-async').
migration_method = "semi-async"
migration_parallel_slots = 100
migration_async_maxbulks = 500
migration_async_maxbytes = "32mb"
migration_async_numkeys = 2000
migration_timeout = "30s"

# 额外核对内置引擎版本、命令、参数元数据和分片配置。DB 数应与 Proxy 一致。
valkey_strict_admission_enabled = false
valkey_admission_databases = 16

# 默认保持普通提升，计划切换必须先核对复制历史并锁住全部相关 Proxy slot。
planned_failover_enabled = false

# Set configs for redis sentinel.
sentinel_client_timeout = "10s"
sentinel_quorum = 2
sentinel_parallel_syncs = 1
sentinel_down_after = "30s"
sentinel_failover_timeout = "5m"
sentinel_notification_script = ""
sentinel_client_reconfig_script = ""

# 通知渠道仅允许在本地配置，放在所有顶层参数之后。示例见 doc/alerts_zh.md。
# [[alert_channels]]
# name = "oncall"
# type = "webhook"
# url = "https://example.invalid/kibikv"
`

type Config struct {
	audit.Settings
	backup.Options
	FunctionManagementEnabled bool `toml:"function_management_enabled" json:"function_management_enabled"`
	FunctionBackfillEnabled   bool `toml:"function_backfill_enabled" json:"function_backfill_enabled"`
	BackupAllowLegacyDownload bool `toml:"backup_allow_legacy_download" json:"-"`
	tlsconfig.Files
	tlsconfig.Outbound
	ConsoleGatewayKeyFile string            `toml:"console_gateway_key_file" json:"-"`
	TasksEnabled          bool              `toml:"tasks_enabled" json:"tasks_enabled"`
	TasksDirectory        string            `toml:"tasks_directory" json:"tasks_directory"`
	TasksParallel         int               `toml:"tasks_parallel" json:"tasks_parallel"`
	ProxyRolloutFile      string            `toml:"proxy_rollout_file" json:"-"`
	AlertsEnabled         bool              `toml:"alerts_enabled" json:"alerts_enabled"`
	AlertDirectory        string            `toml:"alert_directory" json:"alert_directory"`
	AlertChannels         []alert.Channel   `toml:"alert_channels" json:"-"`
	DocsBaseURL           string            `toml:"docs_base_url" json:"docs_base_url,omitempty"`
	ConsoleBaseURL        string            `toml:"console_base_url" json:"-"`
	GrafanaBaseURL        string            `toml:"grafana_base_url" json:"-"`
	HistoryEnabled        bool              `toml:"history_enabled" json:"history_enabled"`
	HistoryDirectory      string            `toml:"history_directory" json:"history_directory"`
	HistoryPeriod         timesize.Duration `toml:"history_period" json:"history_period"`
	HistoryRetentionDays  int               `toml:"history_retention_days" json:"history_retention_days"`
	HistoryMaxBytes       bytesize.Int64    `toml:"history_max_bytes" json:"history_max_bytes"`

	CoordinatorName string `toml:"coordinator_name" json:"coordinator_name"`
	CoordinatorAddr string `toml:"coordinator_addr" json:"coordinator_addr"`

	// coordinatorAuthSet records that coordinator_auth was written in the
	// TOML file, even when its value is empty.
	coordinatorAuthSet bool

	AdminAddr string `toml:"admin_addr" json:"admin_addr"`

	// StatsRefreshPeriod is the Core stats refresh cadence. Zero keeps
	// the 1s default so older config files stay loadable.
	StatsRefreshPeriod timesize.Duration `toml:"stats_refresh_period" json:"stats_refresh_period"`

	HostAdmin string `toml:"-" json:"-"`

	ProductName string `toml:"product_name" json:"product_name"`
	ProductAuth string `toml:"product_auth" json:"-"`

	ValkeyStrictAdmissionEnabled bool `toml:"valkey_strict_admission_enabled" json:"valkey_strict_admission_enabled"`
	ValkeyAdmissionDatabases     int  `toml:"valkey_admission_databases" json:"valkey_admission_databases"`

	BackendAuthUsername string `toml:"backend_auth_username" json:"backend_auth_username"`
	BackendAuthPassword string `toml:"backend_auth_password" json:"-"`

	RDBAnalysisWorkspace                string            `toml:"rdb_analysis_workspace" json:"rdb_analysis_workspace"`
	RDBAnalysisMaxUploadSize            bytesize.Int64    `toml:"rdb_analysis_max_upload_size" json:"rdb_analysis_max_upload_size"`
	RDBAnalysisMaxConcurrentJobs        int               `toml:"rdb_analysis_max_concurrent_jobs" json:"rdb_analysis_max_concurrent_jobs"`
	RDBAnalysisMaxJobsRetained          int               `toml:"rdb_analysis_max_jobs_retained" json:"rdb_analysis_max_jobs_retained"`
	RDBAnalysisMaxTopN                  int               `toml:"rdb_analysis_max_top_n" json:"rdb_analysis_max_top_n"`
	RDBAnalysisCompareMaxSize           bytesize.Int64    `toml:"rdb_analysis_compare_max_size" json:"rdb_analysis_compare_max_size"`
	RDBAnalysisRemoteFetchEnabled       bool              `toml:"rdb_analysis_remote_fetch_enabled" json:"rdb_analysis_remote_fetch_enabled"`
	RDBAnalysisRemoteFetchAuth          string            `toml:"rdb_analysis_remote_fetch_auth" json:"-"`
	RDBAnalysisRemoteFetchTimeout       timesize.Duration `toml:"rdb_analysis_remote_fetch_timeout" json:"rdb_analysis_remote_fetch_timeout"`
	RDBAnalysisRemoteFetchMaxConcurrent int               `toml:"rdb_analysis_remote_fetch_max_concurrent" json:"rdb_analysis_remote_fetch_max_concurrent"`

	PitrEnabled           bool              `toml:"pitr_enabled" json:"pitr_enabled"`
	PitrRedisCheckAofBin  string            `toml:"pitr_redis_check_aof_bin" json:"pitr_redis_check_aof_bin"`
	PitrMaxConcurrentJobs int               `toml:"pitr_max_concurrent_jobs" json:"pitr_max_concurrent_jobs"`
	PitrJobTimeout        timesize.Duration `toml:"pitr_job_timeout" json:"pitr_job_timeout"`
	PitrRestartCommand    string            `toml:"pitr_restart_command" json:"pitr_restart_command"`

	DataMigrationEnabled           bool   `toml:"data_migration_enabled" json:"data_migration_enabled"`
	DataMigrationWorkspace         string `toml:"data_migration_workspace" json:"data_migration_workspace"`
	DataMigrationShakeBin          string `toml:"data_migration_shake_bin" json:"data_migration_shake_bin"`
	DataMigrationMaxConcurrentJobs int    `toml:"data_migration_max_concurrent_jobs" json:"data_migration_max_concurrent_jobs"`
	DataMigrationMaxJobsRetained   int    `toml:"data_migration_max_jobs_retained" json:"data_migration_max_jobs_retained"`
	DataMigrationExternalTLSCAFile string `toml:"data_migration_external_tls_ca_file" json:"-"`

	MigrationMethod        string            `toml:"migration_method" json:"migration_method"`
	MigrationParallelSlots int               `toml:"migration_parallel_slots" json:"migration_parallel_slots"`
	MigrationAsyncMaxBulks int               `toml:"migration_async_maxbulks" json:"migration_async_maxbulks"`
	MigrationAsyncMaxBytes bytesize.Int64    `toml:"migration_async_maxbytes" json:"migration_async_maxbytes"`
	MigrationAsyncNumKeys  int               `toml:"migration_async_numkeys" json:"migration_async_numkeys"`
	MigrationTimeout       timesize.Duration `toml:"migration_timeout" json:"migration_timeout"`

	PlannedFailoverEnabled       bool              `toml:"planned_failover_enabled" json:"planned_failover_enabled"`
	SentinelClientTimeout        timesize.Duration `toml:"sentinel_client_timeout" json:"sentinel_client_timeout"`
	SentinelQuorum               int               `toml:"sentinel_quorum" json:"sentinel_quorum"`
	SentinelParallelSyncs        int               `toml:"sentinel_parallel_syncs" json:"sentinel_parallel_syncs"`
	SentinelDownAfter            timesize.Duration `toml:"sentinel_down_after" json:"sentinel_down_after"`
	SentinelFailoverTimeout      timesize.Duration `toml:"sentinel_failover_timeout" json:"sentinel_failover_timeout"`
	SentinelNotificationScript   string            `toml:"sentinel_notification_script" json:"sentinel_notification_script"`
	SentinelClientReconfigScript string            `toml:"sentinel_client_reconfig_script" json:"sentinel_client_reconfig_script"`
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
	blob, err := os.ReadFile(path)
	if err != nil {
		return errors.New("invalid config file: file is not readable")
	}
	input := struct {
		*Config
		compat.ClusterAliases
		RestoreCluster string `toml:"backup_restore_source_cluster"`
	}{Config: c}
	md, err := toml.Decode(string(blob), &input)
	if err != nil {
		return tomlDecodeError(err)
	}
	if err := input.ClusterAliases.Apply(md, &c.ProductName, &c.ProductAuth); err != nil {
		return err
	}
	if err := compat.ConfigAlias(md, &c.BackupRestoreSourceProduct, "backup_restore_source_product", input.RestoreCluster, "backup_restore_source_cluster"); err != nil {
		return err
	}
	c.coordinatorAuthSet = md.IsDefined("coordinator_auth")
	if strict && len(md.Undecoded()) > 0 {
		return errors.New("unrecognized configuration field")
	}
	return c.Validate()
}

// tomlDecodeError keeps only the position of a malformed TOML document. The
// underlying message may quote the offending line, which can hold a credential,
// so neither the message nor the raw document is echoed back.
func tomlDecodeError(err error) error {
	var perr toml.ParseError
	if stderrors.As(err, &perr) {
		if perr.LastKey != "" {
			return errors.Errorf("invalid config file: malformed toml at line %d for field %q", perr.Position.Line, perr.LastKey)
		}
		return errors.Errorf("invalid config file: malformed toml at line %d", perr.Position.Line)
	}
	return errors.New("invalid config file: malformed toml")
}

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
	x.DataMigrationExternalTLSCAFile = ""
	x.AlertChannels = nil
	x.ConsoleBaseURL = ""
	x.GrafanaBaseURL = ""
	x.BackupS3ConfigFile = ""
	x.BackupDirectory = ""
	x.BackupSourceDirectory = ""
	x.BackupRestoreSourceDirectory = ""
	x.BackupRestoreSourceProduct = ""
	x.ProductAuth = redactSecret(x.ProductAuth)
	x.BackendAuthPassword = redactSecret(x.BackendAuthPassword)
	x.RDBAnalysisRemoteFetchAuth = redactSecret(x.RDBAnalysisRemoteFetchAuth)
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

func (c *Config) Validate() error {
	if c.ValkeyAdmissionDatabases < 0 || c.ValkeyAdmissionDatabases > 2147483647 || c.ValkeyStrictAdmissionEnabled && c.ValkeyAdmissionDatabases == 0 {
		return errors.New("invalid valkey_admission_databases")
	}
	if err := c.ValidateOutbound(); err != nil {
		return err
	}
	if err := c.Files.Validate(); err != nil {
		return err
	}
	if err := c.ValidateAudit(); err != nil {
		return err
	}
	if c.CoordinatorName != CoordinatorNameEtcd {
		return errors.Errorf("invalid coordinator_name: only %q is supported; zookeeper/filesystem/consul coordinators were last supported at %s",
			CoordinatorNameEtcd, deprecatedCoordinatorSHA)
	}
	if c.coordinatorAuthSet {
		return errors.Errorf("coordinator_auth is no longer supported; put credentials in the --etcd-config file (old coordinators were last supported at %s)",
			deprecatedCoordinatorSHA)
	}
	if err := validateCoordinatorAddr(c.CoordinatorAddr); err != nil {
		return err
	}
	if c.AdminAddr == "" {
		return errors.New("invalid admin_addr")
	}
	if c.ProxyRolloutFile != "" && (!c.TasksEnabled || c.ConsoleGatewayKeyFile == "" || !filepath.IsAbs(c.ProxyRolloutFile)) {
		return errors.New("proxy_rollout_file requires an absolute path, tasks_enabled and console_gateway_key_file")
	}
	if c.TasksEnabled && (strings.TrimSpace(c.TasksDirectory) == "" || c.TasksParallel < 1 || c.TasksParallel > 8) {
		return errors.New("tasks require a directory and parallelism between 1 and 8")
	}
	if err := c.alertLinks().Validate(); err != nil {
		return err
	}
	if c.AlertsEnabled {
		if strings.TrimSpace(c.AlertDirectory) == "" || c.HistoryPeriod.Duration() < 5*time.Second || c.HistoryPeriod.Duration() > 5*time.Minute {
			return errors.New("alerts require a directory and 5s-5m history_period")
		}
		if err := alert.ValidateChannels(c.AlertChannels); err != nil {
			return err
		}
	}
	if c.HistoryEnabled && (strings.TrimSpace(c.HistoryDirectory) == "" || c.HistoryPeriod.Duration() < 5*time.Second || c.HistoryPeriod.Duration() > 5*time.Minute ||
		c.HistoryRetentionDays < 1 || c.HistoryRetentionDays > 30 || c.HistoryMaxBytes.Int64() < 1<<20) {
		return errors.New("history requires a directory, 5s-5m period, 1-30 days and >=1mb")
	}
	if c.StatsRefreshPeriod < 0 {
		return errors.New("invalid stats_refresh_period")
	}
	if c.ProductName == "" {
		return errors.New("invalid product_name")
	}
	if c.BackendAuthUsername != "" && c.BackendAuthPassword == "" {
		return errors.New("invalid backend_auth_password")
	}
	if c.FunctionBackfillEnabled && !c.FunctionManagementEnabled {
		return errors.New("function backfill requires function management")
	}
	if c.BackupRestoreEnabled && c.BackupRestoreSourceProduct == c.ProductName {
		return errors.Errorf("backup restore source must be a different product")
	}
	if err := c.Options.Validate(); err != nil {
		return err
	}
	if c.RDBAnalysisMaxUploadSize < 0 {
		return errors.New("invalid rdb_analysis_max_upload_size")
	}
	if c.RDBAnalysisMaxConcurrentJobs < 0 {
		return errors.New("invalid rdb_analysis_max_concurrent_jobs")
	}
	if c.RDBAnalysisMaxJobsRetained < 0 {
		return errors.New("invalid rdb_analysis_max_jobs_retained")
	}
	if c.RDBAnalysisCompareMaxSize < 0 {
		return errors.New("invalid rdb_analysis_compare_max_size")
	}
	if c.RDBAnalysisMaxTopN < 0 {
		return errors.New("invalid rdb_analysis_max_top_n")
	}
	if c.RDBAnalysisRemoteFetchEnabled && c.RDBAnalysisRemoteFetchAuth == "" {
		return errors.New("invalid rdb_analysis_remote_fetch_auth")
	}
	if c.RDBAnalysisRemoteFetchTimeout < 0 {
		return errors.New("invalid rdb_analysis_remote_fetch_timeout")
	}
	if c.RDBAnalysisRemoteFetchMaxConcurrent < 0 {
		return errors.New("invalid rdb_analysis_remote_fetch_max_concurrent")
	}
	if c.PitrMaxConcurrentJobs < 0 {
		return errors.New("invalid pitr_max_concurrent_jobs")
	}
	if c.PitrJobTimeout < 0 {
		return errors.New("invalid pitr_job_timeout")
	}
	if c.DataMigrationMaxConcurrentJobs < 0 {
		return errors.New("invalid data_migration_max_concurrent_jobs")
	}
	if ca := c.DataMigrationExternalTLSCAFile; ca != "" {
		if _, err := tlsconfig.NewPeer(ca, "", "").Ready(); err != nil {
			return errors.New("invalid data_migration_external_tls_ca_file")
		}
	}
	if c.DataMigrationMaxJobsRetained < 0 {
		return errors.New("invalid data_migration_max_jobs_retained")
	}
	if _, ok := models.ParseForwardMethod(c.MigrationMethod); !ok {
		return errors.New("invalid migration_method")
	}
	if c.MigrationParallelSlots <= 0 {
		return errors.New("invalid migration_parallel_slots")
	}
	if c.MigrationAsyncMaxBulks <= 0 {
		return errors.New("invalid migration_async_maxbulks")
	}
	if c.MigrationAsyncMaxBytes <= 0 {
		return errors.New("invalid migration_async_maxbytes")
	}
	if c.MigrationAsyncNumKeys <= 0 {
		return errors.New("invalid migration_async_numkeys")
	}
	if c.MigrationTimeout <= 0 {
		return errors.New("invalid migration_timeout")
	}
	if c.SentinelClientTimeout <= 0 {
		return errors.New("invalid sentinel_client_timeout")
	}
	if c.SentinelQuorum <= 0 {
		return errors.New("invalid sentinel_quorum")
	}
	if c.SentinelParallelSyncs <= 0 {
		return errors.New("invalid sentinel_parallel_syncs")
	}
	if c.SentinelDownAfter <= 0 {
		return errors.New("invalid sentinel_down_after")
	}
	if c.SentinelFailoverTimeout <= 0 {
		return errors.New("invalid sentinel_failover_timeout")
	}
	return nil
}

// validateCoordinatorAddr applies the etcd endpoints rules to coordinator_addr:
// one or more comma separated http(s) URLs of one cluster, no embedded
// credentials, no path or query, no mixed schemes, no empty entry. Error texts
// name the rule and never echo the address. The rules are repeated here because
// pkg/topom must not import pkg/models/etcd (architecture D2).
func validateCoordinatorAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("invalid coordinator_addr: at least one endpoint is required")
	}
	scheme := ""
	for _, raw := range strings.Split(addr, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			return errors.New("invalid coordinator_addr: empty entry")
		}
		u, err := url.Parse(item)
		if err != nil {
			return errors.New("invalid coordinator_addr: malformed URL")
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return errors.New("invalid coordinator_addr: scheme must be http or https")
		}
		if u.User != nil {
			return errors.New("invalid coordinator_addr: credentials are not allowed in the URL")
		}
		if u.Host == "" {
			return errors.New("invalid coordinator_addr: missing host")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid coordinator_addr: query and fragment are not allowed")
		}
		if p := strings.TrimSuffix(u.Path, "/"); p != "" {
			return errors.New("invalid coordinator_addr: path is not allowed")
		}
		if scheme == "" {
			scheme = u.Scheme
		} else if scheme != u.Scheme {
			return errors.New("invalid coordinator_addr: cannot mix http and https")
		}
	}
	return nil
}

func (c *Config) alertLinks() alert.Links {
	return alert.Links{Docs: c.DocsBaseURL, Console: c.ConsoleBaseURL, Grafana: c.GrafanaBaseURL}
}
