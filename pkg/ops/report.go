package ops

import (
	"maps"
	"slices"

	"github.com/realli07kkk/kibikv/pkg/models"
)

type WindowView struct {
	Run
	Availability string `json:"file_status,omitempty"`
}
type SharedReport struct {
	Snapshot
	Shared      bool                   `json:"shared"`
	Definitions map[string]*Definition `json:"definitions"`
	Windows     []WindowView           `json:"windows"`
	Import      *ImportRecord          `json:"imported,omitempty"`
}

func (w *Shared) Report(t models.Term, limit int) *SharedReport {
	v := &SharedReport{Snapshot: w.Snapshot(limit), Shared: true, Definitions: w.Definitions, Windows: []WindowView{}, Import: w.Imported}
	for _, key := range slices.Sorted(maps.Keys(w.Runs)) {
		r := w.Runs[key]
		x := WindowView{Run: *r}
		if r.ArchiveID != "" {
			x.Availability = "origin_only"
			if r.Node == t.NodeID {
				x.Availability = "verification_required"
				if r.Boot == t.BootID && r.Artifact != nil {
					x.Availability = "verified_at_completion"
				}
			}
		}
		v.Windows = append(v.Windows, x)
	}
	return v
}

// 只输出接管时需要检查的信息。没有原主机与进程记录时绝不把异机 PID 当作本机进程。
type Restriction struct {
	ID         string `json:"id"`
	Reason     string `json:"reason"`
	FileStatus string `json:"file_status,omitempty"`
}

func (l *Ledger) Restrictions(epoch int64) []Restriction {
	var list []Restriction
	for _, id := range slices.Sorted(maps.Keys(l.Entries)) {
		r := l.Entries[id]
		if !r.NeedsReview(epoch) {
			continue
		}
		x := Restriction{ID: id, Reason: "target_receipts_required"}
		switch r.Kind {
		case Migration:
			x.Reason = "worker_and_destination_unverified"
			x.FileStatus = "origin_only"
		case PITR:
			x.Reason = "maintenance_and_files_unverified"
			x.FileStatus = "origin_only"
		case Rollout:
			x.Reason = "deployment_and_boot_unverified"
		}
		if x.FileStatus != "" && r.OriginNode == "" {
			x.FileStatus = "origin_unknown"
		}
		list = append(list, x)
	}
	return list
}
