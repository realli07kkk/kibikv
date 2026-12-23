package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/sharding"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// 只探测清单内的 Proxy 业务端口，不依赖 Dashboard、etcd 或 OTel。键名不可由响应指定。
type canary struct {
	Group    int    `json:"group"`
	Slot     int    `json:"slot"`
	Key      string `json:"key"`
	Expected string `json:"expected"`
}

type probeInventory struct {
	Product  string   `json:"product"`
	Entries  []string `json:"entries"`
	Canaries []canary `json:"canaries"`
	Etcd     []string `json:"etcd"`
	Hosts    []string `json:"hosts"`
}

func (l *planLayout) canaries(p clusterPlan) probeInventory {
	u := probeInventory{Product: p.Product, Entries: slices.Sorted(maps.Keys(l.proxies))}
	// 每个实际持有 slot 的组一个固定标签。保持对无 slot 扩容组和隔离恢复目标的区分。
	byGroup := map[int]canary{}
	for i := 0; i < 65536 && len(byGroup) < len(l.groups); i++ {
		key := "__kibikv_probe__:" + p.Product + ":{" + strconv.Itoa(i) + "}"
		slot := sharding.Slot([]byte(key))
		gid := l.owners[slot]
		if _, ok := byGroup[gid]; ok || gid == 0 {
			continue
		}
		byGroup[gid] = canary{gid, slot, key, "v1:" + p.Product + ":" + strconv.Itoa(slot)}
	}
	for _, gid := range l.owners {
		if _, ok := byGroup[gid]; !ok {
			return probeInventory{}
		}
	}
	for _, gid := range sortedGroupIDs(l.groups) {
		if c, ok := byGroup[gid]; ok {
			u.Canaries = append(u.Canaries, c)
		}
	}
	for _, h := range p.Hosts {
		// 与入口使用相同的规范 IP，避免展开的 IPv6 产生两套标签。
		ip, err := netip.ParseAddr(h.IP)
		if err != nil {
			return probeInventory{}
		}
		u.Hosts = append(u.Hosts, ip.String())
		if h.Etcd != 0 {
			u.Etcd = append(u.Etcd, ip.String())
		}
	}
	return u
}

type probeSample struct {
	Entry    string `json:"entry"`
	Group    int    `json:"group"`
	Start    int64  `json:"started_ms"`
	End      int64  `json:"finished_ms"`
	Duration int64  `json:"duration_us"`
	Status   string `json:"status"`
}

func probeOnce(parent context.Context, entry string, c canary, auth redis.RedisAuthIdentity, timeout time.Duration) (s probeSample) {
	start := time.Now()
	s = probeSample{Entry: entry, Group: c.Group, Start: start.UnixMilli(), Status: "unknown"}
	defer func() {
		end := time.Now()
		s.End, s.Duration = end.UnixMilli(), end.Sub(start).Microseconds()
	}()
	if parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	client, err := redis.NewClientWithContext(ctx, entry, auth, timeout)
	if err == nil {
		defer client.Close()
		var result any
		result, err = client.Do("GET", c.Key)
		if err == nil {
			value, ok := result.(string)
			switch {
			case result == nil:
				s.Status = "missing"
			case ok && value == c.Expected:
				s.Status = "ok"
			default:
				s.Status = "mismatch"
			}
			return
		}
	}
	if parent.Err() != nil {
		s.Status = "unknown"
	} else if ctx.Err() != nil || time.Since(start) >= timeout {
		s.Status = "timeout"
	} else {
		s.Status = "error"
	}
	return
}

func probeAll(u probeInventory, auth redis.RedisAuthIdentity) []probeSample {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	n := len(u.Entries) * len(u.Canaries)
	out := make([]probeSample, n)
	work := make(chan int, n)
	for i := range n {
		work <- i
	}
	close(work)
	var wg sync.WaitGroup
	for range min(n, 4) {
		wg.Go(func() {
			for i := range work {
				out[i] = probeOnce(ctx, u.Entries[i%len(u.Entries)], u.Canaries[i/len(u.Entries)], auth, 2*time.Second)
			}
		})
	}
	wg.Wait()
	return out
}

// 缺少执行预算时只报覆盖和时间，不合成延迟或业务失败样本。
func probeMetrics(w io.Writer, product string, rows []probeSample) error {
	buf := bufio.NewWriter(w)
	for _, s := range rows {
		labels := fmt.Sprintf(`{product=%q,entry=%q,group="%d"}`, product, s.Entry, s.Group)
		observed, success := 1, 0
		if s.Status == "unknown" {
			observed = 0
		}
		if s.Status == "ok" {
			success = 1
		}
		fmt.Fprintf(buf, "kibikv_probe_timestamp_seconds%s %.3f\nkibikv_probe_observed%s %d\n", labels, float64(s.End)/1000, labels, observed)
		if observed != 0 {
			fmt.Fprintf(buf, "kibikv_probe_success%s %d\nkibikv_probe_duration_seconds%s %.6f\n", labels, success, labels, float64(s.Duration)/1e6)
		}
	}
	return buf.Flush()
}

func runProbe(cfg *adminConfig, w, diag io.Writer) int {
	p, ok := readClusterPlan(cfg.ClusterPlan.Value)
	report := &planReport{Passed: true}
	l := p.validate(report)
	if !ok || !report.Passed || len(l.proxies) == 0 || len(p.Product) > 128 {
		fmt.Fprintln(diag, "请检查清单、入口和产品名长度（最多 128 字节），隔离恢复目标禁止业务探测")
		return 2
	}
	u := l.canaries(p)
	if len(u.Canaries) == 0 || len(u.Entries)*len(u.Canaries) > 256 {
		fmt.Fprintln(diag, "每轮需要 1–256 个入口与持有 slot 的组组合")
		return 2
	}
	if cfg.Probe.Value == "keys" {
		if json.NewEncoder(w).Encode(u) != nil {
			return 2
		}
		return 0
	}
	auth := redis.RedisAuthIdentity{Username: os.Getenv("KIBIKV_PROBE_USER"), Password: os.Getenv("KIBIKV_PROBE_PASSWORD"),
		TLS: tlsconfig.NewPeer(os.Getenv("KIBIKV_PROBE_CA"), os.Getenv("KIBIKV_PROBE_CERT"), os.Getenv("KIBIKV_PROBE_KEY"))}
	if auth.Validate() != nil {
		fmt.Fprintln(diag, "请核对探测专用账号、口令及 TLS 配置")
		return 2
	}
	rows := probeAll(u, auth)
	var err error
	if cfg.Probe.Value == "sample" {
		err = json.NewEncoder(w).Encode(struct {
			Product string        `json:"product"`
			Samples []probeSample `json:"samples"`
		}{u.Product, rows})
	} else {
		err = probeMetrics(w, u.Product, rows)
	}
	if err != nil {
		return 2
	}
	for _, s := range rows {
		if s.Status != "ok" {
			return 1
		}
	}
	return 0
}
