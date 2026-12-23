package balance

import (
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func TestPlanObjectives(t *testing.T) {
	slots := []Slot{{ID: 0, From: 1, Load: Load{QPS: 40, Bandwidth: 7}}, {ID: 1, From: 1, Load: Load{QPS: 40, Bandwidth: 36}},
		{ID: 2, From: 1, Load: Load{QPS: 10, Bandwidth: 33}}, {ID: 3, From: 2, Load: Load{QPS: 10, Bandwidth: 6}}}
	for _, tc := range []struct {
		mode string
		want int
	}{{QPS, 0}, {Bandwidth, 1}, {Weighted, 0}} {
		p, e := Plan(Options{Mode: tc.mode, Limit: 1}, []int{2, 1}, slots)
		if e != nil || len(p.Moves) != 1 || p.Moves[0].ID != tc.want || p.Moves[0].To != 2 || p.AfterPeak >= p.BeforePeak {
			t.Fatal(tc, p, e)
		}
	}
	p, e := Plan(Options{Mode: Weighted, Limit: 2, Weights: map[int]int{1: 3}}, []int{1, 2}, slots)
	if e != nil || len(p.Moves) != 0 || p.BeforePeak != 1 {
		t.Fatal(p, e)
	}
}
func TestPlanAvoidsOvershoot(t *testing.T) {
	slots := []Slot{{ID: 0, From: 1, Load: Load{Bandwidth: 7}}, {ID: 1, From: 1, Load: Load{Bandwidth: 60}}, {ID: 2, From: 1, Load: Load{Bandwidth: 3}}, {ID: 3, From: 2, Load: Load{Bandwidth: 8}}}
	p, e := Plan(Options{Mode: Bandwidth, Limit: 1}, []int{1, 2}, slots)
	if e != nil || len(p.Moves) != 1 || p.Moves[0].ID != 0 || p.Groups[0].After.Bandwidth != 63 {
		t.Fatal(p, e)
	}
}

func TestPlanEvaluatesClusterGainAndPeak(t *testing.T) {
	for _, tc := range []struct {
		name      string
		a, b, c   float64
		weights   map[int]int
		wantMoves int
	}{
		// 第三组只有一个大 slot，无法拆分。第一组虽已达标，仍可给空组让出一半流量。
		{"at_target", 50, 50, 200, nil, 1},
		// 第二组接收后达到自身目标，超过前两组原峰值，但仍低于第三组的峰值。
		{"weighted", 10, 70, 130, map[int]int{1: 10, 3: 10}, 1},
		// 第二组接收后会超过第三组的峰值，即使偏差降低也不能推荐。
		{"overshoot", 14, 76, 120, map[int]int{1: 10, 3: 10}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots := []Slot{{ID: 0, From: 1, Load: Load{QPS: tc.a}}, {ID: 1, From: 1, Load: Load{QPS: tc.b}}, {ID: 2, From: 3, Load: Load{QPS: tc.c}}}
			p, err := Plan(Options{Mode: QPS, Limit: 1, Weights: tc.weights}, []int{1, 2, 3}, slots)
			if err != nil || len(p.Moves) != tc.wantMoves || p.AfterPeak > p.BeforePeak {
				t.Fatal(p, err)
			}
			if tc.wantMoves > 0 && (p.Moves[0].ID != 0 || p.Moves[0].To != 2 || p.AfterScore >= p.BeforeScore) {
				t.Fatal(p)
			}
		})
	}
}
func TestPlanProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 152))
	for n := range 120 {
		ids := []int{1, 2, 3, 4, 5}
		slots := make([]Slot, 128)
		for i := range slots {
			slots[i] = Slot{ID: i, From: ids[rng.IntN(len(ids))], Load: Load{Bandwidth: float64(rng.IntN(4096)), QPS: float64(rng.IntN(1000))}}
		}
		o := Options{Mode: []string{QPS, Bandwidth, Weighted}[n%3], Limit: 1 + rng.IntN(20), Weights: map[int]int{2: 2, 3: 3}}
		p, e := Plan(o, ids, slots)
		if e != nil {
			t.Fatal(e)
		}
		if len(p.Moves) > o.Limit || p.AfterPeak > p.BeforePeak || len(p.Moves) > 0 && p.AfterScore >= p.BeforeScore {
			t.Fatal(p)
		}
		var before, after Load
		for _, g := range p.Groups {
			before = before.plus(g.Before, 1)
			after = after.plus(g.After, 1)
			if g.After.Slots < 1 {
				t.Fatal(g)
			}
		}
		if before != after {
			t.Fatal("load lost")
		}
		seen := map[int]bool{}
		for _, m := range p.Moves {
			if seen[m.ID] || m.From == m.To || slots[m.ID].From != m.From {
				t.Fatal(m)
			}
			seen[m.ID] = true
		}
		slices.Reverse(slots)
		slices.Reverse(ids)
		other, e := Plan(o, ids, slots)
		if e != nil || !reflect.DeepEqual(p, other) {
			t.Fatal("unstable plan")
		}
	}
}
func TestPlanInvalid(t *testing.T) {
	for _, s := range [][]Slot{nil, {{ID: 10, From: 3}}, {{ID: 1024, From: 1}}, {{From: 1}, {From: 1}}, {{From: 2, Load: Load{QPS: math.NaN()}}}} {
		if _, e := Plan(Options{Mode: QPS, Limit: 1}, []int{1, 2}, s); e == nil {
			t.Fatal(s)
		}
	}
}
func BenchmarkPlan(b *testing.B) {
	slots := make([]Slot, 1024)
	ids := make([]int, 16)
	for i := range ids {
		ids[i] = i + 1
	}
	for i := range slots {
		slots[i] = Slot{ID: i, From: i%14 + 1, Load: Load{QPS: float64(1 + i%12)}}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, e := Plan(Options{Mode: QPS, Limit: 16}, ids, slots); e != nil {
			b.Fatal(e)
		}
	}
}

