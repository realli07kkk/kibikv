package proxy

import (
	"bytes"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

// 客户端输入只构造一次。逐个后端比较实际命令和最终数据，不要求不同主库间全局有序。
type engineTrace struct {
	replies  string
	commands [][][]string
	stores   []map[string]string
}

type engineClient struct {
	t    *testing.T
	d    *Router
	conn net.Conn
	dec  *redis.Decoder
	buf  *bytes.Buffer
}

func contractClient(t *testing.T, d *Router) *engineClient {
	t.Helper()
	c := &engineClient{t: t, d: d}
	if d.config.ProxyEngine == EngineLegacy {
		w := newWireSession(t, d, nil)
		c.conn, c.dec, c.buf = w.conn, w.dec, &w.capture
	} else {
		_, addr := startReactorEngine(t, d, reactorOptions{})
		w := dialReactorTest(t, addr)
		c.conn, c.dec, c.buf = w.c, w.dec, &w.buf
	}
	mustNoError(t, c.conn.SetDeadline(time.Now().Add(5*time.Second)))
	return c
}

func (c *engineClient) send(commands ...[]string) {
	c.t.Helper()
	var raw []byte
	for _, args := range commands {
		raw = append(raw, rawRespCommand(args...)...)
	}
	n, err := c.conn.Write(raw)
	if err != nil || n != len(raw) {
		c.t.Fatalf("写入 %d/%d: %v", n, len(raw), err)
	}
}

func (c *engineClient) read(n int) string {
	c.t.Helper()
	c.buf.Reset()
	for i := range n {
		if _, err := c.dec.Decode(); err != nil {
			c.t.Fatalf("第 %d 条回包失败: %v", i+1, err)
		}
	}
	return c.buf.String()
}

func (c *engineClient) finish() {
	c.t.Helper()
	c.conn.Close()
	waitUntil(c.t, func() bool {
		return c.d.sessions.registry.count() == 0 && c.d.pipeline.live.Load() == 0 && c.d.dedicated.active.Load() == 0
	})
	if c.d.pipeline.peak.Load() == 0 {
		c.t.Fatal("未启用 Pipeline 字节计费")
	}
	for i := range c.d.slots {
		if n := c.d.slots[i].inflightTotal(); n != 0 {
			c.t.Fatalf("slot %d 泄漏 %d 个在途引用", i, n)
		}
	}
}

func compareEngines(t *testing.T, run func(*testing.T, string) engineTrace) {
	t.Helper()
	var results [2]engineTrace
	var ran [2]bool
	for i, engine := range []string{EngineLegacy, EngineReactor} {
		t.Run(engine, func(t *testing.T) {
			results[i] = run(t, engine)
			ran[i] = true
		})
	}
	// 支持用 -run 单独定位一条路径，只有运行了两边才进行交叉比较。
	if ran[0] && ran[1] && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("引擎行为不同\nlegacy: %+v\nreactor: %+v", results[0], results[1])
	}
}

