package failover

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func TestManagedMigrationImageEvidence(t *testing.T) {
	k := imageKey{7, "key\x00\xff"}
	src := image{k: {"original", 1000}}
	dst := image{k: {"encoded", 1000}}
	for _, tc := range []struct {
		name             string
		actual           image
		srcTime, dstTime int64
		ok               bool
	}{
		{"valid", dst, 999, 999, true},
		{"lost", image{}, 999, 999, false},
		{"target ahead", image{}, 999, 1001, false},
		{"source ahead", image{}, 1001, 999, false},
		{"expired", image{}, 1001, 1000, true},
		{"replaced", image{{7, "other"}: {"encoded", 1000}}, 1001, 1001, false},
		{"changed", src, 999, 999, false},
		{"persisted", image{k: {"encoded", -1}}, 1001, 1001, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkImage(src, dst, tc.actual, min(tc.srcTime, tc.dstTime)); (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
	if err := checkImage(image{k: {"original", -1}}, dst, image{}, 1001); err == nil {
		t.Fatal("permanent key disappeared")
	}
}

func TestManagedMigrationRecoveryCopy(t *testing.T) {
	const op = "aaaaaaaa-1234-7890-abcd-000000000001"
	ctx := t.Context()
	p := NewSlotImage(models.SlotMove{ID: op}, redis.RedisAuthIdentity{}, func(context.Context) error { return nil }, func() {})
	dir := t.TempDir()
	if p.Clean(ctx) == nil || p.Restore(ctx) == nil || p.Save(ctx, dir) == nil {
		t.Fatal("out-of-order transition")
	}
	p.source = image{{7, "\xffkey"}: {"\x00dump\xff", -1}}
	p.restored = true
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(ctx, dir); err == nil {
		t.Fatal("non-private directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if p.RemoveCopy() == nil || p.Save(ctx, dir) == nil {
		t.Fatal("copy removed or replaced before commit")
	}
	prior := p.recovery
	p.recovery = ""
	if err := p.Save(ctx, dir); err == nil {
		t.Fatal("overwrote existing file")
	}
	p.recovery = prior
	p.cleaned = true
	if err := p.RemoveCopy(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, op+".snapshot")); !os.IsNotExist(err) {
		t.Fatal("copy still present")
	}
}
