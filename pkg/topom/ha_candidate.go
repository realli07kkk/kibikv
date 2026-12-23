package topom

import (
	stdcontext "context"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
)

// 入口恢复时，原主可能已重新接上全部副本。必须重新取证，不能把选主失败当作原主健康。
func (s *Topom) originalReplicationRestored(g *models.Group) bool {
	p := g.Promoting
	if !p.HAUnsubmitted || p.State != models.ActionPrepared || p.Planned != nil ||
		p.Index <= 0 || p.Index >= len(g.Servers) || p.RunID == "" || strings.Trim(p.ReplID, "0") == "" {
		return false
	}
	addrs := make([]string, len(g.Servers))
	for i, n := range g.Servers {
		addrs[i] = n.Addr
	}
	stats := s.collectProbeStats(stdcontext.Background(), addrs)
	var offset int64
	for i, addr := range addrs {
		h := newServerHealth(stats[addr])
		if h.Missing || h.Timeout || h.Error != "" || h.CommandError || h.Loading ||
			h.RunID == "" || h.ReplID != p.ReplID {
			return false
		}
		if i == 0 {
			n, err := strconv.ParseInt(stats[addr].Stats["master_repl_offset"], 10, 64)
			if err != nil || n < 0 || h.Role != "master" {
				return false
			}
			offset = n
			continue
		}
		if (i == p.Index && h.RunID != p.RunID) || (h.Role != "slave" && h.Role != "replica") ||
			h.MasterAddr != addrs[0] || h.MasterLinkStatus != "up" || h.Syncing || h.Offset != offset {
			return false
		}
	}
	return true
}

// 只比较同一复制历史的偏移量。仍有副本连着旧主时禁止自动切换。
func PromotionCandidate(servers []string, health map[string]*ServerHealth, maxDown int) string {
	if len(servers) < 2 {
		return ""
	}
	master := servers[0]
	if h := health[master]; h == nil || h.Missing || h.CommandError || (!h.Timeout && h.Error == "") {
		return ""
	}
	best := ""
	for _, addr := range servers[1:] {
		h := health[addr]
		if h == nil || h.Missing || h.Timeout || h.Error != "" || h.MasterAddr != master {
			continue
		}
		if h.MasterLinkStatus == "up" {
			return ""
		}
		if (h.Role != "slave" && h.Role != "replica") || h.Loading || h.Syncing || h.MasterLinkStatus != "down" ||
			h.MasterLinkDownSinceSeconds < 0 || h.MasterLinkDownSinceSeconds > int64(maxDown) ||
			h.RunID == "" || strings.Trim(h.ReplID, "0") == "" || h.Offset < 0 {
			continue
		}
		if best != "" {
			prev := health[best]
			if h.ReplID != prev.ReplID {
				return ""
			}
			if h.Offset < prev.Offset || h.Offset == prev.Offset && h.MasterLinkDownSinceSeconds >= prev.MasterLinkDownSinceSeconds {
				continue
			}
		}
		best = addr
	}
	return best
}

type promotionGuard struct {
	master, runID, replID string
	maxDown               int
}

// 在组写入锁下复核 HA 的决策，防止排队期间旧主恢复或地址被另一实例接管。
func (s *Topom) verifyPromotion(g *models.Group, addr string, allowPromoted bool) error {
	servers := make([]string, 0, len(g.Servers))
	for _, x := range g.Servers {
		servers = append(servers, x.Addr)
	}
	h := make(map[string]*ServerHealth, len(servers))
	for a, st := range s.collectProbeStats(stdcontext.Background(), servers) {
		h[a] = newServerHealth(st)
	}
	candidate := h[addr]
	if candidate == nil || candidate.RunID != g.Promoting.RunID {
		return errors.New("HA candidate identity changed")
	}
	if allowPromoted && candidate.Role == "master" && !candidate.Loading {
		return nil
	}
	if candidate.ReplID != g.Promoting.ReplID || PromotionCandidate(servers, h, g.Promoting.MaxDown) != addr {
		return errors.New("HA promotion no longer confirmed")
	}
	return nil
}
