package proxy

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	scanPages    = 16384
	scanLifetime = 5 * time.Minute
	scanSlots    = 16
	scanMaxCount = 1000
	scanMaxKeys  = 2048
	scanMaxBytes = 4 << 20
)

// 游标不可变，可重试同一页。保留完整的 64 位后端游标，不在高位挤入 slot 号。
// 只存筛选和身份的摘要、位置、版本与过期时间，环满后淘汰最旧的位置。
type scanPosition struct {
	version uint64
	scope   [32]byte
	slot    int
	cursor  uint64
	expires time.Time
}
type scanCursors struct {
	sync.Mutex
	positions map[uint64]scanPosition
	ring      []uint64
	next      int
}

func (c *scanCursors) put(pos scanPosition, now time.Time) uint64 {
	c.Lock()
	defer c.Unlock()
	if c.positions == nil {
		c.positions = make(map[uint64]scanPosition)
	}
	var id uint64
	for {
		var b [8]byte
		rand.Read(b[:])
		id = binary.BigEndian.Uint64(b[:]) & ((1 << 53) - 1)
		if _, ok := c.positions[id]; id != 0 && !ok {
			break
		}
	}
	if len(c.ring) < scanPages {
		c.ring = append(c.ring, id)
	} else {
		delete(c.positions, c.ring[c.next])
		c.ring[c.next] = id
		c.next = (c.next + 1) % scanPages
	}
	pos.expires = now.Add(scanLifetime)
	c.positions[id] = pos
	return id
}

func (c *scanCursors) get(id uint64, scope [32]byte, now time.Time) (scanPosition, bool) {
	c.Lock()
	defer c.Unlock()
	p, ok := c.positions[id]
	return p, ok && p.scope == scope && now.Before(p.expires)
}

type scanOptions struct {
	id         uint64
	count      int
	first, end int
	kind       string
	pattern    byteGlob
	scope      [32]byte
}

// 只有完整的字面量键，或首个通配/转义之前已经闭合的第一个标签，
// 才能确定所有匹配键必落在同一 slot。其他模式保留全扫描，包括标签前的 *。
func scanSlotRange(pattern []byte) (int, int) {
	prefix := pattern
	if i := bytes.IndexAny(pattern, "*?[\\"); i >= 0 {
		prefix = pattern[:i]
		if _, ok := hashTagOrKeyWithTag(prefix); !ok {
			return 0, MaxSlotNum
		}
	}
	id := int(Hash(prefix) % MaxSlotNum)
	return id, id + 1
}

