package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type leaseSettings struct {
	OnlineSlotMoves bool `json:"online_slot_moves,omitempty"`
	models.FailoverPolicy
	SharedTasks bool   `json:"shared_tasks,omitempty"`
	TaskChannel string `json:"task_channel,omitempty"`
	Writes      bool   `json:"metadata_writes,omitempty"`
	TTL         int64  `json:"lease_ttl_seconds,omitempty"`
	Deadline    int64  `json:"renew_deadline_seconds,omitempty"`
	Retry       int64  `json:"retry_period_seconds,omitempty"`
	Drain       int64  `json:"drain_timeout_seconds,omitempty"`
}

func (h *leaseSettings) UnmarshalJSON(data []byte) error {
	if err := manifestFields(data); err != nil {
		return err
	}
	type settings leaseSettings
	return httpx.DecodeStrictJSON(data, (*settings)(h))
}

func (h *leaseSettings) checkFeatures() error {
	defaults := models.LeaseDefaults()
	if h.TTL == 0 {
		h.TTL = defaults["lease_ttl_seconds"]
	}
	if h.Deadline == 0 {
		h.Deadline = defaults["renew_deadline_seconds"]
	}
	if h.Retry == 0 {
		h.Retry = defaults["retry_period_seconds"]
	}
	if h.Drain == 0 {
		h.Drain = defaults["drain_timeout_seconds"]
	}
	timing := models.ControlPlan{TTL: h.TTL, Deadline: h.Deadline, Retry: h.Retry, DrainTimeout: h.Drain}
	if err := timing.ValidateLeaseTimings(); err != nil {
		return err
	}
	if err := models.ValidateFeatureIntent(h.OnlineSlotMoves, h.Writes, h.SharedTasks, h.TaskChannel, h.FailoverPolicy); err != nil {
		return err
	}
	_, err := h.Timings()
	return err
}

type capacity struct {
	Clusters   int `json:"max_active_clusters"`
	Servers    int `json:"max_servers"`
	Proxies    int `json:"max_proxies"`
	Recoveries int `json:"max_concurrent_recoveries"`
}

func (m nodeManifest) plan(spec clusterSpec, c *topom.Config, id uint64) (models.ControlPlan, consoleauth.Key, string, error) {
	var p models.ControlPlan
	root, err := consoleauth.LoadKey(c.ConsoleGatewayKeyFile)
	if err != nil {
		return p, root, "", err
	}
	key := root.ForCluster(spec.ID, spec.Generation)
	h := *spec.HA
	if err := h.checkFeatures(); err != nil {
		return p, root, "", err
	}
	resources := slices.Clone(spec.Resources)
	slices.SortFunc(resources, func(a, b models.Resource) int { return compareName(a.Address, b.Address) })
	seen := map[string]bool{}
	for _, r := range resources {
		addrs, err := r.Addresses()
		if err != nil {
			return p, root, "", err
		}
		for _, s := range append(addrs, r.Kind+"/"+r.ID) {
			if seen[s] {
				return p, root, "", fmt.Errorf("duplicate inventory item")
			}
			seen[s] = true
		}
	}
	// 主机路径和证书文件名允许不同。只把控制策略与服务凭据的带密钥证明放进目录。
	type placement struct {
		Identity models.ClusterIdentity
		Demand   capacity
	}
	candidates := map[string]placement{}
	for _, item := range m.Clusters {
		if item.Mode == models.ManagedLease {
			candidates[item.ID] = placement{item.ClusterIdentity, demand(item)}
		}
	}
	data, err := json.Marshal([]any{spec.ClusterIdentity, resources, candidates, c.MigrationMethod, c.ValkeyStrictAdmissionEnabled, c.ValkeyAdmissionDatabases,
		c.BackendTLS().Enabled(), spec.ProxyCA != "", m.TLSCert != "", m.TLSCA != "", m.Capacity})
	if err != nil {
		return p, root, "", err
	}
	p = models.ControlPlan{Failover: h.FailoverPolicy, ClusterIdentity: spec.ClusterIdentity, Protocol: models.LeaseProtocol, EtcdID: id, Nodes: m.Nodes,
		Fingerprint:    key.Attest("control-plan-v1", string(data), c.ProductAuth, c.BackendAuthUsername, c.BackendAuthPassword),
		MetadataWrites: h.Writes, TTL: h.TTL, Deadline: h.Deadline, Retry: h.Retry, DrainTimeout: h.Drain}
	if h.OnlineSlotMoves {
		p.OnlineSlotMoves = true
		p.Fingerprint = key.Attest("online-slot-moves-v1", p.Fingerprint)
	}
	if spec.dynamic {
		p.Fingerprint = key.Attest("catalog-plan-v1", p.Fingerprint)
	}
	if h.SharedTasks {
		if !c.TasksEnabled {
			return p, root, "", fmt.Errorf("shared_tasks requires tasks_enabled")
		}
		p.Work = models.WorkPolicy{Enabled: true, Parallel: c.TasksParallel, Archive: c.BackupEnabled, Interval: int64(c.BackupInterval.Duration().Seconds()), Notifications: h.TaskChannel != ""}
		if !c.BackupEnabled {
			p.Work.Interval = 0
		}
		policy, _ := json.Marshal(p.Work)
		p.Fingerprint = key.Attest("shared-work-v1", p.Fingerprint, string(policy))
		if h.TaskChannel != "" {
			matched := false
			for _, ch := range c.AlertChannels {
				if ch.Name == h.TaskChannel && ch.Type == "webhook" && c.AlertsEnabled {
					p.Fingerprint = key.Attest("task-channel-v1", p.Fingerprint, ch.Name, ch.URL)
					matched = true
				}
			}
			if !matched {
				return p, root, "", fmt.Errorf("expected an enabled webhook for task_channel")
			}
		}
		if p.Work.Archive {
			p.Fingerprint = key.Attest("archive-policy-v1", p.Fingerprint, fmt.Sprint(c.BackupMaxFileBytes.Int64()), fmt.Sprint(c.BackupMaxBytes.Int64()), fmt.Sprint(c.BackupRetentionDays))
		}
	} else if h.TaskChannel != "" || c.BackupEnabled {
		return p, root, "", fmt.Errorf("shared_tasks required")
	}
	if p.Failover.EffectiveMode() == models.FailoverAuto {
		if m.platform == nil {
			return p, root, "", fmt.Errorf("auto requires an independently admitted external fencing platform")
		}
		if err := m.platform.Admit(p, spec.Resources); err != nil {
			return p, root, "", err
		}
	}
	return p, root, fmt.Sprintf("%x", sha256.Sum256(key[:])), p.ValidatePlan()
}

