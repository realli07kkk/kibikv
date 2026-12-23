// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
)

func newHotKeyCacheTestConfig(keys ...string) *Config {
	config := newProxyConfig()
	config.BackendNumberDatabases = 1
	config.HotKeyCacheEnabled = true
	config.HotKeyCacheKeys = keys
	return config
}

func newHotKeyCacheTestRouter(t *testing.T, config *Config, addr string, keys ...string) *Router {
	t.Helper()
	router := NewRouter(config)
	seen := make(map[int]bool)
	for _, key := range keys {
		slot := int(Hash([]byte(key)) % MaxSlotNum)
		if seen[slot] {
			continue
		}
		seen[slot] = true
		if err := router.FillSlot(&models.Slot{
			Id:            slot,
			BackendAddr:   addr,
			ForwardMethod: models.ForwardSync,
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, func() bool {
		return router.pool.primary.Get(addr).BackendConn(0, 0, false) != nil
	})
	return router
}

func hotKeyCacheCall(t *testing.T, session *Session, router *Router, args ...string) *redis.Resp {
	t.Helper()
	multi := make([]*redis.Resp, len(args))
	for i := range args {
		multi[i] = redis.NewBulkBytes([]byte(args[i]))
	}
	r := &Request{
		Multi:    multi,
		Batch:    &sync.WaitGroup{},
		Database: session.getDatabase(),
	}
	if err := session.handleRequest(r, router); err != nil {
		t.Fatal(err)
	}
	resp, err := session.handleResponse(r)
	// A cache hit arms the raw reply path (RawResp) for loopWriter. This
	// helper bypasses the writer, so it must drop that reference itself.
	if rb := r.RawResp.Swap(nil); rb != nil {
		rb.Release()
	}
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestHotKeyCacheDisabledKeepsGetPathUnchanged(t *testing.T) {
	var gets int
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "GET" {
			gets++
			return redistest.Bulk("value")
		}
		t.Fatalf("unexpected command: %v", args)
		return nil
	})

	config := newProxyConfig()
	config.BackendNumberDatabases = 1
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	session := &Session{config: config}
	for i := 0; i < 2; i++ {
		resp := hotKeyCacheCall(t, session, router, "GET", "hot")
		if !resp.IsBulkBytes() || string(resp.Value) != "value" {
			t.Fatalf("GET resp = %v", resp)
		}
	}
	if gets != 2 {
		t.Fatalf("GET count = %d, want 2", gets)
	}
	if stats := router.hotKeyCache.Stats(); stats.Enabled || stats.Hits != 0 || stats.Stores != 0 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCacheGetHitMiss(t *testing.T) {
	var gets int
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "GET" {
			gets++
			return redistest.Bulk("value")
		}
		t.Fatalf("unexpected command: %v", args)
		return nil
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	session := &Session{config: config}
	for i := 0; i < 2; i++ {
		resp := hotKeyCacheCall(t, session, router, "GET", "hot")
		if !resp.IsBulkBytes() || string(resp.Value) != "value" {
			t.Fatalf("GET resp = %v", resp)
		}
	}
	if gets != 1 {
		t.Fatalf("GET count = %d, want 1", gets)
	}
	stats := router.hotKeyCache.Stats()
	if stats.Entries != 1 || stats.Misses != 1 || stats.Hits != 1 || stats.Stores != 1 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCacheColdKeyBypassesCache(t *testing.T) {
	var gets int
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "GET" {
			gets++
			return redistest.Bulk("cold-value")
		}
		t.Fatalf("unexpected command: %v", args)
		return nil
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "cold")
	defer router.Close()

	session := &Session{config: config}
	for i := 0; i < 2; i++ {
		resp := hotKeyCacheCall(t, session, router, "GET", "cold")
		if !resp.IsBulkBytes() || string(resp.Value) != "cold-value" {
			t.Fatalf("GET resp = %v", resp)
		}
	}
	if gets != 2 {
		t.Fatalf("GET count = %d, want 2", gets)
	}
	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 || stats.Misses != 0 || stats.Hits != 0 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCacheDoesNotStoreUncacheableResponses(t *testing.T) {
	counts := make(map[string]int)
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) != "GET" {
			t.Fatalf("unexpected command: %v", args)
		}
		counts[args[1]]++
		switch args[1] {
		case "nil":
			return redis.NewBulkBytes(nil)
		case "err":
			return redistest.Error("ERR backend")
		case "large":
			return redistest.Bulk("large")
		default:
			t.Fatalf("unexpected key: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("nil", "err", "large")
	config.HotKeyCacheMaxValueSize = bytesize.Int64(2)
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "nil", "err", "large")
	defer router.Close()

	session := &Session{config: config}
	for _, key := range []string{"nil", "err", "large"} {
		for i := 0; i < 2; i++ {
			_ = hotKeyCacheCall(t, session, router, "GET", key)
		}
		if counts[key] != 2 {
			t.Fatalf("GET %s count = %d, want 2", key, counts[key])
		}
	}
	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 || stats.Hits != 0 || stats.Stores != 0 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCacheMGetPartialHit(t *testing.T) {
	mgetKeys := make(map[string]int)
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			return redistest.Bulk("value-" + args[1])
		case "MGET":
			mgetKeys[args[1]]++
			return redistest.Array(redistest.Bulk("value-" + args[1]))
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("hot", "hot2")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot", "cold", "hot2")
	defer router.Close()

	session := &Session{config: config}
	resp := hotKeyCacheCall(t, session, router, "GET", "hot")
	if !resp.IsBulkBytes() || string(resp.Value) != "value-hot" {
		t.Fatalf("GET hot resp = %v", resp)
	}

	resp = hotKeyCacheCall(t, session, router, "MGET", "hot", "cold", "hot2")
	if !resp.IsArray() || len(resp.Array) != 3 {
		t.Fatalf("MGET resp = %v", resp)
	}
	for i, want := range []string{"value-hot", "value-cold", "value-hot2"} {
		if !resp.Array[i].IsBulkBytes() || string(resp.Array[i].Value) != want {
			t.Fatalf("MGET resp[%d] = %v, want %s", i, resp.Array[i], want)
		}
	}
	if mgetKeys["hot"] != 0 || mgetKeys["cold"] != 1 || mgetKeys["hot2"] != 1 {
		t.Fatalf("MGET backend keys = %v", mgetKeys)
	}
}

func TestHotKeyCacheSetInvalidatesLocalEntry(t *testing.T) {
	value := "v1"
	var gets int
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			gets++
			return redistest.Bulk(value)
		case "SET":
			value = args[2]
			return redistest.OK()
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	if gets != 1 {
		t.Fatalf("GET count before SET = %d, want 1", gets)
	}
	_ = hotKeyCacheCall(t, session, router, "SET", "hot", "v2")

	resp := hotKeyCacheCall(t, session, router, "GET", "hot")
	if !resp.IsBulkBytes() || string(resp.Value) != "v2" {
		t.Fatalf("GET after SET resp = %v", resp)
	}
	if gets != 2 {
		t.Fatalf("GET count after SET = %d, want 2", gets)
	}
	if stats := router.hotKeyCache.Stats(); stats.Invalidations == 0 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCachePipelineAfterWrite(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprintf("temporary=%v", temporary), func(t *testing.T) {
			kv := newKVBackend()
			kv.handle([]string{"SET", "hot", "old"})
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			server := newReactorGateServer(t)
			server.set(kv.handle, func(args []string) <-chan struct{} {
				if args[0] == "SET" {
					return gate
				}
				return nil
			})
			d := newTestRouterWith(t, server.Addr(), func(c *Config) {
				c.ProxyEngine = EngineLegacy
				c.BackendPrimaryParallel = 1
				c.ProxyRawPassthrough = true
				c.ProxyMultiKeyAggregate = true
				c.HotKeyCacheEnabled = !temporary
				c.HotKeyCacheKeys = []string{"hot"}
				c.HotKeyCacheTTL.Set(time.Minute)
			})
			if temporary {
				rule := newTemporaryCacheRule(t, d, "hot", 0, 1)
				if _, err := d.cacheRules(&rule); err != nil {
					t.Fatal(err)
				}
			}
			w := newWireSession(t, d, nil)
			get := rawRespCommand("GET", "hot")
			if got := string(w.roundTrip(get)); got != "$3\r\nold\r\n" || d.hotKeyCache.Stats().Entries != 1 {
				t.Fatal("缓存预热失败", got)
			}
			batch := append(rawRespCommand("SET", "hot", "new"), get...)
			batch = append(batch, rawRespCommand("MGET", "hot")...)
			batch = append(batch, rawRespCommand("EXISTS", "hot")...)
			w.send(batch)
			// 让 reader 已经处理 GET 和 MGET，再允许后端确认写入。
			waitUntil(t, func() bool { return w.session.Ops.Load() == 5 })
			release()
			if got := string(w.readN(4)); got != "+OK\r\n$3\r\nnew\r\n*1\r\n$3\r\nnew\r\n:1\r\n" {
				t.Errorf("同一连接的后续读取命中了写入前的值 %q", got)
			}
			hits := d.hotKeyCache.Stats().Hits
			for range 2 {
				if got := string(w.roundTrip(get)); got != "$3\r\nnew\r\n" {
					t.Fatalf("写入后的读取为 %q", got)
				}
			}
			if d.hotKeyCache.Stats().Hits <= hits {
				t.Fatal("前序写入完成后未恢复缓存命中")
			}
		})
	}
}

func TestHotKeyCacheRefillWhileWriteReplyFlushes(t *testing.T) {
	server := newKVBackend().serve(t)
	d := newTestRouterWith(t, server.Addr(), func(c *Config) {
		c.HotKeyCacheEnabled = true
		c.HotKeyCacheKeys = []string{"hot"}
		c.HotKeyCacheTTL.Set(time.Minute)
	})
	w := newWireSession(t, d, nil)
	w.send(rawRespCommand("SET", "hot", "new"))
	// net.Pipe 先只收一个字节，使 writer 停在已完成缓存失效的写回阶段。
	var reply [5]byte
	if _, err := io.ReadFull(w.conn, reply[:1]); err != nil {
		t.Fatal(err)
	}
	w.send(rawRespCommand("GET", "hot"))
	waitUntil(t, func() bool { return server.CountCommand("GET") == 1 })
	if _, err := io.ReadFull(w.conn, reply[1:]); err != nil || string(reply[:]) != "+OK\r\n" {
		t.Fatal(err, string(reply[:]))
	}
	if got := string(w.readN(1)); got != "$3\r\nnew\r\n" || d.hotKeyCache.Stats().Entries != 1 {
		t.Fatalf("写回复传输期间，失效完成后的首次 GET 应回填缓存，实际为 %q，%+v", got, d.hotKeyCache.Stats())
	}
}

func TestHotKeyCacheAbandonedWrite(t *testing.T) {
	for _, cmd := range [][]string{{"SET", "hot", "new"}, {"MSET", "hot", "new", "cold", "other"}} {
		t.Run(cmd[0], func(t *testing.T) {
			kv := newKVBackend()
			kv.handle([]string{"SET", "hot", "old"})
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			server := newReactorGateServer(t)
			server.set(kv.handle, func(args []string) <-chan struct{} {
				if args[0] == cmd[0] {
					return gate
				}
				return nil
			})
			d := newTestRouterWith(t, server.Addr(), func(c *Config) {
				c.HotKeyCacheEnabled = true
				c.HotKeyCacheKeys = []string{"hot"}
				c.HotKeyCacheTTL.Set(time.Minute)
				c.ProxyMultiKeyAggregate = false
			})
			reader := newWireSession(t, d, nil)
			get := rawRespCommand("GET", "hot")
			if got := string(reader.roundTrip(get)); got != "$3\r\nold\r\n" || d.hotKeyCache.Stats().Entries != 1 {
				t.Fatal("缓存预热失败", got)
			}
			writer := newWireSession(t, d, nil)
			// 让 writer 阻塞在前一条回复，后续写已交给后端时断开客户端。
			writer.send(rawRespCommand("SELECT", "0"))
			var prefix [1]byte
			if _, err := io.ReadFull(writer.conn, prefix[:]); err != nil || prefix[0] != '+' {
				t.Fatal(err, prefix)
			}
			writer.send(rawRespCommand(cmd...))
			waitUntil(t, func() bool { return writer.session.pendingCacheWrite.Load() != nil })
			writer.conn.Close()
			waitUntil(t, writer.session.broken.IsTrue)
			release()
			waitUntil(t, func() bool {
				d.sessions.registry.RLock()
				defer d.sessions.registry.RUnlock()
				return d.sessions.registry.sessions[writer.session.Id] == nil
			})
			// 同一后端连接上的下一条命令完成后，该写已执行且已经收到后端响应。
			if got := string(reader.roundTrip(rawRespCommand("EXISTS", "hot"))); got != ":1\r\n" {
				t.Fatal(got)
			}
			if got := string(reader.roundTrip(get)); got != "$3\r\nnew\r\n" {
				t.Fatalf("断连后其他会话仍读到 %q，后端 %v", got, kv.dump())
			}
		})
	}
}

func TestHotKeyCachePartialSplitWrite(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		t.Run(fmt.Sprintf("reactor=%v", reactor), func(t *testing.T) {
			kv := newKVBackend()
			server := redistest.NewServer(t, func(args []string) *redis.Resp {
				if args[0] == "UNLINK" {
					return kv.handle([]string{"DEL", args[1]})
				}
				return kv.handle(args)
			})
			d := newTestRouterWith(t, server.Addr(), func(c *Config) {
				c.HotKeyCacheEnabled = true
				c.HotKeyCacheKeys = []string{"hot"}
				c.HotKeyCacheTTL.Set(time.Minute)
				c.SessionBreakOnFailure = false
				c.ProxyMultiKeyAggregate = true
				if reactor {
					c.ProxyEngine = EngineReactor
				}
			})
			fillStreamSlot(t, d, "offline", &models.Slot{})
			var call func([]byte) []byte
			if reactor {
				_, addr := startReactorEngine(t, d, reactorOptions{})
				call = dialReactorTest(t, addr).roundTrip
			} else {
				call = newWireSession(t, d, nil).roundTrip
			}
			for _, op := range []string{"MSET", "DEL", "UNLINK"} {
				call(rawRespCommand("SET", "hot", "old"))
				if got := string(call(rawRespCommand("GET", "hot"))); got != "$3\r\nold\r\n" || d.hotKeyCache.Stats().Entries != 1 {
					t.Fatal("缓存未预热", got)
				}
				cmd, want := rawRespCommand(op, "hot", "offline"), "$-1\r\n"
				if op == "MSET" {
					cmd, want = rawRespCommand(op, "hot", "new", "offline", "x"), "$3\r\nnew\r\n"
				}
				if got := string(call(cmd)); !strings.Contains(got, ErrSlotIsNotReady.Error()) {
					t.Fatalf("%s 未返回第二个 slot 的错误 %q", op, got)
				}
				if got := string(call(rawRespCommand("GET", "hot"))); got != want {
					t.Errorf("%s 部分成功后 GET = %q，期望 %q，后端 %v", op, got, want, kv.dump())
				}
			}
		})
	}
}

func TestHotKeyCacheRESP3EmptyString(t *testing.T) {
	srv := hotKeyWireServer(t)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
		c.RESP3Enabled = true
		c.HotKeyCacheEnabled = true
		c.HotKeyCacheKeys = []string{"empty"}
		c.HotKeyCacheTTL.Set(time.Minute)
	})
	w := newWireSession(t, d, nil)
	if v := string(w.roundTrip(rawRespCommand("GET", "empty"))); v != "$0\r\n\r\n" {
		t.Fatal("后端未返回空字符串", v)
	}
	w.send(rawRespCommand("HELLO", "3"))
	budget := 4096
	if v, err := w.dec.DecodeRESP3(&budget); err != nil || v.Type != redis.TypeMap {
		t.Fatal(v, err)
	}
	for _, op := range []string{"GET", "MGET"} {
		want := "$0\r\n\r\n"
		if op == "MGET" {
			want = "*1\r\n" + want
		}
		if got := string(w.roundTrip(rawRespCommand(op, "empty"))); got != want {
			t.Errorf("RESP3 %s 缓存命中 = %q，期望 %q", op, got, want)
		}
	}
	if d.hotKeyCache.Stats().Hits != 2 {
		t.Fatal("应复用同一缓存条目")
	}
}

