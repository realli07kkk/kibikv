package proxy

import (
	"fmt"
	"net"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// Redis 逻辑 slot 只用于客户端发现。与内部 CRC32 不同，空标签必须回退到完整键。
func logicalKeySlot(key []byte) int64 {
	if tag := hashTagOrKey(key); len(tag) != 0 {
		key = tag
	}
	var crc uint16
	for _, b := range key {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return int64(crc % redisClusterSlotCount)
}

func discoveryAddress(addr string) (string, int64, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || len(host) > 255 {
		return "", 0, false
	}
	// 同一地址也出现在按行解析的 NODES 中，不能允许协议分隔符。
	for _, c := range host {
		if c <= 32 || c == 127 || c == '@' || c == ',' {
			return "", 0, false
		}
	}
	n, e := strconv.ParseUint(port, 10, 16)
	return host, int64(n), e == nil && n > 0
}

func bulkReply(value string) *redis.Resp           { return redis.NewBulkBytes([]byte(value)) }
func arrayReply(values ...*redis.Resp) *redis.Resp { return redis.NewArray(values) }

// 只在拓扑刷新时建立不可变回复。每段逻辑 slot 恰好一个等价入口，不暴露后端或虚构副本。
func (s *clusterNodesState) buildDiscovery(tls bool) {
	if len(s.nodes) == 0 {
		return
	}
	slots := make([]*redis.Resp, 0, len(s.nodes))
	shards := make([]*redis.Resp, 0, len(s.nodes))
	portKey := "port"
	if tls {
		portKey = "tls-port"
	}
	for _, n := range s.nodes {
		host, port, ok := discoveryAddress(n.Addr)
		if !ok {
			return
		}
		start, end := intReply(int64(n.SlotStart)), intReply(int64(n.SlotEnd))
		endpoint, id := bulkReply(host), bulkReply(n.ID)
		slots = append(slots, arrayReply(start, end, arrayReply(endpoint, intReply(port), id)))
		node := arrayReply(
			bulkReply("id"), id,
			bulkReply(portKey), intReply(port),
			bulkReply("ip"), endpoint,
			bulkReply("endpoint"), endpoint,
			bulkReply("role"), bulkReply("master"),
			bulkReply("replication-offset"), intReply(0),
			bulkReply("health"), bulkReply("online"),
		)
		shards = append(shards, arrayReply(
			bulkReply("slots"), arrayReply(start, end),
			bulkReply("nodes"), arrayReply(node),
		))
	}
	s.slots = redis.NewArray(slots)
	s.shards = redis.NewArray(shards)
	s.info = bulkReply(fmt.Sprintf("cluster_state:ok\r\ncluster_slots_assigned:%d\r\ncluster_slots_ok:%d\r\n"+
		"cluster_slots_pfail:0\r\ncluster_slots_fail:0\r\ncluster_known_nodes:%d\r\ncluster_size:%d\r\n"+
		"cluster_current_epoch:0\r\ncluster_my_epoch:0\r\ncluster_stats_messages_sent:0\r\ncluster_stats_messages_received:0\r\n",
		redisClusterSlotCount, redisClusterSlotCount, len(slots), len(slots)))
}

func (p *clusterNodesProvider) discoveryReply(sub string, a []*redis.Resp) *redis.Resp {
	switch sub {
	case "KEYSLOT":
		if len(a) != 3 {
			return redis.NewErrorf("ERR wrong number of arguments for 'CLUSTER KEYSLOT' command")
		}
		return intReply(logicalKeySlot(a[2].Value))
	case "SLOTS", "SHARDS", "INFO":
		if len(a) != 2 {
			return redis.NewErrorf("ERR wrong number of arguments for 'CLUSTER %s' command", sub)
		}
		s := p.state.Load()
		if s == nil || s.info == nil {
			return redis.NewErrorf("TRYAGAIN proxy discovery unavailable")
		}
		switch sub {
		case "SLOTS":
			return s.slots
		case "SHARDS":
			return s.shards
		default:
			return s.info
		}
	default:
		return redis.NewErrorf("ERR unsupported CLUSTER subcommand '%s'", a[1].Value)
	}
}

func (p *clusterNodesProvider) sentinelEndpoint(a []*redis.Resp) *redis.Resp {
	if len(a) != 3 || !streamTokenEqual(a[1].Value, "GET-MASTER-ADDR-BY-NAME") && !streamTokenEqual(a[1].Value, "GET-PRIMARY-ADDR-BY-NAME") {
		return redis.NewErrorf("ERR only SENTINEL get-master-addr-by-name or get-primary-addr-by-name <product> is supported")
	}
	if p == nil || p.self == nil {
		return redis.NewErrorf("TRYAGAIN proxy discovery unavailable")
	}
	if string(a[2].Value) != p.config.ProductName {
		return redis.NewArray(nil)
	}
	host, port, ok := discoveryAddress(p.self.ProxyAddr)
	if !ok {
		return redis.NewErrorf("TRYAGAIN proxy discovery unavailable")
	}
	return redis.NewArray(queryArgs(host, strconv.FormatInt(port, 10)))
}
