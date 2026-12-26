// Command codec 链接目标提交自身的模型，只处理合成输入。旧版和新版各编译一次。
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

type example struct {
	Directory []models.ClusterIdentity `json:"directory"`
	Group     models.Group             `json:"group"`
	Slot      models.SlotMapping       `json:"slot"`
	Plan      models.ControlPlan       `json:"plan"`
	Pending   models.OperationReceipt  `json:"pending"`
	Done      models.OperationReceipt  `json:"done"`
	Move      models.SlotMove          `json:"move"`
	Admission models.Admission         `json:"admission"`
	Route     proxy.StableConfig       `json:"route"`
}

func synthetic() example {
	id := models.ClusterIdentity{ID: "00000000-0000-4000-8000-000000000001", Name: "fixture", Generation: 1}
	const revision int64 = 9007199254740993
	const op = "018f70b9-309e-7c51-8e40-5e5ed560092d"
	term := models.Term{ClusterIdentity: id, Leadership: models.Leadership{Protocol: models.LeaseProtocol, NodeID: "a", BootID: "00000000-0000-4000-8000-000000000002", Phase: models.Ready, EtcdID: 37, PlanRevision: revision}, Epoch: revision + 2, Mod: revision + 4, Lease: 12, Owner: "fixture"}
	p := models.ControlPlan{ClusterIdentity: id, OnlineSlotMoves: true, MetadataWrites: true, Protocol: models.LeaseProtocol, EtcdID: 37, Fingerprint: "fixture", Nodes: map[string]string{"a": "a.test:1", "b": "b.test:2"}, TTL: 15, Retry: 2, Deadline: 10, DrainTimeout: 10}
	r := models.OperationReceipt{ID: op, ClusterIdentity: id, Epoch: term.Epoch, Revision: revision + 5, Action: "slot-move", Actor: "fixture", Role: "admin", State: models.MoveCopy, Digest: "fixture"}
	end := r
	end.State = models.MoveDone
	end.Revision++
	slots := []*models.Slot{{Id: 8, BackendAddr: "a.test:3", BackendAddrGroupId: 1, DispatchEpoch: term.Epoch, DispatchSeq: 1}, {Id: 9, BackendAddr: "b.test:3", BackendAddrGroupId: 2, DispatchEpoch: term.Epoch, DispatchSeq: 1}}
	return example{
		Directory: []models.ClusterIdentity{id}, Group: models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "a.test:3"}, {Addr: "b.test:3"}}},
		Slot: models.SlotMapping{Id: 8, GroupId: 1}, Plan: p, Pending: r, Done: end,
		Move:      models.SlotMove{Term: term, ID: op, Phase: models.MoveCopy, Slot: 8, Databases: 16, From: 1, To: 2, Entries: []models.SlotMoveEntry{{Token: "entry-a", Boot: "boot-a", Route: *slots[0]}, {Token: "entry-b", Boot: "boot-b", Route: *slots[1]}}},
		Admission: models.Admission{Term: term, Token: "entry-a", StartTime: "boot-a"},
		Route:     proxy.StableConfig{Slots: slots, ACL: &models.ACL{Revision: revision}, QPS: &models.ProxyQPSLimit{Revision: revision, Limit: 10}},
	}
}
func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("expected produce, restrictions, digest, read or rewrite")
	}
	v := synthetic()
	switch os.Args[1] {
	case "digest":
		fmt.Println(v.Route.Digest())
		return nil
	case "restrictions":
		v.Plan.Work = models.WorkPolicy{Enabled: true, Parallel: 2, Archive: true, Interval: 3600, Notifications: true}
		v.Plan.Failover = models.FailoverPolicy{Mode: models.FailoverObserve, Interval: "3s", Probe: "50ms", MaxDown: "20s", Drain: "1s"}
	case "produce":
	case "read", "rewrite":
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return err
		}
		v = example{}
		if err = json.Unmarshal(b, &v); err != nil {
			return err
		}
		if os.Args[1] == "rewrite" {
			v.Plan.DrainID = "00000000-0000-4000-8000-000000000005"
		}
	default:
		return fmt.Errorf("unknown mode")
	}
	if err := v.Plan.ValidatePlan(); err != nil {
		return err
	}
	// 对象顺序无关，列表、整数和控制摘要不可改变。
	expected := synthetic()
	if v.Route.Digest() != expected.Route.Digest() {
		return fmt.Errorf("route digest mismatch")
	}
	return json.NewEncoder(os.Stdout).Encode(v)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