func TestEngineContractPipeline(t *testing.T) {
	keys := aggKeys(2, 2)
	a, b, c := keys[0][0], keys[1][0], keys[0][1]
	input := [][]string{{"SET", a, "1"}, {"GET", a}, {"MSET", a, "2", b, "3", c, "4"},
		{"MGET", c, b, a, b}, {"EXISTS", a, a, b}, {"DEL", a, b, a}, {"GET", b}, {"GET", c}}
	const want = "+OK\r\n$1\r\n1\r\n+OK\r\n*4\r\n$1\r\n4\r\n$1\r\n3\r\n$1\r\n2\r\n$1\r\n3\r\n:3\r\n:2\r\n$-1\r\n$1\r\n4\r\n"
	for _, aggregate := range []bool{false, true} {
		// 独立列出两个后端的输入，防止两套引擎共用的分组或拆分逻辑同时出错。
		expected := [][][]string{
			{{"SET", a, "1"}, {"GET", a}, {"MSET", a, "2"}, {"MSET", c, "4"}, {"MGET", c}, {"MGET", a},
				{"EXISTS", a}, {"EXISTS", a}, {"DEL", a}, {"DEL", a}, {"GET", c}},
			{{"MSET", b, "3"}, {"MGET", b}, {"MGET", b}, {"EXISTS", b}, {"DEL", b}, {"GET", b}},
		}
		if aggregate {
			expected = [][][]string{
				{{"SET", a, "1"}, {"GET", a}, {"MSET", a, "2", c, "4"}, {"MGET", c, a}, {"EXISTS", a, a}, {"DEL", a, a}, {"GET", c}},
				{{"MSET", b, "3"}, {"MGET", b, b}, {"EXISTS", b}, {"DEL", b}, {"GET", b}},
			}
		}
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("aggregate=%t/raw=%t", aggregate, raw), func(t *testing.T) {
				compareEngines(t, func(t *testing.T, engine string) engineTrace {
					cfg := newProxyConfig()
					cfg.ProxyEngine, cfg.ProxyMultiKeyAggregate, cfg.ProxyRawPassthrough = engine, aggregate, raw
					cfg.BackendNumberDatabases = 1
					stores := []*kvBackend{newKVBackend(), newKVBackend()}
					left, right := stores[0].serve(t), stores[1].serve(t)
					d := newAggRouter(t, cfg, []string{left.Addr(), right.Addr()})
					client := contractClient(t, d)
					enableRawPassthroughStats()
					defer disableRawPassthroughStats()
					client.send(input...)
					trace := engineTrace{replies: client.read(len(input))}
					client.finish()
					if trace.replies != want {
						t.Fatalf("回复错误 %q", trace.replies)
					}
					var decisions int64
					if raw {
						decisions = 4 // 一条 SET 和三条 GET，四条多键命令均需拆解。
					}
					if n := rawPassthroughDecisions(); n != decisions {
						t.Fatalf("原始帧直通次数 %d，预期 %d", n, decisions)
					}
					for i, be := range []*redistest.Server{left, right} {
						got := be.Commands()
						if !reflect.DeepEqual(got, expected[i]) {
							t.Fatalf("节点 %d 命令 %v，预期 %v", i, got, expected[i])
						}
						trace.commands = append(trace.commands, got)
						trace.stores = append(trace.stores, stores[i].dump())
					}
					if !reflect.DeepEqual(trace.stores, []map[string]string{{c: "s:4"}, {}}) {
						t.Fatal(trace.stores)
					}
					return trace
				})
			})
		}
	}
}

func TestEngineContractDedicatedWait(t *testing.T) {
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		waiting, release := make(chan struct{}, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		be := redistest.NewServer(t, func(args []string) *redistest.Resp {
			if args[0] == "WAIT" {
				waiting <- struct{}{}
				<-release
				return redistest.Int("1")
			}
			return redistest.OK()
		})
		d := newTestRouterWith(t, be.Addr(), func(c *Config) {
			c.ProxyEngine, c.WaitEnabled = engine, true
		})
		client := contractClient(t, d)
		if d.dedicated.active.Load() != 0 {
			t.Fatal("写入前不应占有独享连接")
		}
		input := [][]string{{"SET", "item", "v"}, {"WAIT", "1", "1000"}}
		client.send(input...)
		// Legacy 的 net.Pipe 没有发送缓冲。先读走 SET 的回复，让 WAIT 越过前序屏障。
		replies := client.read(1)
		select {
		case <-waiting:
		case <-time.After(2 * time.Second):
			t.Fatal("WAIT 未到达后端")
		}
		if n := d.dedicated.active.Load(); n != 1 {
			t.Fatalf("WAIT 在途时独享连接数 %d", n)
		}
		unblock()
		replies += client.read(1)
		if replies != "+OK\r\n:1\r\n" || d.dedicated.active.Load() != 1 {
			t.Fatalf("等待完成后应保留会话写连接，回复 %q", replies)
		}
		client.finish() // 断开会话后必须归还独享额度。
		if cmds := be.Commands(); !reflect.DeepEqual(cmds, input) {
			t.Fatalf("写入和复制确认顺序错误 %v", cmds)
		}
		return engineTrace{replies: replies, commands: [][][]string{be.Commands()}}
	})
}