func TestHotKeyCacheInvalidatesAfterWriteResponse(t *testing.T) {
	var (
		mu         sync.Mutex
		value      = "v1"
		gets       int
		setStarted = make(chan struct{})
		releaseSet = make(chan struct{})
		once       sync.Once
	)

	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			mu.Lock()
			gets++
			v := value
			mu.Unlock()
			return redistest.Bulk(v)
		case "SET":
			once.Do(func() { close(setStarted) })
			<-releaseSet
			mu.Lock()
			value = args[2]
			mu.Unlock()
			return redistest.OK()
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	if stats := router.hotKeyCache.Stats(); stats.Entries != 1 || stats.Hits != 1 {
		t.Fatalf("cache stats before SET = %+v", stats)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp := hotKeyCacheCall(t, session, router, "SET", "hot", "v2")
		if !resp.IsString() {
			t.Errorf("SET resp = %v", resp)
		}
	}()

	select {
	case <-setStarted:
	case <-time.After(time.Second):
		t.Fatal("SET did not reach backend")
	}

	resp := hotKeyCacheCall(t, session, router, "GET", "hot")
	if !resp.IsBulkBytes() || string(resp.Value) != "v1" {
		t.Fatalf("GET while SET is in-flight resp = %v", resp)
	}
	mu.Lock()
	gotGets := gets
	mu.Unlock()
	if gotGets != 1 {
		t.Fatalf("GET count while SET is in-flight = %d, want 1", gotGets)
	}
	if stats := router.hotKeyCache.Stats(); stats.Entries != 1 {
		t.Fatalf("cache should not be invalidated before SET response: %+v", stats)
	}

	close(releaseSet)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SET did not finish")
	}

	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 {
		t.Fatalf("cache should be invalidated after SET response: %+v", stats)
	}
	resp = hotKeyCacheCall(t, session, router, "GET", "hot")
	if !resp.IsBulkBytes() || string(resp.Value) != "v2" {
		t.Fatalf("GET after SET resp = %v", resp)
	}
}

