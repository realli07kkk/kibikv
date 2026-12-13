// Package balance 根据不可变的槽负载生成确定性的有限迁移建议，不执行网络或元数据写入。
package balance

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

const (
	Capacity  = "capacity"
	Composite = "composite"
	QPS       = "qps"
	Bandwidth = "bandwidth"
	Weighted  = "weighted"
	MaxGroups = 256
	MaxMoves  = 64
)

type Options struct {
	Mode    string      `json:"mode"`
	Limit   int         `json:"limit"`
	Weights map[int]int `json:"weights"`
}

func (o Options) Validate() error {
	if !slices.Contains([]string{QPS, Bandwidth, Weighted, Capacity, Composite}, o.Mode) || o.Limit < 1 || o.Limit > MaxMoves || len(o.Weights) > MaxGroups {
		return fmt.Errorf("invalid balance mode, move limit or group count")
	}
	for id, w := range o.Weights {
		if id < 1 || w < 1 || w > 1000 {
			return fmt.Errorf("invalid group or weight")
		}
	}
	return nil
}

type Load struct {
	Memory    float64 `json:"memory_bytes,omitempty"`
	Slots     int     `json:"slots"`
	QPS       float64 `json:"qps"`
	Bandwidth float64 `json:"bytes_per_second"`
}

func (a Load) plus(b Load, sign int) Load {
	return Load{Memory: max(0, a.Memory+float64(sign)*b.Memory), Slots: a.Slots + sign*b.Slots, QPS: max(0, a.QPS+float64(sign)*b.QPS), Bandwidth: max(0, a.Bandwidth+float64(sign)*b.Bandwidth)}
}
func (a Load) value(mode string) float64 {
	switch mode {
	case Capacity:
		return a.Memory
	case QPS:
		return a.QPS
	case Bandwidth:
		return a.Bandwidth
	}
	return float64(a.Slots)
}

type Slot struct {
	ID   int `json:"slot"`
	From int `json:"from"`
	Load
}
type Step struct {
	Slot
	To int `json:"to"`
}
type CapacityLimit struct{ Used, Limit float64 }
type Group struct {
	Limit    float64 `json:"capacity_bytes,omitempty"`
	Incoming float64 `json:"incoming_bytes,omitempty"`
	targets  [3]float64
	ID       int     `json:"id"`
	Weight   int     `json:"weight"`
	Target   float64 `json:"target"`
	Before   Load    `json:"before"`
	After    Load    `json:"after"`
}
type Result struct {
	Options
	Groups       []Group `json:"groups"`
	Moves        []Step  `json:"moves"`
	HasCapacity  bool    `json:"has_capacity"`
	Transfer     float64 `json:"transfer_bytes,omitempty"`
	metrics      []measure
	BeforePeak   float64 `json:"before_peak"`
	AfterPeak    float64 `json:"after_peak"`
	BeforeScore  float64 `json:"before_score"`
	AfterScore   float64 `json:"after_score"`
	DominantSlot *int    `json:"dominant_slot,omitempty"`
}

type measure struct {
	mode          string
	total, weight float64
}

func (p *Result) score(g *Group, v Load) (score, peak float64) {
	for i, m := range p.metrics {
		val := v.value(m.mode)
		delta := val - g.targets[i]
		score += delta * delta / g.targets[i] / m.total
		peak = max(peak, val/g.targets[i])
	}
	return score / float64(len(p.metrics)), peak
}

func Plan(o Options, ids []int, slots []Slot) (*Result, error) {
	return PlanWithCapacity(o, ids, slots, nil)
}

