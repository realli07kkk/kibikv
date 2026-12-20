package topom

import (
	stdcontext "context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 只返回内置事件名称。LATENCY DOCTOR 可能包含动态事件名，不能直接作为日志或页面内容。
var engineEventNames = strings.Fields("command fast-command command-unblocking fork expire-cycle expire-del eviction-cycle eviction-del eviction-lazyfree active-defrag-cycle aof-fstat aof-fsync-always aof-rename aof-write aof-write-active-child aof-write-alone aof-write-pending-fsync rdb-unlink-temp-file while-blocked-cron module-acquire-GIL cluster-config-close cluster-config-dir-fsync cluster-config-fsync cluster-config-open cluster-config-rename cluster-config-unlink cluster-config-write")
var histogramWord = identifier.MustCompile(1, 64, "[a-z][a-z0-9_-]*")

func validHistogramCommand(name string) bool {
	cmd, sub, hasSub := strings.Cut(name, "|")
	return histogramWord.MatchString(cmd) && (!hasSub || histogramWord.MatchString(sub))
}

type engineEvent struct {
	Name     string `json:"name"`
	At       int64  `json:"at"`
	LatestMS int64  `json:"latest_ms"`
	MaxMS    int64  `json:"max_ms"`
	TotalMS  *int64 `json:"total_ms,omitempty"`
	Count    *int64 `json:"count,omitempty"`
}
type engineHistogram struct {
	Name    string     `json:"name"`
	Calls   int64      `json:"calls"`
	Buckets [][2]int64 `json:"buckets_us"`
}
type engineDiagnostics struct {
	At         int64              `json:"at"`
	Nodes      []engineNode       `json:"nodes"`
	Selected   engineNode         `json:"selected"`
	Command    string             `json:"command"`
	Event      string             `json:"event"`
	Status     map[string]string  `json:"status"`
	Metrics    map[string]float64 `json:"metrics"`
	Latest     []engineEvent      `json:"latest"`
	History    [][2]int64         `json:"history"`
	Histograms []engineHistogram  `json:"histograms"`
	Doctor     string             `json:"doctor,omitempty"`
	Tips       []string           `json:"tips,omitempty"`
	Omitted    int                `json:"omitted,omitempty"`
}

func (v *engineDiagnostics) latest(raw any) bool {
	rows, ok := raw.([]any)
	if !ok || len(rows) > 512 {
		return false
	}
	events := []engineEvent{}
	var omitted int
	for _, row := range rows {
		a, ok := row.([]any)
		if !ok || len(a) != 6 && len(a) != 4 {
			return false
		}
		name, ok := a[0].(string)
		if !ok {
			return false
		}
		if !slices.Contains(engineEventNames, name) {
			omitted++
			continue
		}
		var numbers [5]int64
		for i, item := range a[1:] {
			n, ok := item.(int64)
			if !ok || n < 0 {
				return false
			}
			numbers[i] = n
		}
		if numbers[0] <= 0 || numbers[2] < numbers[1] {
			return false
		}
		x := engineEvent{Name: name, At: numbers[0], LatestMS: numbers[1], MaxMS: numbers[2]}
		if len(a) == 6 {
			if numbers[4] == 0 || numbers[3] < numbers[2] {
				return false
			}
			x.TotalMS, x.Count = &numbers[3], &numbers[4]
		}
		events = append(events, x)
	}
	slices.SortFunc(events, func(x, y engineEvent) int { return strings.Compare(x.Name, y.Name) })
	v.Latest, v.Omitted = events, omitted
	return true
}
func (v *engineDiagnostics) history(raw any) bool {
	rows, ok := raw.([]any)
	if !ok || len(rows) > 160 {
		return false
	}
	values := make([][2]int64, 0, len(rows))
	for _, row := range rows {
		a, ok := row.([]any)
		if !ok || len(a) != 2 {
			return false
		}
		at, ok1 := a[0].(int64)
		value, ok2 := a[1].(int64)
		if !ok1 || !ok2 || at < 1 || value < 0 {
			return false
		}
		values = append(values, [2]int64{at, value})
	}
	v.History = values
	return true
}
func (v *engineDiagnostics) histogram(raw any) bool {
	rows, ok := engineReplyFields(raw)
	if !ok || len(rows) > 64 {
		return false
	}
	result := []engineHistogram{}
	for name, row := range rows {
		if !validHistogramCommand(name) || name != v.Command && !strings.HasPrefix(name, v.Command+"|") {
			return false
		}
		values, ok := engineReplyFields(row)
		if !ok {
			return false
		}
		count, ok1 := values["calls"].(int64)
		buckets, ok2 := values["histogram_usec"].([]any)
		if !ok1 || !ok2 || count <= 0 || len(buckets)%2 != 0 || len(buckets) > 256 {
			return false
		}
		h := engineHistogram{Name: name, Calls: count}
		last, previous := int64(-1), int64(0)
		for i := 0; i < len(buckets); i += 2 {
			us, a := buckets[i].(int64)
			cumulative, b := buckets[i+1].(int64)
			if !a || !b || us <= last || cumulative <= previous || cumulative > count {
				return false
			}
			h.Buckets = append(h.Buckets, [2]int64{us, cumulative})
			last, previous = us, cumulative
		}
		if previous != count {
			return false
		}
		result = append(result, h)
	}
	slices.SortFunc(result, func(a, b engineHistogram) int { return strings.Compare(a.Name, b.Name) })
	v.Histograms = result
	return true
}

func (v *engineDiagnostics) doctor(raw any) bool {
	text, ok := raw.(string)
	if !ok || len(text) > 64<<10 {
		return false
	}
	switch {
	case strings.Contains(text, "Latency monitoring is disabled"):
		v.Doctor = "disabled"
	case strings.Contains(text, "No latency spike was observed"):
		v.Doctor = "quiet"
	case strings.Contains(text, "Latency spikes are observed"):
		v.Doctor = "spikes"
	case strings.Contains(text, "Here is some advice"):
		v.Doctor = "advice"
	default:
		return false
	}
	for _, key := range []string{"fork", "fsync", "disk", "AOF", "transparent huge pages", "eviction", "large objects", "hz"} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(key)) {
			v.Tips = append(v.Tips, key)
		}
	}
	return true
}
func (v *engineDiagnostics) readLatency(c *redis.Client) {
	queries := []struct {
		k, sub string
		args   []any
		parse  func(any) bool
	}{
		{"latest", "LATEST", nil, v.latest}, {"history", "HISTORY", []any{v.Event}, v.history},
		{"histogram", "HISTOGRAM", []any{v.Command}, v.histogram}, {"doctor", "DOCTOR", nil, v.doctor},
	}
	for _, q := range queries {
		reply, e := c.Do("LATENCY", append([]any{q.sub}, q.args...)...)
		switch {
		case e != nil:
			v.Status[q.k] = diagnosticFailure(e)
		case !q.parse(reply):
			v.Status[q.k] = "invalid"
		default:
			v.Status[q.k] = "ok"
		}
	}
}

