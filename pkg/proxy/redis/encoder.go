// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package redis

import (
	"bytes"
	"io"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/utils/bufio2"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
)

const (
	minItoa = -128
	maxItoa = 32768
)

var (
	itoaOffset [maxItoa - minItoa + 1]uint32
	itoaBuffer string
)

func init() {
	// 现有取值含符号最长五字节。启动时一次申请最终字符串的空间，
	// 避免为每个长度值产生临时字符串和多轮扩容。
	var b strings.Builder
	b.Grow(len(itoaOffset) * 5)
	var digits [20]byte
	for i := range itoaOffset {
		itoaOffset[i] = uint32(b.Len())
		b.Write(strconv.AppendInt(digits[:0], int64(i+minItoa), 10))
	}
	itoaBuffer = b.String()
}

func itoa(i int64) string {
	if i >= minItoa && i <= maxItoa {
		beg := itoaOffset[i-minItoa]
		if i == maxItoa {
			return itoaBuffer[beg:]
		}
		end := itoaOffset[i-minItoa+1]
		return itoaBuffer[beg:end]
	}
	return strconv.FormatInt(i, 10)
}

type Encoder struct {
	bw *bufio2.Writer

	Err error
}

var ErrFailedEncoder = errors.New("use of failed encoder")

func NewEncoder(w io.Writer) *Encoder {
	return NewEncoderBuffer(bufio2.NewWriterSize(w, 8192))
}

func NewEncoderSize(w io.Writer, size int) *Encoder {
	return NewEncoderBuffer(bufio2.NewWriterSize(w, size))
}

func NewEncoderBuffer(bw *bufio2.Writer) *Encoder {
	return &Encoder{bw: bw}
}

func (e *Encoder) Encode(r *Resp, flush bool) error {
	if e.Err != nil {
		return errors.Trace(ErrFailedEncoder)
	}
	if err := e.encodeResp(r); err != nil {
		e.Err = err
	} else if flush {
		e.Err = errors.Trace(e.bw.Flush())
	}
	return e.Err
}

func (e *Encoder) EncodeMultiBulk(multi []*Resp, flush bool) error {
	if e.Err != nil {
		return errors.Trace(ErrFailedEncoder)
	}
	if err := e.encodeMultiBulk(multi); err != nil {
		e.Err = err
	} else if flush {
		e.Err = errors.Trace(e.bw.Flush())
	}
	return e.Err
}

// EncodeSplit 将同一条命令的参数按单键或键值对分别发出。保留原始命令名
// 及大小写，只有数组头和第一项相同，空值和非 bulk 参数仍由通用编码器处理。
func (e *Encoder) EncodeSplit(multi []*Resp, width int, flush bool) error {
	if e.Err != nil {
		return errors.Trace(ErrFailedEncoder)
	}
	if (width != 1 && width != 2) || len(multi) <= width || (len(multi)-1)%width != 0 {
		e.Err = errors.Trace(ErrBadMultiBulkLen)
		return e.Err
	}
	op := multi[0]
	var header [32]byte
	prefix := header[:0]
	if op.Type == TypeBulkBytes && op.Value != nil && len(op.Value) <= 16 {
		prefix = append(prefix, '*', byte('1'+width), '\r', '\n', '$')
		prefix = append(prefix, itoa(int64(len(op.Value)))...)
		prefix = append(prefix, '\r', '\n')
		prefix = append(prefix, op.Value...)
		prefix = append(prefix, '\r', '\n')
	}
	for start := 1; start < len(multi); start += width {
		fields := multi[start : start+width]
		if len(prefix) != 0 {
			if dst := e.bw.Reserve(len(prefix)); dst != nil {
				copy(dst, prefix)
				for _, arg := range fields {
					if err := e.encodeResp(arg); err != nil {
						e.Err = err
						return err
					}
				}
				continue
			}
		}
		cmd := [3]*Resp{op, fields[0]}
		if width == 2 {
			cmd[2] = fields[1]
		}
		if err := e.encodeMultiBulk(cmd[:width+1]); err != nil {
			e.Err = err
			return err
		}
	}
	if flush {
		return e.Flush()
	}
	return nil
}

// EncodeRaw appends an already encoded RESP2 frame. It is the raw passthrough
// counterpart of EncodeMultiBulk: the bytes reach the wire unchanged and share
// the same buffer and flush with every other frame of the batch.
func (e *Encoder) EncodeRaw(frame []byte) error {
	if e.Err != nil {
		return errors.Trace(ErrFailedEncoder)
	}
	if _, err := e.bw.Write(frame); err != nil {
		e.Err = errors.Trace(err)
	}
	return e.Err
}

func (e *Encoder) Flush() error {
	if e.Err != nil {
		return errors.Trace(ErrFailedEncoder)
	}
	if err := e.bw.Flush(); err != nil {
		e.Err = errors.Trace(err)
	}
	return e.Err
}