func PlanWithCapacity(o Options, ids []int, slots []Slot, limits map[int]CapacityLimit) (*Result, error) {
	if e := o.Validate(); e != nil {
		return nil, e
	}
	if len(ids) < 2 || len(ids) > MaxGroups || len(slots) > 1024 {
		return nil, fmt.Errorf("expected 2-256 groups and at most 1024 slots")
	}
	if (o.Mode == Capacity || o.Mode == Composite) && limits == nil {
		return nil, fmt.Errorf("missing per-slot memory evidence")
	}
	ids = slices.Sorted(slices.Values(ids))
	slots = slices.SortedFunc(slices.Values(slots), func(a, b Slot) int { return cmp.Compare(a.ID, b.ID) })
	index := make(map[int]int, len(ids))
	p := &Result{Options: o, Moves: []Step{}, HasCapacity: limits != nil}
	modes := []string{o.Mode}
	if o.Mode == Composite {
		modes = []string{Capacity, QPS, Bandwidth}
	}
	for _, m := range modes {
		p.metrics = append(p.metrics, measure{mode: m})
	}
	for i, id := range ids {
		if id < 1 || i > 0 && ids[i-1] == id {
			return nil, fmt.Errorf("duplicate or invalid group")
		}
		index[id] = i
		g := Group{ID: id, Weight: max(1, o.Weights[id])}
		if limits != nil {
			x, ok := limits[id]
			if !ok || !(x.Used >= 0 && x.Used <= 1e20 && x.Limit > 0 && x.Limit <= 1e20) {
				return nil, fmt.Errorf("invalid capacity")
			}
			g.Limit = x.Limit
		}
		p.Groups = append(p.Groups, g)
	}
	for id := range o.Weights {
		if _, ok := index[id]; !ok {
			return nil, fmt.Errorf("unknown weight group")
		}
	}
	for i := range slots {
		s := &slots[i]
		s.Slots = 1
		idx, ok := index[s.From]
		if !ok || s.ID < 0 || s.ID >= 1024 || i > 0 && slots[i-1].ID == s.ID || !(s.QPS >= 0 && s.QPS <= 1e20 && s.Bandwidth >= 0 && s.Bandwidth <= 1e20 && s.Memory >= 0 && s.Memory <= 1e20) {
			return nil, fmt.Errorf("invalid slot load or owner")
		}
		g := &p.Groups[idx]
		g.Before = g.Before.plus(s.Load, 1)
	}
	for i := range p.Groups {
		g := &p.Groups[i]
		if limits != nil {
			used := limits[g.ID].Used
			if g.Before.Memory > used+max(1, used*1e-9) {
				return nil, fmt.Errorf("slot estimates exceed used memory")
			}
			g.Before.Memory = used
		}
		g.After = g.Before
		for j := range p.metrics {
			m := &p.metrics[j]
			w := float64(g.Weight)
			if m.mode == Capacity {
				w *= g.Limit
			}
			g.targets[j] = w
			m.weight += w
			m.total += g.Before.value(m.mode)
		}
	}
	for _, m := range p.metrics {
		if m.total <= 0 {
			return nil, fmt.Errorf("no load for selected mode")
		}
	}
	var maxTarget [3]float64
	for i := range p.Groups {
		g := &p.Groups[i]
		for j, m := range p.metrics {
			g.targets[j] = m.total * g.targets[j] / m.weight
			maxTarget[j] = max(maxTarget[j], g.targets[j])
		}
		g.Target = g.targets[0]
		score, peak := p.score(g, g.Before)
		p.BeforeScore += score
		p.BeforePeak = max(p.BeforePeak, peak)
	}
	largest := 1.0
	for _, s := range slots {
		for j, m := range p.metrics {
			if n := s.value(m.mode) / maxTarget[j]; n > largest {
				hot := s.ID
				p.DominantSlot = &hot
				largest = n
			}
		}
	}
	var moved [1024]bool
	// 每轮选择最能降低加权平方偏差的单槽移动。槽号和目标组升序遍历，同分保留第一项。
	prev := make([]float64, len(ids))
	for len(p.Moves) < o.Limit {
		var currentPeak, maxScore float64
		for i := range p.Groups {
			g := &p.Groups[i]
			score, peak := p.score(g, g.After)
			prev[i] = score
			currentPeak = max(currentPeak, peak)
			maxScore = max(maxScore, score)
		}
		best := 1e-12
		var step Step
		for _, s := range slots {
			if moved[s.ID] || o.Mode != Composite && s.value(o.Mode) <= 0 || p.HasCapacity && s.Memory <= 0 {
				continue
			}
			k := index[s.From]
			from := &p.Groups[k]
			if from.After.Slots <= 1 {
				continue
			}
			debit, _ := p.score(from, from.After.plus(s.Load, -1))
			improvement := prev[k] - debit
			if o.Mode == Composite {
				improvement -= 0.05 * s.Memory / p.metrics[0].total
			}
			// 源组偏差可能增大，但目标组的收益足以抵消。仅在目标组偏差
			// 降到零也无法胜出时跳过，峰值约束同样按本轮整个集群计算。
			if improvement+maxScore <= best {
				continue
			}
			for j := range p.Groups {
				to := &p.Groups[j]
				if to.ID == s.From {
					continue
				}
				// 不预支出向迁移将释放的内存。按入向数据 1.2 倍预留，峰值限制为容量上限的 85%。
				if p.HasCapacity && to.Before.Memory+1.2*(to.Incoming+s.Memory) > 0.85*to.Limit {
					continue
				}
				credit, peak := p.score(to, to.After.plus(s.Load, 1))
				if peak > currentPeak+1e-12 {
					continue
				}
				gain := improvement + prev[j] - credit
				if gain > best {
					best = gain
					step = Step{Slot: s, To: to.ID}
				}
			}
		}
		if step.To == 0 {
			break
		}
		moved[step.ID] = true
		p.Moves = append(p.Moves, step)
		p.Transfer += step.Memory
		from, to := &p.Groups[index[step.From]], &p.Groups[index[step.To]]
		from.After = from.After.plus(step.Load, -1)
		to.After = to.After.plus(step.Load, 1)
		to.Incoming += step.Memory
	}
	for i := range p.Groups {
		g := &p.Groups[i]
		score, peak := p.score(g, g.After)
		p.AfterScore += score
		p.AfterPeak = max(p.AfterPeak, peak)
	}
	if math.IsNaN(p.AfterScore) || p.AfterScore > p.BeforeScore+1e-9 || p.AfterPeak > p.BeforePeak+1e-9 {
		return nil, fmt.Errorf("plan did not improve load")
	}
	return p, nil
}
