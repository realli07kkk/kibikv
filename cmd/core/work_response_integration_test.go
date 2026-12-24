package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	v3 "go.etcd.io/etcd/client/v3"
)

func TestSharedLargeListReturnsBoundedReceipt(t *testing.T) {
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) { s.HA.SharedTasks = true })
	s := f.manifest.Clusters[0]
	cli, err := v3.New(v3.Config{Endpoints: []string{f.a.EndpointsFlag}, DialTimeout: time.Second})
	mustNode(t, err)
	defer cli.Close()
	ctx := t.Context()
	k := fmt.Sprintf("/kibikv/control/v1/work/%s/%d", s.ID, s.Generation)
	v, err := cli.Get(ctx, k)
	mustNode(t, err)
	var w ops.Shared
	mustNode(t, json.Unmarshal(v.Kvs[0].Value, &w))
	now := time.Now().Unix()
	offline := models.Term{ClusterIdentity: s.ClusterIdentity, Leadership: models.Leadership{NodeID: "offline"}}
	for i := 0; i < 160; i++ {
		x := ops.SharedChange{Change: ops.Change{ID: fmt.Sprintf("health-%03d", i), Action: "create", Spec: &ops.Spec{Kind: ops.Health, At: now + 3600}}}
		mustNode(t, w.Apply(offline, "alice", operationID(t), x, now))
	}
	b, err := w.Encode(s.ClusterIdentity)
	mustNode(t, err)
	if len(b) > ops.AdmissionBytes {
		t.Fatal("oversize")
	}
	_, err = cli.Put(ctx, k, string(b))
	mustNode(t, err)
	f.start(t, "a")
	f.ready(t, 0, 0)
	host := f.manifest.Nodes["a"]
	key := f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Admin)
	sign := func(r *http.Request) error {
		return key.Sign(r, consoleauth.Identity{Role: consoleauth.Admin, Product: s.ID, User: "alice"}, time.Now())
	}
	pool, err := coreclient.New(http.DefaultTransport, host, sign)
	mustNode(t, err)
	path := "/api/topom/tasks/" + rpc.NewXAuth(s.Name)
	change := ops.SharedChange{Change: ops.Change{ID: "final-001", Action: "create", Spec: &ops.Spec{Kind: ops.Health, At: now + 3600}}}
	body, err := json.Marshal(change)
	mustNode(t, err)
	req, err := http.NewRequestWithContext(ctx, "PUT", "http://"+host+"/clusters/"+s.Name+path, bytes.NewReader(body))
	mustNode(t, err)
	resp, err := pool.RoundTrip(req)
	mustNode(t, err)
	defer resp.Body.Close()
	state, _ := readShared(t, f.elections[0])
	data, err := io.ReadAll(resp.Body)
	mustNode(t, err)
	var receipt models.OperationReceipt
	mustNode(t, json.Unmarshal(data, &receipt))
	if receipt.Object != change.ID || receipt.State != "committed" || receipt.Revision <= 0 || len(data) > 4096 || len(state.Definitions) != 161 {
		t.Fatal("invalid task receipt", receipt, len(data))
	}
	if len(f.request(t, 0, "a", "GET", path, "", "", 200)) <= 65536 {
		t.Fatal("task list unexpectedly small")
	}
	if resp.StatusCode != 200 || state.Definitions[change.ID] == nil {
		t.Error("committed task and valid response not recognized")
	}
}
