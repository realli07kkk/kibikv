package proto

import (
	"bufio"
	"strings"
	"testing"
)

func TestReadBoundedBulk(t *testing.T) {
	r := NewReader(bufio.NewReader(strings.NewReader("$5\r\nvalue\r\n$3\r\nabc\r\n$-1\r\n:7\r\n")))
	if _, large, e := r.ReadBoundedBulk(4); e != nil || !large {
		t.Fatal(large, e)
	}
	if b, large, e := r.ReadBoundedBulk(3); e != nil || large || b != "abc" {
		t.Fatal(b, e)
	}
	if _, _, e := r.ReadBoundedBulk(3); e != Nil {
		t.Fatal(e)
	}
	if v, e := r.ReadReply(); e != nil || v != int64(7) {
		t.Fatal(v, e)
	}
}
