//go:build compatibility

package topom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoricalArchiveExchange(t *testing.T) {
	base := os.Getenv("KIBIKV_COMPAT_ARCHIVES")
	mode := os.Getenv("KIBIKV_COMPAT_MODE")
	if !filepath.IsAbs(base) || (mode != "write" && mode != "read") {
		t.Fatal("use the isolated compatibility runner")
	}
	for _, kind := range []string{"ordinary", "coordinated"} {
		t.Run(kind, func(t *testing.T) {
			root := filepath.Join(base, kind)
			testArchiveExchange(t, kind == "coordinated", func(dir string, ref archiveReference) (string, archiveReference, bool) {
				archive := filepath.Join(root, "archive")
				marker := filepath.Join(root, "index.json")
				if mode == "write" {
					if err := os.Mkdir(root, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.CopyFS(archive, os.DirFS(dir)); err != nil {
						t.Fatal(err)
					}
					raw, err := json.Marshal(ref)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(marker, raw, 0600); err != nil {
						t.Fatal(err)
					}
					return "", ref, false
				}
				raw, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				var prior archiveReference
				if json.Unmarshal(raw, &prior) != nil || prior.ID == "" || prior.Ordinary == "" || prior.ID == ref.ID {
					t.Fatal("old source missing")
				}
				// 现行恢复用例会故意破坏一个文件。始终只在本轮副本上注入。
				copy := filepath.Join(t.TempDir(), "archive")
				if err := os.CopyFS(copy, os.DirFS(archive)); err != nil {
					t.Fatal(err)
				}
				if err := filepath.Walk(copy, func(path string, info os.FileInfo, err error) error {
					if err != nil {
						return err
					}
					if info.IsDir() {
						return os.Chmod(path, 0700)
					}
					return os.Chmod(path, 0600)
				}); err != nil {
					t.Fatal(err)
				}
				return copy, prior, true
			})
		})
	}
}