// 保留逐 slot、逐目标全量枚举作为小样本参照。每步直接比较分数，不做合并或剪枝。
func exhaustiveMoves(p *Result, slots []Slot) []Step {
	groups := slices.Clone(p.Groups)
	byID := map[int]*Group{}
	for i := range groups {
		g := &groups[i]
		g.Incoming, g.After = 0, g.Before
		byID[g.ID] = g
	}
	var moved [1024]bool
	var steps []Step
	for len(steps) < p.Limit {
		var peak float64
		for _, g := range groups {
			_, v := p.score(&g, g.After)
			peak = max(peak, v)
		}
		best := 1e-12
		var step Step
		for _, s := range slots {
			s.Slots = 1
			from := byID[s.From]
			if moved[s.ID] || from.After.Slots <= 1 || p.Mode != Composite && s.value(p.Mode) <= 0 {
				continue
			}
			old, _ := p.score(from, from.After)
			debit, _ := p.score(from, from.After.plus(s.Load, -1))
			gain := old - debit
			if p.Mode == Composite {
				gain -= 0.05 * s.Memory / p.metrics[0].total
			}
			for _, to := range groups {
				if to.ID == s.From || p.HasCapacity && to.Before.Memory+1.2*(to.Incoming+s.Memory) > 0.85*to.Limit {
					continue
				}
				prev, _ := p.score(&to, to.After)
				credit, after := p.score(&to, to.After.plus(s.Load, 1))
				if v := gain + prev - credit; after <= peak+1e-12 && v > best {
					best, step = v, Step{Slot: s, To: to.ID}
				}
			}
		}
		if step.To == 0 {
			break
		}
		moved[step.ID] = true
		steps = append(steps, step)
		from, to := byID[step.From], byID[step.To]
		from.After = from.After.plus(step.Load, -1)
		to.After = to.After.plus(step.Load, 1)
		to.Incoming += step.Memory
	}
	return steps
}

