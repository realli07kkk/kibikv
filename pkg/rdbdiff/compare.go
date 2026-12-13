package rdbdiff

import (
	"bufio"
	"cmp"
	"container/heap"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"io"
	"slices"
	"unicode/utf8"
)

type Source struct {
	Index *Index
	Group int
}

type cursor struct {
	index     *Index
	r         *bufio.Reader
	remaining int64
	crc       hash.Hash32
	expected  uint32
	entry     record
}

func (c *cursor) next() (bool, error) {
	if c.remaining == 0 {
		if c.crc.Sum32() != c.expected {
			return false, ErrIndex
		}
		return false, nil
	}
	h, e := c.r.Peek(headerBytes)
	if e != nil {
		return false, ErrIndex
	}
	k, t := int(binary.BigEndian.Uint16(h[16:18])), int(h[18])
	n := headerBytes + k + t
	if k > maxKey || int64(n) > c.remaining || h[19] > 3 {
		return false, ErrIndex
	}
	c.entry.db = int(binary.BigEndian.Uint64(h[:8]))
	c.entry.size = int64(binary.BigEndian.Uint64(h[8:16]))
	c.entry.long = h[19]&1 != 0
	c.entry.external = h[19]&2 != 0
	p, e := c.r.Peek(n)
	if e != nil {
		return false, ErrIndex
	}
	c.entry.key = string(p[headerBytes : headerBytes+k])
	c.entry.kind = string(p[headerBytes+k:])
	c.remaining -= int64(n)
	_, _ = c.r.Discard(n)
	return true, nil
}

type streams []*cursor

func (s streams) Len() int           { return len(s) }
func (s streams) Less(i, j int) bool { return byKey(s[i].entry, s[j].entry) < 0 }
func (s streams) Swap(i, j int)      { s[i], s[j] = s[j], s[i] }
func (s *streams) Push(v any)        { *s = append(*s, v.(*cursor)) }
func (s *streams) Pop() any {
	n := len(*s) - 1
	v := (*s)[n]
	(*s)[n] = nil
	*s = (*s)[:n]
	return v
}
func (s *streams) open(x Source) error {
	for _, part := range x.Index.runs {
		crc := crc32.NewIEEE()
		r := io.NewSectionReader(x.Index.file, part.offset, part.length)
		c := &cursor{index: x.Index, remaining: part.length, crc: crc, expected: part.checksum, r: bufio.NewReaderSize(io.TeeReader(r, crc), 8192)}
		c.entry.group = x.Group
		if ok, e := c.next(); e != nil || !ok {
			return ErrIndex
		}
		heap.Push(s, c)
	}
	return nil
}

// 仅为当前归并到的键加载扩展数据，不能在打开全部归并段时加载。
func (x *Index) readMetadata(ref string) (string, error) {
	if len(ref) != metadataRefSize {
		return "", ErrIndex
	}
	b := []byte(ref)
	at := int64(binary.BigEndian.Uint64(b[:8]))
	n := int64(binary.BigEndian.Uint32(b[8:12]))
	if n <= maxInlineMetadata || n > maxMetadata || at < 0 || at > x.reserved-n {
		return "", ErrIndex
	}
	data := make([]byte, n)
	if _, e := x.file.ReadAt(data, at); e != nil || crc32.ChecksumIEEE(data) != binary.BigEndian.Uint32(b[12:]) {
		return "", ErrIndex
	}
	return string(data), nil
}

// 同一快照集内多个组出现相同键时单列歧义，避免任意挑选一个副本。
func (s *streams) take(ctx context.Context) (record, bool, error) {
	v := (*s)[0].entry
	if v.external {
		data, err := (*s)[0].index.readMetadata(v.kind)
		if err != nil {
			return record{}, false, err
		}
		v.kind = data
	}
	count := 0
	for len(*s) > 0 && byKey((*s)[0].entry, v) == 0 {
		if ctx.Err() != nil {
			return record{}, false, ctx.Err()
		}
		count++
		ok, e := (*s)[0].next()
		if e != nil {
			return record{}, false, e
		}
		if !ok {
			heap.Pop(s)
		} else {
			heap.Fix(s, 0)
		}
	}
	return v, count > 1, nil
}