func parseGlobalScan(r *Request) (scanOptions, *redis.Resp) {
	x := scanOptions{count: 10, end: MaxSlotNum}
	a := r.Multi
	if len(a) < 2 {
		return x, redis.NewErrorf("ERR wrong number of arguments for 'scan' command")
	}
	var ok bool
	x.id, ok = decimalUint(a[1].Value)
	if !ok {
		return x, redis.NewErrorf("ERR invalid cursor")
	}
	if len(a) > 8 || len(a)%2 != 0 {
		return x, redis.NewErrorf("ERR syntax error")
	}
	var match []byte
	var hasCount bool
	for i := 2; i < len(a); i += 2 {
		k, v := a[i].Value, a[i+1].Value
		switch {
		case !hasCount && bytes.EqualFold(k, []byte("COUNT")):
			n, ok := decimalUint(v)
			if !ok || n < 1 || n > 1<<63-1 {
				return x, redis.NewErrorf("ERR invalid SCAN count")
			}
			x.count = int(min(n, scanMaxCount))
			hasCount = true
		case x.pattern == nil && bytes.EqualFold(k, []byte("MATCH")):
			if len(v) > 1024 {
				return x, redis.NewErrorf("ERR SCAN pattern too long")
			}
			match = v
			x.pattern = compileByteGlob(v)
			// 统一 ACL 仍在原来的每个主库检查 SCAN 和逐键权限。
			if r.ACLIdentity == nil {
				x.first, x.end = scanSlotRange(v)
			}
		case x.kind == "" && bytes.EqualFold(k, []byte("TYPE")):
			if len(v) == 0 || len(v) > 64 {
				return x, redis.NewErrorf("ERR invalid SCAN type")
			}
			x.kind = strings.ToLower(string(v))
		default:
			return x, redis.NewErrorf("ERR syntax error")
		}
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d/%t/%q/", r.Database, x.pattern != nil, x.kind)
	if u := r.ACLIdentity; u != nil {
		fmt.Fprintf(h, "%d/%q/%q", u.Revision, u.Username, u.CredentialHash)
	}
	h.Write([]byte{0})
	h.Write(match)
	copy(x.scope[:], h.Sum(nil))
	return x, nil
}

type scanPage struct {
	scanOptions
	scanPosition
	keys                  []*redis.Resp
	work, bytes, examined int
}

func (d *Router) globalScan(r *Request) *redis.Resp {
	opt, err := parseGlobalScan(r)
	if err != nil {
		return err
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	version, ok := d.stableVersion()
	if !ok {
		return topologyRetry()
	}
	pos := scanPosition{version: version, scope: opt.scope, slot: opt.first}
	if opt.id != 0 {
		pos, ok = d.scans.get(opt.id, opt.scope, time.Now())
		if !ok {
			return redis.NewErrorf("ERR invalid or expired SCAN cursor, restart from cursor 0")
		}
		if pos.version != version {
			return topologyRetry()
		}
	}
	page := scanPage{scanOptions: opt, scanPosition: pos, keys: make([]*redis.Resp, 0, 16), work: 8 << 20}
	for i := 0; i < scanSlots && page.slot < opt.end && page.examined < opt.count; i++ {
		q, e := d.primaryQuery(r, page.slot, version)
		if e != nil {
			return e
		}
		if e := page.read(q); e != nil {
			return e
		}
		if !d.queryCurrent(r, version) {
			return topologyRetry()
		}
		if page.cursor != 0 {
			break
		}
		page.slot++
	}
	var next uint64
	if page.slot < opt.end {
		next = d.scans.put(page.scanPosition, time.Now())
	}
	return redis.NewArray([]*redis.Resp{redis.NewBulkBytes(strconv.AppendUint(nil, next, 10)), redis.NewArray(page.keys)})
}

func (p *scanPage) read(q *primaryQuery) *redis.Resp {
	defer q.release()
	if e := q.authorize(q.r.Multi); e != nil {
		return e
	}
	v := q.call(queryArgs("SLOTSSCAN", strconv.Itoa(p.slot), strconv.FormatUint(p.cursor, 10), "COUNT", strconv.Itoa(p.count-p.examined)))
	if v.IsError() {
		return v
	}
	invalid := func() *redis.Resp { return redis.NewErrorf("ERR invalid SLOTSSCAN reply") }
	if !v.IsArray() || len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || !v.Array[1].IsArray() || v.Array[1].Array == nil {
		return invalid()
	}
	cursor, ok := decimalUint(v.Array[0].Value)
	if !ok || cursor != 0 && cursor == p.cursor {
		return invalid()
	}
	p.cursor = cursor
	items := v.Array[1].Array
	p.examined += len(items)
	if p.examined > scanMaxKeys {
		return redis.NewErrorf("ERR SCAN page too large, reduce COUNT")
	}
	start := len(p.keys)
	for _, key := range items {
		if !key.IsBulkBytes() || key.Value == nil {
			return invalid()
		}
		p.bytes += len(key.Value)
		if p.bytes > scanMaxBytes {
			return redis.NewErrorf("ERR SCAN page too large, reduce COUNT")
		}
		if int(Hash(key.Value)%MaxSlotNum) != p.slot {
			return invalid()
		}
		if p.pattern.match(key.Value, &p.work) {
			p.keys = append(p.keys, key)
		}
		if p.work < 0 {
			return redis.NewErrorf("ERR SCAN pattern exceeds work limit")
		}
	}
	// SLOTSSCAN 没有键规格。统一 ACL 下即使未指定 TYPE 也逐键检查，不能用服务身份泄露键名。
	if p.kind != "" || q.r.ACLIdentity != nil {
		keys := p.keys[start:]
		if len(keys) == 0 {
			return nil
		}
		cmd := redis.NewBulkBytes([]byte("TYPE"))
		batch := make([][]*redis.Resp, len(keys))
		for i, k := range keys {
			batch[i] = []*redis.Resp{cmd, k}
		}
		replies, e := q.batch(batch)
		if e != nil {
			return e
		}
		p.keys = p.keys[:start]
		for i, t := range replies {
			if !t.IsString() {
				return invalid()
			}
			if string(t.Value) != "none" && (p.kind == "" || string(t.Value) == p.kind) {
				p.keys = append(p.keys, keys[i])
			}
		}
	}
	return nil
}