func TestPlanCandidatesMatchExhaustive(t *testing.T) {
	ids := []int{5, 3, 1, 2, 4}
	limits := map[int]CapacityLimit{1: {130, 180}, 2: {60, 100}, 3: {40, 120}, 4: {35, 50}, 5: {2, 75}}
	slots := make([]Slot, 20)
	for i := range slots {
		from := 1
		if i >= 12 {
			from = 2 + i%2
		}
		slots[i] = Slot{ID: 2 * i, From: from, Load: Load{
			Slots: 42, Memory: float64(3 + i%5), QPS: float64(i % 4), Bandwidth: float64(i%3) * 1.25,
		}}
	}
	// 相邻浮点数不得合并，同一评分 slot 的不同非评分维度仍应原样进入结果。
	slots[6].QPS = math.Nextafter(slots[6].QPS, 3)
	for _, mode := range []string{Weighted, QPS, Bandwidth, Capacity, Composite} {
		for _, cap := range []map[int]CapacityLimit{nil, limits} {
			if cap == nil && (mode == Capacity || mode == Composite) {
				continue
			}
			for _, weights := range []map[int]int{nil, {1: 1, 3: 3, 5: 2}} {
				input := slices.Clone(slots)
				slices.Reverse(input)
				p, err := PlanWithCapacity(Options{Mode: mode, Limit: 10, Weights: weights}, ids, input, cap)
				if err != nil {
					t.Fatal(mode, err)
				}
				if want := exhaustiveMoves(p, slots); !slices.Equal(p.Moves, want) {
					t.Fatalf("模式 %s，权重 %v，含容量 %t\n计划 %v\n穷举 %v", mode, weights, cap != nil, p.Moves, want)
				}
				slices.Reverse(input)
				if !slices.Equal(input, slots) || ids[0] != 5 {
					t.Fatal("修改调用方输入")
				}
				ordered, err := PlanWithCapacity(p.Options, []int{1, 2, 3, 4, 5}, input, cap)
				if err != nil || !slices.Equal(input, slots) || !slices.Equal(p.Moves, ordered.Moves) ||
					!slices.Equal(p.Groups, ordered.Groups) || p.BeforeScore != ordered.BeforeScore || p.AfterScore != ordered.AfterScore {
					t.Fatal("已排序输入被改写或计划不一致", mode, err)
				}
			}
		}
	}
}

// 各组权重不同，包含同值、相邻浮点数、峰值收紧和已经移走的同类 slot。
// 逐步比较完整计划，防止缓存把已不可选的 slot 再次推荐给另一组。
func TestPairSearchMatchesExhaustive(t *testing.T) {
	ids := []int{1, 2, 3, 4, 5, 6, 7}
	slots := make([]Slot, 54)
	source := make([]int, len(slots))
	for i := range slots {
		source[i] = i % 4
		slots[i] = Slot{ID: i + 17, From: source[i] + 1, Load: Load{QPS: float64(1 + i%11), Bandwidth: float64(1+i%9) * 0.25, Memory: float64(i * i)}}
	}
	slots[4].Bandwidth = math.Nextafter(slots[4].Bandwidth, 2)
	for _, mode := range []string{QPS, Bandwidth} {
		for _, weights := range []map[int]int{nil, {1: 2, 3: 4, 6: 3, 7: 2}} {
			plan, err := Plan(Options{Mode: mode, Limit: 17, Weights: weights}, ids, slots)
			if err != nil {
				t.Fatal(mode, err)
			}
			candidates, _ := plan.moveCandidates(slots, source)
			if plan.newPairSearch(candidates, slots) == nil || len(plan.Moves) < 3 {
				t.Fatal("未覆盖多步组对复用")
			}
			if want := exhaustiveMoves(plan, slots); !slices.Equal(plan.Moves, want) {
				t.Fatalf("模式 %s 权重 %v\n得到 %v\n预期 %v", mode, weights, plan.Moves, want)
			}
		}
	}
}
