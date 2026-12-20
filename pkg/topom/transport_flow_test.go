package topom

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 只作链路诊断，不能把直连耗时从功能验证中扣除。相同的命令和期望回复
// 预先编码，避免把测试客户端构造参数和解码的时间算成代理的工作。
func TestSharedTransportValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.ProxyMultiKeyAggregate = false })
	via := dialCompatibility(t, p)
	direct, err := net.DialTimeout("tcp", nodes[0].addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	tag, _ := compatibilityKeys(t)
	via.do("SET", tag, "ready")
	via.do("GET", tag)
	// 在两个已建立的套接字各完成一次普通读写。
	transportExchange(t, direct, transportCmd("GET", tag), []byte("$5\r\nready\r\n"))
	k := tag + ":status"
	set, get, del := transportCmd("SET", k, "paid"), transportCmd("GET", k), transportCmd("DEL", k)
	single := func(c net.Conn) int64 {
		return transportExchange(t, c, set, []byte("+OK\r\n")) + transportExchange(t, c, get, []byte("$4\r\npaid\r\n")) + transportExchange(t, c, del, []byte(":1\r\n"))
	}
	plain, shared := single(direct), single(via)

	// 与出库相同的 48 件商品、三次独立收发。直连时也逐键执行，
	// 每阶段一次写出 48 帧并读完 48 个独立回复，不把命令合成原子操作。
	write, read, remove := []string{"MSET"}, []string{"MGET"}, []string{"DEL"}
	var puts, gets, deletes, separate, together []byte
	together = append(together, "*48\r\n"...)
	for i := 1; i <= 48; i++ {
		key, value := fmt.Sprintf("%s:item:%02d", tag, i), fmt.Sprintf("sku-%02d", i)
		write, read, remove = append(write, key, value), append(read, key), append(remove, key)
		puts = append(puts, transportCmd("MSET", key, value)...)
		gets = append(gets, transportCmd("MGET", key)...)
		deletes = append(deletes, transportCmd("DEL", key)...)
		separate = fmt.Appendf(separate, "*1\r\n$6\r\n%s\r\n", value)
		together = fmt.Appendf(together, "$6\r\n%s\r\n", value)
	}
	pack := transportExchange(t, via, transportCmd(write...), []byte("+OK\r\n")) + transportExchange(t, via, transportCmd(read...), together) +
		transportExchange(t, via, transportCmd(remove...), []byte(":48\r\n"))
	bare := transportExchange(t, direct, puts, bytes.Repeat([]byte("+OK\r\n"), 48)) + transportExchange(t, direct, gets, separate) +
		transportExchange(t, direct, deletes, bytes.Repeat([]byte(":1\r\n"), 48))
	if nodes[0].do("DBSIZE") != int64(1) || nodes[1].do("DBSIZE") != int64(0) {
		t.Fatal("诊断数据残留")
	}
	t.Logf("transport keys=48 direct_single_ns=%d shared_single_ns=%d direct_shipment_ns=%d shared_shipment_ns=%d", plain, shared, bare, pack)
}

func transportCmd(a ...string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "*%d\r\n", len(a))
	for _, part := range a {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(part), part)
	}
	return b.Bytes()
}
func transportExchange(t *testing.T, c net.Conn, wire, want []byte) int64 {
	t.Helper()
	got := make([]byte, len(want))
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if n, err := c.Write(wire); err != nil || n != len(wire) {
		t.Fatal(n, err)
	}
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start).Nanoseconds()
	if !bytes.Equal(got, want) {
		t.Fatalf("回复 %q，预期 %q", got, want)
	}
	return elapsed
}

