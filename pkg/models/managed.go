package models

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	LegacySingle      = "LegacySingle"
	ManagedPersistent = "ManagedPersistent"
	ManagedLease      = "ManagedLease"
)

type ClusterIdentity struct {
	ID         string `json:"cluster_id"`
	Name       string `json:"name"`
	Generation uint64 `json:"generation"`
}

func (id ClusterIdentity) Validate() error {
	u, err := uuid.Parse(id.ID)
	if err != nil || u == uuid.Nil || u.String() != id.ID || id.Generation == 0 || ValidateProduct(id.Name) != nil {
		return fmt.Errorf("invalid cluster_id, name or generation")
	}
	return nil
}

// 受控安装清单提供持久身份，现场核对 Server run_id 或 Proxy token、启动时间。
// 清单中的第一个地址为实际管理地址，别名只用于全局排他。
type Resource struct {
	ID      string   `json:"resource_id"`
	Kind    string   `json:"kind"`
	Address string   `json:"address"`
	Aliases []string `json:"aliases,omitempty"`
	BootID  string   `json:"boot_id"`
	Token   string   `json:"token,omitempty"`
}

func canonicalAddress(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.ParseUint(port, 10, 16)
	if err != nil || e != nil || n == 0 || host == "" || strings.ContainsAny(host, " /\\@?#%\r\n\t") {
		return "", fmt.Errorf("invalid resource address %q", addr)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if ValidateProduct(host) != nil {
			return "", fmt.Errorf("invalid resource host")
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(int(n))), nil
}

func (r Resource) Addresses() ([]string, error) {
	if ValidateProduct(r.ID) != nil || r.BootID == "" || len(r.Aliases) > 16 ||
		(r.Kind != "server" && r.Kind != "proxy") || (r.Kind == "proxy" && (ValidateProduct(r.Token) != nil || len(r.Aliases) == 0)) || (r.Kind == "server" && r.Token != "") {
		return nil, fmt.Errorf("invalid resource %q", r.ID)
	}
	var out []string
	for _, addr := range append([]string{r.Address}, r.Aliases...) {
		a, e := canonicalAddress(addr)
		if e != nil {
			return nil, e
		}
		out = append(out, a)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (r Resource) MatchesProxy(p *Proxy, name string) bool {
	return p != nil && r.Kind == "proxy" && p.ProductName == name && p.Token == r.Token && p.StartTime == r.BootID && p.AdminAddr == r.Address && slices.Contains(r.Aliases, p.ProxyAddr)
}
