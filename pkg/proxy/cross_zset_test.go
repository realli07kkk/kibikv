package proxy

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestCrossSlotScoreText(t *testing.T) {
	for _, n := range []float64{0, math.Inf(-1), math.Inf(1), math.MaxFloat64, math.SmallestNonzeroFloat64, 1e-4, -1.125e-9, 9007199254740994, 1 << 62, 1.7e+30, 0.1, 1.23456} {
		text := scoreText(n)
		if got, e := strconv.ParseFloat(text, 64); e != nil || got != n {
			t.Fatal(n, text, got, e)
		}
	}
	if scoreText(math.Copysign(0, -1)) != "0" || scoreText(1e-9) != "1e-9" || scoreText(1e-4) != "0.0001" {
		t.Fatal("score format")
	}
	for _, v := range []string{"", "NaN", " 0", "1e+999", "0xfp0", "1_2", "1e-9999"} {
		if _, ok := scoreNumber([]byte(v)); ok {
			t.Fatal(v)
		}
	}
}

func TestCrossSlotZSetValidation(t *testing.T) {
	c := newProxyConfig()
	if c.crossSlotAllowed("LCS") || c.crossSlotAllowed("ZUNION") {
		t.Fatal("default enabled")
	}
	c.CrossSlotLCSEnabled = true
	c.CrossSlotMaxBytes = 3
	if c.Validate() == nil {
		t.Fatal("unlimited LCS")
	}
	for _, args := range [][]string{
		{"ZDIFF", "weights", "1", "1"}, {"ZINTER", "aggregate", "COUNT"}, {"ZINTERCARD", "LIMIT", "-1"}, {"ZINTERCARD", "withscores"},
		{"ZUNION", "weights", "1"}, {"ZINTER", "weights", "1", "NaN"}, {"ZUNION", "unknown"},
	} {
		if _, e := parseZOptions(args[0], 2, queryArgs(args[1:]...)); e == nil {
			t.Fatal(args)
		}
	}
	for _, args := range [][]string{{"LEN", "IDX"}, {"MINMATCHLEN", "notint"}, {"MINMATCHLEN"}, {"foo"}} {
		if _, e := parseLCS(queryArgs(args...)); e == nil {
			t.Fatal(args)
		}
	}
}

func TestCrossSlotZSetResponseLimits(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "TYPE":
			return redis.NewString([]byte("zset"))
		case "ZSCAN":
			switch a[1] {
			case "unpaired":
				return setPage("0", "member")
			case "bad":
				return setPage("0", "member", "NaN")
			case "private":
				return redistest.Error("NOPERM hidden")
			}
			return setPage("0", "a", "1", "b", "2")
		case "GETRANGE":
			switch a[1] {
			case "huge":
				return bulkReply(strings.Repeat("a", maxLCSBytes+1))
			case "big", "big2":
				return bulkReply(strings.Repeat("x", 1600))
			case "mid":
				return bulkReply(strings.Repeat("x", 400))
			case "left":
				return bulkReply("aXb")
			default:
				return bulkReply("aYb")
			}
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
		c.CrossSlotLCSEnabled = true
		c.CrossSlotZSetsEnabled = true
		c.CrossSlotMaxResults = 1
	})
	s := &Session{config: d.config}
	for _, args := range [][]string{
		{"unpaired", "ZUNION", "2", "unpaired", "b"}, {"score", "ZDIFF", "2", "bad", "b"}, {"NOPERM", "ZINTER", "2", "private", "b"},
		{"result limit", "ZUNION", "2", "x", "y"}, {"work limit", "LCS", "big", "big2"}, {"result limit", "LCS", "left", "right", "idx"},
		{"oversized", "LCS", "huge", "other"}, {"CROSSSLOT", "ZDIFFSTORE", "destination", "2", "a", "b"},
	} {
		streamRespErrorContains(t, streamCall(t, s, d, args[1:]...), args[0])
	}
	streamRespErrorContains(t, streamCall(t, s, d, "LCS", "big", "huge"), "oversized")
	if got := string(streamCall(t, s, d, "ZINTERCARD", "2", "x", "y").Value); got != "2" {
		t.Fatal(got)
	}
	d2 := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.CrossSlotLCSEnabled = true; c.CrossSlotMaxBytes = 64 << 10 })
	streamRespErrorContains(t, streamCall(t, &Session{config: d2.config}, d2, "LCS", "big", "mid"), "memory budget")
}

func TestCrossSlotZSetReactor(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "TYPE":
			return redis.NewString([]byte("zset"))
		case "ZSCAN":
			return setPage("0", "a", "2", "a", "2")
		case "GETRANGE":
			return bulkReply("hello")
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) {
		c.ProxyRawPassthrough = true
		c.CrossSlotZSetsEnabled = true
		c.CrossSlotLCSEnabled = true
	})
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("ZUNION", "3", "a", "b", "b", "WEIGHTS", "1", "2", "3", "withscores")
	c.send("LCS", "a", "b", "LEN")
	if v := c.reply(); len(v.Array) != 2 || string(v.Array[1].Value) != "12" || srv.CountCommand("ZSCAN") != 2 {
		t.Fatal(v, srv.Commands())
	}
	if c.replyValue() != "5" {
		t.Fatal("LCS")
	}
}
