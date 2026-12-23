package topom

import (
	stdcontext "context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

func (s *Topom) backupTopology() (backup.Topology, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return backup.Topology{}, e
	}
	t := backup.Topology{Unstable: s.pendingSlotCount.Load() != 0, Slots: make([]int, models.MaxSlotNum)}
	for _, g := range models.SortGroup(snap.group) {
		group := backup.Group{ID: g.Id}
		for i, x := range g.Servers {
			if i == 0 {
				group.Primary = x.Addr
			} else {
				group.Replicas = append(group.Replicas, x.Addr)
			}
		}
		t.Groups = append(t.Groups, group)
		t.Unstable = t.Unstable || g.Promoting.State != "" || g.OutOfSync || g.PitrJobID != ""
	}
	for _, x := range snap.slots {
		if x == nil || x.Id < 0 || x.Id >= len(t.Slots) {
			continue
		}
		t.Slots[x.Id] = x.GroupId
		t.Unstable = t.Unstable || x.Action.State != ""
	}
	return t, nil
}

func (s *Topom) openBackups() {
	h := backup.Hooks{Coordinate: s.coordinatedSnapshot, Restore: s.restoreArchive, Topology: s.backupTopology, Persist: s.runPersistence, ConfirmFresh: s.confirmFreshSnapshot, Slot: func(k string) int { return int(proxy.Hash([]byte(k)) % models.MaxSlotNum) },
		Notify: func(v backup.Summary) {
			if v.Operation == "restore" || v.Operation == "preflight" {
				s.recordEvent("restore_"+v.State, clusterResource, v.ID+" "+v.Operation+" "+v.Error)
				return
			}
			kind := "backup_done"
			if v.State != "done" {
				kind = "backup_failed"
			}
			if v.OnlyGroup > 0 {
				kind = "persistence_done"
				if v.State != "done" {
					kind = "persistence_failed"
				}
				s.recordEvent(kind, fmt.Sprintf("group/%d", v.OnlyGroup), v.Operation+" "+v.State)
				return
			}
			s.recordEvent(kind, clusterResource, v.ID+" "+v.State)
		}}
	c := s.config
	if c.RDBAnalysisRemoteFetchEnabled && c.RDBAnalysisRemoteFetchAuth != "" {
		h.Remote = func(ctx stdcontext.Context, g backup.Group) (io.ReadCloser, int64, error) {
			target, e := s.verifyRDBAnalysisRemoteFetchServer(g.Primary)
			if e != nil || target.group != g.ID || !target.primary {
				return nil, 0, fmt.Errorf("backup primary changed")
			}
			file, e := s.rdbAnalysis.fetchLimitedRDB(ctx, target, c.BackupMaxFileBytes.Int64())
			if e != nil {
				return nil, 0, e
			}
			return file.body, file.size, nil
		}
	}
	m, e := backup.Open(c.Options, c.ProductName, h)
	if e != nil {
		log.Warnf("backup catalog unavailable, check local storage and configuration")
		return
	}
	s.backups.Store(m)
}

func (f *frameBuilder) backupMetrics(s *Topom) {
	if s.config == nil || !s.config.BackupEnabled {
		return
	}
	f.Set(clusterResource, "backup_unavailable", 1)
	if m := s.backups.Load(); m != nil {
		v := m.View(f.At)
		if v.Available {
			f.Set(clusterResource, "backup_unavailable", 0)
		}
		f.Set(clusterResource, "backup_missing", float64(len(v.Missing)))
		f.Set(clusterResource, "backup_stale", float64(len(v.Stale)+len(v.Unknown)))
		f.Set(clusterResource, "backup_used_bytes", float64(v.Used))
		if d := v.Readiness; d != nil {
			flag := func(name string, ok bool) {
				var x float64
				if ok {
					x = 1
				}
				f.Set(clusterResource, name, x)
			}
			f.Set(clusterResource, "backup_groups", float64(d.Groups))
			f.Set(clusterResource, "backup_fresh_groups", float64(d.Fresh))
			flag("backup_candidate", d.Point != nil)
			if q := d.Point; q != nil {
				f.Set(clusterResource, "backup_oldest_seconds", float64(q.Age))
				f.Set(clusterResource, "backup_skew_seconds", float64(q.Skew))
				flag("backup_coordinated", q.Coordinated)
				flag("backup_remote_manifest", q.Remote)
				flag("backup_readback", q.Readback > 0)
			}
			if v.RestoreEnabled {
				if age, ok := d.LastDrillAge(); ok {
					f.Set(clusterResource, "restore_age_seconds", age.Seconds())
				}
				if len(d.Drills) != 0 {
					flag("restore_last_success", d.Drills[0].State == "done")
				}
			}
		}
	}
}

