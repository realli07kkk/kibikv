// Package localstate 管理 Dashboard 单写者本地文件。调用方负责串行写入。
package localstate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type File struct {
	path  string
	limit int64
}

func Open(dir, product, name string, limit int64) (File, error) {
	if strings.TrimSpace(dir) == "" || product == "" || name == "" || filepath.Base(name) != name || name == "." || name == ".." || limit <= 0 {
		return File{}, fmt.Errorf("invalid local state path or limit")
	}
	root := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(product))))
	if err := os.MkdirAll(root, 0700); err != nil {
		return File{}, err
	}
	return File{path: filepath.Join(root, name), limit: limit}, nil
}

func (f File) Read(v any) (bool, error) {
	r, err := os.Open(f.path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, f.limit+1))
	if err != nil {
		return false, err
	}
	if int64(len(data)) > f.limit {
		return false, fmt.Errorf("local state exceeds size limit")
	}
	return true, json.Unmarshal(data, v)
}

func (f File) Write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if int64(len(data)) > f.limit {
		return fmt.Errorf("local state exceeds size limit")
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}