// 先拒绝错误认证，再以带 DB 绑定的 ACL 身份切换协议。HELLO 的连接 ID 每次不同，
// 其余字段、实际后端握手和业务请求必须一致。
func TestEngineContractACLProtocolChange(t *testing.T) {
	input := [][]string{
		{"HELLO", "3", "AUTH", "orders", "wrong"},
		{"HELLO", "3", "AUTH", "orders", "test-secret"},
		{"SELECT", "7"}, {"HGETALL", "item"}, {"HELLO", "2"}, {"GET", "item"},
	}
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		be := newReactorGateServer(t)
		be.set(func(args []string) *redis.Resp {
			switch args[0] {
			case "HELLO":
				return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
			case "HGETALL":
				return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("price"), bulkReply("9")}}
			case "GET":
				return bulkReply("value")
			}
			return RespOK
		}, nil)
		d := newTestRouterWith(t, be.Addr(), func(c *Config) {
			c.ProxyEngine, c.CodisACLEnabled, c.RESP3Enabled = engine, true, true
			c.BackendNumberDatabases, c.BackendPrimaryParallel = 3, 1
		})
		acl := aclTestACL(1, true, "orders", "test-secret")
		db := 2
		acl.Users[0].DB = &db
		mustNoError(t, d.SetACL(acl))
		client := contractClient(t, d)
		var replies bytes.Buffer
		var id string
		for i, args := range input {
			client.send(args)
			limit := 4096
			v, err := client.dec.DecodeRESP3(&limit)
			mustNoError(t, err)
			switch i {
			case 0:
				streamRespErrorContains(t, v, "WRONGPASS")
			case 1, 4:
				if len(v.Array) != 14 || string(v.Array[5].Value) != args[1] || string(v.Array[6].Value) != "id" ||
					i == 1 && v.Type != redis.TypeMap || i == 4 && !v.IsArray() {
					t.Fatalf("HELLO 协商失败 %+v", v)
				}
				if i == 1 {
					id = string(v.Array[7].Value)
				}
				if id == "" || string(v.Array[7].Value) != id {
					t.Fatal("切换协议改变了连接身份")
				}
				v.Array[7] = intReply(0)
			case 2:
				if !v.IsString() || string(v.Value) != "OK" {
					t.Fatal("绑定 DB 的 SELECT 应保持成功")
				}
			case 3:
				if v.Type != redis.TypeMap || len(v.Array) != 2 || string(v.Array[0].Value) != "price" || string(v.Array[1].Value) != "9" {
					t.Fatal("RESP3 映射错误")
				}
			case 5:
				if !v.IsBulkBytes() || string(v.Value) != "value" {
					t.Fatal("切回 RESP2 失败")
				}
			}
			raw, err := redis.EncodeToBytes(v)
			mustNoError(t, err)
			replies.Write(raw)
		}
		client.finish()
		cmds := be.commands()
		if !commandExists(cmds, []string{"SELECT", "2"}) || commandExists(cmds, []string{"SELECT", "7"}) ||
			!commandExists(cmds, []string{"HELLO", "3"}) || commandExists(cmds, []string{"HELLO", "2"}) {
			t.Fatal("后端协议或绑定 DB 错误")
		}
		for _, cmd := range cmds {
			if slices.Contains(cmd, "wrong") || cmd[0] != "AUTH" && slices.Contains(cmd, "test-secret") {
				t.Fatal("向后端业务命令传递了认证参数")
			}
		}
		return engineTrace{replies: replies.String(), commands: [][][]string{cmds}}
	})
}

