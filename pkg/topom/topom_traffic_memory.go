package topom

import (
	"fmt"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type MemoryCheck struct {
	proxy.MemoryCandidate
	Token   string `json:"token"`
	Confirm bool   `json:"confirm"`
}

func (s *Topom) checkMemory(u MemoryCheck) (*proxy.MemoryResult, error) {
	s.traffic.mu.Lock()
	defer s.traffic.mu.Unlock()
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	if !u.Confirm || s.traffic.salt == [32]byte{} || u.CaptureID != proxy.TrafficFingerprint(s.traffic.salt, nil) ||
		topologyDigest(snap) != s.traffic.topology || snap.proxy[u.Token] == nil || u.Slot < 0 || u.Slot >= len(snap.slots) {
		return nil, fmt.Errorf("请刷新采集批次、拓扑和候选后重新确认")
	}
	slot := snap.slots[u.Slot]
	if slot == nil || slot.Action.State != "" || slot.GroupId == 0 {
		return nil, fmt.Errorf("slot 不可用或正在迁移")
	}
	g := snap.group[slot.GroupId]
	if g == nil || g.Promoting.State != "" || g.PitrJobID != "" || g.OutOfSync || len(g.Servers) == 0 {
		return nil, fmt.Errorf("目标组正在变更或尚未同步")
	}
	c := s.newProxyClient(snap.proxy[u.Token])
	c.SetTimeout(time.Second)
	return c.CheckMemory(proxy.MemoryRequest{MemoryCandidate: u.MemoryCandidate, Group: g.Id, Primary: g.Servers[0].Addr})
}

func (s *apiServer) CheckMemory(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	var u MemoryCheck
	if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, r.Body, 4096), &u, "token", "confirm", "capture_id", "id", "db", "slot"); err != nil {
		s.writeError(w, err)
		return
	}
	v, e := s.topom.checkMemory(u)
	if e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}