// 两份独立编译的代理在各自进程持有相同的两台后端。父进程只使用相同的
// 预编码字节，逐个连接完成各个任务。子进程以管道就绪和退出，不开放控制接口。
func TestMacSharedPair(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("KIBIKV_MAC_FUNCTIONAL_PAIR") != "1" {
		t.Skip("仅由 Mac 功能对照脚本启动")
	}
	if endpoints := os.Getenv("KIBIKV_MAC_PAIR_PEERS"); endpoints != "" {
		servePairedProxy(t, strings.Split(endpoints, ","))
		return
	}
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "current-topom.test" {
		t.Fatal("对照程序名称不符合预期", err)
	}
	bin := migrationServerBinary(t)
	nodes := []*migrationRedis{startMigrationRedis(t, bin, "--codis-enabled", "yes"), startMigrationRedis(t, bin, "--codis-enabled", "yes")}
	peers := nodes[0].addr + "," + nodes[1].addr
	base := openPairedProxy(t, filepath.Join(filepath.Dir(exe), "base-topom.test"), peers)
	current := openPairedProxy(t, exe, peers)
	for _, c := range []net.Conn{base, current} {
		transportExchange(t, c, transportCmd("GET", "ready"), []byte("$-1\r\n"))
	}
	compare := func(name string, first, second net.Conn, run func(net.Conn) int64) {
		t.Helper()
		a, b := run(first), run(second)
		if first == current {
			a, b = b, a
		}
		for _, n := range nodes {
			if n.do("DBSIZE") != int64(0) {
				t.Fatal("业务数据残留", name)
			}
		}
		t.Logf("pair mode=%s base_ns=%d current_ns=%d", name, a, b)
	}
	// 普通键不带花括号，覆盖两个主库。每组读到前序递增后的值，最后清空。
	var batch, replies []byte
	for _, k := range []string{"stock", "cost", "cart", "queue"} {
		batch = append(batch, transportCmd("SET", k, "7")...)
		batch = append(batch, transportCmd("INCR", k)...)
		batch = append(batch, transportCmd("GET", k)...)
		batch = append(batch, transportCmd("DEL", k)...)
		replies = append(replies, "+OK\r\n:8\r\n$1\r\n8\r\n:1\r\n"...)
	}
	compare("ordinary", base, current, func(c net.Conn) int64 { return transportExchange(t, c, batch, replies) })
	tag, _ := compatibilityKeys(t)
	shipment := func(prefix string) func(net.Conn) int64 {
		put, read, remove := []string{"MSET"}, []string{"MGET"}, []string{"DEL"}
		want := []byte("*48\r\n")
		for i := 1; i <= 48; i++ {
			k, v := fmt.Sprintf("%s:item:%02d", prefix, i), fmt.Sprintf("sku-%02d", i)
			put, read, remove = append(put, k, v), append(read, k), append(remove, k)
			want = fmt.Appendf(want, "$6\r\n%s\r\n", v)
		}
		w, r, x := transportCmd(put...), transportCmd(read...), transportCmd(remove...)
		return func(c net.Conn) int64 {
			return transportExchange(t, c, w, []byte("+OK\r\n")) + transportExchange(t, c, r, want) + transportExchange(t, c, x, []byte(":48\r\n"))
		}
	}
	compare("shipment", current, base, shipment(tag))
	compare("untagged", base, current, shipment("dispatch"))
	for id, node := range nodes {
		total := 0
		for _, prefix := range []string{tag, "dispatch"} {
			for i := 1; i <= 48; i++ {
				k := fmt.Sprintf("%s:item:%02d", prefix, i)
				if int(proxy.Hash([]byte(k))%2) == id {
					total += 2
				}
			}
		}
		stats := fmt.Sprint(node.do("INFO", "commandstats"))
		for cmd, count := range map[string]int{"mset": total, "mget": total, "del": total + 4, "incr": 4, "set": 4} {
			if !strings.Contains(stats, fmt.Sprintf("cmdstat_%s:calls=%d,", cmd, count)) {
				t.Fatalf("配对检查的主库 %d 命令 %s 次数不符，应为 %d", id, cmd, count)
			}
		}
	}
}

func servePairedProxy(t *testing.T, peers []string) {
	t.Helper()
	if len(peers) != 2 {
		t.Fatal("应有两个本机后端")
	}
	for _, p := range peers {
		a, err := netip.ParseAddrPort(p)
		if err != nil || a.Addr().String() != "127.0.0.1" || a.Port() == 0 {
			t.Fatal("仅允许本机后端")
		}
	}
	cfg := proxy.NewDefaultConfig()
	cfg.ProxyAddr, cfg.AdminAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.BackendNumberDatabases = 2
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	cfg.ProxyRawPassthrough, cfg.ProxyMultiKeyAggregate = true, false
	p, err := proxy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	slots := make([]*models.Slot, models.MaxSlotNum)
	for i := range slots {
		slots[i] = &models.Slot{Id: i, BackendAddr: peers[i%2], BackendAddrGroupId: 1 + i%2}
	}
	if err = p.FillSlots(slots); err != nil {
		t.Fatal(err)
	}
	if err = p.Start(); err != nil {
		t.Fatal(err)
	}
	ready := os.NewFile(3, "ready")
	if _, err := io.WriteString(ready, p.Model().ProxyAddr); err != nil {
		t.Fatal(err)
	}
	ready.Close()
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func openPairedProxy(t *testing.T, exe, peers string) net.Conn {
	t.Helper()
	ready, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	defer send.Close()
	proc := exec.Command(exe, "-test.run=^TestMacSharedPair$", "-test.timeout=30s")
	proc.Env = append(os.Environ(), "KIBIKV_MAC_PAIR_PEERS="+peers)
	proc.ExtraFiles = []*os.File{send}
	var log bytes.Buffer
	proc.Stdout, proc.Stderr = &log, &log
	control, err := proc.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		control.Close()
		if err := proc.Wait(); err != nil {
			t.Errorf("子代理退出 %v %s", err, log.String())
		}
	})
	send.Close()
	address, err := io.ReadAll(io.LimitReader(ready, 64))
	if err != nil || !bytes.HasPrefix(address, []byte("127.0.0.1:")) {
		t.Fatal("子代理未就绪", err)
	}
	c, err := net.DialTimeout("tcp", string(address), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
