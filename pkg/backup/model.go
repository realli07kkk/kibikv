// Package backup 管理已有 RDB 归档、可选的主动持久化和 S3 副本。
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

type Options struct {
	BackupCoordinatedEnabled        bool              `toml:"backup_coordinated_enabled" json:"backup_coordinated_enabled"`
	BackupCoordinatedMaxGroups      int               `toml:"backup_coordinated_max_groups" json:"backup_coordinated_max_groups"`
	BackupCoordinatedPause          timesize.Duration `toml:"backup_coordinated_pause" json:"backup_coordinated_pause"`
	BackupRestoreRequireCoordinated bool              `toml:"backup_restore_require_coordinated" json:"backup_restore_require_coordinated"`

	BackupRestoreEnabled         bool              `toml:"backup_restore_enabled" json:"backup_restore_enabled"`
	BackupRestoreSourceProduct   string            `toml:"backup_restore_source_product" json:"-"`
	BackupRestoreSourceDirectory string            `toml:"backup_restore_source_directory" json:"-"`
	BackupSnapshotEnabled        bool              `toml:"backup_snapshot_enabled" json:"backup_snapshot_enabled"`
	BackupScheduledSnapshot      bool              `toml:"backup_scheduled_snapshot" json:"backup_scheduled_snapshot"`
	BackupRewriteEnabled         bool              `toml:"backup_rewrite_enabled" json:"backup_rewrite_enabled"`
	BackupMaintenanceParallel    int               `toml:"backup_maintenance_parallel" json:"backup_maintenance_parallel"`
	BackupMaintenanceTimeout     timesize.Duration `toml:"backup_maintenance_timeout" json:"backup_maintenance_timeout"`
	BackupMaintenanceWindow      string            `toml:"backup_maintenance_window" json:"backup_maintenance_window"`
	BackupEnabled                bool              `toml:"backup_enabled" json:"backup_enabled"`
	BackupDirectory              string            `toml:"backup_directory" json:"-"`
	BackupSourceDirectory        string            `toml:"backup_source_directory" json:"-"`
	BackupS3ConfigFile           string            `toml:"backup_s3_config_file" json:"-"`
	BackupInterval               timesize.Duration `toml:"backup_interval" json:"backup_interval"`
	BackupStaleAfter             timesize.Duration `toml:"backup_stale_after" json:"backup_stale_after"`
	BackupRetentionDays          int               `toml:"backup_retention_days" json:"backup_retention_days"`
	BackupMaxFileBytes           bytesize.Int64    `toml:"backup_max_file_bytes" json:"backup_max_file_bytes"`
	BackupMaxBytes               bytesize.Int64    `toml:"backup_max_bytes" json:"backup_max_bytes"`
}

func (s Options) Validate() error {
	if s.BackupCoordinatedEnabled {
		pause := s.BackupCoordinatedPause.Duration()
		if !s.BackupEnabled || !s.BackupSnapshotEnabled || s.BackupCoordinatedMaxGroups < 1 || s.BackupCoordinatedMaxGroups > 64 ||
			pause < time.Second || pause > 30*time.Second || pause%time.Millisecond != 0 || s.BackupMaintenanceTimeout.Duration() <= pause {
			return fmt.Errorf("coordinated snapshot requires backup and snapshot permission, 1-64 groups and 1-30 seconds below maintenance timeout")
		}
	}
	if s.BackupRestoreRequireCoordinated && !s.BackupRestoreEnabled {
		return fmt.Errorf("coordinated restore requires restore permission")
	}
	if s.BackupRestoreEnabled && (!s.BackupEnabled || !s.BackupSnapshotEnabled || !filepath.IsAbs(s.BackupRestoreSourceDirectory) || models.ValidateProduct(s.BackupRestoreSourceProduct) != nil) {
		return fmt.Errorf("restore requires backup, snapshot permission, a source product and an absolute source archive directory")
	}
	if !s.BackupEnabled {
		return nil
	}
	if s.BackupScheduledSnapshot && (!s.BackupSnapshotEnabled || s.BackupInterval == 0) {
		return fmt.Errorf("scheduled snapshots require explicit snapshot permission and interval")
	}
	if s.BackupSnapshotEnabled || s.BackupRewriteEnabled {
		if s.BackupMaintenanceParallel < 1 || s.BackupMaintenanceParallel > 8 || s.BackupMaintenanceTimeout.Duration() < 5*time.Second || s.BackupMaintenanceTimeout.Duration() > 24*time.Hour || !validWindow(s.BackupMaintenanceWindow) {
			return fmt.Errorf("invalid backup maintenance bounds or window")
		}
	}
	if s.BackupDirectory == "" || s.BackupDirectory == s.BackupSourceDirectory || s.BackupRetentionDays < 1 || s.BackupRetentionDays > 3650 ||
		s.BackupMaxFileBytes < 1 || s.BackupMaxBytes < s.BackupMaxFileBytes || s.BackupMaxBytes > 1<<60 ||
		s.BackupStaleAfter.Duration() < time.Minute || s.BackupInterval != 0 && s.BackupInterval.Duration() < 5*time.Minute {
		return fmt.Errorf("invalid backup directory, retention, interval or size limit")
	}
	return nil
}

