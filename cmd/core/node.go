package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
	"go.opentelemetry.io/otel/attribute"
)

type nodeManifest struct {
	platform         failover.Platform // 由受信部署绑定，不能通过 JSON 注入隔离命令或跳过准入。
	RebalanceMasters bool              `json:"rebalance_masters,omitempty"`
	NodeID           string            `json:"core_node_id,omitempty"`
	Nodes            map[string]string `json:"core_nodes,omitempty"`
	Capacity         capacity          `json:"capacity,omitempty"`
	AdminAddr        string            `json:"admin_addr"`
	HostAdmin        string            `json:"host_admin,omitempty"`
	StateDir         string            `json:"state_dir"`
	TLSCert          string            `json:"tls_cert_file,omitempty"`
	TLSKey           string            `json:"tls_key_file,omitempty"`
	TLSCA            string            `json:"tls_client_ca_file,omitempty"`
	DirectoryKey     string            `json:"directory_key_file,omitempty"`
	ClusterDirectory string            `json:"cluster_directory,omitempty"`
	Clusters         []clusterSpec     `json:"clusters"`
}
type clusterSpec struct {
	dynamic  bool
	revision int64
	charge   *capacity
	HA       *leaseSettings `json:"core_ha,omitempty"`
	models.ClusterIdentity
	Config     string            `json:"config"`
	EtcdConfig string            `json:"etcd_config,omitempty"`
	Mode       string            `json:"mode"`
	Resources  []models.Resource `json:"resources"`
	ProxyCA    string            `json:"proxy_tls_ca_file,omitempty"`
	ProxyCert  string            `json:"proxy_tls_cert_file,omitempty"`
	ProxyKey   string            `json:"proxy_tls_key_file,omitempty"`
}

// 清单结构字段用规范的小写拼写，防止部署工具与 encoding/json 对大小写别名
// 判定不同。只遍历当前对象，不折叠 core_nodes 中区分大小写的节点名。
func manifestFields(data []byte) error { return checkFields(data, false) }
func checkFields(data []byte, nodes bool) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected manifest object")
	}
	seen := make(map[string]bool)
	for d.More() {
		field, err := d.Token()
		name, ok := field.(string)
		if err != nil || !ok || seen[name] || !nodes && strings.IndexFunc(name, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') }) >= 0 {
			return fmt.Errorf("duplicate or noncanonical manifest field")
		}
		seen[name] = true
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return err
		}
		if !nodes && name == "core_nodes" && !bytes.Equal(raw, []byte("null")) {
			if err := checkFields(raw, true); err != nil {
				return err
			}
		}
		if !nodes && name == "rebalance_masters" && string(raw) == "null" {
			return fmt.Errorf("rebalance_masters must be a boolean")
		}
	}
	return nil
}
func (m *nodeManifest) UnmarshalJSON(data []byte) error {
	if err := manifestFields(data); err != nil {
		return err
	}
	type manifest nodeManifest
	return decodeJSON(bytes.NewReader(data), (*manifest)(m))
}
func (s *clusterSpec) UnmarshalJSON(data []byte) error {
	if err := manifestFields(data); err != nil {
		return err
	}
	type spec clusterSpec
	return decodeJSON(bytes.NewReader(data), (*spec)(s))
}

func readJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return decodeJSON(f, v)
}
func decodeJSON(f io.Reader, v any) error {
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("unexpected trailing input")
	}
	return nil
}

