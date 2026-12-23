package reader

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/internal/testvalkey"
	"github.com/realli07kkk/kibikv/pkg/shake/client"
)

// 直接验证底层发现与 EOF 分帧，控制台的迁移端点仍只接受显式地址。
func TestSentinelDiscoveryAndDisklessRDB(t *testing.T) {
	useShakeConfig(t, nil)
	bin := testvalkey.Server(t, "../../../bin/kibikv-server")
	addr := startScanValkeyServer(t)
	src := newScanTestClient(t, addr)
	src.Do("CONFIG", "SET", "repl-diskless-sync", "yes", "repl-diskless-sync-delay", "0")
	src.Do("SET", "sentinel:diskless", "fixture")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sentinel := listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	dir := t.TempDir()
	_, primaryPort, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "sentinel.conf")
	data := fmt.Sprintf("bind 127.0.0.1\nport %d\ndir \"%s\"\nlogfile server.log\nsentinel monitor origin 127.0.0.1 %s 1\n", port, dir, primaryPort)
	if err := os.WriteFile(conf, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, conf, "--sentinel")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
		defer timer.Stop()
		if err := cmd.Wait(); err != nil {
			t.Errorf("Sentinel 退出异常: %v", err)
		}
	})
	waitScanServerReady(t, sentinel, dir)
	got := client.FetchAddressFromSentinel(&client.SentinelOptions{Address: sentinel, MasterName: "origin"})
	if got != addr {
		t.Fatalf("sentinel primary = %s, want %s", got, addr)
	}
	t.Chdir(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := NewSyncStandaloneReader(ctx, &SyncReaderOptions{Address: got, SyncRdb: true, TryDiskless: true}).(*syncStandaloneReader)
	entries := collectEntries(t, r.StartRead(ctx)[0], 20*time.Second)
	if !r.isDisklessSync() || len(entries) != 1 || len(entries[0].Argv) < 2 || entries[0].Argv[1] != "sentinel:diskless" {
		t.Fatalf("diskless=%v, entries=%v", r.isDisklessSync(), entries)
	}
}
