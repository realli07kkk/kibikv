package migration

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/hdt3213/rdb/model"
	"github.com/realli07kkk/kibikv/pkg/rdbdiff"
)

func TestCheckLogicalContent(t *testing.T) {
	a := &model.HashObject{Hash: map[string][]byte{"a": {0, 1}, "b": {3}}}
	b := &model.HashObject{Hash: map[string][]byte{"b": {3}, "a": {0, 1}}}
	compare := func(x, y model.RedisObject, want bool) {
		t.Helper()
		s, ok := logicalDigest(x)
		z, good := logicalDigest(y)
		if !ok || !good || (s == z) != want {
			t.Fatal("logical comparison", x.GetType(), want)
		}
	}
	compare(a, b, true)
	b.FieldExpirations = map[string]int64{"b": 1000}
	compare(a, b, false)
	x, y := [][]byte{{0}, {1, 2}}, [][]byte{{1, 2}, {0}}
	compare(&model.SetObject{Members: x}, &model.SetObject{Members: y}, true)
	compare(&model.ListObject{Values: x}, &model.ListObject{Values: [][]byte{{0, 1}, {2}}}, false)
	compare(&model.ListObject{Values: x}, &model.ListObject{Values: [][]byte{{1, 2}, {0}}}, false)
	compare(&model.ZSetObject{Entries: []*model.ZSetEntry{{Member: "x", Score: 1}}}, &model.ZSetObject{Entries: []*model.ZSetEntry{{Member: "x", Score: 2}}}, false)
	compare(&model.PathHashObject{Paths: map[string]map[string][]byte{"q": a.Hash}}, &model.PathHashObject{Paths: map[string]map[string][]byte{"p": a.Hash}}, false)
	if _, _, ok := dumpDigest("invalid data", false); ok {
		t.Fatal("bad CRC accepted")
	}
}

func TestCheckTTLAndIncomplete(t *testing.T) {
	a := rdbdiff.Entry{DB: 2, Group: 1, Key: "\xff", Metadata: "hash\x00private", Number: 9000}
	b := a
	b.Number = 9100
	v := CheckResult{Tolerance: 100}
	v.compare(a, b, false, 1000)
	b.Number++
	v.compare(a, b, false, 1000)
	b.Number = 0
	v.compare(a, b, false, 1000)
	v.compare(a, b, true, 1000)
	b.Metadata = ""
	v.compare(b, b, false, 1000)
	v.compare(a, a, false, 10000)
	if v.Equal != 1 || v.TTL != 2 || v.Ambiguous != 1 || v.Uncertain != 3 || v.Different != 2 || !v.Examples[0].Base64 {
		t.Fatal(v)
	}
	for range 200 {
		v.compare(a, rdbdiff.Entry{}, false, 1000)
	}
	data, _ := json.Marshal(v)
	if len(v.Examples) != 100 || v.Missing != 200 || bytes.Contains(data, []byte("private")) {
		t.Fatal(v.Missing)
	}
}
