package migration

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hdt3213/rdb/crc64jones"
	"github.com/hdt3213/rdb/model"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/rdbdiff"
	"github.com/realli07kkk/kibikv/pkg/shake/config"
)

func TestVerifyRequiresPrimaryOnBothSides(t *testing.T) {
	t.Chdir(t.TempDir())
	old := config.Opt
	defer func() { config.Opt = old }()
	// 两端返回完全相同的单键 DUMP，节点降级时 run_id 不变。
	raw := []byte{0, 1, 'v', 81, 0}
	crc := crc64jones.New()
	crc.Write(raw)
	dump := string(binary.LittleEndian.AppendUint64(raw, crc.Sum64()))
	for _, tc := range []struct {
		name, side, role, want string
		after                  int32
	}{
		{"stable", "", "", "equal", 0},
		{"source-replica", "source", "slave", "failed", 0},
		{"target-replica", "target", "replica", "failed", 0},
		{"role-unknown", "target", "", "failed", 0},
		{"demoted-before-scan", "source", "slave", "failed", 1},
		{"demoted-after-scan", "target", "slave", "review", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := func(side string) Endpoint {
				var probes atomic.Int32
				server := redistest.NewServer(t, func(a []string) *redistest.Resp {
					switch strings.ToUpper(a[0]) {
					case "PING":
						return redistest.String("PONG")
					case "INFO":
						switch a[1] {
						case "server":
							return redistest.Bulk("run_id:" + side + "\r\nvalkey_version:9.2.2\r\nredis_version:7.2.4\r\n")
						case "replication":
							if side == tc.side && probes.Add(1) > tc.after {
								return redistest.Bulk("role:" + tc.role + "\r\n")
							}
							return redistest.Bulk("role:master\r\n")
						case "keyspace":
							return redistest.Bulk("db0:keys=1,expires=0,avg_ttl=0\r\n")
						}
					case "SCAN":
						return redistest.Array(redistest.Bulk("0"), redistest.Array(redistest.Bulk("key")))
					case "DUMP":
						return redistest.Bulk(dump)
					case "PEXPIRETIME":
						return redistest.Int("-1")
					case "SELECT":
						return redistest.OK()
					}
					return redistest.Error("ERR unexpected command")
				})
				return Endpoint{Kind: EndpointStandalone, Address: server.Addr()}
			}
			s := Spec{ID: "check", Name: "check", Mode: ModeScan, Source: endpoint("source"), Target: endpoint("target")}
			var result CheckResult
			err := Inspect(t.Context(), "verify", CheckInput{Spec: s}, func(v CheckResult) error {
				result = v
				return nil
			})
			if err != nil || result.State != tc.want || tc.want == "equal" && result.Equal != 1 {
				t.Fatalf("校验结果 %s，期望 %s，匹配 %d，原因 %s，错误 %v", result.State, tc.want, result.Equal, result.Error, err)
			}
		})
	}
}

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

func TestCheckHashFieldTTL(t *testing.T) {
	hash := &model.HashObject{Hash: map[string][]byte{}, FieldExpirations: map[string]int64{}}
	for i := range 80 {
		key := fmt.Sprint(i)
		hash.Hash[key] = []byte("v")
		hash.FieldExpirations[key] = 2000999
	}
	entry := func() rdbdiff.Entry {
		digest, ok := logicalDigest(hash)
		if !ok {
			t.Fatal("无法计算摘要")
		}
		return rdbdiff.Entry{Group: 1, Key: "hash", Metadata: model.HashType + "\x00" + digest}
	}
	left := entry()
	for _, tc := range []struct {
		expires, tolerance int64
		equal              bool
	}{
		{2001000, 1, true}, {2001000, 0, false}, {2001001, 1, false}, {2000998, 1, true}, {0, 60000, false},
	} {
		hash.FieldExpirations["23"] = tc.expires
		v := CheckResult{Tolerance: tc.tolerance}
		v.compare(left, entry(), false, 1000)
		if (v.Equal == 1) != tc.equal || (v.TTL == 1) == tc.equal || v.Content != 0 {
			t.Errorf("%+v equal=%d ttl=%d content=%d", tc, v.Equal, v.TTL, v.Content)
		}
	}
	hash.Hash["23"] = []byte("other")
	v := CheckResult{Tolerance: 60000}
	v.compare(left, entry(), false, 1000)
	if v.Content != 1 {
		t.Fatal("字段值差异被容差掩盖")
	}
}
