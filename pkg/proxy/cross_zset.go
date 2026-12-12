package proxy

import (
	"bytes"
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

type zInput struct {
	weight  float64
	members map[string]float64
}
type zOptions struct {
	inputs     []zInput
	aggregate  string
	withScores bool
	limit      int64
}

func scoreNumber(b []byte) (float64, bool) {
	if len(b) == 0 || len(b) > 256 || bytes.ContainsAny(b, "_xX") {
		return 0, false
	}
	n, e := strconv.ParseFloat(string(b), 64)
	if n == 0 {
		// ParseFloat 会把极小非零值舍入为零，后端拒绝这种下溢权重。
		for _, digit := range b {
			if digit == 'e' || digit == 'E' {
				break
			}
			if digit >= '1' && digit <= '9' {
				return 0, false
			}
		}
	}
	return n, e == nil && !math.IsNaN(n)
}

func parseZOptions(op string, count int, opts []*redis.Resp) (zOptions, *redis.Resp) {
	z := zOptions{inputs: make([]zInput, count), aggregate: "SUM"}
	for i := range z.inputs {
		z.inputs[i].weight = 1
	}
	if op == "ZINTERCARD" {
		limit, e := cardLimit(opts)
		z.limit = limit
		return z, e
	}
	for len(opts) != 0 {
		token := opts[0].Value
		opts = opts[1:]
		switch {
		case streamTokenEqual(token, "WITHSCORES"):
			z.withScores = true
		case op != "ZDIFF" && len(opts) >= count && streamTokenEqual(token, "WEIGHTS"):
			for i := range count {
				v, ok := scoreNumber(opts[i].Value)
				if !ok {
					return z, redis.NewErrorf("ERR weight value is not a float")
				}
				z.inputs[i].weight = v
			}
			opts = opts[count:]
		case op != "ZDIFF" && len(opts) > 0 && streamTokenEqual(token, "AGGREGATE"):
			if !streamSubcommandSupported(opts[0].Value, []string{"SUM", "MIN", "MAX"}) {
				return z, redis.NewErrorf("ERR syntax error")
			}
			z.aggregate = strings.ToUpper(string(opts[0].Value))
			opts = opts[1:]
		default:
			return z, redis.NewErrorf("ERR syntax error")
		}
	}
	return z, nil
}

func (x *crossQuery) readScores(i int, key *redis.Resp) (map[string]float64, *redis.Resp) {
	t := x.call(x.byKey[i], []*redis.Resp{bulkReply("TYPE"), key})
	if t.IsError() {
		return nil, t
	}
	if !t.IsString() {
		return nil, redis.NewErrorf("ERR invalid TYPE reply")
	}
	out := make(map[string]float64)
	cmd, stride := "ZSCAN", 2
	switch string(t.Value) {
	case "none":
		return out, nil
	case "set":
		cmd, stride = "SSCAN", 1
	case "zset":
	default:
		return nil, redis.NewErrorf("WRONGTYPE Operation against a key holding the wrong kind of value")
	}
	e := x.scan(i, key, cmd, func(items []*redis.Resp) *redis.Resp {
		if len(items)%stride != 0 {
			return redis.NewErrorf("ERR unpaired ZSCAN member")
		}
		for j := 0; j < len(items); j += stride {
			m := items[j]
			if !m.IsBulkBytes() || m.Value == nil {
				return redis.NewErrorf("ERR invalid member")
			}
			score := 1.0
			if stride == 2 {
				v, ok := scoreNumber(items[j+1].Value)
				if !ok || !items[j+1].IsBulkBytes() {
					return redis.NewErrorf("ERR invalid ZSCAN score")
				}
				score = v
			}
			if !x.take(192 + len(m.Value)) {
				return crossBudgetError()
			}
			out[string(m.Value)] = score
		}
		return nil
	})
	return out, e
}

// 乘积为 0*Inf、加和为正负 Inf 相抵时，遵循后端聚合约定。
func zValue(n float64) float64 {
	if math.IsNaN(n) {
		return 0
	}
	return n
}
func (z zOptions) merge(a, b float64) float64 {
	switch z.aggregate {
	case "SUM":
		return zValue(a + b)
	case "MIN":
		if b < a {
			return b
		}
	case "MAX":
		if b > a {
			return b
		}
	}
	return a
}

func (x *crossQuery) zsets(keys []*redis.Resp) *redis.Resp {
	op := x.r.OpStr
	z, err := parseZOptions(op, len(keys), x.r.Multi[2+len(keys):])
	if err != nil {
		return err
	}
inputs:
	for i, k := range keys {
		for j, other := range keys[:i] {
			if bytes.Equal(other.Value, k.Value) {
				z.inputs[i].members = z.inputs[j].members
				continue inputs
			}
		}
		values, e := x.readScores(i, k)
		if e != nil {
			return e
		}
		z.inputs[i].members = values
	}
	if op != "ZDIFF" {
		// 按基数升序合并，与后端累加顺序一致。相同输入键仍分别使用各自权重。
		slices.SortStableFunc(z.inputs, func(a, b zInput) int { return cmp.Compare(len(a.members), len(b.members)) })
	}
	result := make(map[string]float64)
	for i, in := range z.inputs {
		if e := x.check(); e != nil {
			return e
		}
		switch {
		case i == 0 || op == "ZUNION":
			for m, s := range in.members {
				value := zValue(s * in.weight)
				if old, ok := result[m]; ok {
					value = z.merge(old, value)
				}
				result[m] = value
			}
		case op == "ZDIFF":
			for m := range in.members {
				delete(result, m)
			}
		default:
			for m, old := range result {
				if s, ok := in.members[m]; ok {
					result[m] = z.merge(old, zValue(s*in.weight))
				} else {
					delete(result, m)
				}
			}
		}
	}
	if op == "ZINTERCARD" {
		n := int64(len(result))
		if z.limit != 0 {
			n = min(n, z.limit)
		}
		return intReply(n)
	}
	if len(result) > x.d.config.CrossSlotMaxResults {
		return redis.NewErrorf("ERR cross-slot result limit exceeded")
	}
	width := 1
	if z.withScores {
		width = 2
	}
	if !x.take((32 + 128*width) * len(result)) {
		return crossBudgetError()
	}
	type ranked struct {
		member string
		score  float64
	}
	rows := make([]ranked, 0, len(result))
	for m, n := range result {
		rows = append(rows, ranked{m, n})
	}
	slices.SortFunc(rows, func(a, b ranked) int {
		if n := cmp.Compare(a.score, b.score); n != 0 {
			return n
		}
		return cmp.Compare(a.member, b.member)
	})
	out := make([]*redis.Resp, 0, len(rows)*width)
	for _, row := range rows {
		if !x.take(len(row.member)) {
			return crossBudgetError()
		}
		if z.withScores && x.r != nil && x.r.resp3 {
			if !x.take(96) {
				return crossBudgetError()
			}
			out = append(out, arrayReply(bulkReply(row.member), &redis.Resp{Type: redis.TypeDouble, Value: []byte(scoreText(row.score))}))
			continue
		}
		out = append(out, bulkReply(row.member))
		if z.withScores {
			out = append(out, bulkReply(scoreText(row.score)))
		}
	}
	return redis.NewArray(out)
}

// 与后端有序索引一致，将负零归一为正零，保留可回读的十进制和无穷值。
func scoreText(n float64) string {
	if math.IsNaN(n) {
		return "nan"
	}
	if math.IsInf(n, 1) {
		return "inf"
	}
	if math.IsInf(n, -1) {
		return "-inf"
	}
	if n == 0 {
		return "0"
	}
	if math.Abs(n) <= 1<<62 && math.Trunc(n) == n {
		return strconv.FormatInt(int64(n), 10)
	}
	scientific := strconv.FormatFloat(n, 'e', -1, 64)
	mantissa, power, _ := strings.Cut(scientific, "e")
	exp, _ := strconv.Atoi(power)
	digits := len(strings.TrimPrefix(mantissa, "-"))
	if strings.Contains(mantissa, ".") {
		digits--
	}
	k := exp - digits + 1
	if k >= 0 && exp < digits+7 || k < 0 && (k > -7 || exp > -4 && exp < 4) {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return mantissa + "e" + power[:1] + strings.TrimLeft(power[1:], "0")
}
