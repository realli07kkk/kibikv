package balance

// 无容量约束的单指标规划中，一个源组到一个目标组的得分只依赖这两组
// 的负载和源组剩余的 slot。保留各组对的最佳选择，不跨 Plan 调用共享状态。
type pairSearch struct {
	rows             [][]scalarCandidate
	best             []pairChoice
	lastFrom, lastTo int
	lastPeak         float64
}

type scalarCandidate struct {
	index       int
	amount      float64
	improvement float64
}

type pairChoice struct {
	gain  float64
	peak  float64
	index int
}

func (p *Result) newPairSearch(candidates []moveCandidate, slots []Slot) *pairSearch {
	n := len(p.Groups)
	// 分组少、目标多时直接枚举。临时表最多 4096 项。
	if p.HasCapacity || p.Mode != QPS && p.Mode != Bandwidth || p.Limit < 2 || n > 64 || len(candidates) <= 2*n {
		return nil
	}
	s := &pairSearch{rows: make([][]scalarCandidate, n), best: make([]pairChoice, n*n)}
	counts := make([]int, n)
	for _, c := range candidates {
		counts[c.from]++
	}
	all := make([]scalarCandidate, len(candidates))
	for k, n := range counts {
		s.rows[k] = all[:0:n]
		all = all[n:]
	}
	for i, c := range candidates {
		s.rows[c.from] = append(s.rows[c.from], scalarCandidate{index: i, amount: slots[c.head].value(p.Mode)})
	}
	return s
}

func (s *pairSearch) choose(p *Result, slots []Slot, candidates []moveCandidate, values, prev []float64, peak float64) (int, Step) {
	// 峰值门槛收紧时只需检查原本的赢家。若它仍可选，次优项不可能
	// 反超它。浮点容差可能使门槛放宽，此时全面重算，防止漏掉新候选。
	refresh := len(p.Moves) == 0 || peak > s.lastPeak
	total := p.metrics[0].total
	best := 1e-12
	chosen, to := -1, -1
	var step Step
	for k, row := range s.rows {
		from := &p.Groups[k]
		if from.After.Slots <= 1 || len(row) == 0 {
			continue
		}
		changed := refresh || k == s.lastFrom || k == s.lastTo
		if changed {
			// 同一候选移出后的得分只取决于源组。目标变化时复用差值，
			// 仍按原来的减、加、减顺序比较浮点数和裁决同分。
			for i := range row {
				debit, _ := metricScore(max(0, values[k]-row[i].amount), from.Target, total)
				row[i].improvement = prev[k] - debit
			}
		}
		for j := range p.Groups {
			if k == j {
				continue
			}
			pair := &s.best[k*len(s.rows)+j]
			dst := &p.Groups[j]
			if changed || j == s.lastFrom || j == s.lastTo || pair.peak > peak+1e-12 {
				*pair = pairChoice{gain: 1e-12, index: -1}
				for _, c := range row {
					upper := c.improvement + prev[j]
					if upper < pair.gain {
						continue
					}
					head := candidates[c.index].head
					if head < 0 {
						continue
					}
					credit, after := metricScore(values[j]+c.amount, dst.Target, total)
					if after > peak+1e-12 {
						continue
					}
					gain := upper - credit
					if gain > pair.gain || gain == pair.gain && pair.index >= 0 && slots[head].ID < slots[candidates[pair.index].head].ID {
						*pair = pairChoice{gain, after, c.index}
					}
				}
			}
			if pair.index < 0 || pair.gain < best {
				continue
			}
			item := slots[candidates[pair.index].head].unit()
			// slot 号全局唯一，目标组按 ID 升序访问，保留原始同分规则。
			if pair.gain > best || pair.gain == best && item.ID < step.ID {
				best, chosen, to = pair.gain, pair.index, j
				step = Step{Slot: item, To: dst.ID}
			}
		}
	}
	if chosen >= 0 {
		s.lastFrom, s.lastTo, s.lastPeak = candidates[chosen].from, to, peak
	}
	return chosen, step
}
