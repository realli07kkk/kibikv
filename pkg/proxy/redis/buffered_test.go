package redis

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestBufferedAcknowledgements(t *testing.T) {
	const ok = "+OK\r\n"
	for _, tt := range []struct {
		typ   RespType
		input string
		sum   int64
		size  int64
	}{
		{TypeString, ok + ok, 0, 5},
		{TypeInt, ":0\r\n:1\r\n", 1, 4},
		{TypeInt, ":1\r\n:1\r\n", 2, 4},
		{TypeInt, ":0\r\n:0\r\n", 0, 4},
		{TypeInt, ":0\r\n:-1\r\n", 0, 0},
		{TypeInt, ":1\r\n:2\r\n", 0, 0},
		{TypeInt, ":1\r\n:x\r\n", 0, 0},
		{TypeInt, ":1\r\n:1\n\n", 0, 0},
		{TypeString, ok + "+other\r\n", 0, 0},
		{TypeString, ok + "-LOADING\r\n", 0, 0},
		{TypeString, ok + "+OK\r", 0, 0},
	} {
		d := NewDecoder(strings.NewReader(tt.input + "+NEXT\r\n"))
		sum, size, consumed := d.TakeAcknowledgements(tt.typ, 2)
		if consumed != (tt.size > 0) || size != tt.size || sum != tt.sum {
			t.Fatalf("错误识别回复 %q %v %v %v", tt.input, sum, size, consumed)
		}
		if consumed {
			if next, err := d.Decode(); err != nil || string(next.Value) != "NEXT" {
				t.Fatal("越过下一帧", err)
			}
		} else if d.br.Position() != 0 {
			t.Fatal("部分消费了无法合并的回复")
		}
	}
	d := NewDecoderSize(strings.NewReader(ok+ok), 6)
	if _, _, consumed := d.TakeAcknowledgements(TypeString, 2); consumed || d.br.Position() != 0 {
		t.Fatal("为凑满一组而读取半包")
	}
	for range 2 {
		if r, err := d.Decode(); err != nil || string(r.Value) != "OK" {
			t.Fatal("回退到流式解码失败", err)
		}
	}
}

func TestSmallBoundedReplyOwnership(t *testing.T) {
	for _, n := range []int{0, 6, 7, 8, 9} {
		value := strings.Repeat("v", n)
		wire := fmt.Sprintf("*1\r\n$%d\r\n%s\r\n", n, value)
		for _, resp3 := range []bool{false, true} {
			d := NewDecoderSize(strings.NewReader(wire+"+"+value+"\r\n"+wire), 13)
			read := d.DecodeBounded
			if resp3 {
				read = d.DecodeRESP3
			}
			limit := 2*96 + 8 + n + 2
			left := limit
			a, err := read(&left)
			if err != nil || left != 0 || len(a.Array) != 1 || a.Array[0].Value == nil {
				t.Fatalf("数组额度或空值错误 %v %d", err, left)
			}
			left = 96 + n + 2
			b, err := read(&left)
			if err != nil || left != 0 || b.Value == nil {
				t.Fatalf("文本额度或空值错误 %v %d", err, left)
			}
			left = limit - 1
			if _, err := read(&left); !errors.Is(err, ErrReplyBudget) {
				t.Fatalf("低于额度仍接受应答 %v", err)
			}
			if string(a.Array[0].Value) != value || string(b.Value) != value {
				t.Fatal("下一条回复改写了上一条")
			}
			for _, size := range []int{2, 12, 256} {
				var buf bytes.Buffer
				enc := NewEncoderSize(&buf, size)
				if enc.Encode(a, false) != nil || enc.Encode(b, true) != nil || buf.String() != wire+"+"+value+"\r\n" {
					t.Fatalf("写出边界错误 %d %q", size, buf.String())
				}
			}
		}
	}
}

