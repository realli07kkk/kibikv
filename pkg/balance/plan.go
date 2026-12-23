// Package balance 根据不可变的 slot 负载生成确定性的有限迁移建议，不执行网络或元数据写入。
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

// 每一条输入只代表一个 slot。只改值副本，调用方已经按 slot 号排列时可直接读原数组。
func (s Slot) unit() Slot {
	s.Slots = 1
	return s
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

func metricScore(val, target, total float64) (score, peak float64) {
	delta := val - target
	return delta * delta / target / total, val / target
}

func (p *Result) score(g *Group, v Load) (score, peak float64) {
	for i, m := range p.metrics {
		s, r := metricScore(v.value(m.mode), g.targets[i], m.total)
		score += s
		peak = max(peak, r)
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
	if !slices.IsSorted(ids) {
		ids = slices.Clone(ids)
		slices.Sort(ids)
	}
	byID := func(a, b Slot) int { return cmp.Compare(a.ID, b.ID) }
	if !slices.IsSortedFunc(slots, byID) {
		slots = slices.Clone(slots)
		slices.SortFunc(slots, byID)
	}
	index := make(map[int]int, len(ids))
	p := &Result{Options: o, Groups: make([]Group, len(ids)), Moves: make([]Step, 0, o.Limit), HasCapacity: limits != nil}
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
		p.Groups[i] = g
	}
	for id := range o.Weights {
		if _, ok := index[id]; !ok {
			return nil, fmt.Errorf("unknown weight group")
		}
	}
	sources := make([]int, len(slots))
	for i := range slots {
		s := slots[i].unit()
		idx, ok := index[s.From]
		if !ok || s.ID < 0 || s.ID >= 1024 || i > 0 && slots[i-1].ID == s.ID || !(s.QPS >= 0 && s.QPS <= 1e20 && s.Bandwidth >= 0 && s.Bandwidth <= 1e20 && s.Memory >= 0 && s.Memory <= 1e20) {
			return nil, fmt.Errorf("invalid slot load or owner")
		}
		g := &p.Groups[idx]
		sources[i] = idx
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
	for i := range slots {
		s := slots[i].unit()
		for j, m := range p.metrics {
			if n := s.value(m.mode) / maxTarget[j]; n > largest {
				hot := s.ID
				p.DominantSlot = &hot
				largest = n
			}
		}
	}
	// 同一源组、同一计分负载的 slot 可共享候选项。保留完整原始 slot 用于结果和转移量。
	candidates, next := p.moveCandidates(slots, sources)
	prev := make([]float64, len(ids))
	values := make([]float64, len(ids))
	pairs := p.newPairSearch(candidates, slots)
	for len(p.Moves) < o.Limit {
		var currentPeak, maxScore float64
		for i := range p.Groups {
			g := &p.Groups[i]
			score, peak := p.score(g, g.After)
			prev[i] = score
			values[i] = g.After.value(o.Mode)
			currentPeak = max(currentPeak, peak)
			maxScore = max(maxScore, score)
		}
		var chosen int
		var step Step
		if pairs != nil {
			chosen, step = pairs.choose(p, slots, candidates, values, prev, currentPeak)
		} else {
			chosen, step = p.chooseMove(slots, candidates, values, prev, currentPeak, maxScore)
		}
		if step.To == 0 {
			break
		}
		candidates[chosen].head = next[candidates[chosen].head]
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

func (p *Result) chooseMove(slots []Slot, candidates []moveCandidate, values, prev []float64, currentPeak, maxScore float64) (int, Step) {
	best := 1e-12
	var step Step
	chosen := -1
	for i, c := range candidates {
		if c.head < 0 {
			continue
		}
		s, k := slots[c.head].unit(), c.from
		from := &p.Groups[k]
		if from.After.Slots <= 1 {
			continue
		}
		amount := s.value(p.Mode)
		var debit float64
		if p.Mode == Composite {
			debit, _ = p.score(from, from.After.plus(s.Load, -1))
		} else {
			debit, _ = metricScore(max(0, values[k]-amount), from.Target, p.metrics[0].total)
		}
		improvement := prev[k] - debit
		if p.Mode == Composite {
			improvement -= 0.05 * s.Memory / p.metrics[0].total
		}
		// 源组偏差可能增大，但目标组的收益足以抵消。仅在目标组偏差
		// 降到零也无法胜出时跳过，峰值约束同样按本轮整个集群计算。
		if improvement+maxScore < best {
			continue
		}
		for j := range p.Groups {
			to := &p.Groups[j]
			if j == k || improvement+prev[j] < best {
				continue
			}
			// 不预支出向迁移将释放的内存。按入向数据 1.2 倍预留，峰值限制为容量上限的 85%。
			if p.HasCapacity && to.Before.Memory+1.2*(to.Incoming+s.Memory) > 0.85*to.Limit {
				continue
			}
			var credit, peak float64
			if p.Mode == Composite {
				credit, peak = p.score(to, to.After.plus(s.Load, 1))
			} else {
				credit, peak = metricScore(values[j]+amount, to.Target, p.metrics[0].total)
			}
			if peak > currentPeak+1e-12 {
				continue
			}
			gain := improvement + prev[j] - credit
			// 同类的最小 slot 号会随迁移推进，显式恢复 slot 号、目标组号升序的同分规则。
			if gain > best || gain == best && chosen >= 0 && s.ID < step.ID {
				best = gain
				chosen = i
				step = Step{Slot: s, To: to.ID}
			}
		}
	}
	return chosen, step
}

type moveCandidate struct {
	from int // 源组在 Groups 中的位置
	head int // 该类尚未选择的最小 slot 在 slots 中的位置
}

func (p *Result) moveCandidates(slots []Slot, sources []int) ([]moveCandidate, []int) {
	// 倒序建链，头部始终是最小 slot 号。只有影响评分、容量准入或
	// 迁入成本的维度才参与比较，浮点数不舍入。
	next := make([]int, len(slots))
	if p.Mode == Weighted && !p.HasCapacity {
		out := make([]moveCandidate, len(p.Groups))
		for i := range out {
			out[i] = moveCandidate{from: i, head: -1}
		}
		for i := len(slots) - 1; i >= 0; i-- {
			c := &out[sources[i]]
			next[i], c.head = c.head, i
		}
		return out, next
	}
	type key struct {
		from                   int
		memory, qps, bandwidth float64
	}
	classes := make(map[key]int)
	var out []moveCandidate
	for i := len(slots) - 1; i >= 0; i-- {
		s := slots[i].unit()
		if p.Mode != Composite && s.value(p.Mode) <= 0 {
			continue
		}
		k := key{from: sources[i]}
		if p.HasCapacity {
			k.memory = s.Memory
		}
		if p.Mode == QPS || p.Mode == Composite {
			k.qps = s.QPS
		}
		if p.Mode == Bandwidth || p.Mode == Composite {
			k.bandwidth = s.Bandwidth
		}
		if j, ok := classes[k]; ok {
			next[i] = out[j].head
			out[j].head = i
		} else {
			classes[k] = len(out)
			out = append(out, moveCandidate{from: k.from, head: i})
			next[i] = -1
		}
	}
	return out, next
}