type admissionBudget struct {
	mu          sync.Mutex
	limit, used capacity
	preferred   map[string]string
	revision    uint64
}

func demand(s clusterSpec) capacity {
	if s.charge != nil {
		return *s.charge
	}
	n := capacity{Clusters: 1}
	for _, r := range s.Resources {
		if r.Kind == "server" {
			n.Servers++
		} else if r.Kind == "proxy" {
			n.Proxies++
		}
	}
	return n
}
func (c capacity) fits(v, limit capacity) bool {
	return c.Clusters+v.Clusters <= limit.Clusters && c.Servers+v.Servers <= limit.Servers && c.Proxies+v.Proxies <= limit.Proxies
}
func (c *capacity) add(v capacity, sign int) {
	c.Clusters += sign * v.Clusters
	c.Servers += sign * v.Servers
	c.Proxies += sign * v.Proxies
}
func compareName(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// 同一份节点清单按稳定顺序模拟单节点失效。推荐位置只影响退避，不能抢占在任者。
func newBudget(m nodeManifest, addr string) (*admissionBudget, error) {
	b := &admissionBudget{limit: m.Capacity, preferred: map[string]string{}}
	var specs []clusterSpec
	for _, s := range m.Clusters {
		if s.Mode == models.ManagedLease {
			specs = append(specs, s)
		}
	}
	if len(specs) == 0 && m.ClusterDirectory == "" {
		return b, nil
	}
	if len(m.Nodes) < 2 || m.Nodes[m.NodeID] != addr || b.limit.Clusters < 1 || b.limit.Servers < 1 || b.limit.Proxies < 1 || b.limit.Recoveries < 1 {
		return nil, fmt.Errorf("explicit candidate identity, endpoints and capacity required")
	}
	nodes := slices.Sorted(maps.Keys(m.Nodes))
	for _, lost := range append([]string{""}, nodes...) {
		available := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool { return node == lost })
		loads := make(map[string]capacity, len(available))
		for _, node := range available {
			loads[node] = capacity{}
		}
		needs := make([]placementNeed, 0, len(specs))
		for _, spec := range specs {
			needs = append(needs, placementNeed{ID: spec.ID, Charge: demand(spec), Nodes: available})
		}
		plan := planPlacement(context.Background(), b.limit, loads, needs, admissionSteps)
		switch plan.Reason {
		case placementFull:
			return nil, fmt.Errorf("insufficient N-1 control capacity with %q unavailable", lost)
		case placementOK:
			if lost == "" {
				b.preferred = plan.Targets
			}
		default:
			return nil, fmt.Errorf("N-1 control capacity unconfirmed with %q unavailable: %s (%d steps)", lost, plan.Reason, plan.Steps)
		}
	}
	return b, nil
}
func (b *admissionBudget) prefers(id, node string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.preferred[id] == node
}

// 节点内目录或预留发生变化时，旧计划必须重新核对。远端观察只决定优先顺序。
func (b *admissionBudget) generation() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.revision
}
func (b *admissionBudget) reserve(v capacity) bool {
	return b.reserveAt(v, b.generation())
}
func (b *admissionBudget) reserveAt(v capacity, version uint64) bool {
	return b.reserveReason(v, version) == placementOK
}

func (b *admissionBudget) reserveReason(v capacity, version uint64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revision != version {
		return placementStale
	}
	if b.used.Recoveries >= b.limit.Recoveries {
		return placementBusy
	}
	if !b.used.fits(v, b.limit) {
		return placementFull
	}
	b.used.add(v, 1)
	b.used.Recoveries++
	b.revision++
	return placementOK
}
func (b *admissionBudget) recovered() {
	b.mu.Lock()
	b.used.Recoveries--
	b.revision++
	b.mu.Unlock()
}
func (b *admissionBudget) release(v capacity) {
	b.mu.Lock()
	b.used.add(v, -1)
	b.revision++
	b.mu.Unlock()
}
