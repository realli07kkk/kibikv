// Package rdbdiff 将离线分析的键和对象大小按有界分段排序，归并比较两个快照集。
package rdbdiff

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
)

const (
	maxKey            = 1024
	maxInlineMetadata = 255
	maxMetadata       = 8 << 20
	metadataRefSize   = 16
	headerBytes       = 20
	chunkBytes        = 4 << 20
	chunkEntries      = 32768
	maxRuns           = 8192
)

var ErrLimit = errors.New("RDB comparison index budget exceeded")
var ErrIndex = errors.New("RDB comparison index unavailable or invalid")

// Budget 在一个 Dashboard 的所有分析任务间共享，只按实际索引字节预留。
type Budget struct {
	Limit int64
	used  atomic.Int64
}

func (b *Budget) Used() int64 { return b.used.Load() }

func (b *Budget) reserve(n int64) bool {
	for {
		used := b.used.Load()
		if n > b.Limit-used {
			return false
		}
		if b.used.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

type record struct {
	db       int
	key      string
	long     bool
	external bool
	kind     string
	size     int64
	group    int
}

// 长键只保留短预览及完整键摘要，标识位防止与真实短键冲突。
func newRecord(db int, key, kind string, size int64) record {
	r := record{db: db, key: key, kind: kind, size: size}
	if len(key) > maxKey {
		digest := sha256.Sum256([]byte(key))
		r.long = true
		r.key = key[:128] + "…#" + hex.EncodeToString(digest[:])
	}
	return r
}
func byKey(a, b record) int {
	if a.db != b.db {
		return cmp.Compare(a.db, b.db)
	}
	if a.long != b.long {
		if a.long {
			return 1
		}
		return -1
	}
	return cmp.Compare(a.key, b.key)
}

type run struct {
	offset, length int64
	checksum       uint32
}

// Index 在 Seal 成功前仅由构造任务持有，之后数据不可变。淘汰时归还所有权，
// 仍在读取的报告可继续使用文件，最后一个读者退出才实际关闭和归还预算。
type Index struct {
	budget         *Budget
	file           *os.File
	runs           []run
	reserved       int64
	buf            []record
	pending        int
	mu             sync.Mutex
	readers        int
	sealed, closed bool
}

func New(dir string, b *Budget) (*Index, error) {
	if b == nil || b.Limit <= 0 {
		return nil, ErrLimit
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, ErrIndex
	}
	f, err := os.CreateTemp(dir, ".kibikv-diff-*")
	if err != nil {
		return nil, ErrIndex
	}
	// 写入第一条记录前解除目录链接，常规路径、workspace 输入与重启后均无法读取。
	if os.Remove(f.Name()) != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, ErrIndex
	}
	return &Index{budget: b, file: f}, nil
}

func (x *Index) Add(db int, key, kind string, size int64) error {
	if x.sealed || x.closed || db < 0 || len(kind) > maxMetadata || size < 0 {
		return ErrIndex
	}
	r := newRecord(db, key, kind, size)
	// 大量 Hash 字段过期时间可能超过单字节长度。在同一匿名文件内
	// 先写扩展数据，归并游标只常驻偏移、长度和校验值，仍共用磁盘预算。
	if len(kind) > maxInlineMetadata {
		n := int64(len(kind))
		if !x.budget.reserve(n) {
			return ErrLimit
		}
		var ref [metadataRefSize]byte
		binary.BigEndian.PutUint64(ref[:8], uint64(x.reserved))
		binary.BigEndian.PutUint32(ref[8:12], uint32(n))
		binary.BigEndian.PutUint32(ref[12:], crc32.ChecksumIEEE([]byte(kind)))
		x.reserved += n
		if _, err := x.file.WriteString(kind); err != nil {
			return ErrIndex
		}
		r.kind = string(ref[:])
		r.external = true
	}
	x.buf = append(x.buf, r)
	x.pending += headerBytes + len(r.key) + len(r.kind)
	if len(x.buf) >= chunkEntries || x.pending >= chunkBytes {
		return x.flush()
	}
	return nil
}

func (x *Index) flush() error {
	if len(x.buf) == 0 {
		return nil
	}
	n := int64(x.pending)
	if len(x.runs) >= maxRuns || !x.budget.reserve(n) {
		return ErrLimit
	}
	run := run{offset: x.reserved, length: n}
	x.reserved += n
	slices.SortFunc(x.buf, byKey)
	crc := crc32.NewIEEE()
	w := bufio.NewWriterSize(io.MultiWriter(x.file, crc), 64<<10)
	var header [headerBytes]byte
	for _, r := range x.buf {
		binary.BigEndian.PutUint64(header[:8], uint64(r.db))
		binary.BigEndian.PutUint64(header[8:16], uint64(r.size))
		binary.BigEndian.PutUint16(header[16:18], uint16(len(r.key)))
		header[18] = byte(len(r.kind))
		header[19] = 0
		if r.long {
			header[19] = 1
		}
		if r.external {
			header[19] |= 2
		}
		if _, err := w.Write(header[:]); err != nil {
			return ErrIndex
		}
		if _, err := w.WriteString(r.key); err != nil {
			return ErrIndex
		}
		if _, err := w.WriteString(r.kind); err != nil {
			return ErrIndex
		}
	}
	if w.Flush() != nil {
		return ErrIndex
	}
	run.checksum = crc.Sum32()
	x.runs = append(x.runs, run)
	clear(x.buf)
	x.buf = x.buf[:0]
	x.pending = 0
	return nil
}

func (x *Index) Seal() error {
	if x.sealed || x.closed {
		return ErrIndex
	}
	if e := x.flush(); e != nil {
		return e
	}
	x.buf = nil
	x.sealed = true
	return nil
}

func (x *Index) acquire() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || !x.sealed {
		return false
	}
	x.readers++
	return true
}
func (x *Index) release() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.readers--
	x.dispose()
}
func (x *Index) dispose() {
	if x.closed && x.readers == 0 && x.file != nil {
		_ = x.file.Close()
		x.file = nil
		x.buf = nil
		x.budget.used.Add(-x.reserved)
	}
}

func (x *Index) Close() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.closed = true
	x.dispose()
}
