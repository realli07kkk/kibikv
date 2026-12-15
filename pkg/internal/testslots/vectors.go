// Package testslots 读取主模块和独立压测模块共用的分片契约向量。仅由测试使用。
package testslots

import (
	"encoding/json"
	"os"
	"testing"
)

type Vector struct {
	Key, Part []byte
	Tagged    bool
	Hash      uint32
	Slot      int
	Logical   int64
}

func Vectors(t testing.TB) []Vector {
	t.Helper()
	raw, err := os.ReadFile("../../tools/kibikv-bench/internal/keyspace/testdata/slots.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []Vector
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		t.Fatal("invalid hash vectors", err)
	}
	return rows
}
