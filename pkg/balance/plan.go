// Package balance 根据不可变的槽负载生成确定性的有限迁移建议，不执行网络或元数据写入。
package balance

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

const (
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
	if !slices.Contains([]string{QPS, Bandwidth, Weighted}, o.Mode) || o.Limit < 1 || o.Limit > MaxMoves || len(o.Weights) > MaxGroups {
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
	Slots     int     `json:"slots"`
	QPS       float64 `json:"qps"`
	Bandwidth float64 `json:"bytes_per_second"`
}

func (a Load) plus(b Load, sign int) Load {
	return Load{Slots: a.Slots + sign*b.Slots, QPS: max(0, a.QPS+float64(sign)*b.QPS), Bandwidth: max(0, a.Bandwidth+float64(sign)*b.Bandwidth)}
}
func (a Load) value(mode string) float64 {
	switch mode {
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
type Group struct {
	ID     int     `json:"id"`
	Weight int     `json:"weight"`
	Target float64 `json:"target"`
	Before Load    `json:"before"`
	After  Load    `json:"after"`
}
type Result struct {
	Options
	Groups       []Group `json:"groups"`
	Moves        []Step  `json:"moves"`
	BeforePeak   float64 `json:"before_peak"`
	AfterPeak    float64 `json:"after_peak"`
	BeforeScore  float64 `json:"before_score"`
	AfterScore   float64 `json:"after_score"`
	DominantSlot *int    `json:"dominant_slot,omitempty"`
}

func (p *Result) score(g *Group, v Load) float64 {
	delta := v.value(p.Mode) - g.Target
	return delta * delta / g.Target
}

func Plan(o Options, ids []int, slots []Slot) (*Result, error) {
	if e := o.Validate(); e != nil {
		return nil, e
	}
	if len(ids) < 2 || len(ids) > MaxGroups || len(slots) > 1024 {
		return nil, fmt.Errorf("expected 2-256 groups and at most 1024 slots")
	}
	ids = slices.Sorted(slices.Values(ids))
	slots = slices.SortedFunc(slices.Values(slots), func(a, b Slot) int { return cmp.Compare(a.ID, b.ID) })
	index := make(map[int]int, len(ids))
	p := &Result{Options: o, Moves: []Step{}}
	sum := 0
	for i, id := range ids {
		if id < 1 || i > 0 && ids[i-1] == id {
			return nil, fmt.Errorf("duplicate or invalid group")
		}
		index[id] = i
		w := max(1, o.Weights[id])
		sum += w
		p.Groups = append(p.Groups, Group{ID: id, Weight: w})
	}
	for id := range o.Weights {
		if _, ok := index[id]; !ok {
			return nil, fmt.Errorf("unknown weight group")
		}
	}
	var total, largest float64
	var hot int
	for i := range slots {
		s := &slots[i]
		s.Slots = 1
		idx, ok := index[s.From]
		if !ok || s.ID < 0 || s.ID >= 1024 || i > 0 && slots[i-1].ID == s.ID || !(s.QPS >= 0 && s.QPS <= 1e20 && s.Bandwidth >= 0 && s.Bandwidth <= 1e20) {
			return nil, fmt.Errorf("invalid slot load or owner")
		}
		g := &p.Groups[idx]
		g.Before = g.Before.plus(s.Load, 1)
		cost := s.value(o.Mode)
		total += cost
		if cost > largest {
			hot = s.ID
			largest = cost
		}
	}
	if total == 0 {
		return nil, fmt.Errorf("no load for selected mode")
	}
	var maxTarget float64
	for i := range p.Groups {
		g := &p.Groups[i]
		g.After = g.Before
		g.Target = total * float64(g.Weight) / float64(sum)
		maxTarget = max(maxTarget, g.Target)
		p.BeforeScore += p.score(g, g.Before) / total
		p.BeforePeak = max(p.BeforePeak, g.Before.value(o.Mode)/g.Target)
	}
	if largest > maxTarget {
		p.DominantSlot = &hot
	}
	var moved [1024]bool
	// 每轮选择最能降低加权平方偏差的单槽移动，目标峰值不可增加。
	// 槽号和目标组升序遍历，收益相同优先保留第一项。
	for len(p.Moves) < o.Limit {
		best := 1e-12 * total
		var step Step
		for _, s := range slots {
			if moved[s.ID] || s.value(o.Mode) <= 0 {
				continue
			}
			from := &p.Groups[index[s.From]]
			if from.After.Slots <= 1 {
				continue
			}
			debit := from.After.plus(s.Load, -1)
			improvement := p.score(from, from.After) - p.score(from, debit)
			if improvement <= 0 {
				continue
			}
			for j := range p.Groups {
				to := &p.Groups[j]
				if to.ID == s.From {
					continue
				}
				credit := to.After.plus(s.Load, 1)
				if credit.value(o.Mode)/to.Target > max(from.After.value(o.Mode)/from.Target, to.After.value(o.Mode)/to.Target)+1e-12 {
					continue
				}
				gain := improvement + p.score(to, to.After) - p.score(to, credit)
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
		from, to := &p.Groups[index[step.From]], &p.Groups[index[step.To]]
		from.After = from.After.plus(step.Load, -1)
		to.After = to.After.plus(step.Load, 1)
	}
	for i := range p.Groups {
		g := &p.Groups[i]
		p.AfterScore += p.score(g, g.After) / total
		p.AfterPeak = max(p.AfterPeak, g.After.value(o.Mode)/g.Target)
	}
	if math.IsNaN(p.AfterScore) || p.AfterScore > p.BeforeScore+1e-9 || p.AfterPeak > p.BeforePeak+1e-9 {
		return nil, fmt.Errorf("plan did not improve load")
	}
	return p, nil
}
