package redis

import (
	"errors"
	"strings"
	"testing"
)

func TestBoundedDecoder(t *testing.T) {
	payload := "*5\r\n:1\r\n$2\r\n\x00\xff\r\n$-1\r\n*0\r\n$0\r\n\r\n"
	d := NewDecoder(strings.NewReader(payload + "+OK\r\n"))
	budget := 800
	r, e := d.DecodeBounded(&budget)
	if e != nil || len(r.Array) != 5 || string(r.Array[1].Value) != "\x00\xff" || r.Array[2].Value != nil || r.Array[3].Array == nil || r.Array[4].Value == nil {
		t.Fatal(r, e)
	}
	if budget >= 800 {
		t.Fatal(budget)
	}
	if v, e := d.DecodeBounded(&budget); e != nil || string(v.Value) != "OK" {
		t.Fatal(v, e)
	}
	if _, e := d.DecodeBounded(&budget); !errors.Is(e, ErrReplyBudget) {
		t.Fatal(budget, e)
	}
	if _, e := d.Decode(); !errors.Is(e, ErrFailedDecoder) {
		t.Fatal(e)
	}
	for _, raw := range []string{"$536870912\r\n", "*1048576\r\n", strings.Repeat("*1\r\n", 34) + "+OK\r\n"} {
		limit := 8192
		if _, e := NewDecoder(strings.NewReader(raw)).DecodeBounded(&limit); !errors.Is(e, ErrReplyBudget) {
			t.Fatal(e)
		}
	}
	for _, raw := range []string{"%1\r\n", "$2\r\nx", "*1\r\n+bad\n", "$1\r\nx\n\n", ":1\n", "*-2\r\n", "$-2\r\n"} {
		limit := 4096
		if _, e := NewDecoder(strings.NewReader(raw)).DecodeBounded(&limit); e == nil {
			t.Fatal(raw)
		}
	}
}