func (m *nodeManifest) validate() error {
	if m.AdminAddr == "" || !filepath.IsAbs(m.StateDir) || (len(m.Clusters) == 0 && m.ClusterDirectory == "") {
		return fmt.Errorf("admin_addr, absolute state_dir and clusters required")
	}
	if m.ClusterDirectory != "" {
		if err := checkCatalogDir(m.ClusterDirectory); err != nil {
			return err
		}
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, s := range m.Clusters {
		if names[s.Name] || ids[s.ID] {
			return fmt.Errorf("ambiguous cluster name or ID")
		}
		names[s.Name], ids[s.ID] = true, true
	}
	return nil
}

func (s clusterSpec) config(root, addr string) (*topom.Config, error) {
	if s.Validate() != nil || (s.Mode != models.ManagedPersistent || s.HA != nil) && (s.Mode != models.ManagedLease || s.HA == nil) {
		return nil, fmt.Errorf("invalid identity or unsupported management mode")
	}
	c := topom.NewDefaultConfig()
	c.ProductName = s.Name
	if err := c.LoadStrict(s.Config); err != nil {
		return nil, err
	}
	if c.ProductName != s.Name || c.ConsoleGatewayKeyFile == "" || c.Files.Enabled() {
		return nil, fmt.Errorf("expected matching product_name, console_gateway_key_file and node-level listener TLS")
	}
	if c.PitrEnabled || c.ProxyRolloutFile != "" {
		return nil, fmt.Errorf("PITR and proxy rollout unavailable on managed Core")
	}
	if c.BackupEnabled {
		if s.HA == nil || !s.HA.SharedTasks || !filepath.IsAbs(c.BackupSourceDirectory) || c.BackupSnapshotEnabled || c.BackupCoordinatedEnabled || c.BackupRewriteEnabled || c.BackupRestoreEnabled || c.BackupS3ConfigFile != "" || c.BackupAllowLegacyDownload {
			return nil, fmt.Errorf("shared backups require an isolated local RDB source and collect-only mode")
		}
		c.BackupSourceDirectory = filepath.Join(c.BackupSourceDirectory, s.ID, strconv.FormatUint(s.Generation, 10))
	}
	c.AdminAddr = addr
	c.DataMigrationEnabled = false
	// 根目录由节点管理员指定。ID 与部署版本号均无法包含路径分隔符，拒绝预置的目录链接。
	dir := root
	for _, part := range []string{"", s.ID, strconv.FormatUint(s.Generation, 10)} {
		dir = filepath.Join(dir, part)
		if err := privateDir(dir); err != nil {
			return nil, err
		}
	}
	for name, dst := range map[string]*string{"tasks": &c.TasksDirectory, "history": &c.HistoryDirectory, "audit": &c.AuditDirectory, "alerts": &c.AlertDirectory, "backup": &c.BackupDirectory, "rdb": &c.RDBAnalysisWorkspace, "migration": &c.DataMigrationWorkspace} {
		*dst = filepath.Join(dir, name)
		if err := privateDir(*dst); err != nil {
			return nil, err
		}
	}
	return c, c.Validate()
}

func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected private directory %s", dir)
	}
	return nil
}

type ClusterRuntime struct {
	stoppedReader *fixedReader
	election      *clusterElection
	spec          clusterSpec
	mu            sync.RWMutex
	topom         *topom.Topom
	starting      *topom.Topom // 只供停止时撤销准入，不能向外发布。
	handler       http.Handler
	err           error
}

type CoreNode struct {
	rebalancing             atomic.Bool
	peers                   candidateCache
	plans                   placementCache
	claims                  reconcileQueue
	catalog                 catalogRuntime
	directoryKey            *consoleauth.Key
	boot                    string
	budget                  *admissionBudget
	routing                 atomic.Bool
	shutdownOnce, closeOnce sync.Once
	shutdownAt              time.Time
	shutdownStep            func(string)
	manifest                nodeManifest
	coordinator             coordarg.Args
	endpoints               string
	etcdID                  uint64
	addr                    string
	tls                     *tlsconfig.Status
	listener                net.Listener
	clusters                map[string]*ClusterRuntime
	otel                    *telemetry.Provider
}

func newCoreNode(m nodeManifest, a coordarg.Args) (*CoreNode, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	if !a.HasEndpoints && !a.HasConfigFile {
		return nil, fmt.Errorf("explicit etcd configuration required")
	}
	baseCfg, _, err := a.BuildForPreflight()
	if err != nil {
		return nil, err
	}
	base, err := etcd.New(baseCfg)
	if err != nil {
		return nil, err
	}
	id, _ := base.InitialEndpointVersions()
	reuse := false
	defer func() {
		if !reuse {
			base.Close()
		}
	}()
	secure, status, err := (tlsconfig.Files{CertFile: m.TLSCert, KeyFile: m.TLSKey, ClientCAFile: m.TLSCA}).Server()
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", m.AdminAddr)
	if err != nil {
		return nil, err
	}
	addr, err := utils.ReplaceUnspecifiedIP("tcp", l.Addr().String(), m.HostAdmin)
	if err != nil {
		l.Close()
		return nil, err
	}
	budget, err := newBudget(m, addr)
	if err != nil {
		l.Close()
		return nil, err
	}
	n := &CoreNode{boot: uuid.NewString(), budget: budget, manifest: m, coordinator: a, endpoints: strings.Join(baseCfg.Endpoints, ","), etcdID: id, addr: addr, tls: status, listener: tlsconfig.Listener(l, secure), clusters: map[string]*ClusterRuntime{}}
	if m.DirectoryKey != "" {
		key, err := consoleauth.LoadKey(m.DirectoryKey)
		if err != nil {
			l.Close()
			return nil, err
		}
		n.directoryKey = &key
	}
	if m.ClusterDirectory != "" {
		n.catalog.client = base
		reuse = true
	}
	for _, s := range m.Clusters {
		n.clusters[s.Name] = &ClusterRuntime{spec: s}
	}
	n.otel, err = telemetry.Open("core", "", n.collect)
	if err != nil {
		if n.catalog.client != nil {
			n.catalog.client.Close()
		}
		l.Close()
		return nil, err
	}
	return n, nil
}