func TestHotKeyCacheStaleMissTokenCannotStoreAfterInvalidation(t *testing.T) {
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		return redistest.OK()
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	token := router.hotKeyCacheToken(0, []byte("hot"))
	if !token.ok {
		t.Fatal("expected cache token for hot key")
	}

	router.hotKeyCache.invalidateKey(0, []byte("hot"))
	router.hotKeyCacheStore(token, redis.NewBulkBytes([]byte("stale")))
	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 {
		t.Fatalf("stale token should not store after invalidation: %+v", stats)
	}
}

func TestHotKeyCacheLateReplyDoesNotRestartTTL(t *testing.T) {
	for _, op := range []string{"GET", "MGET"} {
		t.Run(op, func(t *testing.T) {
			cfg := newHotKeyCacheTestConfig("hot")
			cfg.HotKeyCacheTTL.Set(10 * time.Millisecond)
			srv := routingServer(t, "value")
			d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), "hot")
			defer d.Close()
			s := &Session{config: cfg}
			r := newRequest()
			r.Multi = redisMultiBulk(op, "hot")
			if err := s.handleRequest(r, d); err != nil {
				t.Fatal(err)
			}
			r.Batch.Wait()
			// 模拟前序请求或慢客户端阻塞 writer。业务回复仍然有效，但已不宜再缓存。
			time.Sleep(2 * cfg.HotKeyCacheTTL.Duration())
			res, err := s.handleResponse(r)
			if err != nil || res == nil || res.IsError() {
				t.Fatalf("原请求丢失 %v, %v", res, err)
			}
			if op == "MGET" {
				res = res.Array[0]
			}
			if string(res.Value) != "value" {
				t.Fatalf("原请求返回了 %q", res.Value)
			}
			if stats := d.hotKeyCache.Stats(); stats.Stores != 0 || stats.Entries != 0 {
				t.Fatalf("超过 TTL 仍回填了旧值 %+v", stats)
			}
		})
	}
}

