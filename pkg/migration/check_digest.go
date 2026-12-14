package migration

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"maps"
	"math"
	"slices"

	"github.com/hdt3213/rdb/crc64jones"
	"github.com/hdt3213/rdb/model"
	"github.com/hdt3213/rdb/parser"

	"github.com/realli07kkk/kibikv/pkg/shake/rdb"
)

type valueDigest struct{ hash.Hash }

func (h valueDigest) number(n uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	_, _ = h.Write(b[:])
}
func (h valueDigest) part(v []byte) { h.number(uint64(len(v))); _, _ = h.Write(v) }

// 过期时间单独按字段排序后的序号保存。只存有期限的字段，不记录字段名或值。
func (h valueDigest) fields(m map[string][]byte, ttl map[string]int64) []byte {
	var expires []byte
	h.number(uint64(len(m)))
	for i, k := range slices.Sorted(maps.Keys(m)) {
		h.part([]byte(k))
		h.part(m[k])
		if at := ttl[k]; at > 0 {
			expires = binary.BigEndian.AppendUint32(expires, uint32(i))
			expires = binary.BigEndian.AppendUint64(expires, uint64(at))
		}
	}
	return expires
}

// 仅在字段名和值的摘要一致时，按相同字段逐一比较绝对时间。按容差分桶
// 会在桶边界误报，即使两个时间戳只相差一毫秒。
func compareHashDigest(a, b string, tolerance int64) (sameContent, sameTTL bool) {
	if len(a) < sha256.Size || len(b) < sha256.Size || a[:sha256.Size] != b[:sha256.Size] {
		return false, false
	}
	a, b = a[sha256.Size:], b[sha256.Size:]
	if len(a) != len(b) || len(a)%12 != 0 {
		return true, false
	}
	for len(a) > 0 {
		x, y := binary.BigEndian.Uint64([]byte(a[4:12])), binary.BigEndian.Uint64([]byte(b[4:12]))
		if a[:4] != b[:4] || max(x, y)-min(x, y) > uint64(tolerance) {
			return true, false
		}
		a, b = a[12:], b[12:]
	}
	return true, true
}

// 按值的逻辑顺序比较。无序集合先排序，所有二进制片段都包含长度，避免分隔符歧义。
func logicalDigest(o model.RedisObject) (string, bool) {
	h := valueDigest{sha256.New()}
	switch v := o.(type) {
	case *model.StringObject:
		h.part(v.Value)
	case *model.ListObject:
		for _, b := range v.Values {
			h.part(b)
		}
	case *model.HashObject:
		expires := h.fields(v.Hash, v.FieldExpirations)
		if len(expires)+sha256.Size+len(model.HashType)+1 > maxCheckDump {
			return "", false
		}
		return string(h.Sum(nil)) + string(expires), true
	case *model.PathHashObject:
		for _, path := range slices.Sorted(maps.Keys(v.Paths)) {
			h.part([]byte(path))
			h.fields(v.Paths[path], nil)
		}
	case *model.SetObject:
		slices.SortFunc(v.Members, bytes.Compare)
		for _, b := range v.Members {
			h.part(b)
		}
	case *model.ZSetObject:
		slices.SortFunc(v.Entries, func(x, y *model.ZSetEntry) int { return cmp.Compare(x.Member, y.Member) })
		for _, x := range v.Entries {
			h.part([]byte(x.Member))
			h.number(math.Float64bits(x.Score))
		}
	default:
		return "", false
	}
	return string(h.Sum(nil)), true
}

// DUMP 是类型、对象体、二字节版本及 CRC。先校验再补空键名，复用已验证的 RDB 解码器。
// Stream 的消费组、待确认列表等可能受内部表示影响，仅在归一化对象体一致时确认。
func dumpDigest(raw string, targetValkey bool) (string, string, bool) {
	return dumpDigestAt(raw, targetValkey, 0)
}

func dumpDigestAt(raw string, targetValkey bool, now int64) (string, string, bool) {
	if len(raw) < 11 {
		return "", "", false
	}
	n := len(raw) - 10
	version := binary.LittleEndian.Uint16([]byte(raw[n : n+2]))
	crc := crc64jones.New()
	_, _ = crc.Write([]byte(raw[:n+2]))
	if crc.Sum64() != binary.LittleEndian.Uint64([]byte(raw[n+2:])) {
		return "", "", false
	}
	if version == 0 || version > 13 && version != 80 && version != 81 {
		return "", "", false
	}
	var b bytes.Buffer
	if version >= 80 {
		fmt.Fprintf(&b, "VALKEY%03d", version)
	} else {
		fmt.Fprintf(&b, "REDIS%04d", version)
	}
	b.WriteByte(raw[0])
	b.WriteByte(0)
	b.WriteString(raw[1:n])
	b.WriteByte(255)
	if version >= 5 {
		b.Write(make([]byte, 8))
	}
	size := b.Len()
	dec := parser.NewDecoder(&b)
	var obj model.RedisObject
	var count int
	if e := dec.Parse(func(v model.RedisObject) bool { obj = v; count++; return count == 1 }); e != nil || obj == nil || count != 1 || dec.GetReadCount() != size {
		return "", "", false
	}
	if obj.GetType() == model.StreamType {
		value, e := rdb.ConvertDump(raw, targetValkey)
		if e != nil || len(value) < 11 {
			return "", "", false
		}
		digest := sha256.Sum256([]byte(value[:len(value)-10]))
		return model.StreamType, string(digest[:]), true
	}
	if now > 0 {
		trimExpiredFields(obj, now)
	}
	sum, ok := logicalDigest(obj)
	return obj.GetType(), sum, ok
}

func trimExpiredFields(obj model.RedisObject, now int64) bool {
	v, ok := obj.(*model.HashObject)
	if !ok {
		return false
	}
	for k, t := range v.FieldExpirations {
		if t > 0 && t <= now {
			delete(v.Hash, k)
			delete(v.FieldExpirations, k)
		}
	}
	return len(v.Hash) == 0
}

// MatchRestoredValue 用归档对象核对回读的 DUMP。会丢弃已经过期的字段并排序集合，调用后释放源对象。
func MatchRestoredValue(obj model.RedisObject, raw, actual string, now int64) bool {
	if raw == actual && raw != "" {
		return true
	}
	if trimExpiredFields(obj, now) {
		return actual == ""
	}
	if actual == "" {
		return false
	}
	kind, got, ok := dumpDigestAt(actual, true, now)
	if !ok || kind != obj.GetType() {
		return false
	}
	if kind == model.StreamType {
		_, want, ok := dumpDigest(raw, true)
		return ok && want == got
	}
	want, ok := logicalDigest(obj)
	return ok && want == got
}
