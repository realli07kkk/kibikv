package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestManagedManifestAndServiceKeys(t *testing.T) {
	for _, args := range [][]string{{"--clusters=node.json", "--config=old.toml"}, {"--clusters=node.json", "--product_name=orders"}, {"--clusters=node.json", "--host-admin=x"}, {"--cluster-op=op.json"}} {
		if _, _, err := parseCoreArgs(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	root := consoleauth.NewKey()
	dir := t.TempDir()
	spec := nodeSpec(t, root, "orders")
	m := nodeManifest{AdminAddr: "127.0.0.1:0", StateDir: filepath.Join(dir, "state"), Clusters: []clusterSpec{spec, spec}}
	if err := m.validate(); err == nil {
		t.Fatal("duplicate identity accepted")
	}
	m.Clusters = m.Clusters[:1]
	mustNode(t, m.validate())
	c, err := spec.config(m.StateDir, m.AdminAddr)
	mustNode(t, err)
	alt := spec
	alt.Generation++
	next, err := alt.config(m.StateDir, m.AdminAddr)
	mustNode(t, err)
	if c.TasksDirectory == next.TasksDirectory || c.HistoryDirectory == next.HistoryDirectory {
		t.Fatal("state reused across generations")
	}
	alt.Mode = models.ManagedLease
	if _, err := alt.config(m.StateDir, m.AdminAddr); err == nil {
		t.Fatal("accepted lease mode without core_ha")
	}
	alt.Mode = models.ManagedPersistent
	alt.Generation++
	mustNode(t, os.Symlink(dir, filepath.Join(m.StateDir, alt.ID, "3")))
	if _, err := alt.config(m.StateDir, m.AdminAddr); err == nil {
		t.Fatal("accepted state symlink")
	}
	file := filepath.Join(dir, "operation.json")
	op := clusterOperation{ClusterIdentity: spec.ClusterIdentity, Action: "issue-keys", Output: filepath.Join(dir, "keys")}
	raw, err := json.Marshal(op)
	mustNode(t, err)
	mustNode(t, os.WriteFile(file, raw, 0600))
	cfg := parseCoreUsage(t, "--clusters=node.json", "--cluster-op="+file)
	mustNode(t, runClusterOperation(m, cfg))
	for _, role := range []string{consoleauth.Proxy, consoleauth.CLI} {
		key, err := consoleauth.LoadKey(filepath.Join(op.Output, role+".key"))
		mustNode(t, err)
		req := httptest.NewRequest("GET", "/clusters/orders/api/topom/model", nil)
		id := consoleauth.Identity{User: role, Role: role}
		mustNode(t, key.Sign(req, id, time.Now()))
		v := consoleauth.Verifier{Root: root.ForCluster(spec.ID, spec.Generation), Product: spec.ID}
		if _, ok := v.Verify(req, time.Now()); !ok {
			t.Fatal("scoped key rejected")
		}
		mustNode(t, root.Derive(role).Sign(req, id, time.Now()))
		if _, ok := v.Verify(req, time.Now()); ok {
			t.Fatal("legacy service accepted")
		}
	}
	if err := runClusterOperation(m, cfg); err == nil {
		t.Fatal("overwrote keys")
	}
}