func (a *apiServer) Backups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	t := a.topom
	m := t.backups.Load()
	id := r.PathValue("id")
	if m == nil {
		if r.Method == http.MethodGet && id == "" {
			v := backup.View{Enabled: t.config.BackupEnabled, Issue: "disabled"}
			if v.Enabled {
				v.Issue = "storage"
			}
			a.writeJSON(w, v)
			return
		}
		a.writeError(w, fmt.Errorf("backup service unavailable"))
		return
	}
	if r.Method == http.MethodPut {
		var q struct {
			Action   string `json:"action"`
			Group    int    `json:"group,omitempty"`
			Topology string `json:"topology_digest,omitempty"`
			Confirm  string `json:"confirm,omitempty"`
			ID       string `json:"id,omitempty"`
			Revision int64  `json:"revision,omitempty"`
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if e != nil || httpx.DecodeStrictJSON(b, &q) != nil {
			a.writeError(w, fmt.Errorf("invalid backup request"))
			return
		}
		if q.Action == "preflight" || q.Action == "restore" || q.Action == "stop_restore" {
			if q.Group != 0 || q.Revision != 0 {
				a.writeError(w, fmt.Errorf("unexpected restore options"))
				return
			}
			job, err := m.StartRestore(q.Action, q.ID, q.Topology, q.Confirm)
			if err != nil {
				a.writeError(w, err)
				return
			}
			a.writeJSON(w, job)
			return
		}
		var v backup.Summary
		if q.Action == "snapshot" || q.Action == "coordinated" || q.Action == "bgsave" || q.Action == "rewrite" {
			if q.ID != "" || q.Revision != 0 {
				a.writeError(w, fmt.Errorf("unexpected backup set reference"))
				return
			}
			v, e = m.StartPersistence(q.Action, q.Group, q.Topology, q.Confirm)
		} else if q.Group != 0 || q.Topology != "" || q.Confirm != "" {
			a.writeError(w, fmt.Errorf("unexpected persistence options"))
			return
		} else if q.Action == "collect" && q.ID == "" && q.Revision == 0 {
			v, e = m.Collect(false)
		} else {
			v, e = m.Run(q.Action, q.ID, q.Revision)
		}
		if e != nil {
			a.writeError(w, e)
			return
		}
		a.writeJSON(w, v)
		return
	}
	download := t.verifier != nil || t.config.BackupAllowLegacyDownload
	if id == "" {
		v := m.View(time.Now().Unix())
		v.Download = download
		if d := v.Readiness; d != nil {
			d.PITR = "disabled"
			if t.config.PitrEnabled {
				d.PITR = "unknown"
				if snap, err := t.readTopoSnapshot(); err == nil {
					if snap.sentinel != nil && len(snap.sentinel.Servers) > 0 {
						d.PITR = "sentinel"
					} else if d.TopologyStable {
						d.PITR = "check_local"
					}
				}
			}
		}
		a.writeJSON(w, v)
		return
	}
	if raw := r.PathValue("gid"); raw != "" {
		gid, e := strconv.Atoi(raw)
		if !download || e != nil || gid < 1 || gid > models.MaxGroupId {
			a.writeError(w, fmt.Errorf("backup download unavailable"))
			return
		}
		file, entry, e := m.Download(r.Context(), id, gid)
		if e != nil {
			a.writeError(w, e)
			return
		}
		defer file.Close()
		t.audit.Emit(audit.Record{Kind: "admin", Operation: "GET /api/topom/rdb-analysis/backups/download", User: audit.Actor(r), At: time.Now().UnixMilli(), DB: -1, Slot: -1, Outcome: "accepted", After: fmt.Sprintf("%s/group-%d", id, gid)})
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-group-%d.rdb\"", id, gid))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Codis-SHA256", entry.SHA256)
		if w.Header().Get("Content-Encoding") == "" {
			w.Header().Set("Content-Length", strconv.FormatInt(entry.Size, 10))
		}
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, file)
		}
		return
	}
	v, e := m.Detail(id)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
