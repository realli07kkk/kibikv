package redis

import (
	"errors"
	"io"
	"strconv"
)

var ErrReplyBudget = errors.New("response exceeds decode budget")

// DecodeBounded 仅用于可随时关闭的独立连接。长度和层数在分配前校验，
// 共享 budget 可同时限制多条回复。失败后帧可能未读完，连接不得再用。
func (d *Decoder) DecodeBounded(budget *int) (*Resp, error) {
	if d.Err != nil {
		return nil, ErrFailedDecoder
	}
	v, err := d.bounded(budget, 0, false)
	if err != nil {
		d.Err = err
		return nil, err
	}
	return v, nil
}

// DecodeRESP3 只用于已协商 RESP3 的回复流。各层容器共享结构和字节预算。
// 命令输入与未协商的 RESP2 后端仍只接受原协议。
func (d *Decoder) DecodeRESP3(budget *int) (*Resp, error) {
	if d.Err != nil {
		return nil, ErrFailedDecoder
	}
	v, err := d.bounded(budget, 0, true)
	if err != nil {
		d.Err = err
	}
	return v, err
}

// 状态、短整数和小值的载荷与节点一起分配，仍按原规则扣减预算。
// 不能借用读缓冲，跟踪连接的下一个 Push 可能在这条应答使用前就已到达。
func boundedValue(typ RespType, n int) *Resp {
	if n <= 8 {
		item := new(struct {
			node Resp
			data [8]byte
		})
		item.node = Resp{Type: typ, Value: item.data[:n:n]}
		return &item.node
	}
	return &Resp{Type: typ, Value: make([]byte, n)}
}

func (d *Decoder) bounded(left *int, depth int, resp3 bool) (*Resp, error) {
	const nodeSize = 96
	if depth > 32 || *left < nodeSize {
		return nil, ErrReplyBudget
	}
	*left -= nodeSize
	t, e := d.br.ReadByte()
	if e != nil {
		return nil, e
	}
	typ := RespType(t)
	if !resp3 {
		switch typ {
		case TypeString, TypeInt, TypeError, TypeArray, TypeBulkBytes:
		default:
			return nil, errors.New("invalid bounded reply")
		}
	}
	switch typ {
	case TypeString, TypeInt, TypeError, TypeBoolean, TypeBigNumber, TypeDouble, TypeNull:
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
		r := boundedValue(typ, len(line)-2)
		copy(r.Value, line)
		if resp3 && !validRESP3Text(r) {
			return nil, errors.New("invalid RESP3 scalar")
		}
		return r, nil
	case TypeArray, TypeBulkBytes, TypeMap, TypeSet, TypePush, TypeVerbatim, TypeBlobError, TypeAttribute:
		n, e := d.decodeInt()
		if e != nil {
			return nil, e
		}
		if n == -1 && !resp3 {
			return &Resp{Type: typ}, nil
		}
		if typ != TypeBulkBytes && typ != TypeBlobError && typ != TypeVerbatim {
			if typ == TypeMap || typ == TypeAttribute {
				if n < 0 || n > MaxArrayLen/2 {
					return nil, ErrBadArrayLen
				}
				n *= 2
				if typ == TypeAttribute {
					n++
				}
			}
			if n < 0 || n > MaxArrayLen {
				return nil, ErrBadArrayLen
			}
			if n > int64(*left/(nodeSize+8)) {
				return nil, ErrReplyBudget
			}
			*left -= int(n) * 8
			var r *Resp
			if n == 1 {
				item := new(struct {
					node Resp
					ref  [1]*Resp
				})
				item.node = Resp{Type: typ, Array: item.ref[:]}
				r = &item.node
			} else {
				r = &Resp{Type: typ, Array: make([]*Resp, n)}
			}
			for i := range r.Array {
				r.Array[i], e = d.bounded(left, depth+1, resp3)
				if e != nil {
					return nil, e
				}
			}
			return r, nil
		} else {
			if n < 0 || n > MaxBulkBytesLen {
				return nil, ErrBadBulkBytesLen
			}
			if n+2 > int64(*left) {
				return nil, ErrReplyBudget
			}
			*left -= int(n) + 2
			r := boundedValue(typ, int(n)+2)
			b := r.Value
			if _, e := io.ReadFull(d.br, b); e != nil {
				return nil, e
			}
			if b[n] != '\r' || b[n+1] != '\n' {
				return nil, ErrBadCRLFEnd
			}
			if typ == TypeVerbatim && (n < 4 || b[3] != ':') {
				return nil, ErrBadBulkBytesLen
			}
			r.Value = b[:n]
			return r, nil
		}
	default:
		return nil, errors.New("invalid bounded reply")
	}
}

func validRESP3Text(r *Resp) bool {
	b := r.Value
	switch r.Type {
	case TypeNull:
		return len(b) == 0
	case TypeBoolean:
		return len(b) == 1 && (b[0] == 't' || b[0] == 'f')
	case TypeInt:
		_, err := Btoi64(b)
		return err == nil
	case TypeBigNumber:
		if len(b) > 0 && b[0] == '-' {
			b = b[1:]
		}
		if len(b) == 0 {
			return false
		}
		for _, c := range b {
			if c < '0' || c > '9' {
				return false
			}
		}
	case TypeDouble:
		switch string(b) {
		case "nan", "inf", "-inf":
			return true
		}
		for _, c := range b {
			if (c < '0' || c > '9') && c != '-' && c != '+' && c != '.' && c != 'e' && c != 'E' {
				return false
			}
		}
		_, err := strconv.ParseFloat(string(b), 64)
		// Valkey 的 long double 可能超出 float64 范围。保留原文。
		return err == nil || errors.Is(err, strconv.ErrRange)
	}
	return true
}
