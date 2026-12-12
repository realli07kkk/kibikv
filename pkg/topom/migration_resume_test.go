package topom

import (
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
)

// 仅转发到测试创建的本机实例。在已确认的位置断流，并模拟下一次握手失败。
func migrationBrokenLink(t *testing.T, src *migrationRedis) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connections sync.Map
	var drop atomic.Bool
	closeAll := func() { connections.Range(func(key, _ any) bool { key.(net.Conn).Close(); return true }) }
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			if drop.Swap(false) {
				c.Close()
				continue
			}
			connections.Store(c, true)
			go func() {
				defer connections.Delete(c)
				defer c.Close()
				b, err := net.DialTimeout("tcp", src.addr, time.Second)
				if err != nil {
					return
				}
				defer b.Close()
				go func() { _, _ = io.Copy(b, c); b.Close() }()
				_, _ = io.Copy(c, b)
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); <-stopped; closeAll() })
	return listener.Addr().String(), func() { drop.Store(true); closeAll() }
}

func TestMigrationResumeValkey(t *testing.T) {
	server := migrationServerBinary(t)
	bin := filepath.Join(t.TempDir(), "kibikv-shake")
	if out, e := exec.Command("go", "build", "-mod=readonly", "-o", bin, "../../cmd/shake").CombinedOutput(); e != nil {
		t.Fatal(string(out), e)
	}
	src, dst := startMigrationRedis(t, server), startMigrationRedis(t, server)
	addr, disconnect := migrationBrokenLink(t, src)
	cfg := NewDefaultConfig()
	cfg.DataMigrationEnabled = true
	cfg.DataMigrationWorkspace = t.TempDir()
	cfg.DataMigrationShakeBin = bin
	m := newDataMigrationManager(cfg, nil)
	defer m.Close()
	m.pollInterval = 40 * time.Millisecond
	src.do("SET", "count", "0")
	j, e := m.Create(&DataMigrationCreateRequest{Name: "resume", Mode: migration.ModeSync, SourceReconnectAttempts: 2,
		Source: standaloneEndpoint(addr), Target: standaloneEndpoint(dst.addr)})
	if e != nil {
		t.Fatal(e)
	}
	wait := func(count string, attempts int) {
		t.Helper()
		waitMigrationCheck(t, func() bool {
			v, e := m.Get(j.ID)
			if e != nil {
				t.Fatal(e)
			}
			if v.State == "failed" {
				t.Fatal(v.Error, v.ConsoleTail)
			}
			if !v.Stats.Consistent || v.Stats.ReconnectAttempts != attempts || dst.get("count") != count {
				return false
			}
			if attempts > 0 && v.Stats.Reconnects != 1 {
				t.Fatal(v.Stats)
			}
			return true
		})
	}
	wait("0", 0)
	src.do("INCR", "count")
	wait("1", 0)
	disconnect()
	src.do("INCR", "count")
	src.do("INCR", "count")
	wait("3", 2)
	src.do("INCR", "count")
	wait("4", 2)
	if e = m.Stop(j.ID); e != nil {
		t.Fatal(e)
	}
	v := waitForDataMigrationState(t, m, j.ID, true)
	report, e := m.report(j.ID)
	if e != nil || !report.Checks["offsets"] || report.Checks["verification"] || report.Checkpoints[0].Cutover == "" || report.Recovery != "finished" {
		t.Fatal(report, e)
	}
	info := fmt.Sprintf("%s", src.do("INFO", "stats"))
	if v.State != "stopped" || !v.Stats.Consistent || v.Stats.Reconnects != 1 || dst.get("count") != "4" ||
		!strings.Contains(info, "sync_full:1\r\n") || !strings.Contains(info, "sync_partial_ok:1\r\n") {
		t.Fatal(v.Stats, v.Error, v.ConsoleTail, info)
	}
}

func TestMigrationReportRequiresFinalEvidence(t *testing.T) {
	now := time.Now()
	code, zero := 0, int64(0)
	j := &DataMigrationJob{ID: "report", Mode: "sync", State: "stopped", FinishedAt: &now, ExitCode: &code,
		Dir: t.TempDir(), Reader: []byte(`{"repl_id":"id","cutover_offset":9007199254740993,"aof_sent_offset":9007199254740993,"aof_received_offset":9007199254740993,"aof_applied_offset":9007199254740993,"rdb_applied":true}`),
		Stats: DataMigrationStats{Consistent: true, Shards: 1, ConsistentShards: 1, AofLagBytes: &zero}}
	task := &dataMigrationTask{job: j, check: &migration.CheckResult{State: "equal", Phase: "finish", Started: now.Unix(), Updated: now.Unix(), Equal: 1, Source: migration.CheckSide{Keys: 1}, Target: migration.CheckSide{Keys: 1}}}
	m := &DataMigrationManager{tasks: map[string]*dataMigrationTask{j.ID: task}}
	x, e := m.report(j.ID)
	if e != nil || x.Checks["topology"] || x.Checks["verification"] || !x.Checks["offsets"] || x.Checkpoints[0].Applied != "9007199254740993" {
		t.Fatal(x, e)
	}
	task.check.AfterFinish = true
	j.Stats.Stale = true
	x, e = m.report(j.ID)
	if e != nil || x.Checks["drained"] || x.Checks["offsets"] || x.Recovery != "review" {
		t.Fatal(x, e)
	}
	v := dataMigrationStats(&shakeStatusReply{Consistent: true, Reader: []byte(`[{"status":"syncing aof","repl_id":"a","rdb_applied":true,"recovering":true,"reconnect_attempts":2,"reconnects":1},{"status":"syncing aof","repl_id":"b","rdb_applied":true}]`)}, false)
	if v.Consistent || v.ConsistentShards != 1 || v.Recovering != 1 || v.ReconnectAttempts != 2 || v.Reconnects != 1 {
		t.Fatal(v)
	}
}