func (n *CoreNode) collect(s *telemetry.Snapshot) {
	n.catalog.collect(s)
	n.plans.collect(s)
	n.claims.collect(s)
	for _, rt := range n.routes() {
		rt.mu.RLock()
		var online float64
		if rt.election != nil {
			rt.election.collect(s)
			if rt.election.ready() {
				online = 1
			}
		} else if rt.topom != nil && rt.topom.IsOnline() {
			online = 1
		}
		rt.mu.RUnlock()
		if rt.spec.Validate() == nil {
			s.Gauge("kibikv_core_cluster_online", online, attribute.String("cluster_id", rt.spec.ID), attribute.String("kibikv.product", rt.spec.Name))
		}
	}
}

func (n *CoreNode) start(rt *ClusterRuntime, spec clusterSpec) error {
	if n.stopping() {
		return context.Canceled
	}
	c, err := spec.config(n.manifest.StateDir, n.addr)
	if err != nil {
		return err
	}
	proxyTLS, err := tlsconfig.ProxyClient(spec.ProxyCA, spec.ProxyCert, spec.ProxyKey)
	if err != nil {
		return err
	}
	a := n.coordinator
	if spec.EtcdConfig != "" {
		a.ConfigFile = spec.EtcdConfig
		a.HasConfigFile = true
	}
	connection, err := a.Build(n.endpoints)
	if err != nil {
		return err
	}
	// 总览与实际连接使用同一份解析结果，凭据只留在 etcd 连接配置中。
	c.CoordinatorAddr = strings.Join(connection.Endpoints, ",")
	client, err := etcd.New(connection)
	if err != nil {
		return err
	}
	if id, _ := client.InitialEndpointVersions(); id != n.etcdID {
		client.Close()
		return fmt.Errorf("cluster etcd identity mismatch")
	}
	opts := topom.ManagedOptions{ClusterIdentity: spec.ClusterIdentity, Resources: spec.Resources, AdminAddr: n.addr, TLS: n.tls, NodeTelemetry: n.otel, ProxyTLS: proxyTLS}
	if spec.Mode == models.ManagedLease {
		if c.BackupEnabled {
			if models.ValidateProduct(n.manifest.NodeID) != nil {
				client.Close()
				return fmt.Errorf("invalid backup node identity")
			}
			c.BackupDirectory = filepath.Join(c.BackupDirectory, n.manifest.NodeID)
			if err := privateDir(c.BackupDirectory); err != nil {
				client.Close()
				return err
			}
			key, err := consoleauth.LoadKey(c.ConsoleGatewayKeyFile)
			if err == nil {
				err = bindLocalCatalog(c.BackupDirectory, "backup", n.manifest.NodeID, spec.ClusterIdentity, key)
			}
			if err != nil {
				client.Close()
				return err
			}
		}
		ctrl, err := n.startElection(client, connection, spec, c, opts)
		var reader *fixedReader
		if err != nil && !spec.dynamic {
			if plan, root, auth, planErr := n.manifest.plan(spec, c, n.etcdID); planErr == nil {
				reader = &fixedReader{root: root, id: plan.ClusterIdentity, client: client, auth: auth, verifier: &consoleauth.Verifier{Root: root.ForCluster(spec.ID, spec.Generation), Product: spec.ID}}
			}
		}
		rt.mu.Lock()
		if n.stopping() {
			rt.mu.Unlock()
			if ctrl != nil {
				ctrl.close()
			} else {
				client.Close()
			}
			return context.Canceled
		}
		prev := rt.stoppedReader
		rt.stoppedReader = reader
		if prev != nil {
			defer prev.client.Close()
		}
		if err != nil {
			rt.mu.Unlock()
			if reader == nil {
				client.Close()
			}
			return err
		}
		rt.election = ctrl
		rt.err = nil
		rt.mu.Unlock()
		return nil
	}
	if c.AlertsEnabled {
		key, err := consoleauth.LoadKey(c.ConsoleGatewayKeyFile)
		if err == nil {
			err = bindLocalCatalog(c.AlertDirectory, "alerts", "", spec.ClusterIdentity, key)
		}
		if err != nil {
			client.Close()
			return err
		}
	}
	if c.TasksEnabled {
		sealed, err := client.WorkSealed(spec.ClusterIdentity)
		if err != nil {
			client.Close()
			return err
		}
		if sealed {
			c.TasksEnabled = false
		}
	}
	t, h, err := topom.NewManaged(client, c, opts)
	if err != nil {
		client.Close()
		return err
	}
	rt.mu.Lock()
	if n.stopping() {
		rt.mu.Unlock()
		t.Close()
		return context.Canceled
	}
	rt.starting = t
	rt.mu.Unlock()
	err = t.Start(true)
	rt.mu.Lock()
	rt.starting = nil
	if err != nil || n.stopping() {
		rt.mu.Unlock()
		t.Close()
		if err != nil {
			return err
		}
		return context.Canceled
	}
	rt.topom, rt.handler, rt.err = t, h, nil
	rt.mu.Unlock()
	return nil
}

