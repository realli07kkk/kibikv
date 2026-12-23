package alert

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

type Incident struct {
	Guide      *Guide  `json:"guide,omitempty"`
	ID         int64   `json:"id"`
	RuleID     string  `json:"rule_id"`
	Resource   string  `json:"resource"`
	Severity   string  `json:"severity"`
	Metric     string  `json:"metric"`
	Value      float64 `json:"value"`
	Since      int64   `json:"since"`
	Last       int64   `json:"last"`
	Fired      int64   `json:"fired"`
	Notified   int64   `json:"notified"`
	Ack        int64   `json:"ack"`
	Missing    bool    `json:"missing"`
	Suppressed string  `json:"suppressed,omitempty"`
}

type Record struct {
	Incident
	Seq      int64    `json:"seq"`
	At       int64    `json:"at"`
	Action   string   `json:"action"`
	Delivery string   `json:"delivery"`
	Failed   []string `json:"failed,omitempty"`
}

type State struct {
	Revision int64               `json:"revision"`
	Sequence int64               `json:"sequence"`
	Rules    map[string]Rule     `json:"rules"`
	Silence  map[string]int64    `json:"silence"`
	Active   map[string]Incident `json:"active"`
	History  []Record            `json:"history"`
	Dropped  int64               `json:"dropped"`
}
type View struct {
	State
	Status    string   `json:"status"`
	Channels  []string `json:"channels"`
	Templates []Rule   `json:"templates"`
	Events    []string `json:"events"`
	Scopes    []string `json:"scopes"`
	At        int64    `json:"at"`
}
type Change struct {
	Expected   *int64 `json:"expected_revision"`
	Op         string `json:"op"`
	Rule       *Rule  `json:"rule,omitempty"`
	ID         string `json:"id,omitempty"`
	Until      int64  `json:"until,omitempty"`
	IncidentID int64  `json:"incident_id,omitempty"`
}
type delivery struct {
	record   Record
	channels []string
}
type Engine struct {
	failedNotifications atomic.Int64
	fullQueue           atomic.Int64
	links               Links
	mu                  sync.Mutex
	state               State
	file                localstate.File
	product             string
	period              int64
	channels            map[string]Channel
	queue               chan delivery
	degraded            bool
	last                int64
}

func Open(dir, product string, period time.Duration, channels []Channel) (*Engine, error) {
	return OpenWithLinks(dir, product, period, channels, Links{})
}

func OpenWithLinks(dir, product string, period time.Duration, channels []Channel, links Links) (*Engine, error) {
	if err := links.Validate(); err != nil {
		return nil, err
	}
	if err := ValidateChannels(channels); err != nil {
		return nil, err
	}
	f, err := localstate.Open(dir, product, "alerts.json", 4<<20)
	if err != nil {
		return nil, err
	}
	e := &Engine{file: f, period: max(1, int64(period.Seconds())), product: product, queue: make(chan delivery, 128), channels: make(map[string]Channel)}
	e.links = links
	for _, c := range channels {
		e.channels[c.Name] = c
	}
	s := &e.state
	found, err := f.Read(s)
	if err != nil {
		return nil, err
	}
	if !found {
		s.Active = map[string]Incident{}
		s.Rules = map[string]Rule{}
		s.Silence = map[string]int64{}
		if err = f.Write(s); err != nil {
			return nil, err
		}
	} else if s.Active == nil || s.Rules == nil || s.Silence == nil || len(s.Active) > maxActive || len(s.History) > maxRecords || validate(s.Rules) != nil {
		return nil, fmt.Errorf("invalid alert state")
	}
	// 重启期间无法保证连续采样，也不能推断投递结果。
	for k, a := range s.Active {
		if a.Fired == 0 {
			delete(s.Active, k)
		} else {
			a.Missing = true
			s.Active[k] = a
		}
	}
	for i := range s.History {
		if s.History[i].Delivery == "queued" {
			s.History[i].Delivery = "unknown"
		}
	}
	return e, nil
}
func (s State) copy() State {
	s.Rules = maps.Clone(s.Rules)
	s.Active = maps.Clone(s.Active)
	s.Silence = maps.Clone(s.Silence)
	s.History = slices.Clone(s.History)
	return s
}
func (e *Engine) View() View {
	e.mu.Lock()
	v := View{State: e.state.copy(), Status: "ready", Channels: slices.Sorted(maps.Keys(e.channels)), Events: slices.Clone(events), Scopes: slices.Clone(scopes), Templates: templates(), At: e.last}
	if e.degraded {
		v.Status = "storage_error"
	}
	e.mu.Unlock()
	for id, r := range v.Rules {
		r.Channels = slices.Clone(r.Channels)
		v.Rules[id] = r
	}
	for id, a := range v.Active {
		r := v.Rules[a.RuleID]
		a.Guide = e.links.guide(e.product, a, a.Last, &r)
		v.Active[id] = a
	}
	for i := range v.History {
		v.History[i].Failed = slices.Clone(v.History[i].Failed)
		// 当前规则可能已被修改或删除，不用新阈值解释旧记录。
		v.History[i].Guide = e.links.guide(e.product, v.History[i].Incident, v.History[i].At, nil)
	}
	slices.Reverse(v.History)
	return v
}