func TestSplitEncodingMatchesIndividualCommands(t *testing.T) {
	bulk := func(s string) *Resp { return NewBulkBytes([]byte(s)) }
	for _, test := range []struct {
		width int
		multi []*Resp
	}{
		{1, []*Resp{bulk("mGet"), bulk("k"), bulk(""), NewBulkBytes(nil), bulk("\x00\r\n")}},
		{2, []*Resp{bulk("MSeT"), bulk("k"), bulk("123"), bulk("k"), bulk("\r\nv"), bulk("x"), bulk("")}},
		{1, []*Resp{bulk("a-long-command-name"), bulk("x"), bulk("z")}},
	} {
		var want bytes.Buffer
		slow := NewEncoder(&want)
		for i := 1; i < len(test.multi); i += test.width {
			cmd := append([]*Resp{test.multi[0]}, test.multi[i:i+test.width]...)
			if err := slow.EncodeMultiBulk(cmd, true); err != nil {
				t.Fatal(err)
			}
		}
		for _, size := range []int{3, 17, 1024} {
			var buf bytes.Buffer
			e := NewEncoderSize(&buf, size)
			if err := e.EncodeSplit(test.multi, test.width, false); err != nil {
				t.Fatal(err)
			}
			if size == 1024 && buf.Len() != 0 {
				t.Fatal("非末帧提前刷出")
			}
			if err := e.Flush(); err != nil || !bytes.Equal(buf.Bytes(), want.Bytes()) {
				t.Fatalf("拆分后数据有变 %v %q", err, buf.Bytes())
			}
		}
	}
	e := NewEncoder(io.Discard)
	if e.EncodeSplit([]*Resp{bulk("MSET"), bulk("k")}, 2, true) == nil ||
		e.EncodeSplit([]*Resp{bulk("DEL"), bulk("k")}, 1, true) == nil {
		t.Fatal("缺少参数或失败后仍发出命令")
	}
}

func TestPeekAfterOtherRead(t *testing.T) {
	const a = "*2\r\n$3\r\nGET\r\n$1\r\nx\r\n"
	const b = "*2\r\n$3\r\nGET\r\n$4\r\nnext\r\n"
	d := NewDecoder(strings.NewReader("+OK\r\n" + a + b))
	s := NewFrameScanner(d)
	if _, err := d.Decode(); err != nil {
		t.Fatal(err)
	}
	if _, n := s.PeekBufferedCommand(); n != len(a) {
		t.Fatal("预览错误")
	}
	if _, err := d.DecodeMultiBulk(); err != nil {
		t.Fatal(err)
	}
	f, err := s.Scan()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()
	if string(f.Raw.Bytes()) != b || string(f.HashKey) != "next" || d.BufferedInput() != 0 {
		t.Fatalf("仍使用过期预览 %q", f.Raw.Bytes())
	}
}

func TestBufferedCommandOwnership(t *testing.T) {
	const first = "*4\r\n$4\r\nMGET\r\n$0\r\n\r\n$3\r\n\x00\r\n\r\n$3\r\nsku\r\n"
	const second = "*2\r\n$3\r\nGET\r\n$3\r\nkey\r\n"
	s := NewFrameScanner(NewDecoder(strings.NewReader(first + second)))
	fd := NewFrameDecoder(8192)
	f, err := s.ScanBorrowed()
	if err != nil || f.Raw != nil || s.dec.BufferedInput() != len(second) {
		t.Fatal("首帧或剩余字节数错误", err)
	}
	m, err := s.DecodeScanned(f, nil)
	want, e := DecodeMultiBulkFromBytes([]byte(first))
	if err != nil || e != nil || !reflect.DeepEqual(m, want) || cap(m[1].Value) != 0 {
		t.Fatal("完整帧与流式解码不符", err, e)
	}
	f = s.Own(f)
	g, err := s.Scan()
	if err != nil || s.dec.BufferedInput() != 0 || string(g.HashKey) != "key" {
		t.Fatal("第二条请求错位", err)
	}
	defer g.Raw.Release()
	earlier, err := s.DecodeScanned(f, fd)
	clear(f.Raw.Bytes())
	f.Raw.Release()
	if err != nil || !reflect.DeepEqual(earlier, want) || !reflect.DeepEqual(m, want) {
		t.Fatal("下一帧或缓冲区回收破坏了参数", err)
	}
}

