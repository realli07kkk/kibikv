package monitor

import (
	"cmp"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/internal/identifier"
)

type Query struct {
	From, To, Compare int64
	Scope, Metric     string
	Names             []string
	Points, Top       int
}

type Point [2]float64
type Series struct {
	Name    string  `json:"name"`
	Peak    float64 `json:"peak"`
	Last    float64 `json:"last"`
	Points  []Point `json:"points"`
	Compare []Point `json:"compare,omitempty"`
}

type Result struct {
	Storage
	Enabled   bool     `json:"enabled"`
	Status    string   `json:"status"`
	From      int64    `json:"from"`
	To        int64    `json:"to"`
	Offset    int64    `json:"offset"`
	Step      int64    `json:"step"`
	Metric    string   `json:"metric"`
	Scope     string   `json:"scope"`
	FilesRead int      `json:"files_read"`
	Missing   int      `json:"missing"`
	Dropped   int      `json:"dropped"`
	Metrics   []string `json:"metrics"`
	Names     []string `json:"names"`
	Rows      []Series `json:"rows"`
	Events    []Event  `json:"events"`
}

var ranges = map[string]int64{"5m": 300, "1h": 3600, "6h": 21600, "1d": 86400, "7d": 604800, "30d": 2592000}
var fieldName = identifier.MustCompile(1, 96, "[a-z][a-z0-9_]*")

func Parse(v url.Values, now time.Time) (Query, error) {
	q := Query{To: now.Unix(), Scope: v.Get("scope"), Metric: v.Get("metric"), Points: 180, Top: 8, Names: v["name"]}
	if q.Scope == "" {
		q.Scope = "cluster"
	}
	if q.Metric == "" {
		q.Metric = "qps"
	}
	if !fieldName.MatchString(q.Scope) || !fieldName.MatchString(q.Metric) || len(q.Names) > 20 {
		return q, fmt.Errorf("invalid scope, metric or targets")
	}
	for _, s := range q.Names {
		if len(s) > 256 || s == "" {
			return q, fmt.Errorf("invalid resource name")
		}
	}
	for name, p := range map[string]*int{"points": &q.Points, "top": &q.Top} {
		if s := v.Get(name); s != "" {
			n, e := strconv.Atoi(s)
			if e != nil {
				return q, fmt.Errorf("invalid sample count")
			}
			*p = n
		}
	}
	if v.Has("from") || v.Has("to") {
		var e error
		if q.From, e = strconv.ParseInt(v.Get("from"), 10, 64); e != nil {
			return q, fmt.Errorf("invalid start")
		}
		if q.To, e = strconv.ParseInt(v.Get("to"), 10, 64); e != nil {
			return q, fmt.Errorf("invalid end")
		}
	} else {
		span := v.Get("range")
		if span == "" {
			span = "1h"
		}
		q.From = q.To - ranges[span]
	}
	switch v.Get("compare") {
	case "", "none":
	case "previous":
		q.Compare = q.To - q.From
	case "day":
		q.Compare = 86400
	case "week":
		q.Compare = 7 * 86400
	default:
		return q, fmt.Errorf("invalid comparison")
	}
	if q.From <= 0 || q.To <= q.From || q.To > now.Unix()+60 || q.To-q.From > 30*86400 || q.Points < 2 || q.Points > 480 || q.Top < 1 || q.Top > 20 {
		return q, fmt.Errorf("invalid history bounds")
	}
	return q, nil
}

