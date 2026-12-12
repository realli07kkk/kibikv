package ops

import (
	"cmp"
	"maps"
	"slices"
)

// Observation 只保留源任务的固定字段。原始错误、迁移端点、目录和键值不得进入聚合视图。
type Observation struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	State    string `json:"state"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Progress int    `json:"progress"`
	Detail   string `json:"detail"`
	Terminal bool   `json:"terminal"`
}

func (o Observation) key() string { return o.Kind + "/" + o.ID }

// Observe 定期提交全部仍可见的源任务。消失的进行中任务不推断成功。
func (q *Queue) Observe(rows []Observation, now int64) { q.observe(rows, now, true) }
func (q *Queue) Record(o Observation)                  { q.observe([]Observation{o}, o.Updated, false) }
func (q *Queue) observe(rows []Observation, now int64, full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.broken || q.stopped {
		return
	}
	next := q.data
	next.Observed = maps.Clone(next.Observed)
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		key := row.key()
		seen[key] = true
		if old, ok := next.Observed[key]; ok && old.State == row.State && old.Progress == row.Progress && old.Detail == row.Detail && old.Terminal == row.Terminal {
			continue
		}
		next.Observed[key] = row
	}
	for key, row := range next.Observed {
		if full && !row.Terminal && !seen[key] {
			row.State = Review
			row.Terminal = true
			row.Updated = now
			next.Observed[key] = row
		}
	}
	if len(next.Observed) > maxJobs {
		items := slices.Collect(maps.Values(next.Observed))
		slices.SortFunc(items, func(a, b Observation) int {
			if a.Terminal != b.Terminal {
				if a.Terminal {
					return 1
				}
				return -1
			}
			if n := cmp.Compare(b.Updated, a.Updated); n != 0 {
				return n
			}
			return cmp.Compare(a.key(), b.key())
		})
		for _, row := range items[maxJobs:] {
			delete(next.Observed, row.key())
		}
	}
	old := q.data.Observed
	if maps.Equal(old, next.Observed) || q.save(next) != nil {
		return
	}
	for k, row := range next.Observed {
		// 初次载入历史记录时避免重复通知。
		if before, ok := old[k]; row.Terminal && ((ok && !before.Terminal) || (!ok && row.Created >= now-1)) {
			q.event(row.Kind, row.ID, row.State)
		}
	}
}
