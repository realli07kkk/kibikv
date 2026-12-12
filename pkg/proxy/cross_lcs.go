package proxy

import (
	"bytes"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	maxLCSBytes = 64 << 10
	maxLCSCells = 2 << 20
)

type lcsOptions struct {
	length, index, withLength bool
	minLength                 int64
}

func parseLCS(opts []*redis.Resp) (lcsOptions, *redis.Resp) {
	var o lcsOptions
	for i := 0; i < len(opts); i++ {
		arg := opts[i].Value
		switch {
		case streamTokenEqual(arg, "IDX"):
			o.index = true
		case streamTokenEqual(arg, "LEN"):
			o.length = true
		case streamTokenEqual(arg, "WITHMATCHLEN"):
			o.withLength = true
		case streamTokenEqual(arg, "MINMATCHLEN") && i+1 < len(opts):
			i++
			n, e := strconv.ParseInt(string(opts[i].Value), 10, 64)
			if e != nil {
				return o, redis.NewErrorf("ERR invalid MINMATCHLEN")
			}
			o.minLength = max(0, n)
		default:
			return o, redis.NewErrorf("ERR syntax error")
		}
	}
	if o.index && o.length {
		return o, redis.NewErrorf("ERR If you want both the length and indexes, please just use IDX.")
	}
	return o, nil
}

func (x *crossQuery) lcs(keys []*redis.Resp) *redis.Resp {
	opts, e := parseLCS(x.r.Multi[3:])
	if e != nil {
		return e
	}
	var inputs [2][]byte
	for i, k := range keys {
		v := x.call(x.byKey[i], []*redis.Resp{bulkReply("GETRANGE"), k, bulkReply("0"), bulkReply(strconv.Itoa(maxLCSBytes))})
		if v.IsError() {
			if bytes.HasPrefix(v.Value, []byte("WRONGTYPE")) {
				return redis.NewErrorf("ERR The specified keys must contain string values")
			}
			return v
		}
		if !v.IsBulkBytes() || len(v.Value) > maxLCSBytes {
			return redis.NewErrorf("ERR invalid or oversized LCS input")
		}
		inputs[i] = v.Value
	}
	return x.subsequence(inputs[0], inputs[1], opts)
}

// 先按字节长度限制矩阵，再分配。回溯等长分支保持与目标主库一致。
func (x *crossQuery) subsequence(a, b []byte, o lcsOptions) *redis.Resp {
	width := len(b) + 1
	if len(a)+1 > maxLCSCells/width {
		return redis.NewErrorf("ERR cross-slot LCS work limit exceeded")
	}
	size := (len(a) + 1) * width
	if !x.take(4 * size) {
		return crossBudgetError()
	}
	table := make([]uint32, size)
	for i, ca := range a {
		if i%16 == 0 {
			if e := x.check(); e != nil {
				return e
			}
		}
		for j, cb := range b {
			p := (i+1)*width + j + 1
			if ca == cb {
				table[p] = table[p-width-1] + 1
			} else {
				table[p] = max(table[p-width], table[p-1])
			}
		}
	}
	n := int(table[len(table)-1])
	if o.length {
		return intReply(int64(n))
	}
	if !x.take(n) {
		return crossBudgetError()
	}
	seq := make([]byte, n)
	matches := make([]*redis.Resp, 0)
	end := n
	i, j := len(a), len(b)
	for i > 0 && j > 0 {
		if a[i-1] != b[j-1] {
			at := i*width + j
			if table[at-width] > table[at-1] {
				i--
			} else {
				j--
			}
			continue
		}
		start := i
		for i > 0 && j > 0 && a[i-1] == b[j-1] {
			i--
			j--
			end--
			seq[end] = a[i]
		}
		span := int64(start - i)
		if !o.index || span < o.minLength {
			continue
		}
		if len(matches) >= x.d.config.CrossSlotMaxResults {
			return redis.NewErrorf("ERR cross-slot result limit exceeded")
		}
		if !x.take(1024) {
			return crossBudgetError()
		}
		pair := func(pos int) *redis.Resp { return arrayReply(intReply(int64(pos)), intReply(int64(pos)+span-1)) }
		parts := []*redis.Resp{pair(i), pair(j)}
		if o.withLength {
			parts = append(parts, intReply(span))
		}
		matches = append(matches, redis.NewArray(parts))
	}
	if o.index {
		v := arrayReply(bulkReply("matches"), redis.NewArray(matches), bulkReply("len"), intReply(int64(n)))
		if x.r != nil && x.r.resp3 {
			v.Type = redis.TypeMap
		}
		return v
	}
	return redis.NewBulkBytes(seq)
}
