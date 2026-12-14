package topom

import (
	stdcontext "context"
	"strconv"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

const (
	snapshotPrepared = iota
	snapshotPaused
	snapshotForked
	snapshotConfirmed
	snapshotPhases
)

// 每个主库保留一条已核过身份的连接。参与者提前退出时取消整批，等待者均可退出。
type snapshotGate struct {
	pause   time.Duration
	ready   chan string
	proceed [snapshotPhases]chan struct{}
}

func (g *snapshotGate) arrive(ctx stdcontext.Context, phase int, generation string) bool {
	select {
	case g.ready <- generation:
	case <-ctx.Done():
		return false
	}
	select {
	case <-g.proceed[phase]:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// 只有全部主库都进入暂停后才发 BGSAVE。最后一次核验也必须落在共同的单调时钟预算内。
func (g *snapshotGate) coordinate(ctx stdcontext.Context, count int, current func() bool) *backup.SnapshotWindow {
	var start time.Time
	// 维护超时可达数小时，不能在节点时钟异常或握手迟滞时长期占用拓扑写锁。
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	window := &backup.SnapshotWindow{PauseMS: g.pause.Milliseconds()}
	for phase := range snapshotPhases {
		seen := make(map[string]bool, count)
		for range count {
			select {
			case generation := <-g.ready:
				if generation == "" || seen[generation] {
					return nil
				}
				seen[generation] = true
			case <-ctx.Done():
				return nil
			case <-deadline.C:
				return nil
			}
		}
		if !current() || ctx.Err() != nil {
			return nil
		}
		if phase == snapshotPrepared {
			start = time.Now()
			window.StartMS = start.UnixMilli()
			deadline.Reset(g.pause)
		}
		window.ElapsedMS = time.Since(start).Milliseconds()
		if window.ElapsedMS >= window.PauseMS {
			return nil
		}
		close(g.proceed[phase])
	}
	return window
}

func (s *Topom) coordinatedSnapshot(parent stdcontext.Context, t backup.Topology, pause time.Duration, current func() bool) ([]backup.Persistence, *backup.SnapshotWindow, string) {
	if !s.config.BackupCoordinatedEnabled || len(t.Groups) == 0 || len(t.Groups) > s.config.BackupCoordinatedMaxGroups || pause != s.config.BackupCoordinatedPause.Duration() {
		return nil, nil, "coordination"
	}
	if !s.topoWriteMu.TryLock() {
		return nil, nil, "topology_busy"
	}
	if !s.groupsReadyForSnapshot(t) || !current() {
		s.topoWriteMu.Unlock()
		return nil, nil, "topology"
	}
	gate := &snapshotGate{pause: pause, ready: make(chan string)}
	for i := range gate.proceed {
		gate.proceed[i] = make(chan struct{})
	}
	ctx, cancel := stdcontext.WithCancel(parent)
	defer cancel()
	var wg sync.WaitGroup
	results := make([]backup.Persistence, len(t.Groups))
	for i, group := range t.Groups {
		wg.Go(func() {
			results[i] = s.persistEngine(ctx, "snapshot", group, current, gate)
			if results[i].Status != "ok" {
				cancel()
			}
		})
	}
	window := gate.coordinate(ctx, len(results), current)
	if window == nil {
		cancel()
	}
	// 窗口只覆盖写暂停与 fork 确认。子进程完成和文件复制继续校验拓扑，无需阻塞拓扑管理。
	s.topoWriteMu.Unlock()
	wg.Wait()
	if window == nil || ctx.Err() != nil {
		return results, nil, "coordination"
	}
	return results, window, ""
}

func (s *Topom) groupsReadyForSnapshot(t backup.Topology) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, e := s.newContext()
	if e != nil || c.checkProxyRouting() != nil {
		return false
	}
	for _, g := range t.Groups {
		if c.getGroupMaster(g.ID) != g.Primary || s.checkGroupAvailable(g.ID) != nil {
			return false
		}
		for _, x := range c.group[g.ID].Servers {
			if x.Action.State == models.ActionSyncing || x.Action.State == models.ActionPending {
				return false
			}
		}
	}
	return true
}

func pausedSnapshot(info map[string]string, runID string, pause time.Duration) bool {
	left := persistenceNumber(info, "paused_timeout_milliseconds")
	return capacityPrimary(info) && info["run_id"] == runID && info["master_failover_state"] == "no-failover" &&
		info["paused_actions"] == "write" && info["paused_reason"] == "client_pause" && left > 0 && left <= pause.Milliseconds()
}

func (g *snapshotGate) pauseWrites(ctx stdcontext.Context, c *redis.Client, runID string, p *backup.Persistence) bool {
	info, e := c.Info()
	if e != nil || info["valkey_version"] != embeddedValkeyVersion || !persistenceIdle(info) || info["run_id"] != runID ||
		info["paused_actions"] != "none" || info["master_failover_state"] != "no-failover" || persistenceNumber(info, "rdb_saves") != p.Before ||
		!g.arrive(ctx, snapshotPrepared, p.Generation) {
		return false
	}
	// 不发 UNPAUSE。由各节点分别到期，不能提前解除其他操作者的暂停。
	if result, e := c.Do("CLIENT", "PAUSE", g.pause.Milliseconds(), "WRITE"); e != nil || result != "OK" {
		return false
	}
	now, e := c.Info()
	if e != nil || !pausedSnapshot(now, runID, g.pause) || !persistenceIdle(now) ||
		persistenceNumber(now, "rdb_saves") != p.Before || persistenceNumber(now, "rdb_last_save_time") != p.PreviousSave {
		return false
	}
	offset := persistenceNumber(now, "master_repl_offset")
	p.Start = persistenceNumber(now, "server_time_usec") / 1e6
	if offset < 0 || p.Start <= p.PreviousSave {
		return false
	}
	p.PausedOffset = strconv.FormatInt(offset, 10)
	return g.arrive(ctx, snapshotPaused, p.Generation)
}

func (g *snapshotGate) confirmFork(ctx stdcontext.Context, c *redis.Client, runID string, p *backup.Persistence) bool {
	if !g.arrive(ctx, snapshotForked, p.Generation) {
		return false
	}
	now, e := c.Info()
	if e != nil || !pausedSnapshot(now, runID, g.pause) || now["master_repl_offset"] != p.PausedOffset ||
		persistenceNumber(now, "rdb_saves") != p.Before+1 {
		return false
	}
	p.PauseRemainingMS = persistenceNumber(now, "paused_timeout_milliseconds")
	return g.arrive(ctx, snapshotConfirmed, p.Generation)
}
