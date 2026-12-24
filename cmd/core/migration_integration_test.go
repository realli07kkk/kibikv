//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	goredis "github.com/redis/go-redis/v9"
)

// 只在本地关闭写入口的演练中传输单键。刻意不启用旧版 SLOTS* 的隐式删除。
type moveLab struct {
	term                 models.Term
	entry                *proxy.Proxy
	source, target       *goredis.Client
	reject, key, payload string
	lose                 bool
}

func (l *moveLab) CheckTerm(ctx context.Context, t models.Term) error {
	if t != l.term {
		return failover.ErrDenied
	}
	return ctx.Err()
}
func (l *moveLab) Confirm(ctx context.Context, p failover.MigrationPermit, who, phase string) error {
	if who == l.reject {
		return failover.ErrDenied
	}
	if who == l.entry.Model().StartTime {
		s := l.entry.Slots()[p.Slot]
		if !s.Locked || !l.entry.IsOnline() || s.BackendAddr != l.source.Options().Addr || s.ForwardMethod != p.Method {
			return failover.ErrDenied
		}
		return nil
	}
	for _, c := range []*goredis.Client{l.source, l.target} {
		info, err := c.Info(ctx, "server").Result()
		if err != nil {
			return err
		}
		if (c == l.source && who == p.SourceBoot || c == l.target && who == p.TargetBoot) && containsBoot(info, who) {
			return nil
		}
	}
	return failover.ErrDenied
}
func containsBoot(info, who string) bool { return strings.Contains(info, "run_id:"+who+"\r\n") }
func (l *moveLab) Restore(ctx context.Context, b failover.MigrationBatch) error {
	if b.DB != 0 || b.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(l.payload))) || int(proxy.Hash([]byte(l.key))%models.MaxSlotNum) != b.Slot {
		return failover.ErrDenied
	}
	if err := l.target.Restore(ctx, l.key, 0, l.payload).Err(); err != nil {
		return err
	}
	if l.lose {
		return context.DeadlineExceeded
	}
	return nil
}
func (l *moveLab) RemoveAcknowledged(ctx context.Context, b failover.MigrationBatch) error {
	dest, err := l.target.Dump(ctx, l.key).Result()
	if err != nil || dest != l.payload {
		return failover.ErrDenied
	}
	// 本地单写演练只承认未改变的源数据。
	n, err := l.source.Eval(ctx, "if redis.call('DUMP',KEYS[1])==ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0", []string{l.key}, l.payload).Int()
	if err != nil || n != 1 {
		return failover.ErrDenied
	}
	return nil
}

func TestManagedMigration(t *testing.T) {
	first, second := startGuarded(t, "moves", "source", ""), startGuarded(t, "moves", "target", "")
	connect := func(addr string) *goredis.Client {
		c := goredis.NewClient(&goredis.Options{Addr: addr, Password: "backend-moves", Protocol: 2, DisableIdentity: true, MaxRetries: -1})
		t.Cleanup(func() { c.Close() })
		return c
	}
	l := &moveLab{source: connect(first.Address), target: connect(second.Address)}
	cfg := proxy.NewDefaultConfig()
	cfg.ProductName, cfg.ProductAuth = "moves", "backend-moves"
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	var err error
	l.entry, err = proxy.New(cfg)
	mustNode(t, err)
	defer l.entry.Close()
	mustNode(t, l.entry.Start())
	id := models.ClusterIdentity{Name: "moves", ID: uuid.NewString(), Generation: 1}
	ctx := t.Context()
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		for _, result := range []string{"ok", "late", "lost", "replaced"} {
			t.Run(fmt.Sprintf("%d/%s", method, result), func(t *testing.T) {
				l.key = fmt.Sprintf("moving-%d-%s", method, result)
				l.lose = result == "lost"
				l.reject = ""
				l.term = models.Term{ClusterIdentity: id, Epoch: 101, Leadership: models.Leadership{Phase: models.Ready}}
				slot := int(proxy.Hash([]byte(l.key)) % models.MaxSlotNum)
				mustNode(t, l.entry.FillSlot(&models.Slot{Id: slot, Locked: true, BackendAddr: first.Address, BackendAddrGroupId: 1, ForwardMethod: method}))
				mustNode(t, l.source.Set(ctx, l.key, "original", 0).Err())
				l.payload, err = l.source.Dump(ctx, l.key).Result()
				mustNode(t, err)
				p := failover.MigrationPermit{ClusterIdentity: id, MigrationID: uuid.NewString(), Epoch: l.term.Epoch, Version: 1, SourceBoot: first.BootID, TargetBoot: second.BootID, RouteDigest: "isolated", SourceGroup: 1, TargetGroup: 2, Method: method, Databases: 1, Slot: slot, Entries: []string{l.entry.Model().StartTime}}
				dir := t.TempDir()
				m, err := failover.NewMigration(dir, id, slot, l)
				mustNode(t, err)
				l.reject = p.TargetBoot
				if m.Prepare(ctx, l.term, p) == nil {
					t.Fatal("missing target receipt")
				}
				l.reject = ""
				mustNode(t, m.Prepare(ctx, l.term, p))
				b := failover.MigrationBatch{MigrationPermit: p, Sequence: 1, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(l.payload)))}
				wrong := b
				wrong.DB = 1
				if m.Restore(ctx, l.term, wrong) == nil {
					t.Fatal("wrong DB")
				}
				err = m.Restore(ctx, l.term, b)
				if (err != nil) != l.lose {
					t.Fatal(err)
				}
				if m.Restore(ctx, l.term, b) == nil {
					t.Fatal("repeated restore")
				}
				old := l.term
				if result == "ok" {
					mustNode(t, m.Acknowledge(ctx, l.term, b))
					if m.Acknowledge(ctx, l.term, b) == nil {
						t.Fatal("duplicate ACK")
					}
					mustNode(t, m.Freeze(ctx, l.term, p))
					l.term.Epoch++
					next := p
					next.Epoch = l.term.Epoch
					next.Version++
					mustNode(t, m.Prepare(ctx, l.term, next))
					if m.Prepare(ctx, old, p) == nil || m.Acknowledge(ctx, old, b) == nil {
						t.Fatal("stale generation accepted")
					}
					mustNode(t, m.Freeze(ctx, l.term, next))
					mustNode(t, m.Commit(ctx, l.term, next))
				} else {
					if result == "replaced" {
						l.reject = p.TargetBoot
					}
					l.term.Epoch++
					l.term.Phase = models.RecoveryOnly
					if m.Freeze(ctx, l.term, p) == nil {
						t.Fatal("unconfirmed batch drained")
					}
					m, err = failover.NewMigration(dir, id, slot, l)
					mustNode(t, err)
					if m.Acknowledge(ctx, old, b) == nil || m.Acknowledge(ctx, l.term, b) == nil || m.Commit(ctx, l.term, p) == nil {
						t.Fatal("late ACK or unknown result unlocked")
					}
					r, err := m.Record()
					mustNode(t, err)
					if r.Pending == nil || r.Cursor != 0 || !l.entry.Slots()[slot].Locked {
						t.Fatal("lost outstanding evidence")
					}
				}
				n, err := l.source.Exists(ctx, l.key).Result()
				mustNode(t, err)
				if (n == 0) != (result == "ok") {
					t.Fatal("source deletion inconsistent")
				}
				v, err := l.target.Get(ctx, l.key).Result()
				mustNode(t, err)
				if v != "original" {
					t.Fatal("missing target")
				}
			})
		}
	}

}
