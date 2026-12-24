package backup

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSharedArchiveReadback(t *testing.T) {
	c, h := settingsFixture(t)

	ctx := t.Context()
	for i := 1; i <= 2; i++ {
		backupGroupFile(t, c.BackupSourceDirectory, i, backupRDB(t, i, time.Now().Unix()))
	}
	u, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	id := u.String()
	if err := os.Chmod(c.BackupDirectory, 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err = CollectManaged(ctx, c, "demo", id, h); err == nil {
		t.Fatal("public directory accepted")
	}
	if entries, err := os.ReadDir(c.BackupDirectory); err != nil || len(entries) != 0 {
		t.Fatal("wrote before checking directory", err)
	}
	if err := os.Chmod(c.BackupDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	s, digest, err := CollectManaged(ctx, c, "demo", id, h)
	if err != nil || s.Collected != 2 || !VerifyManaged(ctx, c, "demo", id, digest) {
		t.Fatal(err, s)
	}
	if _, _, err = CollectManaged(ctx, c, "demo", id, h); err == nil {
		t.Fatal("duplicate archive")
	}
	if VerifyManaged(ctx, c, "other", id, digest) || VerifyManaged(ctx, c, "demo", id, "different") {
		t.Fatal("wrong manifest")
	}
	dir := filepath.Join(c.BackupDirectory, fmt.Sprintf("%x", sha256.Sum256([]byte("demo"))))
	path := filepath.Join(dir, dataFile(id, 1))
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[0] ^= 1
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if VerifyManaged(ctx, c, "demo", id, digest) {
		t.Fatal("accepted corrupted bytes")
	}
	b[0] ^= 1
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if !VerifyManaged(ctx, c, "demo", id, digest) {
		t.Fatal("readback changed catalog")
	}
	if err = os.WriteFile(filepath.Join(dir, id+".json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if VerifyManaged(ctx, c, "demo", id, digest) {
		t.Fatal("accepted substituted manifest")
	}
}
