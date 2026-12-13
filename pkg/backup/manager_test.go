package backup

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hdt3213/rdb/core"
	"github.com/hdt3213/rdb/crc64jones"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

func backupRDB(t *testing.T, g int, when int64) []byte {
	t.Helper()
	raw := legacyBackupRDB(t, g, when)
	// 编码器只写 v80。单字符串对象的编码相同，在测试内构造 v81 文件头及对应的 CRC。
	copy(raw, "VALKEY081")
	crc := crc64jones.New()
	_, _ = crc.Write(raw[:len(raw)-8])
	binary.LittleEndian.PutUint64(raw[len(raw)-8:], crc.Sum64())
	return raw
}
func legacyBackupRDB(t *testing.T, g int, when int64) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := core.NewEncoderValkey(&b)
	check := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	check(enc.WriteHeader())
	if when > 0 {
		check(enc.WriteAux("ctime", strconv.FormatInt(when, 10)))
	}
	check(enc.WriteDBHeader(0, 1, 0))
	check(enc.WriteStringObject(strconv.Itoa(g), []byte("private-payload")))
	check(enc.WriteEnd())
	return b.Bytes()
}
func backupGroupFile(t *testing.T, root string, id int, data []byte) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(id))
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "dump.rdb"), data, 0600); e != nil {
		t.Fatal(e)
	}
}

func settingsFixture(t *testing.T) (Options, Hooks) {
	cfg := Options{BackupEnabled: true, BackupDirectory: t.TempDir(), BackupSourceDirectory: t.TempDir(), BackupRetentionDays: 2,
		BackupMaxFileBytes: 1 << 20, BackupMaxBytes: 10 << 20, BackupStaleAfter: timesize.Duration(24 * time.Hour)}
	h := Hooks{Topology: func() (Topology, error) {
		topo := Topology{Groups: []Group{{ID: 1, Primary: "a:1"}, {ID: 2, Primary: "a:2"}}, Slots: make([]int, models.MaxSlotNum)}
		for i := range topo.Slots {
			topo.Slots[i] = i%2 + 1
		}
		return topo, nil
	}, Slot: func(key string) int { n, _ := strconv.Atoi(key); return n - 1 }}
	return cfg, h
}
func managerFixture(t *testing.T, c Options, h Hooks) *Manager {
	t.Helper()
	m, e := Open(c, "demo", h)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(m.Close)
	return m
}

