package topom

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func startBackendTLS(t *testing.T, p testtls.Pair, extra ...string) (*migrationRedis, string) {
	t.Helper()
	bin := os.Getenv("KIBIKV_TEST_TLS_SERVER")
	if bin == "" {
		t.Skip("set KIBIKV_TEST_TLS_SERVER to a BUILD_TLS=yes kibikv-server")
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	l.Close()
	opts := []string{"--codis-enabled", "yes", "--tls-port", port, "--tls-cert-file", p.Cert, "--tls-key-file", p.Key, "--tls-ca-cert-file", p.CA,
		"--tls-auth-clients", "yes", "--tls-cluster", "yes", "--tls-replication", "yes", "--codis-rdb-export-enabled", "yes", "--codis-rdb-export-auth", "test-tls"}
	return startMigrationRedis(t, bin, append(opts, extra...)...), addr
}

func TestValkeyBackendTLS(t *testing.T) {
	pair := testtls.New(t)
	a, addr := startBackendTLS(t, pair)
	mirror, mirrorAddr := startBackendTLS(t, pair)
	cfg := NewDefaultConfig()
	cfg.ProductAuth, cfg.ProductName, cfg.AdminAddr = "", "tlsbackend", "127.0.0.1:0"
	cfg.BackendTLSCAFile, cfg.BackendTLSCertFile, cfg.BackendTLSKeyFile = pair.CA, pair.Cert, pair.Key
	cfg.RDBAnalysisRemoteFetchEnabled = true
	cfg.RDBAnalysisRemoteFetchAuth = "test-tls"
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	if e := s.CreateGroup(1); e != nil {
		t.Fatal(e)
	}
	if e := s.GroupAddServer(1, "", addr); e != nil {
		t.Fatal(e)
	}
	if e := s.ResyncGroup(1); e != nil {
		t.Fatal(e)
	}
	if c, _, issue := s.openEngineNode(t.Context(), engineNode{Group: 1, Address: addr}); c == nil {
		t.Fatal(issue)
	} else {
		c.Close()
	}
	other := testtls.New(t)
	for _, bad := range []tlsconfig.Peer{tlsconfig.NewPeer(other.CA, pair.Cert, pair.Key), tlsconfig.NewPeer(pair.CA, "", "")} {
		c, e := redis.NewClientWithAuthIdentity(addr, redis.RedisAuthIdentity{TLS: bad}, time.Second)
		if e == nil {
			c.Close()
			t.Fatal("invalid trust or missing client certificate accepted")
		}
	}
	pc := proxy.NewDefaultConfig()
	pc.AdminAddr, pc.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	pc.ProxyHeapPlaceholder, pc.ProxyMaxOffheapBytes, pc.BackendNumberDatabases = 0, 0, 3
	pc.Outbound = cfg.Outbound
	pc.ProductName = cfg.ProductName
	pc.BlockingCommandsEnabled = true
	pc.GlobalScanEnabled = true
	pc.MirrorEnabled, pc.MirrorAddr = true, mirrorAddr
	pc.MirrorTLSCAFile, pc.MirrorTLSCertFile, pc.MirrorTLSKeyFile = pair.CA, pair.Cert, pair.Key
	p, e := proxy.New(pc)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	slots := make([]*models.Slot, MaxSlotNum)
	for i := range slots {
		slots[i] = &models.Slot{Id: i, BackendAddr: addr, BackendAddrGroupId: 1}
	}
	if e = p.FillSlots(slots); e != nil {
		t.Fatal(e)
	}
	if e = p.Start(); e != nil {
		t.Fatal(e)
	}
	cl := dialCompatibility(t, p)
	cl.do("SET", "shared", "value")
	if v := cl.do("GET", "shared"); string(v.Value) != "value" {
		t.Fatal(v)
	}
	waitMigrationCheck(t, func() bool { return mirror.get("shared") == "value" })
	cl.do("SELECT", "1")
	cl.do("RPUSH", "queue", "message")
	if v := cl.do("BLPOP", "queue", "1"); len(v.Array) != 2 || string(v.Array[1].Value) != "message" {
		t.Fatal(v)
	}
	cl.do("SCAN", "0")
	if a.get("shared") != "value" {
		t.Fatal("primary")
	}
	a.do("SAVE")
	f, e := s.rdbAnalysis.fetchRemoteRDB(t.Context(), rdbAnalysisRemoteFetchTarget{group: 1, primary: true, serverAddr: addr})
	if e != nil {
		t.Fatal(e)
	}
	content, e := io.ReadAll(f.body)
	f.body.Close()
	if e != nil || !bytes.HasPrefix(content, []byte("VALKEY081")) || !strings.HasPrefix(f.source, "remote-https:") {
		t.Fatal(e, len(content), f.source)
	}
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: 1, GroupId: 1})
	m := &DataMigrationManager{topom: s}
	ep, e := m.resolveEndpoint("source", DataMigrationEndpointRequest{Kind: "codis", CodisScope: "current"}, false)
	if e != nil || !ep.TLS || ep.Trust == nil || ep.Trust.Key != pair.Key {
		t.Fatal("worker profile", e)
	}
	raw, _ := json.Marshal(ep.View())
	if bytes.Contains(raw, []byte(pair.Key)) {
		t.Fatal("credential paths in endpoint view")
	}
	contextCreateProxy(t, s, p.Model())
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/parameters/tls/%s", api.xauth)
	if rpc.ApiGetJson(path+"?proxy=unknown", nil) == nil {
		t.Fatal("unknown proxy")
	}
	for _, url := range []string{path, path + "?proxy=" + p.Model().Token} {
		var current, result tlsconfig.RotationResult
		if err := rpc.ApiGetJson(url, &current); err != nil || len(current.Profiles) < 2 || !current.Profiles[0].Enabled {
			t.Fatal(current, err)
		}
		q := tlsconfig.Rotation{Scope: "backend", Action: "probe", Before: current.Profiles[0].Generation}
		if err := rpc.ApiPutJson(url, q, &result); err != nil || !result.Ready || len(result.Probes) != 1 || result.Probes[0].Address != addr || result.Probes[0].Server == nil {
			t.Fatal(url, result, err)
		}
		q.Action, q.Proof, q.Checked, q.Confirm = "reload", result.Proof, result.Checked, "RELOAD"
		var applied tlsconfig.RotationResult
		if err := rpc.ApiPutJson(url, q, &applied); err != nil || !applied.Applied {
			t.Fatal(applied, err)
		}
	}
	for _, x := range []any{p.Config(), s.Config()} {
		b, _ := json.Marshal(x)
		if bytes.Contains(b, []byte(pair.Key)) || strings.Contains(x.(interface{ String() string }).String(), pair.CA) {
			t.Fatal("configuration leak")
		}
	}
}