func (s *State) record(a Incident, now int64, action, delivery string) Record {
	s.Sequence++
	r := Record{Incident: a, Seq: s.Sequence, At: now, Action: action, Delivery: delivery}
	if len(s.History) >= maxRecords {
		s.History = s.History[1:]
	}
	s.History = append(s.History, r)
	return r
}

func (e *Engine) Apply(c Change, now int64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.state.copy()
	if c.Expected == nil || *c.Expected != s.Revision {
		return fmt.Errorf("alert revision changed, refresh first")
	}
	switch c.Op {
	case "save", "delete":
		id := c.ID
		if c.Op == "save" {
			if c.Rule == nil || id != "" {
				return fmt.Errorf("expected a rule")
			}
			r := *c.Rule
			id = r.ID
			r.Channels = slices.Clone(r.Channels)
			for _, name := range r.Channels {
				if e.channels[name].Name == "" {
					return fmt.Errorf("unknown alert channel")
				}
			}
			s.Rules[id] = r
		} else {
			if _, ok := s.Rules[id]; !ok {
				return fmt.Errorf("unknown rule")
			}
			delete(s.Rules, id)
			delete(s.Silence, id)
		}
		if err := validate(s.Rules); err != nil {
			return err
		}
		for k, a := range s.Active {
			if a.RuleID == id {
				s.record(a, now, "cancelled", "local")
				delete(s.Active, k)
			}
		}
		s.record(Incident{RuleID: id}, now, c.Op, "local")
	case "silence":
		if _, ok := s.Rules[c.ID]; !ok || c.Until != 0 && (c.Until <= now || c.Until-now > 30*86400) {
			return fmt.Errorf("invalid rule or silence period")
		}
		if c.Until == 0 {
			delete(s.Silence, c.ID)
		} else {
			s.Silence[c.ID] = c.Until
		}
		s.record(Incident{RuleID: c.ID}, now, map[bool]string{true: "resume", false: "silence"}[c.Until == 0], "local")
	case "ack", "close":
		found := false
		for k, a := range s.Active {
			if a.ID != c.IncidentID || a.Fired == 0 {
				continue
			}
			if c.Op == "close" {
				if !a.Missing {
					return fmt.Errorf("only missing incidents can be closed")
				}
				delete(s.Active, k)
			} else {
				a.Ack = now
				s.Active[k] = a
			}
			s.record(a, now, c.Op, "local")
			found = true
			break
		}
		if !found {
			return fmt.Errorf("incident is no longer active")
		}
	default:
		return fmt.Errorf("invalid alert action")
	}
	s.Revision++
	if err := e.file.Write(&s); err != nil {
		e.degraded = true
		return fmt.Errorf("alert storage unavailable")
	}
	e.state = s
	e.degraded = false
	return nil
}

func (s *State) suppress(r Rule, resource string, now int64) string {
	if s.Silence[r.ID] > now {
		return "silenced"
	}
	if r.InhibitBy != "" {
		for _, target := range []string{resource, "cluster/total"} {
			if parent := s.Active[r.InhibitBy+"/"+target]; parent.Fired > 0 && parent.Last == now && !parent.Missing {
				return "inhibited"
			}
		}
	}
	return ""
}

func (e *Engine) notify(a Incident, at int64, kind string, r Rule) {
	s := &e.state
	status := "local"
	if a.Suppressed != "" {
		status = a.Suppressed
	} else if len(r.Channels) > 0 {
		status = "queued"
	}
	record := s.record(a, at, kind, status)
	if status != "queued" {
		return
	}
	record.Guide = e.links.guide(e.product, a, at, &r)
	select {
	case e.queue <- delivery{record, r.Channels}:
	default:
		s.History[len(s.History)-1].Delivery = "dropped"
		e.fullQueue.Add(1)
		s.Dropped++
	}
}

