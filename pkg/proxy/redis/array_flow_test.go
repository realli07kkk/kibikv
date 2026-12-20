package redis

import (
	"bytes"
	"strconv"
	"testing"
)

func TestMultiBulkFrameAllocation(t *testing.T) {
	frame := []byte("*101\r\n$4\r\nMGET\r\n")
	for i := range 100 {
		k := "key:" + strconv.Itoa(i)
		frame = append(frame, "$"+strconv.Itoa(len(k))+"\r\n"+k+"\r\n"...)
	}
	d := NewFrameDecoder(8192)
	var m []*Resp
	var err error
	allocs := testing.AllocsPerRun(1, func() { m, err = d.DecodeMultiBulk(frame) })
	if err != nil || len(m) != 101 {
		t.Fatal(err, len(m))
	}
	clear(frame)
	if _, err := d.DecodeMultiBulk([]byte("*1\r\n$4\r\nPING\r\n")); err != nil {
		t.Fatal(err)
	}
	for i, arg := range m[1:] {
		if !arg.IsBulkBytes() || !bytes.Equal(arg.Value, []byte("key:"+strconv.Itoa(i))) {
			t.Fatalf("第 %d 个参数被覆盖", i)
		}
	}
	t.Logf("decode keys=100 allocations=%.0f", allocs)
	t.Run("candidateCost", func(t *testing.T) {
		if allocs > 6 {
			t.Errorf("完整帧不应逐参数分配对象，实际 %.0f 次", allocs)
		}
	})
}

func TestArrayBlockBoundaries(t *testing.T) {
	for _, n := range []int{0, 1, 127, 128, 129, 1025} {
		b := []byte("*" + strconv.Itoa(n) + "\r\n")
		for i := range n {
			b = append(b, "$1\r\n"...)
			b = append(b, byte(i), '\r', '\n')
		}
		resp, err := DecodeFromBytes(b)
		if err != nil || resp.Array == nil || len(resp.Array) != n {
			t.Fatal(n, err)
		}
		if n > 0 {
			args, e := DecodeMultiBulkFromBytes(b)
			if e != nil || len(args) != n {
				t.Fatal(n, e)
			}
			for i, arg := range args {
				if !bytes.Equal(arg.Value, []byte{byte(i)}) || !bytes.Equal(resp.Array[i].Value, arg.Value) {
					t.Fatal(n, i)
				}
			}
			if _, e = DecodeMultiBulkFromBytes(b[:len(b)-1]); e == nil {
				t.Fatal("截断参数被接受")
			}
		} else if _, e := DecodeMultiBulkFromBytes(b); e == nil {
			t.Fatal("空请求被接受")
		}
	}
	nested := []byte("*3\r\n*-1\r\n*0\r\n*1\r\n:4\r\n")
	v, e := DecodeFromBytes(nested)
	if e != nil || len(v.Array) != 3 || v.Array[0].Array != nil || v.Array[1].Array == nil || string(v.Array[2].Array[0].Value) != "4" {
		t.Fatal(v, e)
	}
	if _, e := DecodeMultiBulkFromBytes(nested); e == nil {
		t.Fatal("多键命令接受嵌套参数")
	}
}
