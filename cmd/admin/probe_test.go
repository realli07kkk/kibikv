package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	protocol "github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/sharding"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func TestServiceProbeOfflineAndReadOnly(t *testing.T) {
	for _, name := range []string{"USER", "PASSWORD", "CA", "CERT", "KEY"} {
		t.Setenv("KIBIKV_PROBE_"+name, "")
	}
	for _, args := range [][]string{{"--probe=sample"}, {"--cluster-plan=plan", "--probe=sample", "--dashboard=foo"}, {"--cluster-plan=plan", "--probe=run"}} {
		if _, _, err := parseAdminArgs(args); err == nil {
			t.Fatal("unsafe probe mode", args)
		}
	}
	p, l := examplePlan(t, "demo")
	u := l.canaries(p)
	if len(u.Canaries) != 2 {
		t.Fatal(u)
	}
	data := map[string]string{}
	for _, c := range u.Canaries {
		if sharding.Slot([]byte(c.Key)) != c.Slot || l.owners[c.Slot] != c.Group {
			t.Fatal(c)
		}
		data[c.Key] = c.Expected
	}
	server := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			if _, ok := data[args[1]]; !ok {
				return redistest.Error("unexpected key")
			}
			return redistest.Bulk(data[args[1]])
		case "AUTH":
			return redistest.OK()
		case "PING":
			return redistest.String("PONG")
		default:
			return redistest.Error("unexpected command")
		}
	})
	p.Hosts[0].Proxies[0].Port = int(netip.MustParseAddrPort(server.Addr()).Port())
	b, _ := json.Marshal(p)
	path := filepath.Join(t.TempDir(), "input.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(mode string, status int) string {
		t.Helper()
		cfg, _, err := parseAdminArgs([]string{"--cluster-plan=" + path, "--probe=" + mode})
		if err != nil {
			t.Fatal(err)
		}
		var out, diagnostic bytes.Buffer
		if code := runProbe(cfg, &out, &diagnostic); code != status || strings.Contains(out.String()+diagnostic.String(), "private-marker") {
			t.Fatal(code, out.String(), diagnostic.String())
		}
		return out.String()
	}
	t.Setenv("KIBIKV_PROBE_USER", "isolated")
	if !strings.Contains(run("keys", 0), u.Canaries[0].Key) || len(server.Commands()) != 0 {
		t.Fatal("offline mode contacted server")
	}
	if run("sample", 2) != "" || len(server.Commands()) != 0 {
		t.Fatal("invalid credentials")
	}
	t.Setenv("KIBIKV_PROBE_PASSWORD", "private-marker")
	sample := run("sample", 0)
	if strings.Count(sample, `"status":"ok"`) != 2 || strings.Contains(sample, "__kibikv_probe__") {
		t.Fatal(sample)
	}
	metrics := run("metrics", 0)
	if strings.Count(metrics, "kibikv_probe_success{") != 2 || strings.Count(metrics, "kibikv_probe_duration_seconds{") != 2 {
		t.Fatal(metrics)
	}
	gets := 0
	for _, cmd := range server.Commands() {
		switch strings.ToUpper(cmd[0]) {
		case "HELLO", "AUTH", "PING":
		case "GET":
			gets++
		default:
			t.Fatal("unexpected command", cmd[0])
		}
	}
	if gets != 4 {
		t.Fatal(gets)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if failed := run("metrics", 1); strings.Count(failed, "kibikv_probe_success{") != 2 || strings.Contains(failed, "private-marker") {
		t.Fatal(failed)
	}
}

func TestProbeReasonsAndMissingSamples(t *testing.T) {
	c := canary{Key: "key", Expected: "expected"}
	for status, response := range map[string]*redistest.Resp{"missing": protocol.NewBulkBytes(nil), "mismatch": redistest.Bulk("private-marker"), "error": redistest.Error("ERR private-marker")} {
		server := redistest.NewServer(t, func(cmd []string) *redistest.Resp {
			if strings.EqualFold(cmd[0], "GET") {
				return response
			}
			return redistest.String("PONG")
		})
		s := probeOnce(t.Context(), server.Addr(), c, redis.RedisAuthIdentity{}, time.Second)
		if s.Status != status {
			t.Fatal(status, s)
		}
	}
	server := redistest.NewServer(t, func(cmd []string) *redistest.Resp {
		time.Sleep(100 * time.Millisecond)
		return redistest.String("PONG")
	})
	if s := probeOnce(t.Context(), server.Addr(), c, redis.RedisAuthIdentity{}, 20*time.Millisecond); s.Status != "timeout" {
		t.Fatal(s)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := probeOnce(ctx, server.Addr(), c, redis.RedisAuthIdentity{}, time.Second)
	var b bytes.Buffer
	if s.Status != "unknown" || probeMetrics(&b, "sample", []probeSample{s}) != nil || strings.Contains(b.String(), "probe_success") || !strings.Contains(b.String(), "probe_observed") {
		t.Fatal(s, b.String())
	}
}

func TestProbeCanonicalIPv6(t *testing.T) {
	p, _ := examplePlan(t, "demo")
	p.Hosts[0].IP = "0:0:0:0:0:0:0:1"
	r := planReport{Passed: true}
	layout := p.validate(&r)
	inv := layout.canaries(p)
	if !r.Passed || len(inv.Hosts) != 1 || len(inv.Etcd) != 1 || len(inv.Entries) != 1 ||
		inv.Hosts[0] != "::1" || inv.Etcd[0] != "::1" || inv.Entries[0] != "[::1]:19000" {
		t.Fatal("inconsistent host and target labels", inv)
	}
}
