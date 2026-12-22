package topom

import (
	"reflect"

	"github.com/realli07kkk/kibikv/pkg/internal/masterprobe"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 监控和观察结果由 Topom.mu 保护。探测器自管并发名额和取消，
// 选举判断不持有 Topom 引用，只有提交阶段才允许修改协调器和拓扑。
type sentinelController struct {
	redisp  *redis.Pool
	monitor *redis.Sentinel
	masters map[int]string
	probe   *masterprobe.Prober
}

func (h *sentinelController) stop() {
	if h.monitor != nil {
		h.monitor.Cancel()
		h.monitor = nil
	}
}

type masterElection struct {
	addr     string
	epoch    int64
	observed bool
}

func (e masterElection) next(g *models.Group) (models.MasterEvidence, bool) {
	if c := g.Election; c != nil && (!e.observed || e.epoch < c.Evidence.Epoch || e.epoch == c.Evidence.Epoch && e.addr != c.Addr) {
		return g.Master, false
	}
	if !e.observed {
		return g.Master, g.Master.Source == ""
	}
	next := g.Master.Election(e.epoch)
	return next, next.Supersedes(g.Master)
}

// 先匹配原地址。别名必须由本轮两个非空且相同的 run_id 证明。
func (e masterElection) member(g *models.Group, ids map[string]string) int {
	for i, node := range g.Servers {
		if node.Addr == e.addr {
			return i
		}
	}
	if id := ids[e.addr]; id != "" {
		for i, node := range g.Servers {
			if ids[node.Addr] == id {
				return i
			}
		}
	}
	return -1
}

type electionPlan struct {
	base      *topoSnapshot
	elections map[int]masterElection
	addresses []string
	ids       map[string]string
}

// 仅在别名核对时释放写锁。恢复锁的顺序与其他拓扑写入一致。
func (s *Topom) resolveElections(p *electionPlan, source *redis.Sentinel) {
	auth := s.config.BackendAuthIdentity()
	s.mu.Unlock()
	s.topoWriteMu.Unlock()
	defer s.mu.Lock()
	defer s.topoWriteMu.Lock()
	p.ids = s.ha.probe.Resolve(source, auth, p.addresses)
}

func planElections(base *topoSnapshot, masters map[int]string, epochs map[int]int64) *electionPlan {
	p := &electionPlan{base: base, elections: make(map[int]masterElection, len(masters))}
	for gid, addr := range masters {
		epoch, ok := epochs[gid]
		e := masterElection{addr, epoch, ok}
		p.elections[gid] = e
		g := base.group[gid]
		if g == nil || len(g.Servers) == 0 {
			continue
		}
		if _, apply := e.next(g); !apply || e.member(g, nil) >= 0 {
			continue
		}
		p.addresses = append(p.addresses, addr)
		for _, node := range g.Servers {
			p.addresses = append(p.addresses, node.Addr)
		}
	}
	return p
}

func (p *electionPlan) current(gid int, now *topoSnapshot) bool {
	// 本进程写入用版本识别 A→B→A，Reload 从协调器重读的内容也需一致。
	return p.base == now || now != nil && p.base.groupVersion[gid] == now.groupVersion[gid] && reflect.DeepEqual(p.base.group[gid], now.group[gid])
}