// 只保留恢复评估需要的拓扑字段，禁止直接序列化带有认证信息的内部模型。
type Group struct {
	ID       int      `json:"id"`
	Primary  string   `json:"primary"`
	Replicas []string `json:"replicas,omitempty"`
}
type Topology struct {
	Groups   []Group `json:"groups"`
	Slots    []int   `json:"slots"`
	Unstable bool    `json:"unstable"`
}

func (t Topology) digest() string {
	b, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (t Topology) valid() bool {
	if len(t.Groups) == 0 || len(t.Groups) > models.MaxGroupId || len(t.Slots) != models.MaxSlotNum {
		return false
	}
	prev := 0
	for _, g := range t.Groups {
		if g.ID <= prev || g.ID > models.MaxGroupId {
			return false
		}
		prev = g.ID
	}
	return true
}

type Hooks struct {
	Coordinate   func(context.Context, Topology, time.Duration, func() bool) ([]Persistence, *SnapshotWindow, string)
	Restore      func(context.Context, *Archive, *RestoreJob, func() bool) string
	ConfirmFresh func(context.Context, Group, *Persistence) bool
	Persist      func(context.Context, string, Group, func() bool) Persistence
	Topology     func() (Topology, error)
	Remote       func(context.Context, Group) (io.ReadCloser, int64, error)
	Notify       func(Summary)
	Slot         func(string) int
}

type File struct {
	Persistence *Persistence `json:"persistence,omitempty"`
	Group       int          `json:"group"`
	Size        int64        `json:"size"`
	SHA256      string       `json:"sha256,omitempty"`
	Format      string       `json:"format,omitempty"`
	CRC         bool         `json:"crc"`
	Keys        int64        `json:"keys"`
	OffSlot     int64        `json:"off_slot"`
	Snapshot    int64        `json:"snapshot_at,omitempty"`
	Collected   int64        `json:"collected_at,omitempty"`
	Error       string       `json:"error,omitempty"`
	Uploaded    bool         `json:"uploaded"`
	UploadError string       `json:"upload_error,omitempty"`
}
type Summary struct {
	Coordinated bool `json:"coordinated,omitempty"`

	Fresh     bool   `json:"fresh,omitempty"`
	OnlyGroup int    `json:"only_group,omitempty"`
	Completed int    `json:"completed,omitempty"`
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	State     string `json:"state"`
	Operation string `json:"operation"`
	Source    string `json:"source"`
	Scheduled bool   `json:"scheduled"`
	Created   int64  `json:"created_at"`
	Updated   int64  `json:"updated_at"`
	Verified  int64  `json:"verified_at,omitempty"`
	Groups    int    `json:"groups"`
	Collected int    `json:"collected"`
	Uploaded  int    `json:"uploaded"`
	Bytes     int64  `json:"bytes"`
	Skew      *int64 `json:"skew_seconds"`
	S3        bool   `json:"s3"`
	Location  string `json:"location,omitempty"`
	Manifest  bool   `json:"manifest"`
	Error     string `json:"error,omitempty"`
}
type Set struct {
	Summary
	SnapshotWindow *SnapshotWindow `json:"snapshot_window,omitempty"`

	Product  string   `json:"product"`
	Topology Topology `json:"topology"`
	Changed  bool     `json:"topology_changed"`
	Files    []File   `json:"files"`
	Target   string   `json:"target,omitempty"`
	Issues   []string `json:"issues,omitempty"`
}

func (s *Set) clone() *Set {
	n := *s
	if s.SnapshotWindow != nil {
		w := *s.SnapshotWindow
		n.SnapshotWindow = &w
	}
	n.Files = slices.Clone(s.Files)
	for i, f := range n.Files {
		if f.Persistence != nil {
			p := *f.Persistence
			n.Files[i].Persistence = &p
		}
	}
	n.Issues = slices.Clone(s.Issues)
	return &n
}
func (s *Set) recalc() {
	s.Groups = len(s.Files)
	s.Completed = 0
	s.Collected, s.Uploaded, s.Bytes = 0, 0, 0
	var a, b int64
	s.Skew = nil
	known := true
	for _, f := range s.Files {
		if f.Persistence != nil && f.Persistence.Status == "ok" {
			s.Completed++
		}
		if f.Uploaded {
			s.Uploaded++
		}
		if f.SHA256 != "" {
			s.Bytes += f.Size
			if f.Error == "" {
				s.Collected++
			}
		}
		if f.Snapshot <= 0 || f.Snapshot > f.Collected+60 {
			known = false
		}
		if a == 0 || f.Snapshot < a {
			a = f.Snapshot
		}
		b = max(b, f.Snapshot)
	}
	if known {
		span := b - a
		s.Skew = &span
	}
}
func (s *Set) preflight(current Topology, now, stale int64) []string {
	if s.OnlyGroup != 0 {
		return []string{"maintenance_only"}
	}
	var problems []string
	add := func(x string) {
		if !slices.Contains(problems, x) {
			problems = append(problems, x)
		}
	}
	if (s.Coordinated || s.SnapshotWindow != nil) && !s.validCoordination() {
		add("coordination")
	}
	if s.Collected != s.Groups {
		add("missing")
	}
	if s.Changed || s.Topology.Unstable || current.digest() != s.Topology.digest() {
		add("topology")
	}
	groups := map[int]bool{}
	for _, g := range s.Topology.Groups {
		groups[g.ID] = g.Primary != ""
	}
	for _, id := range s.Topology.Slots {
		if !groups[id] {
			add("unassigned")
			break
		}
	}
	if s.Skew == nil {
		add("time_unknown")
	} else if *s.Skew > 0 {
		add("skew")
	}
	for _, f := range s.Files {
		if f.Error != "" || f.SHA256 == "" {
			continue
		}
		if f.Format != "VALKEY081" {
			add("format")
		}
		if !f.CRC {
			add("no_crc")
		}
		if f.OffSlot > 0 {
			add("ownership")
		}
		if f.Snapshot > 0 && now-f.Snapshot > stale {
			add("stale")
		}
	}
	if s.S3 && !s.Manifest {
		add("s3_incomplete")
	}
	if s.State != "done" {
		add("check_failed")
	}
	return problems
}

// 上传清单只包含不可变的采集结果。重试时间和当前凭据不影响同一备份集的内容。
func (s *Set) manifest() ([]byte, error) {
	return json.Marshal(struct {
		ID             string          `json:"id"`
		Product        string          `json:"product"`
		Created        int64           `json:"created_at"`
		Source         string          `json:"source"`
		Topology       Topology        `json:"topology"`
		Changed        bool            `json:"topology_changed"`
		Files          []File          `json:"files"`
		SnapshotWindow *SnapshotWindow `json:"snapshot_window,omitempty"`
	}{s.ID, s.Product, s.Created, s.Source, s.Topology, s.Changed, s.Files, s.SnapshotWindow})
}

type View struct {
	Readiness            *Readiness `json:"readiness,omitempty"`
	CoordinatedEnabled   bool       `json:"coordinated_enabled"`
	CoordinatedMaxGroups int        `json:"coordinated_max_groups"`
	PauseMS              int64      `json:"pause_ms"`
	RequireCoordinated   bool       `json:"require_coordinated"`

	RestoreEnabled    bool        `json:"restore_enabled"`
	RestoreProduct    string      `json:"restore_product,omitempty"`
	TargetProduct     string      `json:"target_product,omitempty"`
	Restore           *RestoreJob `json:"restore,omitempty"`
	SnapshotEnabled   bool        `json:"snapshot_enabled"`
	RewriteEnabled    bool        `json:"rewrite_enabled"`
	ScheduledSnapshot bool        `json:"scheduled_snapshot"`
	Window            string      `json:"window,omitempty"`
	InWindow          bool        `json:"in_window"`
	Parallel          int         `json:"parallel"`
	Topology          string      `json:"topology_digest"`
	Targets           []Group     `json:"targets,omitempty"`
	Download          bool        `json:"download"`
	Enabled           bool        `json:"enabled"`
	Source            string      `json:"source"`
	Available         bool        `json:"available"`
	S3                bool        `json:"s3"`
	Active            string      `json:"active,omitempty"`
	Issue             string      `json:"issue,omitempty"`
	Interval          int64       `json:"interval_seconds"`
	Next              int64       `json:"next_at,omitempty"`
	Retention         int         `json:"retention_days"`
	StaleAfter        int64       `json:"stale_after"`
	Missing           []int       `json:"missing"`
	Stale             []int       `json:"stale"`
	Unknown           []int       `json:"unknown"`
	Used              int64       `json:"used"`
	Budget            int64       `json:"budget"`
	Sets              []Summary   `json:"sets"`
}