type Value struct {
	Group int    `json:"group"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
}
type Change struct {
	DB     int    `json:"db"`
	Key    string `json:"key"`
	Base64 bool   `json:"base64,omitempty"`
	Long   bool   `json:"long,omitempty"`
	Before *Value `json:"before,omitempty"`
	After  *Value `json:"after,omitempty"`
	Delta  int64  `json:"delta"`
}
type Ranking struct {
	Count int64    `json:"count"`
	Top   []Change `json:"top"`
}

type Diff struct {
	Added     Ranking `json:"added"`
	Removed   Ranking `json:"removed"`
	Growth    Ranking `json:"growth"`
	Shrink    Ranking `json:"shrink"`
	Moved     Ranking `json:"moved"`
	Retyped   Ranking `json:"retyped"`
	Shared    int64   `json:"shared"`
	Ambiguous int64   `json:"ambiguous"`
}

func magnitude(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
func better(a, b Change) int {
	if v := cmp.Compare(magnitude(b.Delta), magnitude(a.Delta)); v != 0 {
		return v
	}
	if a.DB != b.DB {
		return cmp.Compare(a.DB, b.DB)
	}
	if a.Key != b.Key {
		return cmp.Compare(a.Key, b.Key)
	}
	if a.Long != b.Long {
		if a.Long {
			return 1
		}
		return -1
	}
	if a.Base64 != b.Base64 {
		if a.Base64 {
			return 1
		}
		return -1
	}
	return 0
}
func (r *Ranking) add(a, b record, n int) {
	r.Count++
	d := b.size - a.size
	if len(r.Top) == n && magnitude(r.Top[n-1].Delta) > magnitude(d) {
		return
	}
	id := a
	if a.group == 0 {
		id = b
	}
	v := Change{DB: id.db, Key: id.key, Long: id.long, Delta: d}
	if !utf8.ValidString(v.Key) {
		v.Key = base64.StdEncoding.EncodeToString([]byte(id.key))
		v.Base64 = true
	}
	if a.group > 0 {
		v.Before = &Value{Group: a.group, Type: a.kind, Size: a.size}
	}
	if b.group > 0 {
		v.After = &Value{Group: b.group, Type: b.kind, Size: b.size}
	}
	pos, _ := slices.BinarySearchFunc(r.Top, v, better)
	if pos >= n {
		return
	}
	if len(r.Top) == n {
		r.Top = r.Top[:n-1]
	}
	r.Top = slices.Insert(r.Top, pos, v)
}

func walk(ctx context.Context, before, after []Source, visit func(record, record, bool)) error {
	if len(before) == 0 || len(after) == 0 || visit == nil {
		return ErrIndex
	}
	var a, b streams
	for i, set := range [][]Source{before, after} {
		s := &a
		if i == 1 {
			s = &b
		}
		for _, x := range set {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if x.Group <= 0 || x.Index == nil || !x.Index.acquire() {
				return ErrIndex
			}
			defer x.Index.release()
			if len(a)+len(b)+len(x.Index.runs) > maxRuns {
				return ErrLimit
			}
			if e := s.open(x); e != nil {
				return e
			}
		}
	}
	for len(a) > 0 || len(b) > 0 {
		var x, y record
		var da, db bool
		var e error
		order := 0
		switch {
		case len(a) == 0:
			order = 1
		case len(b) == 0:
			order = -1
		default:
			order = byKey(a[0].entry, b[0].entry)
		}
		if order <= 0 {
			x, da, e = a.take(ctx)
			if e != nil {
				return e
			}
		}
		if order >= 0 {
			y, db, e = b.take(ctx)
			if e != nil {
				return e
			}
		}
		visit(x, y, da || db)
	}
	return nil
}

// Entry 暴露归并时的单条摘要。Group 为零表示该侧缺失。长键使用短预览和 SHA-256。
type Entry struct {
	DB       int
	Group    int
	Key      string
	Long     bool
	Metadata string
	Number   int64
}

func (r record) entry() Entry {
	return Entry{DB: r.db, Group: r.group, Key: r.key, Long: r.long, Metadata: r.kind, Number: r.size}
}

// Walk 每个 DB 和键只回调一次，任意一侧存在重复记录时 ambiguous 为 true。
func Walk(ctx context.Context, before, after []Source, visit func(left, right Entry, ambiguous bool)) error {
	if visit == nil {
		return ErrIndex
	}
	return walk(ctx, before, after, func(a, b record, dup bool) { visit(a.entry(), b.entry(), dup) })
}

func Compare(ctx context.Context, before, after []Source, n int) (*Diff, error) {
	if n < 1 || n > 100 {
		return nil, ErrIndex
	}
	out := &Diff{}
	e := walk(ctx, before, after, func(x, y record, duplicate bool) {
		switch {
		case duplicate:
			out.Ambiguous++
		case y.group == 0:
			out.Removed.add(x, y, n)
		case x.group == 0:
			out.Added.add(x, y, n)
		default:
			out.Shared++
			if x.size < y.size {
				out.Growth.add(x, y, n)
			}
			if x.size > y.size {
				out.Shrink.add(x, y, n)
			}
			if x.group != y.group {
				out.Moved.add(x, y, n)
			}
			if x.kind != y.kind {
				out.Retyped.add(x, y, n)
			}
		}
	})
	if e != nil {
		return nil, e
	}
	return out, nil
}
