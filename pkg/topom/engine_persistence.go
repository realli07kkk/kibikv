package topom

import (
	stdcontext "context"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func persistenceNumber(info map[string]string, key string) int64 {
	n, e := strconv.ParseInt(info[key], 10, 64)
	if e != nil || n < 0 {
		return -1
	}
	return n
}
func persistenceIdle(info map[string]string) bool {
	return capacityPrimary(info) && info["rdb_bgsave_in_progress"] == "0" && info["aof_rewrite_in_progress"] == "0" && info["aof_rewrite_scheduled"] == "0"
}

// 只对已经确认的当前主节点发送一次。连接中断、主从切换、计数跨越多次均视为结果不确定。
func (s *Topom) runPersistence(ctx stdcontext.Context, action string, g backup.Group, current func() bool) backup.Persistence {
	return s.persistEngine(ctx, action, g, current, nil)
}

func (s *Topom) persistEngine(ctx stdcontext.Context, action string, g backup.Group, current func() bool, gate *snapshotGate) (p backup.Persistence) {
	p.Status = "not_started"
	c, info, status := s.openEngineNode(ctx, engineNode{Group: g.ID, Address: g.Primary, Role: "primary"})
	if c == nil {
		p.Status = status
		return
	}
	defer c.Close()
	defer func() { p.Finished = time.Now().Unix() }()
	rewrite := action == "rewrite"
	cmd, counter, active, last := "BGSAVE", "rdb_saves", "rdb_bgsave_in_progress", "rdb_last_bgsave_status"
	if rewrite {
		cmd, counter, active, last = "BGREWRITEAOF", "aof_rewrites", "aof_rewrite_in_progress", "aof_last_bgrewrite_status"
	}
	runID := info["run_id"]
	p.Generation = capacityGeneration(info)
	p.Before = persistenceNumber(info, counter)
	if p.Before < 0 || !persistenceIdle(info) {
		p.Status = "busy"
		return
	}
	if rewrite && info["aof_enabled"] != "1" {
		p.Status = "aof_disabled"
		return
	}
	if !rewrite {
		v, e := c.Do("CONFIG", "GET", "forkless-policy")
		fields, ok := engineReplyFields(v)
		if e != nil || !ok || fields["forkless-policy"] != "require-fork" {
			p.Status = "fork_policy"
			return
		}
		raw, e := c.Do("LASTSAVE")
		previous, ok := raw.(int64)
		if e != nil || !ok || previous < 1 || persistenceNumber(info, "rdb_last_save_time") != previous {
			p.Status = "lastsave_unavailable"
			return
		}
		p.PreviousSave = previous
	}
	// LASTSAVE 和 RDB AUX ctime 只有秒精度。同秒启动时等到服务端时钟跨秒再发命令。
	for {
		now, e := c.Info()
		if e != nil || now["run_id"] != runID || !persistenceIdle(now) || persistenceNumber(now, counter) != p.Before || rewrite && now["aof_enabled"] != "1" {
			p.Status = "changed"
			return
		}
		p.Start = persistenceNumber(now, "server_time_usec") / 1e6
		if p.Start <= 0 || !rewrite && (persistenceNumber(now, "rdb_last_save_time") != p.PreviousSave || p.PreviousSave > p.Start+1) {
			p.Status = "clock"
			return
		}
		if rewrite || p.Start > p.PreviousSave {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !current() || ctx.Err() != nil {
		return
	}
	if gate != nil && !gate.pauseWrites(ctx, c, runID, &p) {
		p.Status = "pause_unconfirmed"
		return
	}
	result, e := c.Do(cmd)
	p.Status = "unknown"
	if e != nil {
		if redis.IsRedisCommandError(e) {
			p.Status = "rejected"
		}
		return
	}
	message, _ := result.(string)
	if !strings.HasSuffix(message, " started") && !(rewrite && strings.HasSuffix(message, " scheduled")) {
		return
	}
	p.Accepted = true
	if gate != nil && !gate.confirmFork(ctx, c, runID, &p) {
		p.Status = "fork_unconfirmed"
		return
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now, e := c.Info()
		if e != nil || !capacityPrimary(now) || now["run_id"] != runID {
			return
		}
		p.After = persistenceNumber(now, counter)
		if p.After < p.Before || p.After > p.Before+1 {
			return
		}
		if now[active] == "1" || rewrite && now["aof_rewrite_scheduled"] == "1" {
			continue
		}
		if now[active] != "0" || p.After != p.Before+1 {
			return
		}
		if now[last] != "ok" {
			p.Status = "failed"
			return
		}
		if rewrite {
			if now["aof_enabled"] != "1" || now["aof_last_write_status"] != "ok" {
				p.Status = "failed"
				return
			}
		} else {
			raw, e := c.Do("LASTSAVE")
			value, ok := raw.(int64)
			if e != nil || !ok || value <= p.PreviousSave || value < p.Start || value != persistenceNumber(now, "rdb_last_save_time") || now["rdb_last_bgsave_type"] != "fork" {
				return
			}
			p.LastSave = value
		}
		p.Status = "ok"
		return
	}
}

// 文件复制和解码可能耗时很长。若源节点发生重启或又保存过其他快照，不能把文件归入本批。
func (s *Topom) confirmFreshSnapshot(ctx stdcontext.Context, g backup.Group, p *backup.Persistence) bool {
	check, cancel := stdcontext.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c, info, _ := s.openEngineNode(check, engineNode{Group: g.ID, Address: g.Primary, Role: "primary"})
	if c == nil {
		return false
	}
	defer c.Close()
	return p != nil && p.Generation != "" && p.Generation == capacityGeneration(info) && p.After == persistenceNumber(info, "rdb_saves") &&
		p.LastSave == persistenceNumber(info, "rdb_last_save_time") && info["rdb_bgsave_in_progress"] == "0" && info["rdb_last_bgsave_status"] == "ok"
}
