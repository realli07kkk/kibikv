//go:build unix

package etcd

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/internal/testetcd"
)

func TestLeaseEtcdQuorum(t *testing.T) {
	bin := testetcd.Server(t)
	var endpoints, peers, names []string
	for i := 0; i < 3; i++ {
		endpoints = append(endpoints, "http://127.0.0.1:"+freePort(t))
		peers = append(peers, "http://127.0.0.1:"+freePort(t))
		names = append(names, fmt.Sprintf("n%d=%s", i, peers[i]))
	}
	var members []*testServer
	for i, addr := range endpoints {
		cmd := exec.Command(bin, "--name", fmt.Sprintf("n%d", i), "--listen-client-urls", addr, "--advertise-client-urls", addr, "--listen-peer-urls", peers[i], "--initial-advertise-peer-urls", peers[i], "--initial-cluster", strings.Join(names, ","), "--log-level", "error")
		cmd.Dir = t.TempDir()
		logs := &lockedBuffer{}
		cmd.Stdout, cmd.Stderr = logs, logs
		checked(t, cmd.Start())
		m := &testServer{endpoint: addr, cmd: cmd, logs: logs}
		members = append(members, m)
		t.Cleanup(m.stop)
	}
	for _, m := range members {
		m.waitReady(t, nil)
	}
	c := newTestClient(t, &Config{Endpoints: endpoints, DialTimeout: time.Second, RequestTimeout: 2 * time.Second})
	e, _ := leaseFixture(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	first, err := e.Campaign(ctx, "a", uuid.NewString())
	checked(t, err)
	leader := -1
	for i, addr := range endpoints {
		status, err := c.client.Status(ctx, addr)
		checked(t, err)
		if status.Header.MemberId == status.Leader {
			leader = i
		}
	}
	if leader < 0 {
		t.Fatal("missing etcd leader")
	}
	members[leader].stop()
	one, two := members[(leader+1)%3], members[(leader+2)%3]
	one.waitReady(t, nil)
	// 使用仍在运行的成员校验线性读与写，不让不响应的连接混淆多数派检查。
	other := newTestClient(t, &Config{Endpoints: []string{one.endpoint}, DialTimeout: time.Second, RequestTimeout: 2 * time.Second})
	active, err := other.Election(e.plan, "owner")
	checked(t, err)
	checked(t, other.CheckTerm(ctx, first.Term))
	checked(t, active.Renew(ctx, first.Term))
	checked(t, two.cmd.Process.Signal(syscall.SIGSTOP))
	guard, stop := context.WithTimeout(ctx, 1200*time.Millisecond)
	_, err = active.Observe(guard)
	stop()
	if err == nil {
		t.Fatal("linear read without majority")
	}
	guard, stop = context.WithTimeout(ctx, 600*time.Millisecond)
	_, err = active.Snapshot(guard, first.Term, 0)
	stop()
	if err == nil {
		t.Fatal("admitted snapshot without majority")
	}
	checked(t, two.cmd.Process.Signal(syscall.SIGCONT))
	one.waitReady(t, nil)
	current, err := active.Observe(ctx)
	checked(t, err)
	if current.Term.Epoch != 0 && !current.Term.SameOwner(first.Term) {
		t.Fatal("forced ownership change")
	}
	if current.Term.Epoch != 0 {
		checked(t, active.Release(ctx, current.Term))
	}
	next, err := active.Campaign(ctx, "b", uuid.NewString())
	checked(t, err)
	if next.Term.Epoch <= first.Term.Epoch || other.CheckTerm(ctx, first.Term) == nil {
		t.Fatal("old leader accepted")
	}
	checked(t, active.Release(ctx, next.Term))
}
