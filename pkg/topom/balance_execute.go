package topom

import (
	"crypto/rand"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

// 预览凭据由当前 Dashboard 持有。请求只提交一次性标识，不能传入自选的 slot 映射。
type balanceTicket struct {
	user    string
	preview *balancePreview
}

func (s *Topom) issueBalanceTicket(v *balancePreview, user string) {
	if s.balanceTickets == nil {
		s.balanceTickets = map[string]*balanceTicket{}
	}
	var oldest string
	for id, t := range s.balanceTickets {
		if t.preview.Expires <= v.At {
			delete(s.balanceTickets, id)
			continue
		}
		if oldest == "" || t.preview.At < s.balanceTickets[oldest].preview.At {
			oldest = id
		}
	}
	if len(s.balanceTickets) >= 32 {
		delete(s.balanceTickets, oldest)
	}
	v.Ticket = rand.Text()
	v.Expires = v.At + 90
	s.balanceTickets[v.Ticket] = &balanceTicket{user, v}
}

func sameBalanceProposal(a, b *balancePreview) bool {
	if a == nil || b == nil || a.Plan == nil || b.Plan == nil || !a.Plan.HasCapacity || !b.Plan.HasCapacity || a.Topology != b.Topology || a.Capture != b.Capture ||
		len(a.Plan.Moves) == 0 || len(a.Plan.Moves) != len(b.Plan.Moves) || len(a.Evidence) != len(b.Evidence) {
		return false
	}
	for i, x := range a.Evidence {
		y := b.Evidence[i]
		if x.ID != y.ID || x.Job != y.Job || x.generation != y.generation || x.Limit != y.Limit || math.Abs(x.Used-y.Used) > x.Used*0.05 {
			return false
		}
	}
	for i, x := range a.Plan.Moves {
		y := b.Plan.Moves[i]
		if x.ID != y.ID || x.From != y.From || x.To != y.To || math.Abs(x.Memory-y.Memory) > x.Memory*0.05 {
			return false
		}
	}
	return true
}

func (s *Topom) executeBalance(id, user string) (*balancePreview, error) {
	if !s.balanceMu.TryLock() {
		return nil, fmt.Errorf("balance calculation in progress")
	}
	defer s.balanceMu.Unlock()
	item := s.balanceTickets[id]
	if item == nil || item.user != user || time.Now().Unix() >= item.preview.Expires {
		return nil, fmt.Errorf("invalid or expired balance preview")
	}
	delete(s.balanceTickets, id)
	next, e := s.recomputeBalance(item.preview.Plan.Options)
	if e != nil {
		return nil, e
	}
	if !sameBalanceProposal(item.preview, next) {
		return nil, fmt.Errorf("balance evidence or plan changed: preview again")
	}
	if e = s.queueBalance(next, item.preview.Expires); e != nil {
		return nil, e
	}
	s.recordRebalance(len(next.Plan.Moves))
	s.recordEvent("smart_balance", clusterResource, fmt.Sprintf("%s slots=%d", next.Plan.Mode, len(next.Plan.Moves)))
	return next, nil
}

// 仅把已核对的动作放入原有 slot 迁移队列。网络采样不在拓扑锁内进行。
func (s *Topom) queueBalance(v *balancePreview, expires int64) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, e := s.newContext()
	if e != nil {
		return e
	}
	snap := s.topo.Load()
	now := time.Now().Unix()
	if now >= expires || now-v.At > 5 || now < v.At-1 || snap == nil || topologyDigest(snap) != v.Topology || len(s.pendingSlots) > 0 {
		return fmt.Errorf("balance plan expired or topology changed")
	}
	if e := ctx.checkProxyRouting(); e != nil {
		return e
	}
	st := s.readStatsView()
	for _, x := range v.Evidence {
		g := ctx.group[x.ID]
		if g == nil || x.ID <= 0 || s.checkGroupAvailable(x.ID) != nil {
			return fmt.Errorf("group busy")
		}
		row := groupCapacity(g, st, now, int64(max(3*s.statsRefreshPeriod(), 10*time.Second).Seconds()))
		if row.Status != "ready" || row.generation != x.generation || *row.Limit != x.Limit || *row.Used != x.Used {
			return fmt.Errorf("capacity changed: preview again")
		}
	}
	pending := make([]*models.SlotMapping, 0, len(v.Plan.Moves))
	idx := ctx.maxSlotActionIndex() + 1
	for _, move := range v.Plan.Moves {
		m, e := ctx.getSlotMapping(move.ID)
		if e != nil || m.Action.State != models.ActionNothing || m.Action.Blocked != "" || m.GroupId != move.From || move.To == move.From || ctx.group[move.To] == nil {
			return fmt.Errorf("slot changed: preview again")
		}
		cp := *m
		cp.Action.Index = idx
		idx++
		cp.Action.State = models.ActionPending
		cp.Action.TargetId = move.To
		pending = append(pending, &cp)
	}
	if e := s.storeUpdateSlotMappings(pending); e != nil {
		s.slotBatchUncertain = true
		return fmt.Errorf("balance write unconfirmed: check slot actions before replanning: %w", e)
	}
	s.trackBalance(v, snap)
	return nil
}

func (a *apiServer) BalanceExecute(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	var body struct {
		Ticket string `json:"ticket"`
	}
	data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if e != nil || httpx.DecodeStrictJSON(data, &body) != nil || body.Ticket == "" {
		a.writeError(w, fmt.Errorf("balance preview required"))
		return
	}
	v, e := a.topom.executeBalance(body.Ticket, audit.Actor(r))
	if e != nil {
		a.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.writeJSON(w, v)
}
