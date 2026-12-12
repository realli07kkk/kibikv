package topom

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type rdbChoice struct {
	Group int    `json:"group"`
	Job   string `json:"job"`
}
type rdbJobInfo struct {
	IndexStatus string `json:"index_status,omitempty"`
	rdbChoice
	Source     string `json:"source"`
	Origin     string `json:"origin"`
	Status     string `json:"status"`
	At         int64  `json:"snapshot_at,omitempty"`
	Created    int64  `json:"created_at"`
	Parsed     int64  `json:"analyzed_at,omitempty"`
	Keys       int64  `json:"keys"`
	Size       int64  `json:"size"`
	Persistent int64  `json:"persistent"`
	Truncated  bool   `json:"truncated"`
}
type rdbCatalogGroup struct {
	ID      int    `json:"id"`
	Primary string `json:"primary,omitempty"`
}
type rdbCatalog struct {
	IndexBudget int64             `json:"index_budget"`
	IndexUsed   int64             `json:"index_used"`
	Groups      []rdbCatalogGroup `json:"groups"`
	Jobs        []rdbJobInfo      `json:"jobs"`
	Remote      bool              `json:"remote"`
	Retained    int               `json:"retained"`
}

// 调用方持有任务锁，或已确认任务成功结束且结果只读。
func (j *RDBAnalysisJob) info(topology string) rdbJobInfo {
	v := rdbJobInfo{IndexStatus: j.IndexStatus, rdbChoice: rdbChoice{Group: j.SourceGroup, Job: j.ID}, Source: j.Source, Status: j.Status, At: j.SnapshotAt, Created: j.CreatedAt.Unix(), Keys: j.ObjectsRead, Size: j.TotalSize, Truncated: j.Truncated}
	if j.profile != nil {
		v.Parsed = j.profile.at.Unix()
		v.Persistent = j.profile.ttl[0].KeyCount
	}
	switch {
	case j.SourceGroup == 0:
		v.Origin = "manual"
	case j.origin.topology != topology:
		v.Origin = "changed"
	case !j.origin.primary:
		v.Origin = "replica"
	default:
		v.Origin = "primary"
	}
	return v
}
func (m *RDBAnalysisManager) catalog(snap *topoSnapshot, remote bool) rdbCatalog {
	v := rdbCatalog{IndexBudget: m.budget.Limit, IndexUsed: m.budget.Used(), Remote: remote, Retained: m.maxRetained}
	for _, g := range models.SortGroup(snap.group) {
		x := rdbCatalogGroup{ID: g.Id}
		if len(g.Servers) > 0 {
			x.Primary = g.Servers[0].Addr
		}
		v.Groups = append(v.Groups, x)
	}
	digest := topologyDigest(snap)
	m.mu.Lock()
	for _, j := range m.jobs {
		j.mu.Lock()
		v.Jobs = append(v.Jobs, j.info(digest))
		j.mu.Unlock()
	}
	m.mu.Unlock()
	slices.SortFunc(v.Jobs, func(a, b rdbJobInfo) int { return cmp.Compare(b.Job, a.Job) })
	return v
}

type rdbMember struct {
	group int
	job   *RDBAnalysisJob
}

func compatibleRDB(a, b RDBAnalysisOptions) bool {
	return a.Regex == b.Regex && a.IncludeExpired == b.IncludeExpired && a.MaxDepth == b.MaxDepth && slices.Equal(a.PrefixSeparators, b.PrefixSeparators)
}

// 只引用已完成任务的不可变结果，清理或淘汰不会影响一次计算，也不需在聚合期间占用管理器锁。
func (m *RDBAnalysisManager) selectRDB(choices []rdbChoice) ([]rdbMember, error) {
	if len(choices) == 0 || len(choices) > models.MaxGroupId {
		return nil, fmt.Errorf("select at least one group and one job per group")
	}
	seen := map[string]bool{}
	groups := map[int]bool{}
	out := make([]rdbMember, 0, len(choices))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range choices {
		if c.Group < 1 || c.Group > models.MaxGroupId || groups[c.Group] || seen[c.Job] {
			return nil, fmt.Errorf("invalid or repeated group or job")
		}
		groups[c.Group], seen[c.Job] = true, true
		j := m.jobs[c.Job]
		if j == nil {
			return nil, fmt.Errorf("group %d job is missing, refresh catalog", c.Group)
		}
		j.mu.Lock()
		ready := j.Status == RDBAnalysisStatusDone && j.profile != nil
		j.mu.Unlock()
		if !ready {
			return nil, fmt.Errorf("group %d requires a completed analysis", c.Group)
		}
		if j.SourceGroup != 0 && j.SourceGroup != c.Group {
			return nil, fmt.Errorf("group %d does not match job source", c.Group)
		}
		if len(out) > 0 && !compatibleRDB(j.Options, out[0].job.Options) {
			return nil, fmt.Errorf("group %d has different filters or prefix settings", c.Group)
		}
		out = append(out, rdbMember{group: c.Group, job: j})
	}
	slices.SortFunc(out, func(a, b rdbMember) int { return cmp.Compare(a.group, b.group) })
	return out, nil
}

type rdbAggregateReport struct {
	Groups       []rdbJobInfo          `json:"groups"`
	Missing      []int                 `json:"missing"`
	External     []int                 `json:"external"`
	AllPrimaries bool                  `json:"all_primaries"`
	Options      RDBAnalysisOptions    `json:"options"`
	Skew         *int64                `json:"skew_seconds"`
	Keys         int64                 `json:"keys"`
	Size         int64                 `json:"size"`
	TTL          []RDBAnalysisSummary  `json:"ttl"`
	Types        []RDBAnalysisSummary  `json:"types"`
	Prefixes     []RDBAnalysisSummary  `json:"prefixes"`
	BigKeys      []RDBAnalysisKeyEntry `json:"big_keys"`
	Longest      []rdbElement          `json:"longest"`
	Truncated    bool                  `json:"truncated"`
}

