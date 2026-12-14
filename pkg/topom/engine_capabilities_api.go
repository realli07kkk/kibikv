package topom

import (
	stdcontext "context"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type capabilityView struct {
	Version         string            `json:"version"`
	Strict          bool              `json:"strict"`
	Databases       int               `json:"databases"`
	Expected        int               `json:"expected"`
	Reference       string            `json:"reference"`
	ReferenceStatus string            `json:"reference_status"`
	Topology        string            `json:"topology"`
	Nodes           []*nodeCapability `json:"nodes"`
	Next            int               `json:"next,omitempty"`
}

func (s *Topom) inspectCapabilities(ctx stdcontext.Context, group, offset int, topology string) (*capabilityView, error) {
	if !s.capabilityMu.TryLock() {
		return nil, fmt.Errorf("engine inspection busy")
	}
	defer s.capabilityMu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	if group < 0 || group != 0 && snap.group[group] == nil || offset < 0 {
		return nil, fmt.Errorf("invalid capabilities selection")
	}
	commands, e := engineCommands()
	if e != nil {
		return nil, e
	}
	out := &capabilityView{Version: embeddedValkeyVersion, Strict: s.config.ValkeyStrictAdmissionEnabled,
		Databases: s.config.ValkeyAdmissionDatabases, Expected: len(commands), Topology: topologyDigest(snap), Nodes: []*nodeCapability{}}
	if offset > 0 && topology != out.Topology {
		return nil, fmt.Errorf("topology changed, inspect again")
	}
	nodes := engineNodes(snap)
	selected := nodes[:0]
	for _, node := range nodes {
		if group == 0 || node.Group == group {
			selected = append(selected, node)
		}
	}
	if offset > 0 && offset >= len(selected) {
		return nil, fmt.Errorf("invalid capabilities offset")
	}
	if len(selected) == 0 {
		return out, nil
	}
	if selected[0].Index != 0 {
		return nil, fmt.Errorf("primary missing from topology")
	}
	out.Reference = selected[0].Address
	end := min(len(selected), offset+32)
	if end < len(selected) {
		out.Next = end
	}
	page := selected[offset:end]
	if offset > 0 {
		page = append([]engineNode{selected[0]}, page...)
	}
	rows := make([]*nodeCapability, len(page))
	for i, n := range page {
		rows[i] = &nodeCapability{engineNode: n, Status: "unavailable"}
	}
	engineParallel(ctx, len(page), 4, func(i int) {
		n := page[i]
		c, e := s.engineClient(ctx, n.Address, 3*time.Second)
		if e != nil {
			return
		}
		defer c.Close()
		info, e := c.Info()
		if e != nil {
			return
		}
		_, err := c.SlotsInfo()
		v := s.nodeCapabilities(c, info, err == nil, true)
		v.engineNode = n
		rows[i] = v
	})
	if topologyDigest(s.topo.Load()) != out.Topology {
		return nil, fmt.Errorf("topology changed, inspect again")
	}
	out.ReferenceStatus = rows[0].Status
	for _, row := range rows {
		row.compare(rows[0])
	}
	if offset > 0 {
		rows = rows[1:]
	}
	out.Nodes = rows
	return out, nil
}

func (a *apiServer) GroupCapabilities(w http.ResponseWriter, r *http.Request) {
	if !a.engineRequest(w, r, nil, 0) {
		return
	}
	query := r.URL.Query()
	parse := func(key string) int {
		if !query.Has(key) {
			return 0
		}
		n, e := strconv.ParseInt(query.Get(key), 10, 32)
		if len(query[key]) != 1 || e != nil || n < 0 {
			return -1
		}
		return int(n)
	}
	ctx, cancel := stdcontext.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, e := a.topom.inspectCapabilities(ctx, parse("group"), parse("offset"), query.Get("topology"))
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
