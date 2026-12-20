// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package bufio2

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

func newReader(n int, input string) *Reader {
	return &Reader{rd: strings.NewReader(input), buf: make([]byte, n)}
}

func TestRead(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "hello world %d", i)
	}
	var input = b.String()
	for n := 1; n < len(input); n++ {
		r := newReader(n, input)
		b := make([]byte, len(input))
		_, err := io.ReadFull(r, b)
		assert.MustNoError(t, err)
		assert.Must(t, string(b) == input)
	}
}

func TestReadByte(t *testing.T) {
	t.Parallel()
	var input = "hello world"
	for n := 1; n < len(input); n++ {
		r := newReader(n, input)
		var s string
		for i := 0; i < len(input); i++ {
			b1, err := r.PeekByte()
			assert.MustNoError(t, err)
			b2, err := r.ReadByte()
			assert.MustNoError(t, err)
			assert.Must(t, b1 == b2)
			s += string(b1)
		}
		assert.Must(t, s == input)
	}
}

func TestReadBytes(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "hello world %d ", i)
	}
	var input = b.String()
	for n := 1; n < len(input); n++ {
		r := newReader(n, input)
		var s string
		for i := 0; i < 30; i++ {
			b, err := r.ReadBytes(' ')
			assert.MustNoError(t, err)
			s += string(b)
		}
		assert.Must(t, s == input)
	}
}

func TestReadFull(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "hello world %d ", i)
	}
	var input = b.String()
	for n := 1; n < len(input); n++ {
		r := newReader(n, input)
		b, err := r.ReadFull(len(input))
		assert.MustNoError(t, err)
		assert.Must(t, string(b) == input)
	}
}

func TestBufferedPosition(t *testing.T) {
	r := newReader(4, "abcdefghijklmn")
	if c, err := r.PeekByte(); err != nil || c != 'a' || r.Position() != 0 {
		t.Fatal(c, err, r.Position())
	}
	owned, err := r.ReadFull(3)
	if err != nil || r.Position() != 3 || r.Buffered() != 1 {
		t.Fatal("完整缓冲读取错误", err, r.Position())
	}
	if err := r.Discard(1); err != nil {
		t.Fatal(err)
	}
	var data [5]byte
	if n, err := r.Read(data[:]); err != nil || n != 5 || string(data[:]) != "efghi" || r.Position() != 9 {
		t.Fatal("直读后位置错误", err, r.Position())
	}
	if err := r.Discard(5); err != nil || r.Position() != 14 || string(owned) != "abc" {
		t.Fatal("跨块后位置或原数据错误", err, r.Position(), string(owned))
	}
}

func newWriter(n int, b *bytes.Buffer) *Writer {
	return &Writer{wr: b, buf: make([]byte, n)}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	for n := 1; n < 20; n++ {
		var input string
		var b bytes.Buffer
		var w = newWriter(n, &b)
		for i := 0; i < 10; i++ {
			s := fmt.Sprintf("hello world %d", i)
			_, err := w.Write([]byte(s))
			assert.MustNoError(t, err)
			input += s
		}
		assert.MustNoError(t, w.Flush())
		assert.Must(t, b.String() == input)
	}
}

func TestWriteBytes(t *testing.T) {
	t.Parallel()
	var input = "hello world!!"
	for n := 1; n < 20; n++ {
		var b bytes.Buffer
		var w = newWriter(n, &b)
		for i := 0; i < len(input); i++ {
			assert.MustNoError(t, w.WriteByte(input[i]))
		}
		assert.MustNoError(t, w.Flush())
		assert.Must(t, b.String() == input)
	}
}

func TestWriteString(t *testing.T) {
	t.Parallel()
	for n := 1; n < 20; n++ {
		var input string
		var b bytes.Buffer
		var w = newWriter(n, &b)
		for i := 0; i < 10; i++ {
			s := fmt.Sprintf("hello world %d", i)
			_, err := w.WriteString(s)
			assert.MustNoError(t, err)
			input += s
		}
		assert.MustNoError(t, w.Flush())
		assert.Must(t, b.String() == input)
	}
}

func TestReservePreservesBoundaries(t *testing.T) {
	var dest bytes.Buffer
	w := NewWriterSize(&dest, 5)
	if _, e := w.WriteString("A"); e != nil {
		t.Fatal(e)
	}
	if w.Reserve(-1) != nil || w.Reserve(5) != nil || w.available() != 4 || dest.Len() != 0 {
		t.Fatal("失败的预留改变了状态")
	}
	out := w.Reserve(4)
	if len(out) != 4 || cap(out) != 4 || w.available() != 0 {
		t.Fatal("跨越当前缓冲边界")
	}
	copy(out, "BCDE")
	if _, e := w.WriteString("FG"); e != nil {
		t.Fatal(e)
	}
	if err := w.Flush(); err != nil || dest.String() != "ABCDEFG" {
		t.Fatal(err, dest.String())
	}
	w.err = io.ErrShortWrite
	if w.Reserve(1) != nil {
		t.Fatal("错误后允许继续预留")
	}
}
