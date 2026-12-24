package cluster

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
)

// Spec represents the cluster.json written by scripts/validation/env/setup_cluster.py.
type Spec struct {
	Status      string           `json:"status"`
	Error       string           `json:"error,omitempty"`
	Product     string           `json:"product"`
	XAuth       string           `json:"xauth"`
	BinDir      string           `json:"bin_dir"`
	Repo        string           `json:"repo,omitempty"`
	Coordinator *CoordinatorSpec `json:"coordinator,omitempty"`
	Core        *CoreSpec        `json:"core,omitempty"`
	Slots       []slotRow        `json:"slots,omitempty"`
	Groups      []GroupSpec      `json:"groups"`
	Proxies     []ProxySpec      `json:"proxies"`
	Features    struct {
		ProxyOnline bool `json:"proxy_online"`
	} `json:"features"`

	// Raw preserves unknown fields so saving updated proxy PIDs keeps cluster.json intact.
	Raw map[string]any `json:"-"`
}

type CoordinatorSpec struct {
	ConfigFile     string   `json:"config_file,omitempty"`
	Endpoints      []string `json:"endpoints,omitempty"`
	ConnectionArgs []string `json:"connection_args,omitempty"`
}

type CoreSpec struct {
	Addr string `json:"addr"`
	Host string `json:"host"`
	Port int    `json:"port"`
	Conf string `json:"conf"`
	Log  string `json:"log"`
	PID  int    `json:"pid"`
}

func (d *CoreSpec) ConnectAddr() string {
	if d.Addr == "" && d.Port > 0 {
		return ConnectAddr(net.JoinHostPort(d.Host, strconv.Itoa(d.Port)))
	}
	return ConnectAddr(d.Addr)
}

// 与 vlib.proxy_start_command 保持一致。连接文件可能只含认证或 TLS 配置，
// 此时必须保留显式 --etcd，且不能再传互斥的 --core。
func (s *Spec) proxyOnlineArgs() ([]string, error) {
	var args []string
	if c := s.Coordinator; c != nil {
		if c.ConfigFile != "" {
			args = []string{"--etcd-config", c.ConfigFile}
		}
		// 只接受建群脚本记录的两种形式，不透传清单里的任意启动参数。
		if len(c.ConnectionArgs) != 0 && !slices.Equal(c.ConnectionArgs, args) {
			endpoints := strings.Join(c.Endpoints, ",")
			args = append(args, "--etcd="+endpoints)
			if endpoints == "" || !slices.Equal(c.ConnectionArgs, args) {
				return nil, fmt.Errorf("coordinator.connection_args inconsistent with config_file or endpoints")
			}
			return args, nil
		}
	}
	if s.Core == nil {
		return nil, fmt.Errorf("proxy restart requires a core")
	}
	addr := s.Core.ConnectAddr()
	if err := checkAddr(addr); err != nil {
		return nil, err
	}
	return append([]string{"--core=" + addr}, args...), nil
}

type GroupSpec struct {
	GID     int          `json:"gid"`
	ID      int          `json:"id"`
	Servers []ServerSpec `json:"servers"`
}

func (g GroupSpec) GroupID(fallback int) int {
	if g.GID > 0 {
		return g.GID
	}
	if g.ID > 0 {
		return g.ID
	}
	return fallback
}

type ServerSpec struct {
	Addr string `json:"addr"`
	Host string `json:"host"`
	Port int    `json:"port"`
	Role string `json:"role"`
	Conf string `json:"conf"`
	Log  string `json:"log"`
	PID  int    `json:"pid"`
	AOF  bool   `json:"aof"`
}