func Encode(w io.Writer, r *Resp) error {
	return NewEncoder(w).Encode(r, true)
}

func EncodeToBytes(r *Resp) ([]byte, error) {
	// 已知长度的标量直接构造最终帧，避免为每条短回复创建独立的流式缓冲区。
	switch r.Type {
	case TypeNull, TypeBoolean, TypeDouble, TypeBigNumber, TypeString, TypeError, TypeInt:
		b := make([]byte, 1, len(r.Value)+3)
		b[0] = byte(r.Type)
		b = append(b, r.Value...)
		return append(b, '\r', '\n'), nil
	case TypeBulkBytes, TypeVerbatim, TypeBlobError:
		return bulkFrame(r.Type, r.Value), nil
	}
	var b = &bytes.Buffer{}
	if err := Encode(b, r); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func bulkFrame(t RespType, value []byte) []byte {
	if value == nil {
		return []byte{byte(t), '-', '1', '\r', '\n'}
	}
	size := itoa(int64(len(value)))
	b := make([]byte, 1, 5+len(size)+len(value))
	b[0] = byte(t)
	b = append(b, size...)
	b = append(b, '\r', '\n')
	b = append(b, value...)
	return append(b, '\r', '\n')
}

func (e *Encoder) encodeResp(r *Resp) error {
	switch r.Type {
	case TypeBulkBytes, TypeVerbatim, TypeBlobError:
		return e.encodeBulkBytes(r.Type, r.Value)
	case TypeNull, TypeBoolean, TypeDouble, TypeBigNumber, TypeString, TypeError, TypeInt:
		if dst := e.bw.Reserve(3 + len(r.Value)); dst != nil {
			dst[0] = byte(r.Type)
			pos := 1 + copy(dst[1:], r.Value)
			dst[pos], dst[pos+1] = '\r', '\n'
			return nil
		}
		if err := e.bw.WriteByte(byte(r.Type)); err != nil {
			return errors.Trace(err)
		}
		return e.encodeTextBytes(r.Value)
	}
	if err := e.bw.WriteByte(byte(r.Type)); err != nil {
		return errors.Trace(err)
	}
	switch r.Type {
	default:
		return errors.Errorf("bad resp type %s", r.Type)
	case TypeArray, TypePush, TypeSet:
		return e.encodeArray(r.Array)
	case TypeMap, TypeAttribute:
		// Map 使用交错键值，Attribute 的最后一项是随附的完整回复。
		if (len(r.Array)%2 == 1) != (r.Type == TypeAttribute) {
			return ErrBadArrayLen
		}
		if err := e.encodeInt(int64(len(r.Array) / 2)); err != nil {
			return err
		}
		for _, item := range r.Array {
			if err := e.encodeResp(item); err != nil {
				return err
			}
		}
		return nil
	}
}

func (e *Encoder) encodeMultiBulk(multi []*Resp) error {
	if err := e.bw.WriteByte(byte(TypeArray)); err != nil {
		return errors.Trace(err)
	}
	return e.encodeArray(multi)
}

func (e *Encoder) encodeTextBytes(b []byte) error {
	if _, err := e.bw.Write(b); err != nil {
		return errors.Trace(err)
	}
	if _, err := e.bw.WriteString("\r\n"); err != nil {
		return errors.Trace(err)
	}
	return nil
}

func (e *Encoder) encodeTextString(s string) error {
	if _, err := e.bw.WriteString(s); err != nil {
		return errors.Trace(err)
	}
	if _, err := e.bw.WriteString("\r\n"); err != nil {
		return errors.Trace(err)
	}
	return nil
}

func (e *Encoder) encodeInt(v int64) error {
	return e.encodeTextString(itoa(v))
}

func (e *Encoder) encodeBulkBytes(typ RespType, b []byte) error {
	header := itoa(int64(len(b)))
	if b != nil {
		if dst := e.bw.Reserve(len(header) + len(b) + 5); dst != nil {
			dst[0] = byte(typ)
			pos := 1 + copy(dst[1:], header)
			dst[pos], dst[pos+1] = '\r', '\n'
			pos += 2
			pos += copy(dst[pos:], b)
			dst[pos], dst[pos+1] = '\r', '\n'
			return nil
		}
	}
	if err := e.bw.WriteByte(byte(typ)); err != nil {
		return errors.Trace(err)
	}
	if b == nil {
		return e.encodeInt(-1)
	}
	if err := e.encodeTextString(header); err != nil {
		return err
	}
	return e.encodeTextBytes(b)
}

func (e *Encoder) encodeArray(array []*Resp) error {
	if array == nil {
		return e.encodeInt(-1)
	} else {
		if err := e.encodeInt(int64(len(array))); err != nil {
			return err
		}
		for _, r := range array {
			if err := e.encodeResp(r); err != nil {
				return err
			}
		}
		return nil
	}
}
