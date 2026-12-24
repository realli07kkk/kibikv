package backup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

var ErrArchiveUnconfirmed = errors.New("managed backup not verified")

// CollectManaged 只归档已有 RDB，不启动本机调度器，不发后端持久化或远端写。
// 归档号在领取时生成。即使本机目录已有同号文件也不能借此再次执行。
func CollectManaged(ctx context.Context, cfg Options, product, id string, h Hooks) (Summary, string, error) {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 7 || u.String() != id || !filepath.IsAbs(cfg.BackupDirectory) || !filepath.IsAbs(cfg.BackupSourceDirectory) || cfg.BackupSnapshotEnabled || cfg.BackupCoordinatedEnabled || cfg.BackupRewriteEnabled || cfg.BackupS3ConfigFile != "" || cfg.BackupRestoreEnabled || h.Topology == nil || ctx.Err() != nil {
		return Summary{}, "", ErrArchiveUnconfirmed
	}
	for _, path := range []string{filepath.Dir(cfg.BackupSourceDirectory), cfg.BackupSourceDirectory, cfg.BackupDirectory} {
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || path == cfg.BackupDirectory && st.Mode().Perm()&0077 != 0 {
			return Summary{}, "", ErrArchiveUnconfirmed
		}
	}
	dir := filepath.Join(cfg.BackupDirectory, fmt.Sprintf("%x", sha256.Sum256([]byte(product))))
	if st, err := os.Lstat(dir); err == nil && (!st.IsDir() || st.Mode().Perm()&0077 != 0) || err != nil && !os.IsNotExist(err) {
		return Summary{}, "", ErrArchiveUnconfirmed
	}
	m, err := Open(cfg, product, h)
	if err != nil {
		return Summary{}, "", err
	}
	defer m.Close()
	topo, err := h.Topology()
	if err != nil || !topo.valid() || topo.Unstable || m.sets[id] != nil || len(m.sets) >= maxSets {
		return Summary{}, "", ErrArchiveUnconfirmed
	}
	budget := cfg.BackupMaxBytes.Int64()
	for _, prev := range m.sets {
		budget -= prev.Bytes
	}
	s := &Set{Summary: Summary{ID: id, Created: time.Now().Unix(), Source: "directory", Operation: "collect", State: "running"}, Product: product, Topology: topo}
	for _, g := range topo.Groups {
		if g.Primary == "" {
			return Summary{}, "", ErrArchiveUnconfirmed
		}
		s.Files = append(s.Files, File{Group: g.ID})
	}
	if budget <= 0 || ctx.Err() != nil || !m.progress(s) {
		return Summary{}, "", ErrArchiveUnconfirmed
	}
	m.execute(ctx, s, budget)
	if ctx.Err() != nil || m.broken || s.State != "done" || s.Changed || s.Collected != len(topo.Groups) {
		return s.Summary, "", ErrArchiveUnconfirmed
	}
	b, err := json.Marshal(s)
	if err != nil {
		return Summary{}, "", err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(b))
	if !VerifyManaged(ctx, cfg, product, id, digest) {
		return s.Summary, "", ErrArchiveUnconfirmed
	}
	return s.Summary, digest, nil
}

// VerifyManaged 只读核对共享摘要引用的那一份清单与全部本地文件。
// 不调用会恢复中断状态的 Open，不根据本地目录推断文件归属。
func VerifyManaged(ctx context.Context, cfg Options, product, id, digest string) bool {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id || u.Version() != 7 || len(digest) != 64 || !cfg.BackupEnabled || !filepath.IsAbs(cfg.BackupDirectory) || ctx.Err() != nil {
		return false
	}
	dir := filepath.Join(cfg.BackupDirectory, fmt.Sprintf("%x", sha256.Sum256([]byte(product))))
	for _, name := range []string{cfg.BackupDirectory, dir} {
		st, err := os.Lstat(name)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
			return false
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	f, n, err := regular(root, id+".json")
	if err != nil {
		return false
	}
	defer f.Close()
	if n <= 0 || n > maxMetadata {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, n+1))
	var s Set
	if err != nil || int64(len(b)) != n || fmt.Sprintf("%x", sha256.Sum256(b)) != digest || json.Unmarshal(b, &s) != nil || s.ID != id || s.Product != product || s.State != "done" || s.Changed || s.Collected < 1 || len(s.Files) != s.Collected || s.Collected != len(s.Topology.Groups) {
		return false
	}
	m := &Manager{root: root}
	for _, file := range s.Files {
		f, err := m.verified(ctx, id, file)
		if err != nil {
			return false
		}
		f.Close()
	}
	return ctx.Err() == nil
}