// 各集群独立启动。失败仅影响自身路由，不在 HTTP 就绪路径中等待其他集群。
func (n *CoreNode) startAll() error {
	var wg sync.WaitGroup
	for _, rt := range n.clusters {
		wg.Go(func() {
			if err := n.start(rt, rt.spec); err != nil {
				rt.mu.Lock()
				rt.err = err
				rt.mu.Unlock()
				log.WarnErrorf(err, "cluster %q unavailable", rt.spec.Name)
			}
		})
	}
	wg.Wait()
	for _, rt := range n.clusters {
		if rt.election != nil || rt.topom != nil {
			n.enableRouting()
			break
		}
	}
	if n.catalog.client != nil {
		n.startCatalog()
	} else if !n.routing.Load() {
		return fmt.Errorf("no cluster could start")
	}
	if n.stopping() {
		return context.Canceled
	}
	n.startCandidateSampling()
	return nil
}

// SIGHUP 重试静态实例并唤醒目录同步。监听、静态集合和候选集变更仍需重启。
func (n *CoreNode) retryStopped(path string) error {
	if n.stopping() {
		return context.Canceled
	}
	var next nodeManifest
	if err := readJSON(path, &next); err != nil {
		return err
	}
	if err := next.validate(); err != nil {
		return err
	}
	if next.RebalanceMasters != n.manifest.RebalanceMasters || next.DirectoryKey != n.manifest.DirectoryKey || next.ClusterDirectory != n.manifest.ClusterDirectory || next.NodeID != n.manifest.NodeID || !maps.Equal(next.Nodes, n.manifest.Nodes) || next.Capacity != n.manifest.Capacity || next.AdminAddr != n.manifest.AdminAddr || next.HostAdmin != n.manifest.HostAdmin || next.StateDir != n.manifest.StateDir || next.TLSCert != n.manifest.TLSCert || next.TLSKey != n.manifest.TLSKey || next.TLSCA != n.manifest.TLSCA || len(next.Clusters) != len(n.clusters) {
		return fmt.Errorf("node configuration changed, restart required")
	}
	for _, s := range next.Clusters {
		rt := n.clusters[s.Name]
		if rt == nil || s.ClusterIdentity != rt.spec.ClusterIdentity || s.Mode != rt.spec.Mode {
			return fmt.Errorf("cluster identity changed")
		}
	}
	if n.catalog.wake != nil {
		select {
		case n.catalog.wake <- struct{}{}:
		default:
		}
	}
	for _, s := range next.Clusters {
		rt := n.clusters[s.Name]
		if rt.election != nil {
			continue
		}
		if old := rt.topom; old != nil {
			if !old.IsClosed() {
				continue
			}
			// Close 会等上一次清理完成，禁止文件、连接池与持久锁重叠。
			if err := old.Close(); err != nil {
				return err
			}
		}
		if err := n.start(rt, s); err != nil {
			log.WarnErrorf(err, "cluster %s remains stopped", s.Name)
		}
	}
	return nil
}