func TestBufferedCommandFallback(t *testing.T) {
	for _, wire := range []string{
		"*1\r\n$4\r\nPING\r\n", "*2\r\n$3\r\nGET\r\n$-1\r\n", "*+1\r\n$4\r\nPING\r\n",
		"*1\r\n$04\r\nPING\r\n", "*1\r\n$4\r\nPING\n\n", "*1\r\n$4\r\nPING\r", "*1\r\n$12345\r\n",
		"GET some-key\r\n", "*0\r\n", "*1\r\n$001\r\nx\r\n", "*1\r\n$001", "*1\r\n$12",
		"*1\r\n$8192\r\n" + strings.Repeat("x", 8192) + "\r\n", "*129\r\n" + strings.Repeat("$1\r\nx\r\n", 129),
	} {
		for _, size := range []int{8, 16384} {
			s := NewFrameScanner(NewDecoderSize(strings.NewReader(wire), size))
			f, err := s.Scan()
			want, e := NewDecoderSize(strings.NewReader(wire), size).DecodeMultiBulk()
			if (err == nil) != (e == nil) {
				t.Fatalf("流式解码与扫描错误不一致 %q %v %v", wire[:min(20, len(wire))], e, err)
			}
			if err != nil {
				continue
			}
			got, err := s.DecodeScanned(f, NewFrameDecoder(8192))
			same := bytes.Equal(f.Raw.Bytes(), []byte(wire))
			f.Raw.Release()
			if !same || err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("解码不符 %q %v", wire[:min(20, len(wire))], err)
			}
		}
	}
}

func TestBufferedReplyOwnership(t *testing.T) {
	EnableRawBufferTracking()
	defer DisableRawBufferTracking()
	short := "+" + strings.Repeat("s", shortFrameSize-3) + "\r\n"
	long := "+" + strings.Repeat("l", shortFrameSize-2) + "\r\n"
	s := NewRespFrameScanner(NewDecoder(strings.NewReader(short + long + "$-1\r\n$00\r\n\r\n")))
	a, err := s.Scan()
	if err != nil || cap(a.Raw.Bytes()) != shortFrameSize || !a.Canonical {
		t.Fatal("短回复未使用小缓冲", err)
	}
	a.Raw.Retain()
	if a.Raw.Release() {
		t.Fatal("仍有读者时回收")
	}
	b, err := s.Scan()
	if err != nil || cap(b.Raw.Bytes()) != rawSlabSize || string(a.Raw.Bytes()) != short || string(b.Raw.Bytes()) != long {
		t.Fatal("跨小块边界内容错误", err)
	}
	if !b.Raw.Release() || !a.Raw.Release() {
		t.Fatal("归还失败")
	}
	for i, want := range []string{"$-1\r\n", "$00\r\n\r\n"} {
		v, err := s.Scan()
		if err != nil || string(v.Raw.Bytes()) != want || v.Canonical != (i == 0) {
			t.Fatal("空值与非规范头混淆", i, err)
		}
		v.Raw.Release()
	}
	if RawBuffersLive() != 0 {
		t.Fatal("仍持有缓冲", RawBuffersLive())
	}
}

func TestDecodeIntoKeepsElements(t *testing.T) {
	d := NewDecoder(strings.NewReader("+OK\r\n*1\r\n$4\r\nitem\r\n*0\r\n*1\r\n$3\r\nb"))
	var item, element Resp
	single := []*Resp{&element}
	if err := d.DecodeInto(&item, nil); err != nil || string(item.Value) != "OK" {
		t.Fatal(err)
	}
	if err := d.DecodeInto(&item, single); err != nil || !item.IsArray() || item.Array[0] != &element || string(element.Value) != "item" || item.Value != nil {
		t.Fatal(err)
	}
	if err := d.DecodeInto(&item, nil); err != nil || item.Array == nil || len(item.Array) != 0 || string(element.Value) != "item" {
		t.Fatal(err)
	}
	if err := d.DecodeInto(&item, single); err == nil {
		t.Fatal("接受了截断的数组")
	}
	if err := d.DecodeInto(&item, nil); err == nil {
		t.Fatal("错误后继续读取")
	}
}

func TestPeekBufferedCommandDoesNotAdvance(t *testing.T) {
	const next = "*2\r\n$3\r\nGET\r\n$1\r\nk\r\n"
	d := NewDecoder(strings.NewReader("+A\r\n" + next + next[:13]))
	scanner := NewFrameScanner(d)
	if _, n := scanner.PeekBufferedCommand(); n != 0 || d.BufferedInput() != 0 {
		t.Fatal("发生了底层读取")
	}
	if _, err := d.Decode(); err != nil {
		t.Fatal(err)
	}
	f, n := scanner.PeekBufferedCommand()
	if n != len(next) || d.BufferedInput() != len(next)+13 || string(f.HashKey) != "k" {
		t.Fatal(n, d.BufferedInput())
	}
	frame, err := scanner.Scan()
	if err != nil || string(frame.Raw.Bytes()) != next {
		t.Fatal(err)
	}
	frame.Release()
	if _, n := scanner.PeekBufferedCommand(); n != 0 || d.BufferedInput() != 13 {
		t.Fatal("消耗了半包")
	}
}