func waitBackup(t *testing.T, m *Manager, id string) *Set {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if v := m.View(time.Now().Unix()); v.Active == "" {
			if len(v.Sets) == 0 {
				t.Fatal("no persisted jobs")
			}
			if id == "" {
				id = v.Sets[0].ID
			}
			s, e := m.Detail(id)
			if e != nil {
				t.Fatal(e)
			}
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("backup timeout")
	return nil
}
func collectBackup(t *testing.T, m *Manager) *Set {
	t.Helper()
	v, e := m.Collect(false)
	if e != nil {
		t.Fatal(e)
	}
	return waitBackup(t, m, v.ID)
}

func TestBackupLocalAndS3Restart(t *testing.T) {
	c, h := settingsFixture(t)
	remote := newS3Fixture(t)
	c.BackupS3ConfigFile = remote.config
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now-int64(i)))
	}
	m := managerFixture(t, c, h)
	if v := m.View(now); len(v.Missing) != 2 || !v.Available || !v.S3 {
		t.Fatal(v)
	}
	s := collectBackup(t, m)
	if s.State != "done" || !s.Manifest || s.Collected != 2 || s.Uploaded != 2 || s.Skew == nil || *s.Skew != 1 || len(s.Issues) != 1 || s.Issues[0] != "skew" {
		t.Fatalf("%+v %+v %v", s.Summary, s.Files, s.Issues)
	}
	if len(remote.objects) != 3 {
		t.Fatal(remote.objects)
	}
	manifest := remote.objects[testPrefix+"demo/"+s.ID+"/manifest.json"]
	if !bytes.Contains(manifest, []byte("slots")) || bytes.Contains(manifest, []byte("private-payload")) || bytes.Contains(manifest, []byte("fixture-secret")) {
		t.Fatal("manifest")
	}
	f, file, e := m.Download(t.Context(), s.ID, 2)
	if e != nil {
		t.Fatal(e)
	}
	data, e := io.ReadAll(f)
	f.Close()
	if e != nil || !file.CRC || file.Keys != 1 || !bytes.Equal(data, remote.objects[testPrefix+remoteName("demo", s.ID, 2)]) {
		t.Fatal(file, e)
	}
	if _, _, e = m.Download(t.Context(), "../"+s.ID, 2); e == nil {
		t.Fatal("unsafe path")
	}
	m.Close()
	m = managerFixture(t, c, h)
	if v := m.View(now); len(v.Sets) != 1 || v.Sets[0].ID != s.ID || v.Used != s.Bytes || len(v.Missing) != 0 {
		t.Fatal(v)
	}
	if _, e = m.Run("verify", s.ID, 0); e == nil {
		t.Fatal("stale revision")
	}
	if _, e = m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	s = waitBackup(t, m, s.ID)
	if s.State != "done" || s.Error != "" {
		t.Fatal(s.Summary)
	}
	remote.badRead = true
	if _, e = m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	s = waitBackup(t, m, s.ID)
	if s.State != "failed" || s.Manifest || s.Uploaded != 0 {
		t.Fatal(s.Summary)
	}
	remote.badRead = false
	if _, e = m.Run("upload", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	if s = waitBackup(t, m, s.ID); s.State != "done" || !s.Manifest {
		t.Fatal(s.Summary)
	}
	corrupted := append([]byte(nil), data...)
	corrupted[0] ^= 1
	if e = m.root.WriteFile(dataFile(s.ID, 2), corrupted, 0600); e != nil {
		t.Fatal(e)
	}
	if _, _, e = m.Download(t.Context(), s.ID, 2); e == nil {
		t.Fatal("corrupted file served")
	}
	if _, e = m.Run("verify", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	s = waitBackup(t, m, s.ID)
	if s.State != "partial" || s.Files[1].Error != "corrupt" {
		t.Fatal(s.Summary, s.Files)
	}
}

func TestBackupLimitsMissingCorruptionAndClock(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	raw := backupRDB(t, 1, now-90000)
	c.BackupMaxFileBytes = bytesize.Int64(len(raw))
	backupGroupFile(t, c.BackupSourceDirectory, 1, raw)
	m := managerFixture(t, c, h)
	s := collectBackup(t, m)
	if s.State != "partial" || s.Collected != 1 || s.Files[1].Error != "source" || s.Skew != nil {
		t.Fatal(s.Summary, s.Files)
	}
	v := m.View(now)
	if len(v.Missing) != 1 || v.Missing[0] != 2 || len(v.Stale) != 1 || v.Stale[0] != 1 {
		t.Fatal(v)
	}
	raw[len(raw)-1] ^= 1
	backupGroupFile(t, c.BackupSourceDirectory, 1, raw)
	backupGroupFile(t, c.BackupSourceDirectory, 2, append(raw, 0))
	s = collectBackup(t, m)
	if s.State != "failed" || s.Files[0].Error != "invalid_rdb" || s.Files[1].Error != "size_limit" {
		t.Fatal(s.Summary, s.Files)
	}
	m.cfg.BackupMaxFileBytes = 1024
	backupGroupFile(t, c.BackupSourceDirectory, 1, append(backupRDB(t, 1, now), 0))
	backupGroupFile(t, c.BackupSourceDirectory, 2, backupRDB(t, 1, 0))
	s = collectBackup(t, m)
	if s.State != "partial" || s.Files[0].Error != "invalid_rdb" || s.Files[1].OffSlot != 1 || s.Skew != nil {
		t.Fatal(s.Summary, s.Files)
	}
	if e := os.Rename(filepath.Join(c.BackupSourceDirectory, "2"), filepath.Join(c.BackupSourceDirectory, "moved")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("moved", filepath.Join(c.BackupSourceDirectory, "2")); e != nil {
		t.Fatal(e)
	}
	if s = collectBackup(t, m); s.Files[1].Error != "source" {
		t.Fatal(s.Files)
	}
}

func TestBackupScheduleRetentionAndRecovery(t *testing.T) {
	c, h := settingsFixture(t)
	c.BackupInterval = timesize.Duration(time.Hour)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	m := managerFixture(t, c, h)
	m.Tick(now)
	first := waitBackup(t, m, "")
	if !first.Scheduled || first.State != "done" || len(first.Issues) != 0 {
		t.Fatal(first.Summary, first.Issues)
	}
	m.Tick(now + 1)
	if v := m.View(now); len(v.Sets) != 1 || v.Next != first.Created+3600 {
		t.Fatal(v)
	}
	last := collectBackup(t, m)
	m.mu.Lock()
	m.pruneLocked(now + 3*86400)
	m.mu.Unlock()
	if v := m.View(now); len(v.Sets) != 1 || v.Sets[0].ID != last.ID {
		t.Fatal(v)
	}
	if _, e := m.root.Stat(dataFile(first.ID, 1)); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	last.State = "running"
	if e := m.save(last); e != nil {
		t.Fatal(e)
	}
	m.Close()
	m = managerFixture(t, c, h)
	s, e := m.Detail(last.ID)
	if e != nil || s.State != "review" || s.Error != "interrupted" {
		t.Fatal(e, s)
	}
	if v := m.View(now); v.Next != 1 {
		t.Fatal(v)
	}
}

func TestBackupCancelAndRefuseOverlapping(t *testing.T) {
	c, h := settingsFixture(t)
	c.BackupSourceDirectory = ""
	start := make(chan struct{})
	h.Remote = func(ctx context.Context, g Group) (io.ReadCloser, int64, error) {
		close(start)
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	m := managerFixture(t, c, h)
	v, e := m.Collect(false)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-start:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	if _, e = m.Collect(false); e == nil {
		t.Fatal("overlap")
	}
	if _, e = m.Run("cancel", v.ID, v.Revision); e != nil {
		t.Fatal(e)
	}
	if s := waitBackup(t, m, v.ID); s.State != "canceled" {
		t.Fatal(s)
	}
}

func TestBackupNeverLeaksS3Errors(t *testing.T) {
	c, h := settingsFixture(t)
	f := newS3Fixture(t)
	f.deny = true
	c.BackupS3ConfigFile = f.config
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, time.Now().Unix()))
	}
	m := managerFixture(t, c, h)
	s := collectBackup(t, m)
	b, _ := json.Marshal(s)
	if s.State != "failed" || s.Manifest || s.Collected != 2 || strings.Contains(string(b), "fixture-secret") || strings.Contains(string(b), f.config) {
		t.Fatal("sensitive data or missing upload failure")
	}
	m.mu.Lock()
	m.pruneLocked(time.Now().Unix() + 7*86400)
	m.mu.Unlock()
	if v := m.View(0); len(v.Sets) != 1 {
		t.Fatal("deleted pending upload")
	}
	f.deny = false
	if _, e := m.Run("upload", s.ID, s.Revision); e != nil {
		t.Fatal(e)
	}
	if s = waitBackup(t, m, s.ID); s.State != "done" || !s.Manifest {
		t.Fatal(s.Summary)
	}
}