func (s *Topom) engineDiagnostics(parent stdcontext.Context, q url.Values) (*engineDiagnostics, error) {
	bad := fmt.Errorf("invalid Valkey diagnostic parameters")
	for name, list := range q {
		if len(list) != 1 || !slices.Contains([]string{"group", "index", "command", "event", "forward"}, name) {
			return nil, bad
		}
	}
	cmd := strings.ToLower(q.Get("command"))
	if cmd == "" {
		cmd = "get"
	}
	event := q.Get("event")
	if event == "" {
		event = "command"
	}
	if !validHistogramCommand(cmd) || !slices.Contains(engineEventNames, event) {
		return nil, bad
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	nodes := engineNodes(snap)
	v := &engineDiagnostics{At: time.Now().Unix(), Nodes: nodes, Command: cmd, Event: event, Status: map[string]string{}}
	if q.Has("group") || q.Has("index") {
		gid, err := strconv.Atoi(q.Get("group"))
		index, err2 := strconv.Atoi(q.Get("index"))
		n, ok := getEngineNode(snap, gid, index)
		if err != nil || err2 != nil || !ok {
			return nil, bad
		}
		v.Selected = n
	} else if len(nodes) > 0 {
		v.Selected = nodes[0]
	} else {
		v.Status["node"] = "empty"
		return v, nil
	}
	ctx, cancel := stdcontext.WithTimeout(parent, 4*time.Second)
	defer cancel()
	c, info, status := s.openEngineNode(ctx, v.Selected)
	v.Status["node"] = status
	if c == nil {
		return v, nil
	}
	defer c.Close()
	v.Metrics = collectEngineMetrics(info)
	v.readLatency(c)
	if !s.IsOnline() || s.topo.Load() != snap && topologyDigest(snap) != topologyDigest(s.topo.Load()) {
		return nil, fmt.Errorf("topology changed, refresh first")
	}
	return v, nil
}

func (a *apiServer) EngineDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !a.engineRequest(w, r, nil, 0) {
		return
	}
	v, e := a.topom.engineDiagnostics(r.Context(), r.URL.Query())
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
