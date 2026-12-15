package keyspace

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// 独立模块不依赖主仓库的 go.mod。两个模块读取同一份带二进制键的测试向量。
func TestShardVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/slots.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Key, Part []byte
		Hash      uint32
		Slot      int
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		t.Fatal(err)
	}
	for _, v := range rows {
		if !bytes.Equal(hashTagOrKey(v.Key), v.Part) || Hash(v.Key) != v.Hash || Slot(v.Key) != v.Slot {
			t.Errorf("hash changed for key %x", v.Key)
		}
	}
}