// 仅在配额不足时，按最后采到的时间归档已经消失的临时资源。
// 缺测不代表恢复。保留常驻资源、明确指定的资源及本帧重新出现的资源。
func (e *Engine) archiveCandidates(f *monitor.Frame) []string {
	s := &e.state
	keys := make([]string, 0)
	for k, a := range s.Active {
		r := s.Rules[a.RuleID]
		if !a.Missing || f.At-a.Last <= 2*e.period || r.Resource != "" || (r.Scope != "migration" && r.Scope != "error") {
			continue
		}
		if _, present := f.Values[a.Resource]; !present {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(s.Active[a].Last, s.Active[b].Last), cmp.Compare(a, b))
	})
	return keys
}

// 分两步计算，先确定全部触发和恢复的实例，再计算抑制关系，避免规则顺序影响结果。
func (e *Engine) Observe(f *monitor.Frame) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f.At <= e.last {
		return
	}
	s := &e.state
	e.last = f.At
	before, drop, live := s.Sequence, s.Dropped, len(s.Active)
	var recovered []Incident
	var candidates []string
	resources := slices.Sorted(maps.Keys(f.Values))
	ids := slices.Sorted(maps.Keys(s.Rules))
	for _, id := range ids {
		r := s.Rules[id]
		if r.Disabled || r.Event != "" {
			continue
		}
		for _, target := range resources {
			if !strings.HasPrefix(target, r.Scope+"/") || (r.Resource != "" && target != r.Resource) {
				continue
			}
			v, ok := f.Values[target][r.Metric]
			if !ok || strings.HasPrefix(r.Metric, "key_") && f.Values["cluster/total"]["slot_data_stable"] != 1 {
				continue
			}
			k := id + "/" + target
			a, known := s.Active[k]
			if !r.matches(v) {
				if known {
					delete(s.Active, k)
					if a.Fired != 0 {
						a.Value = v
						a.Last = f.At
						a.Missing = false
						recovered = append(recovered, a)
					}
				}
				continue
			}
			if !known {
				if len(s.Active) >= maxActive {
					if candidates == nil {
						candidates = e.archiveCandidates(f)
					}
					if len(candidates) == 0 {
						s.Dropped++
						continue
					}
					old := candidates[0]
					candidates = candidates[1:]
					s.record(s.Active[old], f.At, "archived", "local")
					delete(s.Active, old)
				}
				s.Sequence++
				a = Incident{ID: s.Sequence, RuleID: id, Resource: target, Metric: r.Metric, Severity: r.Severity, Since: f.At}
			}
			if a.Fired == 0 && f.At-a.Last > 2*e.period {
				a.Since = f.At
			}
			a.Value = v
			a.Last = f.At
			a.Missing = false
			if a.Fired == 0 && f.At-a.Since >= r.For {
				a.Fired = f.At
			}
			s.Active[k] = a
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.Active)) {
		a := s.Active[k]
		if a.Last != f.At {
			if a.Fired == 0 {
				delete(s.Active, k)
			} else {
				a.Missing = true
				s.Active[k] = a
			}
			continue
		}
		if a.Fired == 0 {
			continue
		}
		r := s.Rules[a.RuleID]
		a.Suppressed = s.suppress(r, a.Resource, f.At)
		if a.Ack == 0 && (a.Notified == 0 || r.Repeat > 0 && f.At-a.Notified >= r.Repeat) {
			kind := "firing"
			if a.Notified != 0 {
				kind = "repeat"
			}
			if a.Suppressed == "" {
				a.Notified = f.At
				e.notify(a, f.At, kind, r)
			} else if a.Fired == f.At {
				s.record(a, f.At, kind, a.Suppressed)
			}
		}
		s.Active[k] = a
	}
	for _, a := range recovered {
		r := s.Rules[a.RuleID]
		a.Suppressed = s.suppress(r, a.Resource, f.At)
		if a.Notified == 0 {
			s.record(a, f.At, "resolved", "local")
		} else {
			e.notify(a, f.At, "resolved", r)
		}
	}
	for _, event := range f.Events {
		for _, id := range ids {
			r := s.Rules[id]
			if r.Disabled || r.Event == "" || r.Event != event.Kind || r.Resource != "" && r.Resource != event.Resource {
				continue
			}
			a := Incident{RuleID: id, Resource: event.Resource, Severity: r.Severity, Metric: event.Kind, Fired: event.At, Since: event.At, Last: event.At, Suppressed: s.suppress(r, event.Resource, f.At)}
			e.notify(a, f.At, "event", r)
		}
	}
	if live != 0 || s.Sequence != before || drop != s.Dropped || e.degraded {
		e.degraded = e.file.Write(s) != nil
	}
}

func (e *Engine) Revision() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.Revision
}
