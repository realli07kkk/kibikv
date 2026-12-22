package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

const (
	development = "development"
	staging     = "staging"
	production  = "production"
)

func validateDeploymentArgs(c *adminConfig, args *cli.Args) error {
	switch c.DeploymentPreflight.Value {
	case development, staging, production:
	default:
		return fmt.Errorf("--deployment-preflight requires development, staging or production")
	}
	if _, err := args.ExactlyOne("dashboard-config", "proxy-config"); err != nil {
		return err
	}
	if c.AdminCIDR.Provided {
		prefix, err := netip.ParsePrefix(c.AdminCIDR.Value)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return fmt.Errorf("invalid --admin-cidr")
		}
	}
	return nil
}

// 报告只接收固定检查名和修复提示。原始解析错误可能含口令、路径或整行 TOML。
type deploymentReport struct {
	Profile   string              `json:"profile"`
	Component string              `json:"component"`
	Passed    bool                `json:"passed"`
	Findings  []deploymentFinding `json:"findings"`
}

type deploymentFinding struct {
	Level   string `json:"level"`
	Check   string `json:"check"`
	Message string `json:"message"`
}

func (r *deploymentReport) require(minimum string, ok bool, check, tip string) {
	if ok {
		return
	}
	level := "warning"
	if minimum == development || minimum == staging && r.Profile != development || r.Profile == production {
		level = "error"
		r.Passed = false
	}
	r.Findings = append(r.Findings, deploymentFinding{level, check, tip})
}

func runDeploymentPreflight(c *adminConfig, w io.Writer) int {
	r := deploymentReport{Profile: c.DeploymentPreflight.Value, Passed: true, Findings: []deploymentFinding{}}
	if c.ProxyConfig.Provided {
		r.Component = "proxy"
		cfg := proxy.NewDefaultConfig()
		if r.load(c.ProxyConfig.Value, cfg) {
			r.proxy(c, cfg)
		}
	} else {
		r.Component = "dashboard"
		cfg := topom.NewDefaultConfig()
		if r.load(c.DashboardConfig.Value, cfg) {
			r.dashboard(c, cfg)
		}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if enc.Encode(r) != nil || !r.Passed {
		return 1
	}
	return 0
}

type deploymentConfig interface {
	LoadFromFile(string) error
	LoadStrict(string) error
}

func (r *deploymentReport) load(path string, cfg deploymentConfig) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		r.require(development, false, "config", "请指定可读的普通 TOML 文件，不能使用符号链接")
		return false
	}
	r.require(staging, info.Mode().Perm()&0077 == 0, "config.permissions", "配置文件仅允许服务账号读写")
	load := cfg.LoadFromFile
	if r.Profile != development {
		load = cfg.LoadStrict
	}
	if load(path) != nil {
		r.require(development, false, "config", "组件配置无效，请核对 TOML、字段名、类型和开关组合")
		return false
	}
	return true
}

func deploymentSecret(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "test", "password", "changeme", "replace", "<redacted>":
		return false
	}
	return true
}

func (r *deploymentReport) common(c *adminConfig, admin, product, auth, backend string, peer tlsconfig.Outbound) {
	r.require(development, models.ValidateProduct(product) == nil && (!c.Product.Provided || c.Product.Value == product), "product_name", "产品名必须合法且与 --product 一致")
	// 旧产品名也是 etcd 隔离键，不能为了通过检查而更换命名空间。
	r.require(staging, c.Product.Provided || product != "kibikv-demo" && product != compat.ImplicitProduct, "product_name.demo", "新建产品请设置实际产品名，存量产品请用 --product 核对原名")
	addr, err := netip.ParseAddrPort(admin)
	ip := addr.Addr().Unmap()
	r.require(staging, err == nil && addr.Port() != 0 && ip.Zone() == "" && (ip.IsPrivate() || ip.IsLoopback()), "admin_addr", "管理端应绑定明确的私网或回环 IP 和非零端口")
	if c.AdminCIDR.Provided {
		prefix, _ := netip.ParsePrefix(c.AdminCIDR.Value)
		r.require(development, prefix.Contains(ip), "admin_cidr", "管理端监听地址不在指定网段")
	}
	r.require(staging, deploymentSecret(auth), "product_auth", "应设置非示例产品凭据")
	r.require(staging, deploymentSecret(backend), "backend_auth", "后端服务身份需要有效口令")
	r.require(staging, peer.BackendTLS().Enabled(), "backend_tls", "请配置后端 TLS 信任根")
	r.require(development, peer.Prepare() == nil, "outbound_tls", "请核对后端和 Sentinel 的 CA、证书、私钥权限与有效期")
}