// 在同一连接经历围栏、源端执行、已搬走但 slot 仍在迁移、最终稳定四个状态。
func TestEngineContractMigratingKeys(t *testing.T) {
	keys := aggKeys(2, 1)
	moving, stable := keys[0][0], keys[1][0]
	write := []string{"SET", moving, "old"}
	read := []string{"MGET", moving, stable}
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		from, to := newKVBackend(), newKVBackend()
		var attempts atomic.Int32
		var moved atomic.Bool
		source := redistest.NewServer(t, func(a []string) *redistest.Resp {
			if len(a) < 4 || a[0] != "SLOTSMGRT-EXEC-WRAPPER" || a[1] != moving {
				return redistest.Error("ERR unexpected source command")
			}
			if moved.Load() {
				return redistest.Array(redistest.Int("0"), redistest.OK())
			}
			if a[2] == "SET" && attempts.Add(1) == 1 {
				return redistest.Array(redistest.Int("1"), redistest.Error("ERR the specified key is being migrated"))
			}
			return redistest.Array(redistest.Int("2"), from.handle(a[2:]))
		})
		target := to.serve(t)
		d := newTestRouterWith(t, target.Addr(), func(c *Config) {
			c.ProxyEngine, c.ProxyMultiKeyAggregate, c.ProxyRawPassthrough = engine, true, true
		})
		slot := &models.Slot{Id: aggSlot(moving), BackendAddr: target.Addr(),
			MigrateFrom: source.Addr(), ForwardMethod: models.ForwardSemiAsync}
		mustNoError(t, d.FillSlot(slot))
		client := contractClient(t, d)
		client.send(write, []string{"SET", stable, "s"}, read)
		got := client.read(3)
		const landed = "*2\r\n$3\r\nold\r\n$1\r\ns\r\n"
		if got != "+OK\r\n+OK\r\n"+landed || attempts.Load() != 2 || from.dump()[moving] != "s:old" {
			t.Fatalf("围栏或源端执行错误 %q %v", got, source.Commands())
		}
		// 模拟内核确认整批搬迁，Dashboard 仍未清除源地址。
		from.handle([]string{"DEL", moving})
		to.handle(write)
		moved.Store(true)
		client.send(read)
		got += client.read(1)
		slot.MigrateFrom = ""
		mustNoError(t, d.FillSlot(slot))
		client.send(read)
		got += client.read(1)
		client.finish()
		expected := [][]string{{"SET", stable, "s"}, {"MGET", stable}, {"MGET", moving}, {"MGET", stable}, read}
		if got != "+OK\r\n+OK\r\n"+strings.Repeat(landed, 3) || len(source.Commands()) != 4 ||
			!reflect.DeepEqual(target.Commands(), expected) || len(from.dump()) != 0 {
			t.Fatalf("slot 迁移转发错误 %q 源 %v 目标 %v", got, source.Commands(), target.Commands())
		}
		return engineTrace{got, [][][]string{source.Commands(), target.Commands()}, []map[string]string{from.dump(), to.dump()}}
	})
}

// 第一条来自慢节点，第二条先完成且报业务错误。最后的读取仍须配对成功。
func TestEngineContractOutOfOrder(t *testing.T) {
	keys := aggKeys(2, 1)
	a, b := keys[0][0], keys[1][0]
	input := [][]string{{"GET", a}, {"SET", b, "x"}, {"GET", b}}
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		release, fast := make(chan struct{}), make(chan struct{}, 1)
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		left := redistest.NewServer(t, func([]string) *redistest.Resp {
			<-release
			return redistest.Bulk("a")
		})
		right := redistest.NewServer(t, func(args []string) *redistest.Resp {
			if args[0] == "SET" {
				return redistest.Error("ERR injected")
			}
			fast <- struct{}{}
			return redistest.Bulk("b")
		})
		cfg := newProxyConfig()
		cfg.ProxyEngine, cfg.ProxyRawPassthrough = engine, true
		cfg.BackendNumberDatabases = 1
		d := newAggRouter(t, cfg, []string{left.Addr(), right.Addr()})
		client := contractClient(t, d)
		client.send(input...)
		select {
		case <-fast:
		case <-time.After(3 * time.Second):
			t.Fatal("另一主库的请求未完成")
		}
		unblock()
		got := client.read(len(input))
		client.finish()
		if got != "$1\r\na\r\n-ERR injected\r\n$1\r\nb\r\n" {
			t.Fatalf("乱序或回包错位 %q", got)
		}
		return engineTrace{replies: got, commands: [][][]string{left.Commands(), right.Commands()}}
	})
}