func TestHotKeyCacheOutOfOrderFills(t *testing.T) {
	srv := routingServer(t, "value")
	cfg := newHotKeyCacheTestConfig("static")
	d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), "static", "temporary")
	d.Start()
	defer d.Close()
	u := newTemporaryCacheRule(t, d, "temporary", 0, 1)
	if _, err := d.cacheRules(&u); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"static", "temporary"} {
		key := []byte(name)
		next := d.hotKeyCacheToken(0, key)
		early := next
		early.capturedAt -= int64(time.Millisecond)
		d.hotKeyCacheStore(next, redis.NewBulkBytes([]byte("new")))
		usage := *d.hotKeyCache.usage()
		d.hotKeyCacheStore(early, redis.NewBulkBytes([]byte("stale")))
		if got, _, ok := d.hotKeyCacheLookup(0, key); !ok || string(got.Value) != "new" {
			t.Errorf("%s 的较早请求覆盖了新值 %v", name, got)
		}
		if got := *d.hotKeyCache.usage(); got != usage {
			t.Errorf("乱序回填改变了预算 %v -> %v", usage, got)
		}
	}
}

func TestHotKeyCacheWriteInvalidationCommandGroups(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"setex", []string{"SETEX", "hot", "10", "v2"}},
		{"psetex", []string{"PSETEX", "hot", "1000", "v2"}},
		{"getset", []string{"GETSET", "hot", "v2"}},
		{"append", []string{"APPEND", "hot", "x"}},
		{"incr", []string{"INCR", "hot"}},
		{"incrby", []string{"INCRBY", "hot", "1"}},
		{"decr", []string{"DECR", "hot"}},
		{"decrby", []string{"DECRBY", "hot", "1"}},
		{"setbit", []string{"SETBIT", "hot", "0", "1"}},
		{"setrange", []string{"SETRANGE", "hot", "0", "v2"}},
		{"expire", []string{"EXPIRE", "hot", "10"}},
		{"expireat", []string{"EXPIREAT", "hot", "2000000000"}},
		{"pexpire", []string{"PEXPIRE", "hot", "1000"}},
		{"pexpireat", []string{"PEXPIREAT", "hot", "2000000000000"}},
		{"persist", []string{"PERSIST", "hot"}},
		{"mset", []string{"MSET", "hot", "v2"}},
		{"del", []string{"DEL", "hot"}},
		{"eval", []string{"EVAL", "return 1", "1", "hot"}},
		{"unknown-may-write", []string{"UNKNOWNWRITE", "hot"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value := "v1"
			var gets int
			s := redistest.NewServer(t, func(args []string) *redistest.Resp {
				switch strings.ToUpper(args[0]) {
				case "GET":
					gets++
					return redistest.Bulk(value)
				case "MSET", "SETEX", "PSETEX", "GETSET", "APPEND", "SETBIT", "SETRANGE":
					value = "v2"
					return redistest.OK()
				case "DEL", "EXPIRE", "EXPIREAT", "PEXPIRE", "PEXPIREAT", "PERSIST",
					"INCR", "INCRBY", "DECR", "DECRBY", "EVAL", "UNKNOWNWRITE":
					value = "v2"
					return redistest.Int("1")
				default:
					t.Fatalf("unexpected command: %v", args)
					return nil
				}
			})

			config := newHotKeyCacheTestConfig("hot")
			router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
			defer router.Close()

			session := &Session{config: config}
			_ = hotKeyCacheCall(t, session, router, "GET", "hot")
			_ = hotKeyCacheCall(t, session, router, "GET", "hot")
			if gets != 1 {
				t.Fatalf("GET count before write = %d, want 1", gets)
			}

			_ = hotKeyCacheCall(t, session, router, tt.args...)
			resp := hotKeyCacheCall(t, session, router, "GET", "hot")
			if !resp.IsBulkBytes() || string(resp.Value) != "v2" {
				t.Fatalf("GET after %s resp = %v", tt.name, resp)
			}
			if gets != 2 {
				t.Fatalf("GET count after %s = %d, want 2", tt.name, gets)
			}
		})
	}
}

