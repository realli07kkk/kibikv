package failover

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/sharding"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 删除前的核对副本只写入执行节点私有目录。以原始字节计量，绝不把键和值写入日志或 etcd。
const (
	MaxSlotImageBytes = 128 << 20
	MaxSlotImageKeys  = 65536
	MaxSlotValueBytes = 64 << 20
	maxMoveDBs        = 1024
)

var ErrImageLimit = errors.New("slot image exceeds admission limit")
var ErrOccupiedTarget = errors.New("target slot is not empty")

type imageKey struct {
	db  int
	key string
}
type imageValue struct {
	dump    string
	expires int64
}
type image map[imageKey]imageValue

func (items image) ordered() []imageKey {
	list := slices.Collect(maps.Keys(items))
	slices.SortFunc(list, func(a, b imageKey) int {
		if a.db != b.db {
			return a.db - b.db
		}
		return strings.Compare(a.key, b.key)
	})
	return list
}

func (items image) writeTo(h io.Writer) error {
	for _, k := range items.ordered() {
		v := items[k]
		if _, err := fmt.Fprintf(h, "%d/%d/%d/%d/", k.db, v.expires, len(k.key), len(v.dump)); err != nil {
			return err
		}
		if _, err := io.WriteString(h, k.key); err != nil {
			return err
		}
		if _, err := io.WriteString(h, v.dump); err != nil {
			return err
		}
	}
	return nil
}
func (items image) digest() string {
	h := sha256.New()
	_ = items.writeTo(h)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// 同一主库、同进程、同一物理连接是最小执行边界。
// 数据命令与身份检查在同一个服务端执行单元中，任何一步出错均不向新地址补发。
const imageGuard = `
local info=redis.call('INFO','server')
local repl=redis.call('INFO','replication')
if not string.find(info,'run_id:'..ARGV[1]..'\r\n',1,true) or not string.find(repl,'role:master\r\n',1,true) then
    return redis.error_reply('STALE primary changed')
end
`
const readImageKey = imageGuard + `
local payload=redis.call('DUMP',KEYS[1])
if not payload then return false end
if string.len(payload)>tonumber(ARGV[2]) then return -1 end
return {payload,redis.call('PEXPIRETIME',KEYS[1])}
`
const restoreImageKey = imageGuard + `
redis.call('SELECT',ARGV[4])
if ARGV[2]=='-1' then
    redis.call('RESTORE',KEYS[1],0,ARGV[3])
else
    redis.call('RESTORE',KEYS[1],ARGV[2],ARGV[3],'ABSTTL')
end
local payload=redis.call('DUMP',KEYS[1])
if not payload then return 0 end
return {payload,redis.call('PEXPIRETIME',KEYS[1])}
`
const deleteImageKey = imageGuard + `
redis.call('SELECT',ARGV[4])
if redis.call('DUMP',KEYS[1])~=ARGV[3] or redis.call('PEXPIRETIME',KEYS[1])~=tonumber(ARGV[2]) then return 0 end
return redis.call('DEL',KEYS[1])
`

func matchesPeer(c *redis.Client, r models.Resource) bool {
	info, err := c.Info()
	return err == nil && info["run_id"] == r.BootID && info["role"] == "master" && info["kibikv_control_protocol"] == "1" && (info["maxmemory"] == "0" || info["maxmemory_policy"] == "noeviction")
}
func slotPeer(ctx context.Context, r models.Resource, auth redis.RedisAuthIdentity) (*redis.Client, int, error) {
	c, err := redis.NewPinnedClient(ctx, r.Address, auth, 3*time.Second)
	if err != nil {
		return nil, 0, err
	}
	if !matchesPeer(c, r) {
		c.Close()
		return nil, 0, ErrDenied
	}
	raw, err := c.Do("CONFIG", "GET", "databases")
	vals, ok := raw.([]any)
	if err != nil || !ok || len(vals) != 2 || vals[0] != "databases" {
		c.Close()
		return nil, 0, ErrDenied
	}
	n, err := strconv.Atoi(fmt.Sprint(vals[1]))
	if err != nil || n <= 0 || n > maxMoveDBs {
		c.Close()
		return nil, 0, ErrDenied
	}
	return c, n, nil
}

// 预检不发起事务，不改变入口和数据。所有数据库都必须覆盖。
func CheckSlotPeers(ctx context.Context, m models.SlotMove, auth redis.RedisAuthIdentity) (int, error) {
	src, n, err := slotPeer(ctx, m.Source, auth)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	dst, count, err := slotPeer(ctx, m.Target, auth)
	if err != nil {
		return 0, err
	}
	defer dst.Close()
	if n != count {
		return 0, ErrDenied
	}
	for db := 0; db < n; db++ {
		if err = dst.Select(db); err != nil {
			return 0, err
		}
		sizes, err := dst.SlotsInfo()
		if err != nil {
			return 0, err
		}
		if sizes[m.Slot] != 0 {
			return 0, ErrOccupiedTarget
		}
	}
	return n, nil
}

// SlotImage 由唯一管理执行者串行使用。复制中止直接关闭事务连接，不会把暂存键暴露给业务。
type SlotImage struct {
	plan           models.SlotMove
	auth           redis.RedisAuthIdentity
	source, target image
	queued         *redis.Client
	check          func(context.Context) error
	progress       func()
	sealed         bool
	recovery       string
	restored       bool
	cleaned        bool
	cleaning       bool
}

func NewSlotImage(m models.SlotMove, auth redis.RedisAuthIdentity, check func(context.Context) error, progress func()) *SlotImage {
	return &SlotImage{plan: m, auth: auth, check: check, progress: progress}
}

func (p *SlotImage) Close() {
	if p.queued != nil {
		p.queued.Close()
		p.queued = nil
	}
}

func valueOf(raw any) (imageValue, error) {
	pair, ok := raw.([]any)
	if !ok || len(pair) != 2 {
		return imageValue{}, ErrDenied
	}
	dump, ok := pair[0].(string)
	at, valid := pair[1].(int64)
	if !ok || !valid || dump == "" || at <= 0 && at != -1 {
		return imageValue{}, ErrDenied
	}
	return imageValue{dump, at}, nil
}

func (p *SlotImage) scan(ctx context.Context, r models.Resource) (image, error) {
	c, n, err := slotPeer(ctx, r, p.auth)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if n != p.plan.Databases {
		return nil, ErrDenied
	}
	items := image{}
	bytes := 0
	for db := 0; db < n; db++ {
		if err = c.Select(db); err != nil {
			return nil, err
		}
		cursor := "0"
		seen := map[string]bool{}
		for {
			if err = p.check(ctx); err != nil {
				return nil, err
			}
			raw, err := c.Do("SLOTSSCAN", p.plan.Slot, cursor, "COUNT", 128)
			reply, ok := raw.([]any)
			if err != nil || !ok || len(reply) != 2 {
				return nil, ErrDenied
			}
			cursor, ok = reply[0].(string)
			keys, valid := reply[1].([]any)
			if !ok || !valid {
				return nil, ErrDenied
			}
			if _, err := strconv.ParseUint(cursor, 10, 64); err != nil || seen[cursor] {
				return nil, ErrDenied
			}
			seen[cursor] = true
			for _, item := range keys {
				key, ok := item.(string)
				if !ok || sharding.Slot([]byte(key)) != p.plan.Slot {
					return nil, ErrDenied
				}
				raw, err := c.Do("EVAL", readImageKey, 1, key, r.BootID, MaxSlotValueBytes)
				if err != nil {
					return nil, err
				}
				k := imageKey{db, key}
				if raw == int64(-1) {
					return nil, ErrImageLimit
				}
				if raw == nil {
					continue
				}
				v, err := valueOf(raw)
				if err != nil {
					return nil, err
				}
				if old, seen := items[k]; seen {
					bytes -= len(old.dump) + len(key)
				}
				bytes += len(v.dump) + len(key)
				items[k] = v
				if bytes > MaxSlotImageBytes || len(items) > MaxSlotImageKeys {
					return nil, ErrImageLimit
				}
			}
			if len(keys) > 0 || cursor == "0" {
				p.progress()
			}
			if cursor == "0" {
				break
			}
		}
	}
	return items, nil
}

// 每次 EVAL 内先选择目标 DB，SELECT 失败时不得继续在上一个 DB 执行。
// 回执丢失则关闭连接并保留当前记录，绝不在新连接上续写剩余批次。
func (p *SlotImage) queue(ctx context.Context, r models.Resource, script string, items image) (*redis.Client, error) {
	c, n, err := slotPeer(ctx, r, p.auth)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if n != p.plan.Databases {
		return nil, ErrDenied
	}
	if reply, err := c.Do("MULTI"); err != nil || reply != "OK" {
		return nil, ErrDenied
	}
	for i, k := range items.ordered() {
		if i%128 == 0 {
			if err = p.check(ctx); err != nil {
				return nil, err
			}
			if i > 0 {
				p.progress()
			}
		}
		v := items[k]
		if reply, err := c.Do("EVAL", script, 1, k.key, r.BootID, v.expires, v.dump, k.db); err != nil || reply != "QUEUED" {
			return nil, ErrDenied
		}
	}
	ok = true
	return c, nil
}

func (p *SlotImage) Copy(ctx context.Context) error {
	if p.queued != nil || p.source != nil {
		return ErrDenied
	}
	var err error
	p.source, err = p.scan(ctx, p.plan.Source)
	if err != nil {
		return err
	}
	p.queued, err = p.queue(ctx, p.plan.Target, restoreImageKey, p.source)
	return err
}

// 所有入口均排空后再取权威数据。并发改写、创建、删除和过期都会使旧事务失效。
// 丢弃的是从未 EXEC 的暂存事务，没有重放任何客户端操作。
func (p *SlotImage) Seal(ctx context.Context) (string, int, error) {
	if p.sealed || p.queued == nil {
		return "", 0, ErrDenied
	}
	fresh, err := p.scan(ctx, p.plan.Source)
	if err != nil {
		return "", 0, err
	}
	if !maps.Equal(p.source, fresh) {
		p.Close()
		p.source = fresh
		p.queued, err = p.queue(ctx, p.plan.Target, restoreImageKey, p.source)
		if err != nil {
			return "", 0, err
		}
	}
	if n, err := CheckSlotPeers(ctx, p.plan, p.auth); err != nil || n != p.plan.Databases {
		return "", 0, ErrDenied
	}
	p.sealed = true
	return p.source.digest(), len(p.source), nil
}

func (p *SlotImage) exec(ctx context.Context, c *redis.Client, items image, restoring bool) (image, error) {
	// 清源前先完成目标建连，再核对当前许可，并在原目标连接上排除等许可时发生的重启。
	var peer *redis.Client
	if !restoring {
		target, n, err := slotPeer(ctx, p.plan.Target, p.auth)
		if err != nil {
			return nil, err
		}
		defer target.Close()
		if n != p.plan.Databases {
			return nil, ErrDenied
		}
		peer = target
	}
	if err := p.check(ctx); err != nil {
		return nil, err
	}
	if peer != nil && !matchesPeer(peer, p.plan.Target) || ctx.Err() != nil {
		return nil, ErrDenied
	}
	raw, err := c.Do("EXEC")
	replies, ok := raw.([]any)
	if err != nil || !ok {
		return nil, models.ErrResultUnknown
	}
	ack := image{}
	for _, k := range items.ordered() {
		if len(replies) == 0 {
			return nil, ErrMigrationPending
		}
		reply := replies[0]
		replies = replies[1:]
		if restoring {
			// 集合在另一进程中可能重新编码。核对 RESTORE 回执，并记录目标自身的序列化原文。
			if reply == int64(0) && items[k].expires > 0 {
				continue
			}
			v, err := valueOf(reply)
			if err != nil || v.expires != items[k].expires {
				return nil, ErrMigrationPending
			}
			ack[k] = v
		} else if reply != int64(1) {
			return nil, ErrMigrationPending
		}
	}
	if len(replies) != 0 {
		return nil, ErrMigrationPending
	}
	return ack, p.check(ctx)
}

func (p *SlotImage) Restore(ctx context.Context) error {
	if !p.sealed || p.queued == nil || p.target != nil {
		return ErrDenied
	}
	defer p.Close()
	var err error
	p.target, err = p.exec(ctx, p.queued, p.source, true)
	if err != nil {
		return err
	}
	_, err = p.verify(ctx)
	p.restored = err == nil
	return err
}

// 仅承认原进程自己报告的时间。机器时间不同步时，宁可保留锁等待核对。
func (p *SlotImage) peerTime(ctx context.Context, r models.Resource) (int64, error) {
	c, n, err := slotPeer(ctx, r, p.auth)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	if n != p.plan.Databases {
		return 0, ErrDenied
	}
	raw, err := c.Do("TIME")
	pair, ok := raw.([]any)
	if err != nil || !ok || len(pair) != 2 {
		return 0, ErrDenied
	}
	seconds, e1 := strconv.ParseInt(fmt.Sprint(pair[0]), 10, 64)
	micros, e2 := strconv.ParseInt(fmt.Sprint(pair[1]), 10, 64)
	if e1 != nil || e2 != nil || seconds <= 0 || seconds > 1<<50 || micros < 0 || micros >= 1000000 {
		return 0, ErrDenied
	}
	return seconds*1000 + micros/1000, nil
}
func (p *SlotImage) expiryCutoff(ctx context.Context) (int64, error) {
	src, err := p.peerTime(ctx, p.plan.Source)
	if err != nil {
		return 0, err
	}
	dst, err := p.peerTime(ctx, p.plan.Target)
	if err != nil {
		return 0, err
	}
	return min(src, dst), nil
}

func (p *SlotImage) CheckTarget(ctx context.Context) error {
	_, err := p.peerTime(ctx, p.plan.Target)
	return err
}

// 拒绝未知键、被改写的键和提前消失的键。集合等类型在两端的序列化顺序可能不同。
func checkImage(original, expected, actual image, now int64) error {
	for k, v := range actual {
		prior, ok := original[k]
		if !ok || expected[k] != v || prior.expires != v.expires {
			return ErrMigrationPending
		}
	}
	for k, prior := range original {
		if _, ok := actual[k]; !ok && (prior.expires < 0 || prior.expires > now) {
			return ErrMigrationPending
		}
	}
	return nil
}
func (p *SlotImage) verify(ctx context.Context) (image, error) {
	src, err := p.scan(ctx, p.plan.Source)
	if err != nil {
		return nil, err
	}
	dst, err := p.scan(ctx, p.plan.Target)
	if err != nil {
		return nil, err
	}
	now, err := p.expiryCutoff(ctx)
	if err != nil {
		return nil, err
	}
	if err = checkImage(p.source, p.source, src, now); err != nil {
		return nil, err
	}
	if err = checkImage(p.source, p.target, dst, now); err != nil {
		return nil, err
	}
	for k := range src {
		if _, ok := dst[k]; !ok {
			return nil, ErrMigrationPending
		}
	}
	return src, nil
}

// 清理前再次从原进程读取目标。源端在同一执行单元内比较原文、绝对过期时间再删除。
func (p *SlotImage) Clean(ctx context.Context) error {
	if p.recovery == "" || p.cleaning || p.target == nil {
		return ErrDenied
	}
	src, err := p.verify(ctx)
	if err != nil {
		return err
	}
	c, err := p.queue(ctx, p.plan.Source, deleteImageKey, src)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err = p.verify(ctx); err != nil {
		return err
	}
	p.cleaning = true
	if _, err = p.exec(ctx, c, src, false); err != nil {
		return err
	}
	left, err := p.scan(ctx, p.plan.Source)
	if err != nil || len(left) != 0 {
		return ErrMigrationPending
	}
	dst, err := p.scan(ctx, p.plan.Target)
	if err != nil {
		return err
	}
	now, err := p.expiryCutoff(ctx)
	if err != nil {
		return err
	}
	if err = checkImage(p.source, p.target, dst, now); err != nil {
		return err
	}
	if err = p.check(ctx); err != nil {
		return err
	}
	p.cleaned = true
	return nil
}