func (r *deploymentReport) listener(name string, files tlsconfig.Files) {
	if !files.Enabled() {
		r.require(staging, false, name, "请开启入口 TLS 并配置证书及私钥")
		return
	}
	_, _, err := files.Server()
	r.require(development, err == nil, name, "请核对入口证书、有效期、私钥权限、密钥对和客户端 CA")
}

func (r *deploymentReport) proxy(c *adminConfig, p *proxy.Config) {
	r.common(c, p.AdminAddr, p.ProductName, p.ProductAuth, p.BackendAuthIdentity().Password, p.Outbound)
	r.listener("tls", p.Files)
	r.listener("admin_tls", tlsconfig.Files{CertFile: p.AdminTLSCertFile, KeyFile: p.AdminTLSKeyFile, ClientCAFile: p.AdminTLSClientCAFile})
	// codis_acl_enabled 只允许安装 ACL。还没收到启用的快照时，认证取决于 session_auth。
	r.require(staging, deploymentSecret(p.SessionAuth) || p.SessionAuth == "" && p.ClientCAFile != "", "client_identity", "请设置非示例 session_auth，留空时需业务双向 TLS")
	r.require(staging, p.SessionAuth == "" || p.SessionAuth != p.ProductAuth && p.SessionAuth != p.BackendAuthIdentity().Password, "session_auth", "业务口令不能与管理或后端口令相同")
	r.key("dashboard_key", compat.Env("KIBIKV_DASHBOARD_KEY_FILE", "CODIS_DASHBOARD_KEY_FILE"))
	tls, err := tlsconfig.DashboardClient()
	r.require(development, err == nil, "dashboard_tls.files", "请检查 KIBIKV_DASHBOARD_TLS_* 文件")
	r.require(staging, tls != nil, "dashboard_tls", "请配置 Dashboard 的 TLS 信任根")
	if p.MirrorEnabled {
		m := tlsconfig.NewPeer(p.MirrorTLSCAFile, p.MirrorTLSCertFile, p.MirrorTLSKeyFile)
		_, err := m.Ready()
		r.require(development, err == nil, "mirror_tls.files", "请检查镜像出口证书")
		r.require(staging, m.Enabled(), "mirror_tls", "已启用的镜像出口需要 TLS")
	}
	if p.CodisACLEnabled {
		r.require(production, p.ACLBackendMaxConnections > 0, "acl_backend_max_connections", "启用 ACL 时请限制身份连接池总数")
	}
	r.require(production, p.ProxyMaxClients > 0 && p.BackendMaxPipeline > 0 && p.SessionMaxPipeline > 0, "connections", "请限制客户端数、会话和后端流水线长度")
	r.require(production, p.SessionPipelineBytes > 0 && p.ProxyPipelineBytes >= p.SessionPipelineBytes, "pipeline_bytes", "需要正的会话字节限额和不小于它的全局字节限额")
	r.require(production, p.BackendRecvTimeout > 0 && p.BackendSendTimeout > 0 && p.SessionSendTimeout > 0, "timeouts", "请设置正的后端读写和客户端写超时")
	if p.AuditEnabled {
		r.directory("audit_directory", p.AuditDirectory)
	}
	// 与 Proxy 的 onlineRegistryFactory 和 onlineMode 一致。单独传入连接文件
	// 不会启用注册或发现，关闭两者时也不应要求在主机上部署 etcd 凭据。
	if p.EtcdRegisterOnline || c.CoordinatorArg.HasEndpoints {
		r.coordinator(c, "")
	}
}

