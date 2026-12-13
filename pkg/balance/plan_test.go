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
		// 第三组只有一个大槽，无法拆分。第一组虽已达标，仍可给空组让出一半流量。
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
