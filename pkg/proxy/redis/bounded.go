package redis

import (
	"errors"
	"io"
)

var ErrReplyBudget = errors.New("response exceeds decode budget")

// DecodeBounded 仅用于可随时关闭的独立连接。长度和层数在分配前校验，
// 共享 budget 可同时限制多条回复。失败后帧可能未读完，连接不得再用。
func (d *Decoder) DecodeBounded(budget *int) (*Resp, error) {
	if d.Err != nil {
		return nil, ErrFailedDecoder
	}
	v, err := d.bounded(budget, 0)
	if err != nil {
		d.Err = err
		return nil, err
	}
	return v, nil
}
func (d *Decoder) bounded(left *int, depth int) (*Resp, error) {
	const nodeSize = 96
	if depth > 32 || *left < nodeSize {
		return nil, ErrReplyBudget
	}
	*left -= nodeSize
	t, e := d.br.ReadByte()
	if e != nil {
		return nil, e
	}
	r := &Resp{Type: RespType(t)}
	switch r.Type {
	case TypeString, TypeInt, TypeError:
		// 简短状态、数字和错误必须在一行缓冲中放下。
		line, e := d.br.ReadSlice('\n')
		if e != nil {
			return nil, e
		}
		if len(line) < 2 || line[len(line)-2] != '\r' {
			return nil, ErrBadCRLFEnd
		}
		if len(line) > *left {
			return nil, ErrReplyBudget
		}
		*left -= len(line)
		r.Value = append([]byte{}, line[:len(line)-2]...)
	case TypeArray, TypeBulkBytes:
		n, e := d.decodeInt()
		if e != nil {
			return nil, e
		}
		if n == -1 {
			return r, nil
		}
		if r.Type == TypeArray {
			if n < 0 || n > MaxArrayLen {
				return nil, ErrBadArrayLen
			}
			if n > int64(*left/(nodeSize+8)) {
				return nil, ErrReplyBudget
			}
			*left -= int(n) * 8
			r.Array = make([]*Resp, n)
			for i := range r.Array {
				r.Array[i], e = d.bounded(left, depth+1)
				if e != nil {
					return nil, e
				}
			}
		} else {
			if n < 0 || n > MaxBulkBytesLen {
				return nil, ErrBadBulkBytesLen
			}
			if n+2 > int64(*left) {
				return nil, ErrReplyBudget
			}
			*left -= int(n) + 2
			b := make([]byte, int(n)+2)
			if _, e := io.ReadFull(d.br, b); e != nil {
				return nil, e
			}
			if b[n] != '\r' || b[n+1] != '\n' {
				return nil, ErrBadCRLFEnd
			}
			r.Value = b[:n]
		}
	default:
		return nil, errors.New("invalid bounded reply")
	}
	return r, nil
}