func (r *deploymentReport) dashboard(c *adminConfig, d *topom.Config) {
	r.common(c, d.AdminAddr, d.ProductName, d.ProductAuth, d.BackendAuthIdentity().Password, d.Outbound)
	r.listener("tls", d.Files)
	r.key("console_gateway_key_file", d.ConsoleGatewayKeyFile)
	tls, err := tlsconfig.ProxyAdminClient()
	r.require(development, err == nil, "proxy_admin_tls.files", "请检查 KIBIKV_PROXY_ADMIN_TLS_* 文件")
	r.require(staging, tls != nil, "proxy_admin_tls", "请配置调用 Proxy 管理端所需的双向 TLS")
	r.coordinator(c, d.CoordinatorAddr)
	if d.DataMigrationEnabled {
		r.require(production, d.DataMigrationMaxConcurrentJobs > 0, "data_migration_max_concurrent_jobs", "启用迁移时请设置正的并发作业上限")
		r.require(production, filepath.Clean(d.DataMigrationWorkspace) != topom.NewDefaultConfig().DataMigrationWorkspace, "data_migration_workspace.default", "请将迁移工作区移出默认临时目录")
		r.executable("data_migration_shake_bin", compat.Binary(d.DataMigrationShakeBin, "shake"))
	}
	if d.PitrEnabled {
		r.require(production, d.PitrMaxConcurrentJobs > 0 && d.PitrJobTimeout > 0, "pitr_limits", "启用 PITR 时请限制并发作业数和超时")
		r.executable("pitr_redis_check_aof_bin", d.PitrRedisCheckAofBin)
	}
	for _, item := range []struct {
		enabled    bool
		name, path string
	}{
		{d.HistoryEnabled, "history_directory", d.HistoryDirectory},
		{d.TasksEnabled, "tasks_directory", d.TasksDirectory},
		{d.AlertsEnabled, "alert_directory", d.AlertDirectory},
		{d.AuditEnabled, "audit_directory", d.AuditDirectory},
		{d.DataMigrationEnabled, "data_migration_workspace", d.DataMigrationWorkspace},
	} {
		if item.enabled {
			r.directory(item.name, item.path)
		}
	}
	r.require(production, d.BackupEnabled, "backup_enabled", "请开启并配置周期备份归档")
	if !d.BackupEnabled {
		return
	}
	r.directory("backup_directory", d.BackupDirectory)
	r.require(production, d.BackupInterval > 0 && d.BackupStaleAfter >= d.BackupInterval, "backup_interval", "需要自动归档，过期阈值不能短于归档周期")
	r.require(production, !d.BackupAllowLegacyDownload, "backup_allow_legacy_download", "请关闭旧版下载入口")
	if d.BackupSourceDirectory != "" {
		src, ok := readDirectory(d.BackupSourceDirectory)
		dest, _ := os.Stat(d.BackupDirectory)
		r.require(production, ok && (dest == nil || !os.SameFile(src, dest)), "backup_source_directory", "请指定独立于归档目录且可读的绝对来源目录")
	} else {
		r.require(production, d.RDBAnalysisRemoteFetchEnabled && deploymentSecret(d.RDBAnalysisRemoteFetchAuth), "backup_source", "需要来源目录或带认证的远程 RDB 采集")
	}
	if d.BackupS3ConfigFile != "" {
		r.require(development, backup.ValidateS3Config(d.BackupS3ConfigFile) == nil, "backup_s3_config_file", "请检查 S3 配置、权限和 CA 文件")
	}
}

func (r *deploymentReport) executable(name, path string) {
	ok := filepath.IsAbs(path)
	if ok {
		_, err := exec.LookPath(path)
		ok = err == nil
	}
	r.require(production, ok, name, "请指定该组件在本机可执行的绝对路径")
}

func (r *deploymentReport) key(name, path string) {
	if path == "" {
		r.require(staging, false, name, "请配置对应角色的管理签名密钥")
		return
	}
	_, err := consoleauth.LoadKey(path)
	r.require(development, err == nil, name, "签名密钥格式或私有文件权限无效")
}

func readDirectory(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if !filepath.IsAbs(path) || err != nil || !info.IsDir() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	actual, err := f.Stat()
	return actual, err == nil && os.SameFile(info, actual)
}

func (r *deploymentReport) directory(name, path string) {
	info, ok := readDirectory(path)
	r.require(production, ok && info.Mode().Perm() == 0700, name, "请指定已创建、由服务账号独占的绝对目录，权限 0700")
}

func (r *deploymentReport) coordinator(c *adminConfig, fallback string) {
	conn := c.CoordinatorArg
	if conn.HasConfigFile {
		info, err := os.Lstat(conn.ConfigFile)
		if err != nil || !info.Mode().IsRegular() {
			r.require(development, false, "etcd.config", "请指定可读的普通 etcd 连接文件，不能使用符号链接")
			return
		}
		r.require(staging, info.Mode().Perm()&0077 == 0, "etcd.permissions", "连接文件应为私有普通文件")
	}
	cfg, err := conn.Build(fallback)
	if err != nil {
		r.require(development, false, "etcd.config", "请检查 etcd 地址、连接文件、身份和 TLS 配置")
		return
	}
	tls, err := cfg.TLSConfig()
	r.require(staging, err == nil && tls != nil, "etcd.tls", "etcd 所有生效地址都应使用 HTTPS")
	r.require(staging, cfg.CertFile != "" || cfg.Username != "" && deploymentSecret(cfg.Password.Value()), "etcd.identity", "需要 etcd 客户端证书或用户名及口令")
	if cfg.KeyFile != "" {
		resolve := func(path string) string {
			if filepath.IsAbs(path) {
				return path
			}
			return filepath.Join(filepath.Dir(conn.ConfigFile), path)
		}
		_, err := tlsconfig.NewPeer("system", resolve(cfg.CertFile), resolve(cfg.KeyFile)).Ready()
		r.require(staging, err == nil, "etcd.key_file", "请检查 etcd 客户端证书有效期和私钥权限")
	}
}