func TestValkeyBackendTLSMigration(t *testing.T) {
	pair := testtls.New(t)
	_, src := startBackendTLS(t, pair)
	dest, dst := startBackendTLS(t, pair)
	auth := redis.RedisAuthIdentity{TLS: tlsconfig.NewPeer(pair.CA, pair.Cert, pair.Key)}
	c, err := redis.NewClientWithAuthIdentity(src, auth, 4*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, key := range []string{"one", "two"} {
		if _, e := c.Do("SET", key, "over-tls"); e != nil {
			t.Fatal(e)
		}
		slot := int(proxy.Hash([]byte(key)) % MaxSlotNum)
		if key == "one" {
			_, err = c.MigrateSlot(slot, dst)
		} else {
			_, err = c.MigrateSlotAsync(slot, dst, &redis.MigrateSlotAsyncOption{MaxBulks: 100, MaxBytes: 1 << 20, NumKeys: 10, Timeout: 3 * time.Second})
		}
		if err != nil || dest.get(key) != "over-tls" {
			t.Fatalf("slot %s: %v", key, err)
		}
	}
}

func startSentinelTLS(t *testing.T, p testtls.Pair) (*migrationRedis, string) {
	t.Helper()
	bin := os.Getenv("KIBIKV_TEST_TLS_SERVER")
	if bin == "" {
		t.Skip("set KIBIKV_TEST_TLS_SERVER to a BUILD_TLS=yes kibikv-server")
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	l.Close()
	conf := t.TempDir() + "/sentinel.conf"
	if e := os.WriteFile(conf, nil, 0600); e != nil {
		t.Fatal(e)
	}
	return startMigrationRedisWithConfig(t, bin, conf, "--sentinel", "--tls-port", port, "--tls-cert-file", p.Cert, "--tls-key-file", p.Key, "--tls-ca-cert-file", p.CA, "--tls-auth-clients", "yes", "--tls-replication", "yes"), addr
}

func TestValkeyBackendTLSSentinelAndReplication(t *testing.T) {
	p := testtls.New(t)
	primary, addr := startBackendTLS(t, p)
	host, port, _ := net.SplitHostPort(addr)
	replica, replicaAddr := startBackendTLS(t, p, "--replicaof", host, port)
	waitMigrationCheck(t, func() bool { v, e := replica.c.Info(); return e == nil && v["master_link_status"] == "up" })
	primary.do("SET", "tls-repl", "v")
	waitMigrationCheck(t, func() bool { return replica.get("tls-repl") == "v" })
	_, sentinelAddr := startSentinelTLS(t, p)
	cfg := NewDefaultConfig()
	cfg.ProductAuth, cfg.AdminAddr, cfg.ProductName = "", "127.0.0.1:0", "secure-tls"
	cfg.BackendTLSCAFile, cfg.BackendTLSCertFile, cfg.BackendTLSKeyFile = p.CA, p.Cert, p.Key
	cfg.SentinelTLSCAFile, cfg.SentinelTLSCertFile, cfg.SentinelTLSKeyFile = p.CA, p.Cert, p.Key
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, addr, replicaAddr))
	if e := s.AddSentinel(sentinelAddr); e != nil {
		t.Fatal(e)
	}
	if e := s.ResyncSentinels(); e != nil {
		t.Fatal(e)
	}
	c, e := s.ha.redisp.GetClient(sentinelAddr)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if _, e = c.Info(); e != nil {
		t.Fatal(e)
	}
	monitor := redis.NewSentinel(cfg.ProductName, "").WithTLS(cfg.SentinelTLS())
	defer monitor.Cancel()
	entries, e := monitor.MastersAndSlaves(sentinelAddr, 2*time.Second)
	if e != nil || len(entries) != 1 {
		t.Fatal(entries, e)
	}
}
