package etcd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

// 模拟下一版本在有相同租约协议号的控制计划中增加限制。
// 旧读者能解出已知字段，不代表可以覆盖未知约束。
func TestSharedPlanCannotEraseRestrictions(t *testing.T) {
	for _, suffix := range []string{`,"future_restriction":{"allow":false}}`, `,"metadata_writes":true}`, `,"online_slot_moves":null}`} {
		c := managedTestClients(t)()
		_, p := leaseFixture(t, c)
		key := controlKey(p.Name)
		data, _, _, _, err := c.ReadWithRevision(key)
		checked(t, err)
		entry, _, _, _, err := c.ReadWithRevision(directoryKey(p.ID))
		checked(t, err)
		raw := append(bytes.Clone(data[:len(data)-1]), suffix...)
		tx, err := c.client.Txn(t.Context()).Then(v3.OpPut(key, string(raw)), v3.OpPut(directoryKey(p.ID), string(entry)), v3.OpPut(managementKey(p.Name), string(entry))).Commit()
		checked(t, err)
		rev := tx.Header.Revision
		if _, err := c.Election(p, "owner"); err == nil {
			t.Error("candidate admitted a plan it cannot represent")
		}
		if err := c.ChangeLeaseMode("drain-lease", p, "owner", rev, uuid.NewString()); err == nil {
			t.Error("unrepresentable plan overwritten")
		}
		after, _, revision, _, err := c.ReadWithRevision(key)
		checked(t, err)
		if !bytes.Equal(raw, after) || revision != rev {
			t.Error("record or revision changed after rejected write")
		}
	}
}

func TestSharedPlanNodeKeyCase(t *testing.T) {
	const raw = `{"cluster_id":"00000000-0000-4000-8000-000000000001","name":"fixture","generation":1,"protocol":1,"etcd_id":"37","nodes":{"A":"a:1","a":"a:2"},"fingerprint":"fixture","lease_ttl_seconds":15,"renew_deadline_seconds":10,"retry_period_seconds":2,"drain_timeout_seconds":10}`
	for _, tc := range []struct {
		data string
		ok   bool
	}{
		{raw, true},
		{strings.Replace(raw, `"A"`, `"a"`, 1), false},
		{strings.Replace(raw, `"nodes":`, `"NODES":{},"nodes":`, 1), false},
		{strings.Replace(raw, `"a:1"`, `null`, 1), false},
		{strings.Replace(raw, `"nodes":`, `"nodeſ":{},"nodes":`, 1), false},
	} {
		var p models.ControlPlan
		if trustedPlan([]byte(tc.data), &p) != tc.ok {
			t.Fatal(tc.data)
		}
	}
}
