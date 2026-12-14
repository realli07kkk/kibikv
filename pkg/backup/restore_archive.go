package backup

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"strconv"
	"strings"

	"github.com/hdt3213/rdb/crc64jones"
	"github.com/hdt3213/rdb/model"
	"github.com/hdt3213/rdb/parser"
)

// Archive 的文件引用来自只读挂载；工作线程不能自行选择文件名、目标或覆盖策略。
type Archive struct {
	Target Topology
	source *Manager
	id     string
	files  []File
}

type Entry struct {
	Object   model.RedisObject
	Dump     string
	Library  string
	ExpireAt int64
}

func (a *Archive) Matches(t Topology) bool { return a.Target.digest() == t.digest() }

const maxRestoreValue = 64 << 20

// Walk 在每一轮解析前重新校验文件，绝不通过逐条 HSET 等命令降级。
// 只保留当前对象，按原始编码构造 Valkey DUMP，保护 Stream 消费组和字段过期时间。
func (a *Archive) Walk(ctx context.Context, i int, dbCount int, visit func(Entry) string) string {
	file := a.files[i]
	f, err := a.source.verified(ctx, a.id, file)
	if err != nil {
		return "checksum"
	}
	defer f.Close()
	var head [9]byte
	var tail [8]byte
	if _, e := f.ReadAt(head[:], 0); e != nil || string(head[:]) != "VALKEY081" {
		return "format"
	}
	if _, e := f.ReadAt(tail[:], file.Size-8); e != nil || binary.LittleEndian.Uint64(tail[:]) == 0 {
		return "checksum"
	}
	dec := parser.NewDecoder(bufio.NewReaderSize(ctxReader{ctx, io.NewSectionReader(f, 0, file.Size)}, 1<<20)).WithSpecialOpCode().Standalone()
	var failure string
	var keys, ctime int64
	var libraries, libraryBytes int
	consume := func(obj model.RedisObject) string {
		if ctx.Err() != nil {
			return "interrupted"
		}
		switch v := obj.(type) {
		case *model.AuxObject:
			switch strings.ToLower(v.Key) {
			case "codis-pending", "lua":
				return "unsupported_aux"
			case "ctime":
				if ctime != 0 || v.Value != strconv.FormatInt(file.Snapshot, 10) {
					return "snapshot_time"
				}
				ctime = file.Snapshot
			}
			return ""
		case *model.DBSizeObject:
			return ""
		case *model.FunctionsObject:
			libraries++
			libraryBytes += len(v.FunctionsLua)
			if len(v.FunctionsLua) == 0 || libraryBytes > 8<<20 || libraries > 256 {
				return "libraries"
			}
			return visit(Entry{Library: v.FunctionsLua})
		}
		db, key := obj.GetDBIndex(), obj.GetKey()
		if db < 0 || db >= dbCount {
			return "database"
		}
		slot := a.source.hooks.Slot(key)
		if slot < 0 || slot >= len(a.Target.Slots) || a.Target.Slots[slot] != file.Group {
			return "ownership"
		}
		typ, start, n := dec.ValueSpan()
		if n <= 0 || n > maxRestoreValue-11 || len(key) > maxRestoreValue || typ > 23 || typ == 6 || typ == 7 || typ == 8 {
			return "unsupported_value"
		}
		b := make([]byte, int(n)+1, int(n)+11)
		b[0] = typ
		if _, e := f.ReadAt(b[1:], start); e != nil {
			return "checksum"
		}
		b = binary.LittleEndian.AppendUint16(b, 81)
		crc := crc64jones.New()
		_, _ = crc.Write(b)
		b = binary.LittleEndian.AppendUint64(b, crc.Sum64())
		item := Entry{Object: obj, Dump: string(b)}
		if at := obj.GetExpiration(); at != nil {
			item.ExpireAt = at.UnixMilli()
		}
		keys++
		return visit(item)
	}
	err = dec.Parse(func(obj model.RedisObject) bool { failure = consume(obj); return failure == "" })
	if failure != "" {
		return failure
	}
	if err != nil || int64(dec.GetReadCount()) != file.Size || keys != file.Keys || ctime == 0 {
		return "invalid_rdb"
	}
	return ""
}