func TestBackupEngineFormatPreflight(t *testing.T) {
	c, h := settingsFixture(t)
	data, e := os.ReadFile(filepath.Join("..", "..", "third_party", "rdb", "core", "testdata", "valkey92.rdb"))
	if e != nil {
		t.Fatal(e)
	}
	backupGroupFile(t, c.BackupSourceDirectory, 1, data)
	backupGroupFile(t, c.BackupSourceDirectory, 2, legacyBackupRDB(t, 2, 0))
	s := collectBackup(t, managerFixture(t, c, h))
	if s.State != "done" || s.Files[0].Format != "VALKEY081" || s.Files[0].Keys != 15 || s.Files[1].Format != "VALKEY080" || !slices.Contains(s.Issues, "format") {
		t.Fatal(s.Summary, s.Files, s.Issues)
	}
}

func TestBackupProtectPreviousIfLatestDisappears(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	m := managerFixture(t, c, h)
	old := collectBackup(t, m)
	latest := collectBackup(t, m)
	if e := m.root.Remove(dataFile(latest.ID, 1)); e != nil {
		t.Fatal(e)
	}
	m.Tick(now)
	v, e := m.Detail(latest.ID)
	if e != nil || v.State != "failed" || v.Files[0].Error != "corrupt" {
		t.Fatal(v, e)
	}
	m.Tick(now + 3*86400)
	if s, e := m.Detail(old.ID); e != nil || s.State != "done" {
		t.Fatal(s, e)
	}
}

