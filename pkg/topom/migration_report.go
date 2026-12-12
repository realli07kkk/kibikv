package topom

import (
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
)

// 导出的摘要使用白名单，不包含凭据、日志、原始 reader、路径或键样例。
// 偏移用十进制字符串，避免浏览器将超过 2^53 的值舍入。
type migrationCheckpoint struct {
	Shard     int    `json:"shard"`
	History   string `json:"history"`
	Received  string `json:"received"`
	Parsed    string `json:"parsed"`
	Applied   string `json:"applied"`
	Cutover   string `json:"cutover,omitempty"`
	Confirmed bool   `json:"confirmed"`
}
type migrationReport struct {
	ID             string                `json:"id"`
	Mode           string                `json:"mode"`
	State          string                `json:"state"`
	AsOf           time.Time             `json:"as_of"`
	Updated        time.Time             `json:"updated"`
	Started        *time.Time            `json:"started,omitempty"`
	Finished       *time.Time            `json:"finished,omitempty"`
	Exit           *int                  `json:"exit_code,omitempty"`
	ElapsedSeconds float64               `json:"elapsed_seconds"`
	Stats          DataMigrationStats    `json:"stats"`
	Limit          int                   `json:"reconnect_limit_per_shard"`
	Checkpoints    []migrationCheckpoint `json:"checkpoints"`
	CheckState     string                `json:"check_state"`
	CheckTime      int64                 `json:"check_time,omitempty"`
	Equal          int64                 `json:"equal"`
	Different      int64                 `json:"different"`
	Uncertain      int64                 `json:"uncertain"`
	Tolerance      int64                 `json:"ttl_tolerance_ms"`
	Checks         map[string]bool       `json:"checks"`
	Manual         []string              `json:"manual"`
	Recovery       string                `json:"recovery"`
}

func (m *DataMigrationManager) report(id string) (*migrationReport, error) {
	t, err := m.task(id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	j, v := t.snapshot(), t.check
	m.mu.Unlock()
	r := &migrationReport{ID: j.ID, Mode: j.Mode, State: j.State, AsOf: time.Now(), Updated: j.UpdatedAt, Started: j.StartedAt, Finished: j.FinishedAt, Exit: j.ExitCode,
		Stats: j.Stats, Limit: j.SourceReconnectAttempts, CheckState: "none", Checkpoints: []migrationCheckpoint{},
		Checks: make(map[string]bool), Manual: []string{"freeze", "backup", "scope", "sample", "rollback"}, Recovery: "disabled"}
	if j.StartedAt != nil {
		end := r.AsOf
		if j.FinishedAt != nil {
			end = *j.FinishedAt
		}
		r.ElapsedSeconds = max(0, end.Sub(*j.StartedAt).Seconds())
	}
	sync := j.Mode == migration.ModeSync
	stats := j.Stats
	r.Checks["finished"] = j.FinishedAt != nil && j.Error == "" && j.ExitCode != nil && *j.ExitCode == 0 &&
		(sync && j.State == DataMigrationStateStopped || !sync && j.State == DataMigrationStateSucceeded)
	r.Checks["drained"] = stats.Shards > 0 && stats.Consistent && stats.ConsistentShards == stats.Shards && stats.PendingEntries == 0 && !stats.Stale && stats.Recovering == 0 &&
		stats.MisplacedKeys == 0 && stats.ExtraKeys == 0
	if sync {
		if j.SourceReconnectAttempts > 0 {
			r.Recovery = "live_only"
		}
		readers := dataMigrationReaderStats(j.Reader)
		all := len(readers) > 0 && len(readers) == stats.Shards && stats.AofLagBytes != nil && *stats.AofLagBytes == 0
		for i, row := range readers {
			p := migrationCheckpoint{Shard: i + 1, History: row.ReplID, Received: strconv.FormatInt(row.AofReceivedOffset, 10), Parsed: strconv.FormatInt(row.AofSentOffset, 10), Applied: strconv.FormatInt(row.AofAppliedOffset, 10)}
			if row.CutoverOffset != nil {
				p.Cutover = strconv.FormatInt(*row.CutoverOffset, 10)
				p.Confirmed = !stats.Stale && !row.Recovering && row.RDBApplied && row.ReplID != "" && *row.CutoverOffset >= 0 && row.AofAppliedOffset >= *row.CutoverOffset &&
					row.AofReceivedOffset == row.AofSentOffset && row.AofSentOffset == row.AofAppliedOffset
			}
			all = all && p.Confirmed
			r.Checkpoints = append(r.Checkpoints, p)
		}
		r.Checks["offsets"] = all
	}
	if dataMigrationStateIsTerminal(j.State) {
		r.Recovery = "finished"
		if !r.Checks["finished"] || !r.Checks["drained"] || sync && !r.Checks["offsets"] {
			r.Recovery = "review"
		}
	}
	spec, e := migration.LoadSpec(filepath.Join(j.Dir, migration.SpecFileName))
	r.Checks["topology"] = e == nil && sameMigrationInputs(spec, j) && !m.topologyChanged(&dataMigrationTask{
		spec: spec, currentSource: j.CurrentSource, currentTarget: j.CurrentTarget})
	r.Checks["verification"] = false
	if v != nil {
		r.CheckState, r.CheckTime, r.Equal, r.Different, r.Uncertain, r.Tolerance = v.State, v.Updated, v.Equal, v.Different, v.Uncertain, v.Tolerance
		r.Checks["verification"] = v.AfterFinish && v.State == "equal" && v.Phase == "finish" && v.Error == "" && v.Equal > 0 && v.Different == 0 && v.Uncertain == 0 &&
			v.Source.Keys == v.Equal && v.Target.Keys == v.Equal && j.FinishedAt != nil && v.Started >= j.FinishedAt.Unix() && v.Updated >= v.Started
	}
	return r, nil
}

func (a *apiServer) DataMigrationReport(w http.ResponseWriter, r *http.Request) {
	m := a.checkManager(w, r)
	if m == nil {
		return
	}
	v, e := m.report(r.PathValue("id"))
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
