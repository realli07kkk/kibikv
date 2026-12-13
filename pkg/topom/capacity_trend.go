package topom

import (
	"cmp"
	stdcontext "context"
	"math"
	"slices"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/monitor"
)

// 只拟合从最近一次有效采集向前的连续片段。拓扑、主进程、配置上限和
// 采样缺口任一项中断时，不混用变更前后的数据。
func (v *capacityReport) trend(ctx stdcontext.Context, store *monitor.Store, period int64) {
	maxGap := max(3*period, 3*(v.Window/96+1))
	first := true
	last := v.At
	boundary := ""
	err := store.VisitRecent(ctx, v.At-v.Window, v.At, 96, func(f *monitor.Frame) bool {
		switch {
		case first && len(v.Groups) > 0 && v.At-f.At > max(30, period*3):
			boundary = "stale"
			return false
		case last-f.At > maxGap:
			boundary = "gap"
			return false
		case f.Topology != v.Topology || f.Values[clusterResource]["slots_pending"] > 0:
			boundary = "topology"
			return false
		}
		first = false
		last = f.At
		for i := range v.Groups {
			row := &v.Groups[i]
			if row.Boundary != "" || row.Status != "ready" {
				continue
			}
			m := f.Values["group/"+strconv.Itoa(row.ID)]
			x, ok := m["used_bytes"]
			// 桶内只读最后一帧，瞬时速率会漏掉中间发生的淘汰。比较同一
			// 主进程的累计计数，计数清零或证据中断也不能跨越。
			evicted, counted := f.Values[row.serverKey]["evicted_total"]
			switch {
			case row.generation == "" || f.GroupRuns[row.ID] != row.generation:
				row.Boundary = "generation"
			case !ok || x < 0 || x > math.MaxInt64 || m["online"] != 1 || m["sentinel_mismatch"] == 1:
				row.Boundary = "gap"
			case m["capacity_bytes"] != *row.Limit:
				row.Boundary = "limit"
			case row.evicted != nil && (!counted || evicted > *row.evicted):
				row.Boundary = "gap"
			case m["evictions_per_second"] > 0 || row.evicted != nil && evicted < *row.evicted:
				row.Boundary = "evicted"
			default:
				if counted && row.evicted == nil {
					row.evicted = &evicted
				}
				row.Points = append(row.Points, monitor.Point{float64(f.At), x})
			}
		}
		return true
	})
	if err != nil {
		v.History = "read_error"
		boundary = "gap"
	}
	for i := range v.Groups {
		g := &v.Groups[i]
		if g.Boundary == "" {
			g.Boundary = boundary
		}
		slices.Reverse(g.Points)
	}
}

// 使用真实采集时间做最小二乘拟合。下降趋势不用于抵扣扩容预算，
// 避免把过期淘汰或短期删除当成可以长期依赖的额外空间。
func (g *capacityGroup) forecast(days int) {
	n := len(g.Points)
	if g.Status != "ready" || n < 6 || g.Points[n-1][0]-g.Points[0][0] < 1800 {
		return
	}
	var xbar, ybar float64
	start := g.Points[0][0]
	for _, p := range g.Points {
		xbar += (p[0] - start) / 86400
		ybar += p[1]
	}
	xbar /= float64(n)
	ybar /= float64(n)
	var xx, yy, xy float64
	for _, p := range g.Points {
		x, y := (p[0]-start)/86400-xbar, p[1]-ybar
		xx += x * x
		yy += y * y
		xy += x * y
	}
	if xx <= 0 {
		return
	}
	slope := xy / xx
	fit := 1.0
	if yy > 0 {
		fit = min(1, xy*xy/(xx*yy))
	}
	g.Daily = finiteNumber(slope)
	g.Fit = finiteNumber(fit)
	if fit < 0.6 || g.Daily == nil || g.Fit == nil {
		g.Trend = "volatile"
		return
	}
	g.Trend = "stable"
	if slope > 0 {
		g.Trend = "growing"
		g.FullDays = finiteNumber(max(0, *g.Limit-*g.Used) / slope)
	} else if slope < 0 {
		g.Trend = "declining"
	}
	g.Forecast = finiteNumber(*g.Used + float64(days)*max(0, slope))
}

func (v *capacityReport) finish() {
	var sum, peak, load, peakLoad, projected, removed float64
	known := 0
	for i := range v.Groups {
		g := &v.Groups[i]
		if g.QPS != nil {
			known++
			load += *g.QPS
			peakLoad = max(peakLoad, *g.QPS)
		}
		if g.Status != "ready" {
			continue
		}
		v.Complete++
		sum += *g.Percent
		peak = max(peak, *g.Percent)
		v.Used += *g.Used
		v.Limit += *g.Limit
		if g.ID == v.Remove {
			removed = *g.Limit
		}
		switch {
		case v.Changing:
			g.Trend = "topology"
		case v.History != "ready":
			g.Trend = v.History
		default:
			g.forecast(v.Days)
		}
		if g.Forecast != nil {
			v.Predicted++
			projected += *g.Forecast
		}
	}
	slices.SortFunc(v.Groups, func(a, b capacityGroup) int {
		if a.Percent == nil || b.Percent == nil {
			if a.Percent != nil {
				return -1
			}
			if b.Percent != nil {
				return 1
			}
		} else if d := cmp.Compare(*b.Percent, *a.Percent); d != 0 {
			return d
		}
		return cmp.Compare(a.ID, b.ID)
	})
	n := len(v.Groups)
	if known == n && load > 0 {
		v.LoadSkew = finiteNumber(peakLoad * float64(n) / load)
	}
	v.Risk = "unknown"
	if v.Complete != n || n == 0 {
		return
	}
	if sum > 0 {
		v.Skew = finiteNumber(peak * float64(n) / sum)
	}
	remaining := v.Limit - removed
	v.Remaining = &remaining
	// 先乘 100 再除整数百分比，避免 57 / 0.57 之类的舍入误差被向上取整成 1 字节。
	gap := func(used float64) *float64 {
		return finiteNumber(math.Ceil(max(0, used*100/float64(v.Target)-remaining)))
	}
	v.CurrentGap = gap(v.Used)
	if v.Predicted == n {
		v.ForecastGap = gap(projected)
	}
	switch {
	case remaining <= 0 || v.Used >= remaining:
		v.Risk = "exhausted"
	case *v.CurrentGap > 0:
		v.Risk = "shortfall"
	case v.Changing:
		v.Risk = "topology"
	case v.ForecastGap == nil:
		v.Risk = "history"
	case *v.ForecastGap > 0:
		v.Risk = "future"
	case peak > float64(v.Target):
		v.Risk = "skew"
	default:
		v.Risk = "within"
	}
}