func (n *CoreNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if n.stopping() && r.URL.Path != "/health/live" {
		problem(w, http.StatusServiceUnavailable, "routing_unavailable")
		return
	}
	if n.nodeRequest(w, r) {
		return
	}
	name, inner := consoleauth.SplitClusterPath(r.URL.Path)
	if name != "" && inner == "/health/leader" && r.Method == http.MethodGet && r.URL.RawQuery == "" && r.URL.EscapedPath() == r.URL.Path {
		n.leaderProbe(w, name)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || name == "" || !strings.HasPrefix(r.URL.EscapedPath(), "/clusters/"+name+"/") ||
		q.Has("forward") || q.Has("cluster") || q.Has("cluster_id") || q.Has("product") || len(r.Header.Values(consoleauth.Header)) != 1 {
		http.Error(w, "one explicit signed cluster path required", http.StatusBadRequest)
		return
	}
	rt := n.routes()[name]
	if rt == nil {
		if n.directoryPending(r.Context(), name) {
			problem(w, 503, "cluster_configuration_pending")
			return
		}
		http.NotFound(w, r)
		return
	}
	rt.mu.RLock()
	h, t, ctrl, stopped := rt.handler, rt.topom, rt.election, rt.stoppedReader
	rt.mu.RUnlock()
	if ctrl != nil {
		w.Header().Set(consoleauth.ModeHeader, models.ManagedLease)
		ctrl.ServeHTTP(w, r)
		return
	}
	if stopped != nil {
		if _, ok := stopped.verifier.Verify(r, time.Now()); !ok {
			problem(w, 403, "forbidden")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if active, _, err := stopped.read(ctx, 0); err == nil && !active {
			http.NotFound(w, r)
			return
		}
		problem(w, 503, "directory_uncertain")
		return
	}
	if t == nil || !t.IsOnline() {
		http.Error(w, "cluster unavailable", http.StatusServiceUnavailable)
		return
	}
	if rt.spec.Mode == models.ManagedPersistent {
		w.Header().Set(consoleauth.ModeHeader, models.ManagedPersistent)
	}
	h.ServeHTTP(w, r)
}

func (n *CoreNode) closeResources() {
	n.beginShutdown()
	n.listener.Close()
	if n.peers.stop != nil {
		n.peers.stop()
		<-n.peers.done
	}
	n.catalog.close()
	for _, rt := range n.routes() {
		if rt.stoppedReader != nil {
			rt.stoppedReader.client.Close()
		}
		if rt.election != nil {
			rt.election.cancel()
		}
	}
	var wg sync.WaitGroup
	for _, rt := range n.routes() {
		if rt.election != nil {
			wg.Go(rt.election.close)
		}
		if rt.topom != nil {
			wg.Go(func() {
				if err := rt.topom.Close(); err != nil {
					log.WarnErrorf(err, "close cluster %s", rt.spec.Name)
				}
			})
		}
	}
	wg.Wait()
	n.otel.Close()
	n.stopEvent("resources_closed")
}

func runCoreNode(cfg *coreConfig) error {
	var m nodeManifest
	if err := readJSON(cfg.Clusters.Value, &m); err != nil {
		return err
	}
	if err := m.validate(); err != nil {
		return err
	}
	if cfg.ClusterOp.Provided {
		return runClusterOperation(m, cfg)
	}
	n, err := newCoreNode(m, cfg.CoordinatorArg)
	if err != nil {
		return err
	}
	defer n.close()
	if cfg.Pidfile.Provided {
		if err := os.WriteFile(cfg.Pidfile.Value, []byte(strconv.Itoa(os.Getpid())), 0644); err != nil {
			return err
		}
		defer os.Remove(cfg.Pidfile.Value)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 启动和 SIGHUP 重载也可能等待协调器。先恢复第二次信号的默认处理，
	// 不等主循环返回就封闭新工作。
	cancelWatch := context.AfterFunc(ctx, func() { stop(); n.beginShutdown() })
	defer cancelWatch()
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	srv := utils.NewAdminHTTPServer(n)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(n.listener) }()
	defer srv.Close()
	if err := n.startAll(); err != nil {
		if ctx.Err() != nil {
			return n.shutdownHTTP(srv)
		}
		return err
	}
	log.Warnf("managed Core listening on %s", n.addr)
	for {
		select {
		case <-reload:
			if err := n.retryStopped(cfg.Clusters.Value); err != nil {
				log.WarnErrorf(err, "cannot retry stopped clusters")
			}
		case <-ctx.Done():
			stop()
			return n.shutdownHTTP(srv)
		case err := <-done:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}

}
