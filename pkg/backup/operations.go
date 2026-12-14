package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"time"
)

func (m *Manager) execute(ctx context.Context, s *Set, budget int64) {
	if snapshotOperation(s.Operation) || s.OnlyGroup != 0 {
		if !m.persist(ctx, s) {
			return
		}
		if s.OnlyGroup != 0 {
			m.finishMaintenance(ctx, s)
			return
		}
	}
	if s.Operation == "collect" || snapshotOperation(s.Operation) {
		for i := range s.Files {
			if ctx.Err() != nil {
				break
			}
			p := s.Files[i].Persistence
			if s.Fresh {
				if p == nil || p.Status != "ok" {
					continue
				}
				current, e := m.hooks.Topology()
				if e != nil || s.Topology.digest() != current.digest() {
					s.Changed = true
					s.Files[i].Error = "topology"
					continue
				}
			}
			f := m.capture(ctx, s, i, budget)
			f.Persistence = p
			budget -= f.Size
			s.Files[i] = f
			if !m.progress(s) {
				return
			}
		}
		current, e := m.hooks.Topology()
		s.Changed = s.Changed || e != nil || s.Topology.digest() != current.digest()
		if !m.progress(s) {
			return
		}
	}
	if s.Operation == "verify" {
		for i, file := range s.Files {
			if ctx.Err() != nil {
				break
			}
			if file.SHA256 == "" {
				continue
			}
			f, e := m.verified(ctx, s.ID, file)
			if f != nil {
				f.Close()
			}
			if ctx.Err() != nil {
				break
			}
			if e != nil {
				file.Error = "corrupt"
			} else {
				file.Error = ""
			}
			s.Files[i] = file
			if !m.progress(s) {
				return
			}
		}
	}
	if (s.Coordinated || s.SnapshotWindow != nil) && !s.validCoordination() {
		s.State, s.Error = "failed", "coordination"
		if ctx.Err() != nil {
			s.State, s.Error = "canceled", "canceled"
		}
		m.progress(s)
		return
	}
	if s.S3 && ctx.Err() == nil && s.Bytes > 0 && !(s.Fresh && s.Changed) {
		// 复核期间沿用已确认的清单，取消没有提供对象失效的证据。
		if err := m.syncStore(ctx, s, s.Operation == "verify"); err != nil && ctx.Err() == nil {
			s.Manifest = false
			s.Error = err.Error()
		}
	}
	s.recalc()
	switch {
	case ctx.Err() != nil:
		s.State = "canceled"
		s.Error = "canceled"
	case s.Fresh && s.Changed:
		s.State = "failed"
		s.Error = "topology"
	case s.Collected != s.Groups:
		s.State = "partial"
		if s.Collected == 0 {
			s.State = "failed"
		}
		if s.Error == "" {
			s.Error = "missing"
		}
	case s.S3 && !s.Manifest:
		s.State = "failed"
	default:
		s.State = "done"
		s.Verified = time.Now().Unix()
	}
	m.progress(s)
}

func (m *Manager) syncStore(ctx context.Context, s *Set, verifyOnly bool) error {
	remote, e := loadStore(m.cfg.BackupS3ConfigFile)
	if e != nil {
		return errS3Config
	}
	defer remote.close()
	if s.Target != "" && s.Target != remote.target {
		return fmt.Errorf("S3 destination changed")
	}
	s.Target = remote.target
	s.Location = "s3://" + remote.bucket + "/" + remote.prefix + m.product + "/" + s.ID + "/"
	// 先绑定目的地，再发送文件。配置热更新只允许为同一目标更换凭据。
	if !m.progress(s) {
		return fmt.Errorf("storage")
	}
	for i, file := range s.Files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if file.SHA256 == "" || file.Error != "" {
			continue
		}
		key := remoteName(m.product, s.ID, file.Group)
		var err error
		switch {
		case verifyOnly:
			err = remote.verify(ctx, key, file.Size, file.SHA256)
		default:
			f, e := m.verified(ctx, s.ID, file)
			if e != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				file.Error = "corrupt"
				err = fmt.Errorf("corrupt")
			} else {
				// 人工补传优先复核已成功的对象。确实缺失时才重试上传，条件写入防止覆盖。
				if file.Uploaded {
					err = remote.verify(ctx, key, file.Size, file.SHA256)
				}
				if ctx.Err() == nil && (!file.Uploaded || err != nil) {
					err = remote.put(ctx, key, f, file.Size, file.SHA256)
				}
				f.Close()
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		file.Uploaded = err == nil
		file.UploadError = ""
		if err != nil {
			s.Manifest = false
			file.UploadError = err.Error()
		}
		s.Files[i] = file
		if !m.progress(s) {
			return fmt.Errorf("storage")
		}
	}
	if s.Collected != s.Groups {
		return fmt.Errorf("missing")
	}
	if s.Uploaded != s.Groups {
		if verifyOnly {
			return errVerify
		}
		return errUpload
	}
	b, e := s.manifest()
	if e != nil {
		return fmt.Errorf("storage")
	}
	key := m.product + "/" + s.ID + "/manifest.json"
	size, digest := int64(len(b)), fmt.Sprintf("%x", sha256.Sum256(b))
	if verifyOnly {
		e = remote.verify(ctx, key, size, digest)
	} else {
		e = remote.put(ctx, key, bytes.NewReader(b), size, digest)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e != nil {
		return e
	}
	s.Manifest = true
	return nil
}
