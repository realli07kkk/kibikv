package proxy

import (
	"bytes"
	"math/bits"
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

func (x *crossQuery) parallelLCS() bool {
	return x.r.OpStr == "LCS" && x.r.ACLIdentity == nil && len(x.nodes) == 2
}

// 两个主库先按键序预约。名额不足时一个请求也不写。只并行建立本次
// 运算的两条短连接，全部返回后才允许读取，结束时仍由 x.close 统一释放。
func (x *crossQuery) prepareLCS() *redis.Resp {
	for _, n := range x.nodes {
		if e := x.check(); e != nil {
			return e
		}
		l, fail := x.d.reserveDedicated(x.r, n.addr, dedicatedPinned, x.version, dedicatedCross)
		if fail != nil {
			return fail
		}
		n.wire = l
	}
	connect := func(n *crossNode) *redis.Resp {
		_, fail := x.d.connectDedicated(n.wire, x.r, x.version, x.deadline)
		return fail
	}
	done := make(chan *redis.Resp, 1)
	go func() { done <- connect(x.nodes[1]) }()
	first := connect(x.nodes[0])
	last := <-done
	if first != nil {
		return first
	}
	return last
}

func (x *crossQuery) lcs(keys []*redis.Resp) *redis.Resp {
	opts, e := parseLCS(x.r.Multi[3:])
	if e != nil {
		return e
	}
	args := func(k *redis.Resp) []*redis.Resp {
		return []*redis.Resp{bulkReply("GETRANGE"), k, bulkReply("0"), bulkReply(strconv.Itoa(maxLCSBytes))}
	}
	parallel := x.parallelLCS()
	if parallel {
		// 先发出两个有界读取。解码仍按输入顺序，共用一份预算。
		for i, k := range keys {
			if fail := x.beginCall(); fail != nil {
				return fail
			}
			l := x.byKey[i].wire
			if err := l.wire.enc.EncodeMultiBulk(args(k), true); err != nil {
				l.stop("failed")
				return crossReply(nil, err)
			}
		}
	}
	var inputs [2][]byte
	for i, k := range keys {
		var v *redis.Resp
		if parallel {
			if e := x.check(); e != nil {
				return e
			}
			l := x.byKey[i].wire
			reply, err := l.wire.readReply(&x.remaining)
			if err != nil {
				l.stop("failed")
			} else {
				l.touch()
			}
			v = crossReply(reply, err)
		} else {
			v = x.call(x.byKey[i], args(k))
		}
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

// 每行相邻两个前缀的 LCS 长度只差 0 或 1。用一位记录一次增长，
// 一行的置位总数即其长度。LEN 只需滚动更新一行，其余模式保留回溯所需的位。
func (x *crossQuery) lcsRows(a, b []byte, lengthOnly bool) ([]uint64, int, *redis.Resp) {
	if len(a) == 0 || len(b) == 0 {
		return nil, 0, nil
	}
	width := (len(b) + 63) / 64
	height := len(a)
	if lengthOnly {
		height = 1
	}
	// 只为两边都有的字节建掩码，避免短串与长串比较时分配 256 个长掩码。
	var present [256]bool
	for _, c := range a {
		present[c] = true
	}
	var index [256]int
	masks := make([]uint64, width*min(len(a), len(b), 256))
	count := 0
	for j, c := range b {
		if !present[c] {
			continue
		}
		if index[c] == 0 {
			count++
			index[c] = count
		}
		masks[(index[c]-1)*width+j/64] |= uint64(1) << (j % 64)
	}
	table := make([]uint64, height*width)
	prev := table[:width]
	for i, ca := range a {
		if i%16 == 0 {
			if e := x.check(); e != nil {
				return nil, 0, e
			}
		}
		row := prev
		if !lengthOnly {
			row = table[i*width : (i+1)*width]
		}
		if index[ca] == 0 {
			copy(row, prev)
			prev = row
			continue
		}
		mask := masks[(index[ca]-1)*width : index[ca]*width]
		// 旧增长点与本字节的匹配位置构成候选。减去左移一位并补 1 的旧行，
		// 借位在每个区间的第一个候选处停止。移位进位和减法借位均须跨字传递。
		shift, borrow := uint64(1), uint64(0)
		for j, old := range prev {
			candidates := old | mask[j]
			diff, next := bits.Sub64(candidates, old<<1|shift, borrow)
			row[j] = candidates &^ diff
			shift, borrow = old>>63, next
		}
		prev = row
	}
	n := 0
	for _, word := range prev {
		n += bits.OnesCount64(word)
	}
	return table, n, nil
}

func (x *crossQuery) subsequence(a, b []byte, o lcsOptions) *redis.Resp {
	// 继续按原始矩阵扣减逻辑预算，压缩存储不放宽已有准入上限。
	if len(a)+1 > maxLCSCells/(len(b)+1) {
		return redis.NewErrorf("ERR cross-slot LCS work limit exceeded")
	}
	if !x.take(4 * (len(a) + 1) * (len(b) + 1)) {
		return crossBudgetError()
	}
	table, n, fail := x.lcsRows(a, b, o.length)
	if fail != nil {
		return fail
	}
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
	width := (len(b) + 63) / 64
	for i > 0 && j > 0 {
		if a[i-1] != b[j-1] {
			// 不匹配时当前值为上、左两者最大值。仅当该列增长时上方严格
			// 大于左方，平局仍走左方，保持 Valkey 返回的字节和区间顺序。
			at := (i-1)*width + (j-1)/64
			if table[at]&(uint64(1)<<((j-1)%64)) != 0 {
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
