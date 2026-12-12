package topom

import (
	stdcontext "context"
	"fmt"
	"net/http"

	rdbmodel "github.com/hdt3213/rdb/model"
	"github.com/realli07kkk/kibikv/pkg/rdbdiff"
)

type rdbIndexBuilder struct {
	index  *rdbdiff.Index
	status string
}

func (b *rdbIndexBuilder) start(m *RDBAnalysisManager) {
	if m.budget.Limit <= 0 {
		b.status = "disabled"
		return
	}
	var e error
	b.index, e = rdbdiff.New(m.workspace, &m.budget)
	if e != nil {
		b.fail(e)
	}
}
func (b *rdbIndexBuilder) close() {
	b.index.Close()
	b.index = nil
}
func (b *rdbIndexBuilder) fail(e error) {
	b.close()
	b.status = "unavailable"
	if e == rdbdiff.ErrLimit {
		b.status = "limit"
	}
}
func (b *rdbIndexBuilder) add(o rdbmodel.RedisObject) {
	if e := b.index.Add(o.GetDBIndex(), o.GetKey(), o.GetType(), int64(o.GetSize())); e != nil {
		b.fail(e)
	}
}

func (b *rdbIndexBuilder) publish(ctx stdcontext.Context, m *RDBAnalysisManager, j *RDBAnalysisJob) {
	if b.index != nil {
		if e := b.index.Seal(); e != nil {
			b.fail(e)
		} else {
			b.status = "ready"
		}
	}
	// 与管理器关闭串行。失败、取消、超额时不发布部分索引。
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.IndexStatus = b.status
	j.index = b.index
	b.index = nil
}
func (j *RDBAnalysisJob) closeIndex() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.index.Close()
}

type rdbTrendPoint struct {
	Groups []rdbJobInfo `json:"groups"`
	Keys   int64        `json:"keys"`
	Size   int64        `json:"size"`
	First  int64        `json:"first,omitempty"`
	Last   int64        `json:"last,omitempty"`
	Change int64        `json:"change"`
	PerDay *float64     `json:"per_day,omitempty"`
}
type rdbComparison struct {
	Points    []rdbTrendPoint    `json:"points"`
	Change    int64              `json:"change"`
	KeyChange int64              `json:"key_change"`
	Ordered   bool               `json:"ordered"`
	Options   RDBAnalysisOptions `json:"options"`
	Diff      *rdbdiff.Diff      `json:"diff,omitempty"`
	Reason    string             `json:"reason,omitempty"`
}
type rdbCompareRequest struct {
	Series [][]rdbChoice `json:"series"`
	Limit  int           `json:"limit"`
}

func rdbPoint(rows []rdbMember, digest string) rdbTrendPoint {
	v := rdbTrendPoint{}
	known := true
	for _, r := range rows {
		g := r.job.info(digest)
		g.Group = r.group
		v.Groups = append(v.Groups, g)
		v.Keys += g.Keys
		v.Size += g.Size
		if g.At <= 0 || g.At > g.Parsed+60 {
			known = false
		}
		if v.First == 0 || g.At < v.First {
			v.First = g.At
		}
		v.Last = max(v.Last, g.At)
	}
	if !known {
		v.First = 0
		v.Last = 0
	}
	return v
}

func (m *RDBAnalysisManager) compareRDB(ctx stdcontext.Context, q rdbCompareRequest, snap *topoSnapshot) (*rdbComparison, error) {
	if len(q.Series) < 2 || len(q.Series) > 16 || q.Limit < 0 || q.Limit > 100 {
		return nil, fmt.Errorf("select 2–16 snapshots and up to 100 results")
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	v := &rdbComparison{Ordered: true}
	digest := topologyDigest(snap)
	var before, after []rdbdiff.Source
	for i, choices := range q.Series {
		rows, e := m.selectRDB(choices)
		if e != nil {
			return nil, e
		}
		if i == 0 {
			v.Options = rows[0].job.Options
		} else {
			if !compatibleRDB(v.Options, rows[0].job.Options) {
				return nil, fmt.Errorf("use the same RDB filters and prefix settings for all snapshots")
			}
			prev := v.Points[i-1]
			if len(prev.Groups) != len(rows) {
				return nil, fmt.Errorf("group coverage differs between snapshots")
			}
			same := true
			for n, r := range rows {
				if r.group != prev.Groups[n].Group {
					return nil, fmt.Errorf("group coverage differs between snapshots")
				}
				same = same && r.job.ID == prev.Groups[n].Job
			}
			if same {
				return nil, fmt.Errorf("select different snapshots")
			}
		}
		point := rdbPoint(rows, digest)
		if i > 0 {
			prev := v.Points[i-1]
			point.Change = point.Size - prev.Size
			if prev.Last > 0 && point.First > prev.Last {
				rate := float64(point.Change) * 86400 / float64(point.Last-prev.Last)
				point.PerDay = &rate
			} else {
				v.Ordered = false
			}
		}
		v.Points = append(v.Points, point)
		if i == 0 || i == len(q.Series)-1 {
			for _, r := range rows {
				if r.job.index == nil {
					v.Reason = "index_required"
				}
				x := rdbdiff.Source{Group: r.group, Index: r.job.index}
				if i == 0 {
					before = append(before, x)
				} else {
					after = append(after, x)
				}
			}
		}
	}
	last := v.Points[len(v.Points)-1]
	v.Change = last.Size - v.Points[0].Size
	v.KeyChange = last.Keys - v.Points[0].Keys
	if v.Reason == "" {
		d, e := rdbdiff.Compare(ctx, before, after, q.Limit)
		if e != nil {
			return nil, e
		}
		v.Diff = d
	}
	return v, nil
}

func (a *apiServer) RDBCompare(w http.ResponseWriter, r *http.Request) {
	var q rdbCompareRequest
	a.rdbReporting(w, r, &q, func(m *RDBAnalysisManager, snap *topoSnapshot) (any, error) {
		return m.compareRDB(r.Context(), q, snap)
	})
}
