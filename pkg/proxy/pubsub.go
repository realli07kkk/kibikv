package proxy

import (
	"bytes"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	maxSubscriptions    = 256
	maxChannelBytes     = 4096
	maxPublicationBytes = 1 << 20
	dedicatedPubSub     = "pubsub"
)

func registerPubSub(table map[string]OpInfo) {
	for _, name := range []string{"PUBLISH", "SPUBLISH", "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE"} {
		flag := OpFlag(FlagMasterOnly)
		if name == "PUBLISH" || name == "SPUBLISH" {
			flag = FlagWrite
		}
		table[name] = OpInfo{name, flag | FlagNotAllow}
		conditionalCommands[name] = func(c *Config) bool { return c.PubSubEnabled }
		rawExcludedOps[name] = struct{}{}
		reactorSlowOps[name] = struct{}{}
		mirrorDeniedOps = append(mirrorDeniedOps, name)
	}
	rawExcludedOps["PUBSUB"] = struct{}{}
	reactorSlowOps["PUBSUB"] = struct{}{}
}

func subscriptionControl(op string) bool {
	switch op {
	case "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE":
		return true
	}
	return false
}
func subscriberPong(a []*redis.Resp) *redis.Resp {
	if len(a) > 2 {
		return redis.NewErrorf("ERR wrong number of arguments for 'ping' command")
	}
	data := bulkReply("")
	if len(a) == 2 {
		data = a[1]
	}
	return arrayReply(bulkReply("pong"), data)
}

// 只在频道的主库发布一次。普通与分片频道沿用 Valkey 独立的命名空间。
func (d *Router) publish(r *Request) error {
	if len(r.Multi) != 3 {
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for '%s' command", r.OpStr)
		return nil
	}
	if len(r.Multi[1].Value) > maxChannelBytes || len(r.Multi[2].Value) > maxPublicationBytes {
		r.Resp = redis.NewErrorf("ERR channel or message too large")
		return nil
	}
	id := int(Hash(r.Multi[1].Value) % MaxSlotNum)
	q, e := d.primaryQuery(r, id, d.topoVersion.Load())
	if e != nil {
		r.Resp = e
		return nil
	}
	if r.latency != nil {
		r.latency.slot = id
	}
	r.SlotStripe = q.stripe
	r.mirrorRouted = true
	q.backend.PushBack(r)
	return nil
}

func (d *Router) queryPubSub(r *Request) *redis.Resp {
	if r.requiresReplica() {
		return redis.NewErrorf("TRYAGAIN %s", errNoReplica)
	}
	a := r.Multi
	if len(a) < 2 || len(a) > maxSubscriptions+2 {
		return redis.NewErrorf("ERR invalid PUBSUB arguments")
	}
	for _, v := range a[1:] {
		if len(v.Value) > maxChannelBytes {
			return redis.NewErrorf("ERR PUBSUB argument too large")
		}
	}
	var sub string
	for _, name := range []string{"CHANNELS", "SHARDCHANNELS", "NUMSUB", "SHARDNUMSUB", "NUMPAT", "HELP"} {
		if streamTokenEqual(a[1].Value, name) {
			sub = name
			break
		}
	}
	if sub == "" || (sub == "HELP" || sub == "NUMPAT") && len(a) != 2 || (sub == "CHANNELS" || sub == "SHARDCHANNELS") && len(a) > 3 {
		return redis.NewErrorf("ERR invalid PUBSUB subcommand or arguments")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY too many global queries")
	}
	defer d.globalActive.Add(-1)
	p, e := d.planPrimaries()
	if e != nil {
		return e
	}
	// 整个查询共用一个截止时间和解码上限。每次只占一个配额，不把多主库的部分结果当作成功。
	budget := 16 << 20
	deadline := time.Now().Add(dedicatedIOTimeout)
	out := make([]*redis.Resp, 0)
	var patterns *redis.Resp
	counts := sub == "NUMSUB" || sub == "SHARDNUMSUB"
	if counts {
		out = make([]*redis.Resp, 2*(len(a)-2))
	}
	for i, node := range p.nodes {
		if sub == "HELP" && i != 0 {
			break
		}
		cmd := a
		var positions []int
		if counts {
			cmd = append([]*redis.Resp(nil), a[:2]...)
			for j, x := range a[2:] {
				if p.owner[Hash(x.Value)%MaxSlotNum] == i {
					cmd = append(cmd, x)
					positions = append(positions, j)
				}
			}
			if len(positions) == 0 && (len(a) > 2 || i > 0) {
				continue
			}
		}
		l, fail := d.openDedicated(r, node.address, dedicatedAllSlots, p.version, "pubsub_query", deadline)
		if fail != nil {
			return fail
		}
		reply, err := l.call(cmd, &budget)
		l.close()
		if err != nil {
			return redis.NewErrorf("ERR PUBSUB query failed or exceeded budget")
		}
		if reply.IsError() {
			return reply
		}
		invalid := func() *redis.Resp { return redis.NewErrorf("ERR invalid PUBSUB response") }
		switch {
		case sub == "NUMPAT":
			if !reply.IsInt() {
				return invalid()
			}
			// 每个模式在全部主库各注册一次，求和会重复。不一致时拒绝给出误导性的计数。
			if patterns != nil && !bytes.Equal(patterns.Value, reply.Value) {
				return redis.NewErrorf("TRYAGAIN inconsistent pattern counts")
			}
			patterns = reply
		case !reply.IsArray():
			return invalid()
		case sub == "HELP":
			out = reply.Array
		case counts:
			if len(reply.Array) != len(positions)*2 {
				return invalid()
			}
			for j, k := range positions {
				key, count := reply.Array[2*j], reply.Array[2*j+1]
				if !key.IsBulkBytes() || !bytes.Equal(key.Value, a[k+2].Value) || !count.IsInt() {
					return invalid()
				}
				out[2*k], out[2*k+1] = key, count
			}
		default:
			for _, v := range reply.Array {
				if !v.IsBulkBytes() {
					return invalid()
				}
				if p.owner[Hash(v.Value)%MaxSlotNum] == i {
					out = append(out, v)
				}
			}
		}
	}
	if !d.queryCurrent(r, p.version) {
		return topologyRetry()
	}
	if patterns != nil {
		return patterns
	}
	if sub == "CHANNELS" || sub == "SHARDCHANNELS" {
		slices.SortFunc(out, func(a, b *redis.Resp) int { return bytes.Compare(a.Value, b.Value) })
	}
	return redis.NewArray(out)
}
