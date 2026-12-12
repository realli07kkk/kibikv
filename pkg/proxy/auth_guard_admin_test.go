package proxy

import (
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthGuardAdminPageAndStaleUnlock(t *testing.T) {
	c := newAuthBruteforceTestConfig()
	c.SessionAuthBruteforceLockDuration.Set(time.Minute)
	g := newAuthBruteforceGuard(c)
	now := time.Now()
	lock := func() {
		for range 3 {
			g.RecordAuthFailure("[::1]:30", false, now)
		}
	}
	lock()
	for i := range 60 {
		g.RecordAuthFailure(fmt.Sprintf("192.0.2.%d", i), false, now)
	}
	q, e := ParseAuthGuard(nil)
	if e != nil {
		t.Fatal(e)
	}
	if v := g.page(q, false, now); v.LockedIPs != 1 || v.Matched != 0 || len(v.Rows) > 0 || v.Managed {
		t.Fatal(v)
	}
	v := g.page(q, true, now)
	if v.Matched != 1 || v.TrackedIPs != 61 || v.Rows[0].IP != "::1" || v.Rows[0].LockID == "" {
		t.Fatal(v)
	}
	x := AuthUnlock{IP: v.Rows[0].IP, LockID: v.Rows[0].LockID}
	q.Locked = false
	q.Page = 2
	if p := g.page(q, true, now); p.Matched != 61 || len(p.Rows) != 11 || p.Rows[0].LockID != "" {
		t.Fatal(p)
	}
	var wg sync.WaitGroup
	var n atomic.Int64
	for range 16 {
		wg.Go(func() {
			if g.unlock(x, now) {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 || g.BeforeAuth("::1", false, now) || g.Stats().ManualUnlocks != 1 || g.Stats().Unlocks != 0 {
		t.Fatal(n.Load(), g.Stats())
	}
	lock()
	if g.unlock(x, now) || !g.BeforeAuth("::1", false, now) {
		t.Fatal("stale unlock")
	}
	q, _ = ParseAuthGuard(url.Values{"ip": {"::1"}})
	x.LockID = g.page(q, true, now).Rows[0].LockID
	if g.unlock(x, now.Add(time.Minute)) || g.Stats().Unlocks != 1 {
		t.Fatal("expired lock counted as manual")
	}
	for _, bad := range []url.Values{{"ip": {"0.0.0.0/0"}}, {"page": {"-1"}}, {"locked": {"all"}}} {
		if _, err := ParseAuthGuard(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