func TestBackupCanceledVerificationKeepsLastCompleteSet(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	m := managerFixture(t, c, h)
	s := collectBackup(t, m)
	if s.State != "done" || s.Verified == 0 {
		t.Fatal(s.Summary)
	}
	// 模拟排队成功后、开始校验文件前收到取消，随后 Dashboard 重启。
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.Operation = "verify"
	m.execute(ctx, s, 0)
	m.Close()
	m = managerFixture(t, c, h)
	m.Tick(now + 3*86400)
	current, err := m.Detail(s.ID)
	if err != nil || current.State != "canceled" || current.Collected != 2 {
		t.Fatal("取消复核后丢失最后一份完整备份", current, err)
	}
	for _, file := range current.Files {
		f, _, err := m.Download(t.Context(), s.ID, file.Group)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	next := collectBackup(t, m)
	m.Tick(now + 4*86400)
	if v := m.View(now); len(v.Sets) != 1 || v.Sets[0].ID != next.ID {
		t.Fatal("新备份成功后仍应正常清理", v)
	}
}

// 首次检查允许进入校验循环，读文件时取消，避免用大文件和定时器制造竞态。
type cancelDuringCheck struct {
	context.Context
	cancel  context.CancelFunc
	started bool
}

func (c *cancelDuringCheck) Err() error {
	if c.started {
		c.cancel()
	}
	c.started = true
	return c.Context.Err()
}

func TestBackupCanceledReadDoesNotMarkCorrupt(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	m := managerFixture(t, c, h)
	s := collectBackup(t, m)
	s.Operation = "verify"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.execute(&cancelDuringCheck{Context: ctx, cancel: cancel}, s, 0)
	if s.State != "canceled" || s.Collected != 2 || s.Files[0].Error != "" {
		t.Fatal(s.Summary, s.Files)
	}
}

func TestBackupProtectEachPendingUpload(t *testing.T) {
	c, h := settingsFixture(t)
	now := time.Now().Unix()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
	}
	m := managerFixture(t, c, h)
	s := collectBackup(t, m)
	// 第一组已上传但本地副本丢失，第二组仍只有本地副本。两项总数相同。
	s.S3, s.State, s.Files[0].Uploaded = true, "failed", true
	if !m.progress(s) {
		t.Fatal("保存备份集失败")
	}
	if err := m.root.Remove(dataFile(s.ID, 1)); err != nil {
		t.Fatal(err)
	}
	m.Tick(now + 3*86400)
	f, _, err := m.Download(t.Context(), s.ID, 2)
	if err != nil {
		t.Fatal("未上传的副本被清理", err)
	}
	f.Close()
}

func TestCanceledS3VerificationPreservesCompleteSet(t *testing.T) {
	for _, suffix := range []string{"group-2.rdb", "manifest.json"} {
		t.Run(suffix, func(t *testing.T) {
			c, h := settingsFixture(t)
			remote := newS3Fixture(t)
			c.BackupS3ConfigFile = remote.config
			now := time.Now().Unix()
			for i := 1; i <= 2; i++ {
				backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, now))
			}
			m := managerFixture(t, c, h)
			s := collectBackup(t, m)
			if !s.Manifest || s.Uploaded != 2 {
				t.Fatal(s.Summary)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			remote.mu.Lock()
			remote.onRead = func(key string) {
				if strings.HasSuffix(key, suffix) {
					cancel()
				}
			}
			remote.mu.Unlock()
			s.Operation = "verify"
			m.execute(ctx, s, 0)
			m.Close()
			m = managerFixture(t, c, h)
			m.Tick(now + 3*86400)
			got, err := m.Detail(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != "canceled" || !got.Manifest || got.Uploaded != 2 || got.Files[1].UploadError != "" || slices.Contains(got.Issues, "s3_incomplete") {
				t.Fatal("取消复核后应保留完整的远端状态", got.Summary, got.Issues)
			}
		})
	}
}