func (s ServerSpec) ConnectAddr() string {
	if s.Host != "" && s.Port > 0 {
		return ConnectAddr(net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
	}
	return ConnectAddr(s.Addr)
}

type ProxySpec struct {
	Index     int    `json:"index"`
	Addr      string `json:"addr"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	AdminAddr string `json:"admin_addr"`
	AdminPort int    `json:"admin_port"`
	Conf      string `json:"conf"`
	Log       string `json:"log"`
	PID       int    `json:"pid"`
	Command   string `json:"command"`
}

func (p ProxySpec) ConnectAddr() string {
	if p.Host != "" && p.Port > 0 {
		return ConnectAddr(net.JoinHostPort(p.Host, strconv.Itoa(p.Port)))
	}
	return ConnectAddr(p.Addr)
}

func (p ProxySpec) ConnectAdminAddr() string {
	if p.AdminAddr != "" {
		return ConnectAddr(p.AdminAddr)
	}
	if p.AdminPort > 0 {
		host := p.Host
		if host == "" {
			host = "127.0.0.1"
		}
		return ConnectAddr(net.JoinHostPort(host, strconv.Itoa(p.AdminPort)))
	}
	return ""
}

// Local 仅将明确指向本机回环的业务和管理地址视为可操作的本机进程。
func (p ProxySpec) Local() bool {
	for _, addr := range []string{p.ConnectAddr(), p.ConnectAdminAddr()} {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return false
		}
	}
	return true
}

// XAuthFor computes the core xauth token matching vlib.xauth_for(product).
func XAuthFor(product string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("Codis-XAuth-[%s]", product)))
	return hex.EncodeToString(sum[:])[:32]
}

// ConnectAddr normalizes wildcard bind addresses (0.0.0.0 / ::) to 127.0.0.1.
func ConnectAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// Load reads and parses a cluster.json file.
func Load(path string) (*Spec, error) {
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cluster file %s: %w", path, err)
	}
	var spec Spec
	// 读旧清单时沿用其中的进程信息，更新 PID 时仍按 Raw 原格式写回。
	input := struct {
		*Spec
		Dashboard *CoreSpec `json:"dashboard"`
	}{Spec: &spec}
	if err := json.Unmarshal(rawBytes, &input); err != nil {
		return nil, fmt.Errorf("parse cluster file %s: %w", path, err)
	}
	if input.Dashboard != nil {
		if spec.Core != nil && *spec.Core != *input.Dashboard {
			return nil, fmt.Errorf("conflicting core and dashboard in cluster file")
		}
		spec.Core = input.Dashboard
	}
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(rawBytes))
	dec.UseNumber() // etcd cluster_id 等 64 位整数在更新 PID 时不能变成浮点数。
	if err := dec.Decode(&raw); err == nil {
		spec.Raw = raw
	}
	if spec.XAuth == "" && spec.Product != "" {
		spec.XAuth = XAuthFor(spec.Product)
	}
	if spec.BinDir == "" && spec.Repo != "" {
		spec.BinDir = filepath.Join(spec.Repo, "bin")
	}
	return &spec, nil
}

// MasterShard describes one group's master server.
type MasterShard struct {
	GroupID int
	Label   string
	Addr    string
	PID     int
}

// GroupMasters returns the master server for every group in cluster.json.
func (s *Spec) GroupMasters() []MasterShard {
	if s == nil {
		return nil
	}
	out := make([]MasterShard, 0, len(s.Groups))
	for i, g := range s.Groups {
		if len(g.Servers) == 0 {
			continue
		}
		master := g.Servers[0]
		for _, srv := range g.Servers {
			if strings.EqualFold(srv.Role, "master") {
				master = srv
				break
			}
		}
		gid := g.GroupID(i + 1)
		out = append(out, MasterShard{
			GroupID: gid,
			Label:   fmt.Sprintf("group-%d", gid),
			Addr:    master.ConnectAddr(),
			PID:     master.PID,
		})
	}
	return out
}

// ShardInfos converts GroupMasters to keyspace.ShardInfo entries.
func (s *Spec) ShardInfos() []keyspace.ShardInfo {
	masters := s.GroupMasters()
	out := make([]keyspace.ShardInfo, len(masters))
	for i, m := range masters {
		out[i] = keyspace.ShardInfo{
			ID:     m.GroupID,
			Label:  m.Label,
			Target: m.Addr,
		}
	}
	return out
}

// SaveProxyPID persists an updated proxy PID into cluster.json when possible.
func (s *Spec) SaveProxyPID(clusterPath string, index, newPID int) error {
	if s == nil || index < 0 || index >= len(s.Proxies) {
		return nil
	}
	s.Proxies[index].PID = newPID
	if clusterPath == "" || s.Raw == nil {
		return nil
	}
	proxiesAny, ok := s.Raw["proxies"].([]any)
	if !ok || index >= len(proxiesAny) {
		return nil
	}
	if pMap, ok := proxiesAny[index].(map[string]any); ok {
		pMap["pid"] = newPID
	}
	data, err := json.MarshalIndent(s.Raw, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(clusterPath, data, 0o644)
}
