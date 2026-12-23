package etcd

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

type refillTrace struct {
	*Client
	calls, records, payload int
}

func (c *refillTrace) Read(path string, must bool) ([]byte, error) {
	v, err := c.Client.Read(path, must)
	c.calls++
	if v != nil {
		c.records++
		c.payload += len(v)
	}
	return v, err
}

func (c *refillTrace) account(values map[string][]byte, err error) (map[string][]byte, error) {
	c.calls++
	c.records += len(values)
	for _, v := range values {
		c.payload += len(v)
	}
	return values, err
}

func (c *refillTrace) ReadPrefix(dir string) (map[string][]byte, error) {
	return c.account(c.Client.ReadPrefix(dir))
}

func (c *refillTrace) ReadBatch(paths []string) (map[string][]byte, error) {
	return c.account(c.Client.ReadBatch(paths))
}

// 真实的本机单成员协调器。一次初始化完整 slot 表后，分别恢复一次单 slot 和一次部分 slot。
func TestIntegrationSlotRefill(t *testing.T) {
	server := startEtcd(t, "http")
	server.waitReady(t, nil)
	c := newTestClient(t, &Config{Endpoints: []string{server.endpoint}, DialTimeout: time.Second, RequestTimeout: 3 * time.Second})
	trace := &refillTrace{Client: c}
	store := models.NewStore(trace, "refill")
	initial := make([]*models.SlotMapping, models.MaxSlotNum)
	for id := range initial {
		initial[id] = &models.SlotMapping{Id: id, GroupId: 1 + id/128}
	}
	if err := store.UpdateSlotMappings(initial); err != nil {
		t.Fatal(err)
	}
	slots, err := store.SlotMappings()
	if err != nil || trace.calls != 1 || trace.records != len(slots) {
		t.Fatal(err, trace.calls, trace.records)
	}
	for _, ids := range [][]int{{19}, {0, 161, 512, 1023}} {
		for _, id := range ids {
			slots[id] = nil
		}
		*trace = refillTrace{Client: c}
		first := slots[1]
		start := time.Now()
		err := store.LoadSlotMappingsInto(slots)
		elapsed := time.Since(start)
		if err != nil || slots[1] != first || trace.calls != 1 {
			t.Fatal(err, trace.calls)
		}
		for i, v := range slots {
			if v == nil || *v != *initial[i] {
				t.Fatalf("slot %d 恢复错误 %+v", i, v)
			}
		}
		t.Logf("refill dirty=%d elapsed_ns=%d records=%d payload=%d", len(ids), elapsed.Nanoseconds(), trace.records, trace.payload)
		t.Run("candidateCost", func(t *testing.T) {
			if trace.records != len(ids) {
				t.Errorf("只需读取 %d 个脏 slot，实际返回 %d 条", len(ids), trace.records)
			}
		})
	}
}
