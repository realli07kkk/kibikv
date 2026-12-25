package failover

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Save 在源端可能删除前将冻结时的原文写入私有目录。首行为 JSON，正文与阶段摘要
// 的输入逐字节一致。目录或文件无法同步、读回不符时不允许清源，绝不覆盖已有副本。
func (p *SlotImage) Save(ctx context.Context, dir string) error {
	m := p.plan
	info, err := os.Lstat(dir)
	if !p.restored || p.recovery != "" || len(m.ID) != 36 || filepath.Base(m.ID) != m.ID || !filepath.IsAbs(dir) || err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return ErrDenied
	}
	if err = p.check(ctx); err != nil {
		return err
	}
	digest := p.source.digest()
	header, err := json.Marshal(map[string]any{
		"version": 1, "cluster": m.Term.ClusterIdentity, "epoch": m.Term.Epoch, "id": m.ID,
		"slot": m.Slot, "from": m.From, "to": m.To, "source_boot": m.Source.BootID, "target_boot": m.Target.BootID,
		"keys": len(p.source), "digest": digest,
	})
	if err != nil {
		return err
	}
	header = append(header, '\n')
	path := filepath.Join(dir, m.ID+".snapshot")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	verified := false
	defer func() {
		if !verified {
			f.Close()
			os.Remove(path)
		}
	}()
	w := bufio.NewWriter(f)
	if _, err = w.Write(header); err != nil {
		return err
	}
	if err = p.source.writeTo(w); err != nil {
		return err
	}
	if err = w.Flush(); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = syncDirectory(dir); err != nil {
		return err
	}
	if err = syncDirectory(filepath.Dir(dir)); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	actual := make([]byte, len(header))
	if _, err = io.ReadFull(f, actual); err != nil || !bytes.Equal(header, actual) {
		return ErrDenied
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil || fmt.Sprintf("%x", h.Sum(nil)) != digest {
		return ErrDenied
	}
	if err = f.Close(); err != nil {
		return err
	}
	verified = true
	p.recovery = path
	return p.check(ctx)
}

// RemoveCopy 只由已取得最终提交回执的执行者调用。未知结果交由原节点人工核对。
func (p *SlotImage) RemoveCopy() error {
	if !p.cleaned || p.recovery == "" {
		return ErrDenied
	}
	if err := os.Remove(p.recovery); err != nil {
		return err
	}
	dir := filepath.Dir(p.recovery)
	p.recovery = ""
	return syncDirectory(dir)
}