func (s *Store) Query(ctx context.Context, q Query) (*Result, error) {
	if q.Points < 2 || q.Points > 480 || q.Top < 1 || q.Top > 20 || q.From >= q.To {
		return nil, fmt.Errorf("invalid query")
	}
	select {
	case s.readers <- struct{}{}:
		defer func() { <-s.readers }()
	default:
		return nil, fmt.Errorf("history query busy")
	}
	s.mu.RLock()
	files := slices.Clone(s.files)
	s.mu.RUnlock()
	result := &Result{Storage: s.Status(), Enabled: true, Status: "ready", From: q.From, To: q.To, Offset: q.Compare,
		Scope: q.Scope, Metric: q.Metric, Step: (q.To - q.From + int64(q.Points)) / int64(q.Points), Rows: []Series{}, Events: []Event{}}
	selected := make(map[int64]entry)
	required := make(map[int64]bool)
	events := 0
	for i := len(files) - 1; i >= 0; i-- {
		x := files[i]
		if x.at < q.From || x.at > q.To {
			continue
		}
		b := (x.at - q.From) / result.Step
		if _, ok := selected[b]; !ok {
			selected[b] = x
			required[x.at] = true
		}
		if x.tier == 2 {
			if events < maxEvents {
				required[x.at] = true
			} else {
				result.Dropped++
			}
			events++
		}
	}
	metrics, names := make(map[string]bool), make(map[string]bool)
	series := make(map[string]*Series)
	prefix := q.Scope + "/"
	var totalBytes int64
	visit := func(x entry) (*Frame, error) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		totalBytes += x.size
		if totalBytes > 96<<20 {
			return nil, fmt.Errorf("history query too large, reduce points")
		}
		f, e := read(x)
		if e != nil {
			result.Missing++
			return nil, nil
		}
		result.FilesRead++
		result.Dropped += f.Dropped
		return f, nil
	}
	for _, x := range files {
		if !required[x.at] {
			continue
		}
		f, e := visit(x)
		if e != nil {
			return nil, e
		}
		if f == nil {
			continue
		}
		result.Events = append(result.Events, f.Events...)
		if n := len(result.Events) - maxEvents; n > 0 {
			result.Events = result.Events[n:]
			result.Dropped += n
		}
		if selected[(x.at-q.From)/result.Step].at != x.at {
			continue
		}
		for k, m := range f.Values {
			name, ok := strings.CutPrefix(k, prefix)
			if !ok {
				continue
			}
			if len(names) < maxSeries {
				names[name] = true
			}
			for metric := range m {
				if len(metrics) < 512 {
					metrics[metric] = true
				}
			}
			if len(q.Names) > 0 && !slices.Contains(q.Names, name) {
				continue
			}
			v, ok := m[q.Metric]
			if !ok {
				continue
			}
			r := series[name]
			if r == nil {
				if len(series) >= maxSeries {
					result.Dropped++
					continue
				}
				r = &Series{Name: name, Peak: v}
				series[name] = r
			}
			r.Points = append(r.Points, Point{float64(x.at), v})
			r.Last = v
			r.Peak = max(r.Peak, v)
		}
	}
	result.Metrics = slices.Sorted(maps.Keys(metrics))
	result.Names = slices.Sorted(maps.Keys(names))
	for _, r := range series {
		result.Rows = append(result.Rows, *r)
	}
	slices.SortFunc(result.Rows, func(a, b Series) int { return cmp.Or(cmp.Compare(b.Peak, a.Peak), cmp.Compare(a.Name, b.Name)) })
	result.Rows = result.Rows[:min(len(result.Rows), max(q.Top, len(q.Names)))]
	if q.Compare > 0 && len(result.Rows) > 0 {
		prev := make(map[int64]entry)
		start := q.From - q.Compare
		for _, x := range files {
			if x.at >= start && x.at <= q.To-q.Compare {
				prev[(x.at-start)/result.Step] = x
			}
		}
		for _, b := range slices.Sorted(maps.Keys(prev)) {
			f, e := visit(prev[b])
			if e != nil {
				return nil, e
			}
			if f == nil {
				continue
			}
			for i := range result.Rows {
				r := &result.Rows[i]
				if v, ok := f.Values[prefix+r.Name][q.Metric]; ok {
					r.Compare = append(r.Compare, Point{float64(f.At), v})
				}
			}
		}
	}
	return result, nil
}

func csvText(v string) string {
	if strings.ContainsAny(v[:min(len(v), 1)], "=+-@\r\n\t") {
		return "'" + v
	}
	return v
}

func (r *Result) CSV(w io.Writer) error {
	out := csv.NewWriter(w)
	if err := out.Write([]string{"timestamp", "scope", "resource", "metric", "value", "period"}); err != nil {
		return err
	}
	for _, series := range r.Rows {
		for i, points := range [][]Point{series.Points, series.Compare} {
			for _, p := range points {
				if e := out.Write([]string{time.Unix(int64(p[0]), 0).UTC().Format(time.RFC3339), csvText(r.Scope), csvText(series.Name), csvText(r.Metric),
					strconv.FormatFloat(p[1], 'g', -1, 64), []string{"current", "compare"}[i]}); e != nil {
					return e
				}
			}
		}
	}
	out.Flush()
	return out.Error()
}

// 使用来源与资源标签区分同名指标。指标名只来自固定采集项。
func (f *Frame) Prometheus(w io.Writer, product string) {
	for _, resource := range slices.Sorted(maps.Keys(f.Values)) {
		scope, name, ok := strings.Cut(resource, "/")
		if !ok {
			continue
		}
		for _, metric := range slices.Sorted(maps.Keys(f.Values[resource])) {
			if fieldName.MatchString(metric) {
				fmt.Fprintf(w, "codis_%s{product=%q,scope=%q,resource=%q} %g %d\n", metric, product, scope, name, f.Values[resource][metric], f.At*1000)
			}
		}
	}
}