func TestHotKeyCacheTTLAndEviction(t *testing.T) {
	counts := make(map[string]int)
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) != "GET" {
			t.Fatalf("unexpected command: %v", args)
		}
		counts[args[1]]++
		return redistest.Bulk("value-" + args[1])
	})

	config := newHotKeyCacheTestConfig("a", "b")
	config.HotKeyCacheTTL.Set(20 * time.Millisecond)
	config.HotKeyCacheMaxEntries = 1
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "a", "b")
	defer router.Close()

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "GET", "a")
	_ = hotKeyCacheCall(t, session, router, "GET", "a")
	if counts["a"] != 1 {
		t.Fatalf("GET a count before TTL = %d, want 1", counts["a"])
	}
	time.Sleep(30 * time.Millisecond)
	_ = hotKeyCacheCall(t, session, router, "GET", "a")
	if counts["a"] != 2 {
		t.Fatalf("GET a count after TTL = %d, want 2", counts["a"])
	}

	_ = hotKeyCacheCall(t, session, router, "GET", "b")
	if stats := router.hotKeyCache.Stats(); stats.Entries != 1 || stats.Evictions == 0 {
		t.Fatalf("cache stats = %+v", stats)
	}
}

func TestHotKeyCacheSlotInvalidationAndMayWriteClear(t *testing.T) {
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			return redistest.Bulk("value-" + args[1])
		case "EVAL":
			return redistest.Int("1")
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("hot", "hot2")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot", "hot2")
	defer router.Close()

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	_ = hotKeyCacheCall(t, session, router, "GET", "hot2")
	if stats := router.hotKeyCache.Stats(); stats.Entries != 2 {
		t.Fatalf("cache stats before clear = %+v", stats)
	}

	_ = hotKeyCacheCall(t, session, router, "EVAL", "return 1", "1", "hot")
	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 {
		t.Fatalf("cache stats after EVAL = %+v", stats)
	}

	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	slot := int(Hash([]byte("hot")) % MaxSlotNum)
	if err := router.FillSlot(&models.Slot{
		Id:            slot,
		BackendAddr:   s.Addr(),
		ForwardMethod: models.ForwardSync,
		Locked:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if stats := router.hotKeyCache.Stats(); stats.Entries != 0 {
		t.Fatalf("cache stats after FillSlot = %+v", stats)
	}
	if _, _, ok := router.hotKeyCacheLookup(0, []byte("hot")); ok {
		t.Fatal("locked slot should not return hot key cache hit")
	}
}

func TestHotKeyCacheStatsAreExposedByProxyStats(t *testing.T) {
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "GET" {
			return redistest.Bulk("value")
		}
		t.Fatalf("unexpected command: %v", args)
		return nil
	})

	config := newHotKeyCacheTestConfig("hot")
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")
	_ = hotKeyCacheCall(t, session, router, "GET", "hot")

	proxy := &Proxy{config: config, router: router}
	stats := proxy.Stats(StatsFull)
	if stats.HotKeyCache == nil || !stats.HotKeyCache.Enabled || stats.HotKeyCache.Entries != 1 ||
		stats.HotKeyCache.Hits != 1 || stats.HotKeyCache.Misses != 1 {
		t.Fatalf("proxy stats hot key cache = %+v", stats.HotKeyCache)
	}
}

