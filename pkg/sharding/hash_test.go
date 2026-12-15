package sharding

import (
	"bytes"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/internal/testslots"
)

func TestShardVectors(t *testing.T) {
	for _, v := range testslots.Vectors(t) {
		part, tagged := Tag(v.Key)
		if tagged != v.Tagged || !bytes.Equal(part, v.Part) || Hash(v.Key) != v.Hash || Slot(v.Key) != v.Slot {
			t.Fatalf("hash changed for key %x", v.Key)
		}
	}
}
