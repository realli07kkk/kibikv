package topom

import (
	"fmt"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/internal/testslots"
	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func TestShardVectorsValkeyAcrossDatabases(t *testing.T) {
	r := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes")
	vectors := testslots.Vectors(t)
	for _, db := range []int{0, 1, 15} {
		if err := r.c.Select(db); err != nil {
			t.Fatal(err)
		}
		for _, v := range vectors {
			k := string(v.Key)
			got := r.do("SLOTSHASHKEY", k)
			if proxy.Hash(v.Key) != v.Hash || migration.CodisSlot(k) != v.Slot || fmt.Sprint(got) != fmt.Sprintf("[%d]", v.Slot) {
				t.Fatalf("db=%d key=%x slot=%v want=%d", db, v.Key, got, v.Slot)
			}
			r.do("SET", k, fmt.Sprint(db))
		}
	}
	for _, db := range []int{1, 0, 15} {
		if err := r.c.Select(db); err != nil {
			t.Fatal(err)
		}
		for _, v := range vectors {
			if r.get(string(v.Key)) != fmt.Sprint(db) {
				t.Fatal("unexpected DB", db, v.Key)
			}
		}
	}
}
