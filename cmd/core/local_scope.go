package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

// 旧格式只按名称散列。非空目录必须已有绑定，不能把挂错的旧数据自动认领给新部署。
// 归档目录还绑定节点。租约模式不会打开旧的告警引擎。
func bindLocalCatalog(dir, kind, node string, id models.ClusterIdentity, key consoleauth.Key) error {
	invalid := errors.New("unverified managed " + kind + " directory")
	if id.Validate() != nil || key == (consoleauth.Key{}) || !filepath.IsAbs(dir) {
		return invalid
	}
	root := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(id.Name))))
	if err := privateDir(root); err != nil {
		return err
	}
	marker := filepath.Join(root, ".managed-owner")
	stamp := key.ForCluster(id.ID, id.Generation).Attest("managed-catalog-v1", id.Name, kind, node)
	st, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		entries, e := os.ReadDir(root)
		if e != nil || len(entries) != 0 {
			return invalid
		}
		f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = f.WriteString(stamp)
		if e == nil {
			e = f.Sync()
		}
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		return e
	}
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() != int64(len(stamp)) {
		return invalid
	}
	f, err := os.Open(marker)
	if err != nil {
		return invalid
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return invalid
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(len(stamp)+1)))
	if err != nil || string(b) != stamp {
		return invalid
	}
	return nil
}
