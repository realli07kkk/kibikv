package writer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/realli07kkk/kibikv/pkg/shake/client/proto"
	"github.com/realli07kkk/kibikv/pkg/shake/config"
	"github.com/realli07kkk/kibikv/pkg/shake/entry"
	"github.com/realli07kkk/kibikv/pkg/shake/log"
)

func sampleTransaction() *entry.Entry {
	e := &entry.Entry{DbId: 1, CmdName: "MULTI"}
	for i := range 5 {
		e.Transaction = append(e.Transaction, k5Cmd(1, "SET", "{order}:step", strconv.Itoa(i)))
	}
	return e
}

func transactionTarget(t *testing.T, reject string) *k5Target {
	f := newK5Target(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply = func(argv []string) []byte {
		switch argv[0] {
		case "MULTI":
			if reject == "MULTI" {
				return []byte("-ERR begin denied\r\n")
			}
		case "SET":
			if argv[2] == "2" {
				switch reject {
				case "queue":
					return []byte("-ERR item denied\r\n")
				case "status":
					return []byte("+OK\r\n")
				}
			}
			return []byte("+QUEUED\r\n")
		case "EXEC":
			if reject == "EXEC" {
				return []byte("*5\r\n+OK\r\n+OK\r\n-ERR apply denied\r\n+OK\r\n+OK\r\n")
			}
			return []byte("*5\r\n" + strings.Repeat("+OK\r\n", 5))
		}
		return nil
	}
	return f
}

func TestWriterTransactionBounds(t *testing.T) {
	initLogForTest(t, "warn")
	size := int64(proto.StringSliceSize(sampleTransaction().Transaction[0].Argv))
	for _, tc := range []struct {
		limit          uint64
		bytes, batches int64
	}{
		{16, 5 * size, 1}, {2, 5 * size, 3}, {16, 2 * size, 3}, {16, size - 1, 5}, {1, size, 5}, {0, size, 5},
	} {
		f := transactionTarget(t, "")
		w := newK5Writer(t, f.addr(), 2, func(o *config.ShakeOptions) {
			o.Advanced.PipelineCountLimit = tc.limit
			o.Advanced.TargetRedisClientMaxQuerybufLen = tc.bytes
		})
		e := sampleTransaction()
		acks := 0
		e.Applied = func() { acks++ }
		w.Write(e)
		w.close()
		// SELECT、MULTI 和 EXEC 各自确认，只有它们之间的命令允许成批发送。
		if acks != 1 || !w.StatusConsistent() || w.flushCount() != tc.batches+3 {
			t.Fatal(tc, acks, w.flushCount(), w.Status())
		}
		events, _ := f.snapshot()
		seen := 0
		for _, event := range events {
			if event.argv[0] == "SET" {
				if event.argv[2] != strconv.Itoa(seen) || event.db != 1 {
					t.Fatal(event)
				}
				seen++
			}
		}
		if seen != len(e.Transaction) {
			t.Fatal(seen)
		}
	}
}

func TestWriterTransactionFailure(t *testing.T) {
	// 写端遇到协议或执行错误会退出进程。由父进程观察是否真的发出了 EXEC。
	if addr := os.Getenv("KIBIKV_TEST_TX_TARGET"); strings.HasPrefix(addr, "127.0.0.1:") {
		log.Init("warn", "shake.log", os.Getenv("KIBIKV_TEST_TX_LOG"), false, 0, 0, 0, false)
		w := newK5Writer(t, addr, 1, nil)
		e := sampleTransaction()
		e.Applied = func() { os.Exit(3) }
		w.Write(e)
		w.close()
		return
	}
	for _, tc := range []struct {
		reject, message string
		exec            bool
	}{
		{"MULTI", "begin denied", false}, {"queue", "item denied", false},
		{"status", "transaction command SET rejected", false}, {"EXEC", "EXEC failed at command 2", true},
	} {
		t.Run(tc.reject, func(t *testing.T) {
			f := transactionTarget(t, tc.reject)
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWriterTransactionFailure$", "-test.timeout=10s")
			cmd.Env = append(os.Environ(), "KIBIKV_TEST_TX_TARGET="+f.addr(), "KIBIKV_TEST_TX_LOG="+dir)
			out, err := cmd.CombinedOutput()
			var status *exec.ExitError
			if !errors.As(err, &status) || status.ExitCode() != 1 {
				t.Fatalf("事务失败未终止进程 %v %s", err, out)
			}
			logs, err := os.ReadFile(filepath.Join(dir, "shake.log"))
			if err != nil || !strings.Contains(string(logs), tc.message) {
				t.Fatalf("事务错误未上报 %v %s %s", err, logs, out)
			}
			events, _ := f.snapshot()
			executed := 0
			for _, v := range events {
				if v.argv[0] == "SET" && tc.reject == "MULTI" {
					t.Fatal("MULTI 被拒后仍有写入")
				}
				if v.argv[0] == "EXEC" {
					executed++
				}
			}
			if executed > 1 || (executed == 1) != tc.exec {
				t.Fatal("EXEC 次数异常", executed)
			}
		})
	}
}

func TestTransactionConsumesRateSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		limiter := newShardRateLimiter(10000)
		first, second := laneRate{limiter: limiter}, laneRate{limiter: limiter}
		first.waitBatch(3)
		if time.Since(start) != 200*time.Microsecond {
			t.Fatal("事务未等待最后一条的发送额度")
		}
		first.wait()
		if time.Since(start) != 300*time.Microsecond {
			t.Fatal("共用额度错误")
		}
		second.waitBatch(2)
		if time.Since(start) != 1100*time.Microsecond {
			t.Fatal("分片限速未共享")
		}
		first.waitBatch(7)
		if time.Since(start) != 2*time.Millisecond {
			t.Fatal("跨两个预约窗口时重复消费额度")
		}
	})
}