func mergeRDBSummary(dst map[string]RDBAnalysisSummary, x RDBAnalysisSummary) {
	prev := dst[x.Name]
	x.KeyCount += prev.KeyCount
	x.Size += prev.Size
	dst[x.Name] = x
}

func rankRDBSummary(data map[string]RDBAnalysisSummary, limit int) []RDBAnalysisSummary {
	list := slices.Collect(maps.Values(data))
	slices.SortFunc(list, func(a, b RDBAnalysisSummary) int {
		if a.Size != b.Size {
			return cmp.Compare(b.Size, a.Size)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	list = slices.Clone(list[:min(len(list), limit)])
	for i := range list {
		list[i] = exportRDBAnalysisSummary(&list[i])
	}
	return list
}

func aggregateRDB(rows []rdbMember, snap *topoSnapshot) *rdbAggregateReport {
	digest := topologyDigest(snap)
	v := &rdbAggregateReport{AllPrimaries: true, Options: rows[0].job.Options}
	v.Options.TopN = min(100, v.Options.TopN)
	for _, r := range rows {
		v.Options.TopN = min(v.Options.TopN, r.job.Options.TopN)
	}
	big := newRDBAnalysisTopKeys(v.Options.TopN, true)
	var seq, first, last int64
	sum := newRDBProfile(time.Now())
	prefixes := map[string]RDBAnalysisSummary{}
	types := map[string]RDBAnalysisSummary{}
	present := map[int]bool{}
	prefixBytes := 0
	known := true
	for _, r := range rows {
		present[r.group] = true
		j := r.job
		info := j.info(digest)
		info.Group = r.group
		v.Groups = append(v.Groups, info)
		if snap.group[r.group] == nil {
			v.External = append(v.External, r.group)
		}
		v.AllPrimaries = v.AllPrimaries && info.Origin == "primary"
		if info.At <= 0 || info.At > info.Parsed+60 {
			known = false
		}
		if first == 0 || first > info.At {
			first = info.At
		}
		last = max(last, info.At)
		v.Truncated = v.Truncated || j.Truncated
		v.Keys += j.ObjectsRead
		v.Size += j.TotalSize
		for i, x := range j.profile.ttl {
			sum.ttl[i].KeyCount += x.KeyCount
			sum.ttl[i].Size += x.Size
		}
		for _, x := range j.profile.longest {
			x.Group = r.group
			sum.consider(x)
		}
		for _, x := range j.TopBigKeys {
			x.Group = r.group
			seq++
			big.add(x, seq)
		}
		for _, x := range j.TypeSummary {
			mergeRDBSummary(types, x)
		}
		for _, x := range j.profile.prefixes {
			if _, ok := prefixes[x.Name]; !ok {
				if len(prefixes) >= 4*rdbAnalysisMaxPrefixes || prefixBytes+len(x.Name) > 4*rdbAnalysisMaxPrefixBytes {
					v.Truncated = true
					continue
				}
				prefixBytes += len(x.Name)
			}
			mergeRDBSummary(prefixes, x)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(snap.group)) {
		if !present[id] {
			v.Missing = append(v.Missing, id)
		}
	}
	v.AllPrimaries = v.AllPrimaries && len(v.Missing) == 0 && len(v.External) == 0
	if known {
		skew := last - first
		v.Skew = &skew
	}
	for i := range sum.ttl {
		v.TTL = append(v.TTL, exportRDBAnalysisSummary(&sum.ttl[i]))
	}
	for _, k := range slices.Sorted(maps.Keys(sum.longest)) {
		v.Longest = append(v.Longest, sum.longest[k])
	}
	v.BigKeys = big.export()
	v.Types = rankRDBSummary(types, len(types))
	v.Prefixes = rankRDBSummary(prefixes, v.Options.TopN)
	return v
}

func (a *apiServer) rdbReporting(w http.ResponseWriter, r *http.Request, query any, report func(*RDBAnalysisManager, *topoSnapshot) (any, error)) {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	m, e := a.rdbAnalysisManager()
	if e != nil {
		a.writeError(w, e)
		return
	}
	if query != nil {
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if e != nil || httpx.DecodeStrictJSON(b, query) != nil {
			a.writeError(w, fmt.Errorf("invalid RDB report request"))
			return
		}
		if !m.reporting.TryLock() {
			a.writeError(w, fmt.Errorf("RDB report busy"))
			return
		}
		defer m.reporting.Unlock()
	}
	snap, e := a.topom.readTopoSnapshot()
	if e != nil {
		a.writeError(w, e)
		return
	}
	v, e := report(m, snap)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}

func (a *apiServer) RDBCatalog(w http.ResponseWriter, r *http.Request) {
	a.rdbReporting(w, r, nil, func(m *RDBAnalysisManager, snap *topoSnapshot) (any, error) {
		return m.catalog(snap, a.topom.config.RDBAnalysisRemoteFetchEnabled), nil
	})
}

func (a *apiServer) RDBAggregate(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Jobs []rdbChoice `json:"jobs"`
	}
	a.rdbReporting(w, r, &q, func(m *RDBAnalysisManager, snap *topoSnapshot) (any, error) {
		rows, e := m.selectRDB(q.Jobs)
		if e != nil {
			return nil, e
		}
		return aggregateRDB(rows, snap), nil
	})
}
