package balance

import "testing"

func TestPlanCapacityHeadroom(t *testing.T) {
	l := map[int]CapacityLimit{1: {Used: 850, Limit: 1000}, 2: {Used: 150, Limit: 1000}}
	var slots []Slot
	for id := range 6 {
		slots = append(slots, Slot{ID: id, From: 1, Load: Load{Memory: 100, QPS: 100, Bandwidth: 5000}})
	}
	for _, mode := range []string{Capacity, Composite, Bandwidth, QPS} {
		o := Options{Mode: mode, Limit: 5}
		p, e := PlanWithCapacity(o, []int{1, 2}, slots, l)
		if e != nil || !p.HasCapacity || len(p.Moves) != 3 || p.Transfer != 300 || p.Groups[1].After.Memory != 450 || p.Groups[0].After.Memory != 550 {
			t.Fatal(mode, p, e)
		}
		if p.AfterPeak >= p.BeforePeak || p.BeforeScore <= p.AfterScore {
			t.Fatal(p)
		}
	}
	// 目标只能再容纳一个 100 字节的 slot，不能按 slot 数或 QPS 单独决定。
	l[2] = CapacityLimit{Used: 600, Limit: 900}
	p, e := PlanWithCapacity(Options{Mode: QPS, Limit: 4}, []int{1, 2}, slots, l)
	if e != nil || len(p.Moves) != 1 || p.Transfer != 100 {
		t.Fatal(p, e)
	}
	if _, e := Plan(Options{Mode: Capacity, Limit: 1}, []int{1, 2}, slots); e == nil {
		t.Fatal("missing memory")
	}
	l[1] = CapacityLimit{Used: 500, Limit: 1000}
	if _, e := PlanWithCapacity(Options{Mode: QPS, Limit: 8}, []int{1, 2}, slots, l); e == nil {
		t.Fatal("invalid footprint")
	}
}

func TestZeroMemoryWithCapacityEvidence(t *testing.T) {
	limits := map[int]CapacityLimit{1: {Used: 400, Limit: 1000}, 2: {Used: 400, Limit: 1000}}
	slots := []Slot{{From: 1, Load: Load{QPS: 5, Bandwidth: 10}}, {ID: 1, From: 1, Load: Load{QPS: 5, Bandwidth: 10}}}
	for _, mode := range []string{QPS, Bandwidth, Weighted, Composite, Capacity} {
		p, err := PlanWithCapacity(Options{Mode: mode, Limit: 1}, []int{1, 2}, slots, limits)
		want := 1
		if mode == Capacity {
			want = 0
		}
		if err != nil || len(p.Moves) != want || p.Transfer != 0 {
			t.Errorf("%s: %+v %v", mode, p, err)
		}
	}
}