func TestEngineContractLostWriteReply(t *testing.T) {
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		db := newKVBackend()
		be := newReactorGateServer(t)
		be.set(func(args []string) *redis.Resp {
			reply := db.handle(args)
			if args[0] == "SET" {
				return nil
			}
			return reply
		}, nil)
		d := newTestRouterWith(t, be.Addr(), func(c *Config) {
			c.ProxyEngine = engine
			c.BackendRecvTimeout.Set(200 * time.Millisecond)
		})
		client := contractClient(t, d)
		client.send([]string{"SET", "k", "once"})
		// 传输错误包含本机动态端口，比较错误类别，业务回复逐字节核对。
		failure := client.read(1)
		if !strings.HasPrefix(failure, "-ERR ") || !strings.Contains(failure, "timeout") {
			t.Fatalf("丢失确认未报告超时 %q", failure)
		}
		client.send([]string{"GET", "k"})
		got := client.read(1)
		client.finish()
		want := [][]string{{"SET", "k", "once"}, {"GET", "k"}}
		if got != "$4\r\nonce\r\n" || !reflect.DeepEqual(be.commands(), want) {
			t.Fatalf("重放写或重连失败 %q %v", got, be.commands())
		}
		return engineTrace{replies: got, commands: [][][]string{be.commands()}, stores: []map[string]string{db.dump()}}
	})
}

// 断开时 SET 已经离开客户端，后端尚未返回。两条路径都应等回复才归还额度，
// 且迟到的成功写必须作废缓存。随后从独立连接读取同一个键。
func TestEngineContractAbandonedWrite(t *testing.T) {
	compareEngines(t, func(t *testing.T, engine string) engineTrace {
		started, release := make(chan struct{}, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		db := newKVBackend()
		db.handle([]string{"SET", "hot", "old"})
		be := redistest.NewServer(t, func(args []string) *redistest.Resp {
			if args[0] == "SET" {
				started <- struct{}{}
				<-release
			}
			return db.handle(args)
		})
		d := newTestRouterWith(t, be.Addr(), func(c *Config) {
			c.ProxyEngine = engine
			c.HotKeyCacheEnabled, c.HotKeyCacheKeys = true, []string{"hot"}
		})
		client := contractClient(t, d)
		client.send([]string{"GET", "hot"})
		if got := client.read(1); got != "$3\r\nold\r\n" || d.hotKeyCache.Stats().Entries != 1 {
			t.Fatalf("缓存预热失败 %q", got)
		}
		client.send([]string{"SET", "hot", "new"})
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("写入未到达后端")
		}
		client.conn.Close()
		if d.pipeline.live.Load() == 0 || d.slots[aggSlot("hot")].inflightTotal() == 0 {
			t.Fatal("未确认写的资源提前释放")
		}
		unblock()
		client.finish()
		if d.hotKeyCache.Stats().Entries != 0 {
			t.Fatal("迟到写回未作废缓存")
		}
		next := contractClient(t, d)
		next.send([]string{"GET", "hot"})
		got := next.read(1)
		next.finish()
		if got != "$3\r\nnew\r\n" || be.CountCommand("SET") != 1 || be.CountCommand("GET") != 2 {
			t.Fatalf("重新读取错误 %q %v", got, be.Commands())
		}
		return engineTrace{replies: got, commands: [][][]string{be.Commands()}, stores: []map[string]string{db.dump()}}
	})
}