func TestHotKeyCacheStatsAreOmittedWhenDisabled(t *testing.T) {
	config := newProxyConfig()
	router := NewRouter(config)
	defer router.Close()

	proxy := &Proxy{config: config, router: router}
	stats := proxy.Stats(0)
	if stats.HotKeyCache != nil {
		t.Fatalf("disabled hot key cache stats should be omitted, got %+v", stats.HotKeyCache)
	}
}

func TestHotKeyCacheRemoteInvalidationAPI(t *testing.T) {
	binaryHotKey := string([]byte{0xff, 'h', 'o', 't'})
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "GET" {
			return redistest.Bulk("value")
		}
		t.Fatalf("unexpected command: %v", args)
		return nil
	})

	config := newHotKeyCacheTestConfig(binaryHotKey)
	p, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.FillSlot(&models.Slot{
		Id:            int(Hash([]byte(binaryHotKey)) % MaxSlotNum),
		BackendAddr:   s.Addr(),
		ForwardMethod: models.ForwardSync,
	}); err != nil {
		t.Fatal(err)
	}

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, p.router, "GET", binaryHotKey)
	_ = hotKeyCacheCall(t, session, p.router, "GET", binaryHotKey)
	if stats := p.router.hotKeyCache.Stats(); stats.Entries != 1 {
		t.Fatalf("cache stats before remote invalidation = %+v", stats)
	}

	client := NewApiClient(p.Model().AdminAddr)
	client.SetXAuth(config.ProductName, config.ProductAuth, p.Model().Token)
	result, err := client.InvalidateHotKeyCache(&HotKeyCacheInvalidationRequest{
		Database: 0,
		Keys:     [][]byte{[]byte(binaryHotKey), []byte("cold")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TotalKeys != 2 || result.Invalidated != 1 {
		t.Fatalf("remote invalidation result = %+v", result)
	}
	stats := p.router.hotKeyCache.Stats()
	if stats.Entries != 0 || stats.RemoteInvalidations != 1 {
		t.Fatalf("cache stats after remote invalidation = %+v", stats)
	}
}

func TestHotKeyCacheBroadcastRequiresCompleteMSet(t *testing.T) {
	kv := newKVBackend()
	kv.handle([]string{"SET", "hot", "old"})
	server := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "MSET" && args[1] == "cold" && args[2] == "fail" {
			return redistest.Error("ERR injected failure")
		}
		return kv.handle(args)
	})
	d := newTestRouterWith(t, server.Addr(), func(c *Config) {
		c.HotKeyCacheEnabled = true
		c.HotKeyCacheKeys = []string{"hot", "cold"}
		c.HotKeyCacheTTL.Set(time.Minute)
		c.ProxyMultiKeyAggregate = false
		c.SessionBreakOnFailure = false
	})
	// 只观察入队，不启动异步发送，避免用超时判断是否广播。
	queue := make(chan hotKeyCacheBroadcastEvent, 2)
	d.hotKeyCacheBroadcast = &hotKeyCacheBroadcastReporter{
		enabled: true, timeout: time.Second, queue: queue,
		topomAdminAddr: "test", sourceProxyToken: "source", xauth: "test",
	}
	w := newWireSession(t, d, nil)
	get := rawRespCommand("GET", "hot")
	if got := string(w.roundTrip(get)); got != "$3\r\nold\r\n" || d.hotKeyCache.Stats().Entries != 1 {
		t.Fatal("缓存预热失败", got)
	}
	if got := string(w.roundTrip(rawRespCommand("MSET", "hot", "new", "cold", "fail"))); !strings.HasPrefix(got, "-ERR") {
		t.Fatal("未返回第二个分片的错误", got)
	}
	if len(queue) != 0 || d.hotKeyCache.Stats().Entries != 0 {
		t.Fatalf("部分成功后广播数为 %d，本地缓存为 %d", len(queue), d.hotKeyCache.Stats().Entries)
	}
	if got := string(w.roundTrip(get)); got != "$3\r\nnew\r\n" {
		t.Fatal("未观察到首个分片已执行的写", got)
	}
	if got := string(w.roundTrip(rawRespCommand("MSET", "hot", "ok", "cold", "ok"))); got != "+OK\r\n" || len(queue) != 1 {
		t.Fatal("完整写入应触发一次广播", got, len(queue))
	}
}

