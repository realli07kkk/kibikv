package redis

import (
	"bytes"
	"sync"
)

// 只识别缓冲内完整、规范的小命令。未命中时不消费字节，由流式解码器
// 统一处理半包、空参数、非规范数值、过长头及协议错误。
type shortCommand struct {
	offsets [128]struct{ lo, hi uint16 }
	count   int
}

// 只接受 0 或无前导零的 1 到 4 位十进制数，其他情况交给完整解析器。
func shortHeader(b []byte, pos int, typ byte) (int, int) {
	if len(b)-pos < 4 || b[pos] != typ || b[pos+1]-'0' > 9 {
		return -1, 0
	}
	v := int(b[pos+1] - '0')
	pos += 2
	if b[pos] != '\r' && v != 0 {
		for i := 0; i < 3 && len(b)-pos >= 3 && b[pos]-'0' <= 9; i++ {
			v = 10*v + int(b[pos]-'0')
			pos++
		}
	}
	if b[pos] != '\r' || b[pos+1] != '\n' {
		return -1, 0
	}
	return v, pos + 2
}

func (c *shortCommand) parse(b []byte) int {
	if len(b) > 8192 {
		b = b[:8192]
	}
	n, pos := shortHeader(b, 0, '*')
	if n <= 0 || n > len(c.offsets) {
		return 0
	}
	for i := range n {
		size, lo := shortHeader(b, pos, '$')
		hi := lo + size
		if size < 0 || hi+2 > len(b) || b[hi] != '\r' || b[hi+1] != '\n' {
			return 0
		}
		c.offsets[i].lo, c.offsets[i].hi = uint16(lo), uint16(hi)
		pos = hi + 2
	}
	c.count = n
	return pos
}

func (c *shortCommand) arg(b []byte, i int) []byte {
	part := c.offsets[i]
	return b[part.lo:part.hi:part.hi]
}

func (c *shortCommand) frame(b []byte) ScannedFrame {
	f := ScannedFrame{Op: c.arg(b, 0), NArgs: c.count, Canonical: true}
	if c.count > 1 {
		f.HashKey = c.arg(b, 1)
	}
	return f
}

// PeekBufferedCommand 只查看已到达的完整小命令。返回的命令名和键借用
// 当前读缓冲，下一次读取前有效。没有完整帧时不等客户端继续发送。
func (s *FrameScanner) PeekBufferedCommand() (ScannedFrame, int) {
	buf := s.dec.br.BufferedBytes()
	s.borrowed = nil
	s.peeked = s.short.parse(buf)
	if s.peeked != 0 {
		s.peekAt = s.dec.br.Position()
		return s.short.frame(buf), s.peeked
	}
	return ScannedFrame{}, 0
}

// Own 让最近一次 ScanBorrowed 返回的命令脱离读缓冲，再交给后端写协程。
func (s *FrameScanner) Own(f ScannedFrame) ScannedFrame {
	if f.Raw == nil {
		raw := canonicalFrame(s.borrowed, TypeArray)
		f = s.short.frame(raw.Bytes())
		f.Raw = raw
		s.borrowed = nil
	}
	return f
}

// Release 归还拥有的帧，借用的视图没有独立缓冲需要释放。
func (f ScannedFrame) Release() {
	if f.Raw != nil {
		f.Raw.Release()
	}
}

func (c *shortCommand) decode(b []byte) []*Resp {
	// 按帧复制一次。每个参数的容量止于自身末尾，追加、回收原帧和
	// 切换到下一条命令都不能改写相邻参数。
	owned := bytes.Clone(b)
	items := make([]Resp, c.count)
	args := make([]*Resp, c.count)
	for i := range items {
		items[i] = Resp{Type: TypeBulkBytes, Value: c.arg(owned, i)}
		args[i] = &items[i]
	}
	return args
}

// DecodeScanned 使用最近一帧在扫描时记录的参数位置。其他帧仍可独立解码。
func (s *FrameScanner) DecodeScanned(f ScannedFrame, fallback *FrameDecoder) ([]*Resp, error) {
	if f.Raw == nil {
		return s.short.decode(s.borrowed), nil
	}
	return fallback.DecodeMultiBulk(f.Raw.Bytes())
}

// 命令和状态回复常只有几十字节。已知完整长度时可以一起借出描述符和小块，
// 避免每条短命令都占用一块 4 KiB 收发缓冲。驻留缓存仍按精确长度分配。
const shortFrameSize = 128

var shortFramePool = sync.Pool{New: func() any {
	b := make([]byte, shortFrameSize)
	return &RawBuffer{slab: &b}
}}

func canonicalFrame(data []byte, typ RespType) *RawBuffer {
	var rb *RawBuffer
	if len(data) <= shortFrameSize {
		rb = shortFramePool.Get().(*RawBuffer)
		rb.buf = (*rb.slab)[:len(data)]
		copy(rb.buf, data)
		rb.refcnt.Store(1)
		trackBufferCreated(rb)
	} else {
		rb = NewRawBuffer(data)
	}
	rb.Type, rb.Canonical = typ, true
	return rb
}

// 保持与 scanValue 一致的口径。文本值不改变内容，只有规范长度的
// bulk 才能原样交付。其余情形交回完整扫描器，统一处理错误和半包。
func bufferedReplyLen(b []byte) int {
	if len(b) < 3 {
		return 0
	}
	switch RespType(b[0]) {
	case TypeInt, TypeString, TypeError:
		if i := bytes.IndexByte(b, '\n'); i >= 2 && b[i-1] == '\r' {
			return i + 1
		}
	case TypeBulkBytes:
		if bytes.HasPrefix(b, []byte("$-1\r\n")) {
			return 5
		}
		n, pos := shortHeader(b, 0, '$')
		end := pos + n
		if n >= 0 && end+2 <= len(b) && b[end] == '\r' && b[end+1] == '\n' {
			return end + 2
		}
	}
	return 0
}

// TakeAcknowledgements 仅接受连续的 +OK，或仅含 :0、:1 的整数组。
// 最多等第一帧的首次读取。逐条校验成功才一起消费，返回整数和及每帧长度。
// 半包、后端报错、其他合法值和格式错误都从原位置交给常规解码。
func (d *Decoder) TakeAcknowledgements(typ RespType, count int) (sum, size int64, ok bool) {
	if count <= 0 || d.Err != nil || typ != TypeString && typ != TypeInt {
		return 0, 0, false
	}
	if _, err := d.br.PeekByte(); err != nil {
		return 0, 0, false
	}
	data := d.br.BufferedBytes()
	if typ == TypeString {
		const ack = "+OK\r\n"
		if count > len(data)/len(ack) {
			return 0, 0, false
		}
		for range count {
			if string(data[:len(ack)]) != ack {
				return 0, 0, false
			}
			data = data[len(ack):]
		}
		size = int64(len(ack))
	} else {
		if count > len(data)/4 {
			return 0, 0, false
		}
		for range count {
			if data[0] != ':' || data[1]-'0' > 1 || data[2] != '\r' || data[3] != '\n' {
				return 0, 0, false
			}
			sum += int64(data[1] - '0')
			data = data[4:]
		}
		size = 4
	}
	_ = d.br.Discard(count * int(size))
	return sum, size, true
}