func TestHotKeyCacheBroadcastAfterWrite(t *testing.T) {
	binaryHotKey := string([]byte{0xff, 'h', 'o', 't'})
	requests := make(chan HotKeyCacheBroadcastRequest, 1)
	topom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/topom/hot-key-cache/invalidate/xauth" {
			t.Errorf("unexpected topom path = %s", r.URL.Path)
		}
		defer r.Body.Close()
		var req HotKeyCacheBroadcastRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request failed: %v", err)
		}
		requests <- req
		_ = json.NewEncoder(w).Encode(&HotKeyCacheBroadcastResult{TotalProxies: 1})
	}))
	defer topom.Close()

	value := "v1"
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			return redistest.Bulk(value)
		case "MSET":
			value = "v2"
			return redistest.OK()
		case "SET":
			return redistest.Error("ERR backend")
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig(binaryHotKey, "hot2")
	config.HotKeyCacheBroadcastEnabled = true
	config.HotKeyCacheBroadcastTimeout.Set(time.Second)
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), binaryHotKey, "hot2", "cold")
	defer router.Close()
	router.hotKeyCacheBroadcast.SetSource("source-token", "xauth")
	u, err := url.Parse(topom.URL)
	if err != nil {
		t.Fatal(err)
	}
	router.hotKeyCacheBroadcast.SetTopomAdminAddr(u.Host)

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "MSET", binaryHotKey, "v2", "hot2", "v3", "cold", "v4")

	select {
	case req := <-requests:
		if req.SourceProxyToken != "source-token" || req.Database != 0 {
			t.Fatalf("broadcast request = %+v", req)
		}
		gotKeys := make(map[string]bool)
		for _, key := range req.Keys {
			gotKeys[string(key)] = true
		}
		if len(gotKeys) != 2 || !gotKeys[binaryHotKey] || !gotKeys["hot2"] {
			t.Fatalf("broadcast keys = %v", req.Keys)
		}
		if req.TimeoutMillis <= 0 {
			t.Fatalf("broadcast timeout should be included: %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("broadcast request was not sent")
	}
	waitUntil(t, func() bool {
		return router.hotKeyCache.Stats().BroadcastAttempts == 1
	})
	if stats := router.hotKeyCache.Stats(); stats.BroadcastFailures != 0 {
		t.Fatalf("broadcast stats after MSET = %+v", stats)
	}

	_ = hotKeyCacheCall(t, session, router, "SET", binaryHotKey, "v2")
	if stats := router.hotKeyCache.Stats(); stats.BroadcastAttempts != 1 {
		t.Fatalf("backend error should not trigger broadcast: %+v", stats)
	}
}

func TestHotKeyCacheBroadcastRequiresTopomAddr(t *testing.T) {
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "MSET":
			return redistest.OK()
		default:
			t.Fatalf("unexpected command: %v", args)
			return nil
		}
	})

	config := newHotKeyCacheTestConfig("hot")
	config.HotKeyCacheBroadcastEnabled = true
	config.HotKeyCacheBroadcastTimeout.Set(time.Second)
	router := newHotKeyCacheTestRouter(t, config, s.Addr(), "hot")
	defer router.Close()
	router.hotKeyCacheBroadcast.SetSource("source-token", "xauth")

	session := &Session{config: config}
	_ = hotKeyCacheCall(t, session, router, "MSET", "hot", "v2")
	if stats := router.hotKeyCache.Stats(); stats.BroadcastAttempts != 0 || stats.BroadcastFailures != 0 {
		t.Fatalf("broadcast should be disabled without topom addr: %+v", stats)
	}
}

func TestHotKeyCacheBroadcastCoalescesDuplicateKeys(t *testing.T) {
	requests := make(chan HotKeyCacheBroadcastRequest, 2)
	topom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req HotKeyCacheBroadcastRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request failed: %v", err)
		}
		requests <- req
		_ = json.NewEncoder(w).Encode(&HotKeyCacheBroadcastResult{TotalProxies: 1})
	}))
	defer topom.Close()

	config := newHotKeyCacheTestConfig("hot")
	config.HotKeyCacheBroadcastEnabled = true
	config.HotKeyCacheBroadcastTimeout.Set(time.Second)
	config.HotKeyCacheBroadcastQueueSize = 64
	router := NewRouter(config)
	defer router.Close()
	router.hotKeyCacheBroadcast.SetSource("source-token", "xauth")
	u, err := url.Parse(topom.URL)
	if err != nil {
		t.Fatal(err)
	}
	router.hotKeyCacheBroadcast.SetTopomAdminAddr(u.Host)

	router.hotKeyCacheBroadcastKeys(0, [][]byte{[]byte("hot")})
	router.hotKeyCacheBroadcastKeys(0, [][]byte{[]byte("hot")})

	select {
	case req := <-requests:
		if len(req.Keys) != 1 || string(req.Keys[0]) != "hot" {
			t.Fatalf("coalesced request = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("broadcast request was not sent")
	}
	waitUntil(t, func() bool {
		return router.hotKeyCache.Stats().BroadcastCoalesced != 0
	})
	if stats := router.hotKeyCache.Stats(); stats.BroadcastAttempts != 1 || stats.BroadcastFailures != 0 {
		t.Fatalf("broadcast stats = %+v", stats)
	}
}

func TestHotKeyCacheBroadcastSplitsCoalescedKeys(t *testing.T) {
	requests := make(chan HotKeyCacheBroadcastRequest, 4)
	topom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req HotKeyCacheBroadcastRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request failed: %v", err)
		}
		if len(req.Keys) > HotKeyCacheBroadcastMaxKeys {
			t.Errorf("request keys len = %d, max = %d", len(req.Keys), HotKeyCacheBroadcastMaxKeys)
		}
		requests <- req
		_ = json.NewEncoder(w).Encode(&HotKeyCacheBroadcastResult{TotalProxies: 1})
	}))
	defer topom.Close()

	config := newHotKeyCacheTestConfig("hot")
	config.HotKeyCacheBroadcastEnabled = true
	config.HotKeyCacheBroadcastTimeout.Set(time.Second)
	config.HotKeyCacheBroadcastQueueSize = 4
	router := NewRouter(config)
	defer router.Close()
	router.hotKeyCacheBroadcast.SetSource("source-token", "xauth")
	u, err := url.Parse(topom.URL)
	if err != nil {
		t.Fatal(err)
	}
	router.hotKeyCacheBroadcast.SetTopomAdminAddr(u.Host)

	keys := make([][]byte, HotKeyCacheBroadcastMaxKeys+1)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("hot-%04d", i))
	}
	router.hotKeyCacheBroadcastKeys(0, keys)

	gotTotal := 0
	for i := 0; i < 2; i++ {
		select {
		case req := <-requests:
			gotTotal += len(req.Keys)
		case <-time.After(time.Second):
			t.Fatalf("broadcast request %d was not sent", i+1)
		}
	}
	if gotTotal != HotKeyCacheBroadcastMaxKeys+1 {
		t.Fatalf("broadcast keys total = %d, want %d", gotTotal, HotKeyCacheBroadcastMaxKeys+1)
	}
	waitUntil(t, func() bool {
		return router.hotKeyCache.Stats().BroadcastAttempts == 2
	})
	if stats := router.hotKeyCache.Stats(); stats.BroadcastFailures != 0 {
		t.Fatalf("broadcast stats = %+v", stats)
	}
}

func TestHotKeyCacheBroadcastDropsWhenQueueIsFull(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	released := false

	topom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(&HotKeyCacheBroadcastResult{TotalProxies: 1})
	}))
	defer topom.Close()
	defer func() {
		if !released {
			close(release)
		}
	}()

	config := newHotKeyCacheTestConfig("hot")
	config.HotKeyCacheBroadcastEnabled = true
	config.HotKeyCacheBroadcastTimeout.Set(time.Second)
	config.HotKeyCacheBroadcastQueueSize = 1
	router := NewRouter(config)
	defer router.Close()
	router.hotKeyCacheBroadcast.SetSource("source-token", "xauth")
	u, err := url.Parse(topom.URL)
	if err != nil {
		t.Fatal(err)
	}
	router.hotKeyCacheBroadcast.SetTopomAdminAddr(u.Host)

	router.hotKeyCacheBroadcastKeys(0, [][]byte{[]byte("hot")})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first broadcast request was not sent")
	}

	for i := 0; i < 100; i++ {
		router.hotKeyCacheBroadcastKeys(0, [][]byte{[]byte("hot")})
	}
	waitUntil(t, func() bool {
		return router.hotKeyCache.Stats().BroadcastDropped != 0
	})

	close(release)
	released = true
}

func TestCacheRuleEnabledDuringPipelineWrite(t *testing.T) {
	kv := newKVBackend()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	be := newReactorGateServer(t)
	be.set(kv.handle, func(a []string) <-chan struct{} {
		if a[0] == "SET" {
			return gate
		}
		return nil
	})
	d := newTestRouterWith(t, be.Addr(), func(c *Config) {
		c.ProxyEngine = EngineLegacy
		c.BackendPrimaryParallel = 1
		c.ProxyRawPassthrough = true
	})
	w := newWireSession(t, d, nil)
	w.send(rawRespCommand("SET", "hot", "new"))
	waitUntil(t, func() bool {
		for _, a := range be.commands() {
			if a[0] == "SET" {
				return true
			}
		}
		return false
	})
	u := newTemporaryCacheRule(t, d, "hot", 0, 1)
	if _, err := d.cacheRules(&u); err != nil {
		t.Fatal(err)
	}
	d.hotKeyCacheStore(d.hotKeyCacheToken(0, u.Key), redis.NewBulkBytes([]byte("old")))
	if d.hotKeyCache.Stats().Entries != 1 {
		t.Fatal("预热失败")
	}
	w.send(append(rawRespCommand("GET", "hot"), rawRespCommand("MGET", "hot")...))
	waitUntil(t, func() bool { return w.session.Ops.Load() == 3 })
	release()
	if got := string(w.readN(3)); got != "+OK\r\n$3\r\nnew\r\n*1\r\n$3\r\nnew\r\n" {
		t.Fatalf("读到了旧值 %q", got)
	}
}

func TestCacheScriptBroadcastDeclaredKeys(t *testing.T) {
	be := newReactorGateServer(t)
	d := newTestRouterWith(t, be.Addr(), func(c *Config) { c.HotKeyCacheEnabled = true; c.HotKeyCacheKeys = []string{"hot", "arg"} })
	for _, op := range []string{"EVAL", "EVALSHA", "FCALL"} {
		r := &Request{OpStr: op, OpFlag: FlagWrite, Multi: redisMultiBulk(op, "f", "2", "hot", "hot", "arg")}
		plan := d.hotKeyCacheInvalidationPlanForRequest(r)
		if keys := plan.broadcastKeys(); !plan.clearDB || len(keys) != 1 || string(keys[0]) != "hot" {
			t.Errorf("%s: %q", op, keys)
		}
	}
}

func TestCacheScriptBroadcastAndCount(t *testing.T) {
	broadcasts := make(chan HotKeyCacheBroadcastRequest, 3)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req HotKeyCacheBroadcastRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		broadcasts <- req
		_ = json.NewEncoder(w).Encode(&HotKeyCacheBroadcastResult{TotalProxies: 1})
	}))
	defer target.Close()
	backend := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, backend.Addr(), func(c *Config) { autoTestConfig(c); c.FunctionCallEnabled = true })
	p := autoTestInstall(t, d, "p")
	autoTestEnable(p)
	d.hotKeyCacheBroadcast.SetTopomAdminAddr(strings.TrimPrefix(target.URL, "http://"))
	s := &Session{config: d.config}
	for _, op := range []string{"EVAL", "EVALSHA", "FCALL"} {
		if reply := hotKeyCacheCall(t, s, d, op, "f", "1", "hot:x", "hot:argument"); reply.IsError() {
			t.Fatal(reply)
		}
		select {
		case b := <-broadcasts:
			if len(b.Keys) != 1 || string(b.Keys[0]) != "hot:x" {
				t.Fatal(op, b.Keys)
			}
		case <-time.After(2 * time.Second):
			t.Fatal(op, "未广播声明键")
		}
	}
	if stats := autoTestTick(p); stats.SampledWrites != 3 {
		t.Fatal(stats)
	}
}
