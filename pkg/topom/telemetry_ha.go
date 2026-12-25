package topom

import (
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

type failoverMetrics struct {
	detection, election, notElected telemetry.Durations
	subscriptionErrors              atomic.Int64
	routes                          [routeKindCount][2]telemetry.Durations
	// 仅拓扑写路径访问。按分组和 Sentinel 配置版本关联重试，不把同地址的首次同步算成主库切换。
	switched map[int]models.MasterEvidence
}

const (
	routePromotion = iota
	routePlanned
	routeSentinel
	routeHADeferred
	routeHARetained
	routeKindCount
)

func (f *failoverMetrics) observe(stage string, d time.Duration) {
	switch stage {
	case "detection":
		f.detection.Observe(d)
	case "election":
		f.election.Observe(d)
	case "not_elected":
		f.notElected.Observe(d)
	}
}

func (f *failoverMetrics) collect(m *telemetry.Snapshot) {
	source := attribute.String("source", "sentinel")
	m.Counter("kibikv_ha_subscription_failures_total", f.subscriptionErrors.Load(), source)
	m.Durations("kibikv_ha_failure_detection_duration_seconds", &f.detection, source)
	m.Durations("kibikv_ha_election_duration_seconds", &f.election, source, attribute.Bool("success", true))
	m.Durations("kibikv_ha_election_duration_seconds", &f.notElected, source, attribute.Bool("success", false))
	for i, kind := range [routeKindCount]string{"promotion", "planned", "sentinel", "ha_deferred", "ha_retained"} {
		for result := range f.routes[i] {
			m.Durations("kibikv_ha_route_convergence_duration_seconds", &f.routes[i][result], attribute.String("source", kind), attribute.Bool("success", result == 0))
		}
	}
}

func (f *failoverMetrics) switchedMaster(g *models.Group) {
	if f.switched == nil {
		f.switched = make(map[int]models.MasterEvidence)
	}
	f.switched[g.Id] = g.Master
}

func (s *Topom) publishSentinelRoutes(c *context, slots []*models.SlotMapping, gids []int) error {
	for _, gid := range gids {
		if version, ok := s.observations.failover.switched[gid]; ok && c.group[gid] != nil && c.group[gid].Master == version {
			return s.publishFailoverRoutes(routeSentinel, c, slots)
		}
	}
	return s.resyncSlotMappings(c, slots...)
}

// 只计最终路由下发，排除 slot 锁、空路由和无代理时的空操作。失败保留单次尝试耗时。
func (s *Topom) publishFailoverRoutes(kind int, c *context, slots []*models.SlotMapping) error {
	if !s.otel.MetricsEnabled() || len(slots) == 0 || len(c.proxy) == 0 {
		return s.resyncSlotMappings(c, slots...)
	}
	start := time.Now()
	if kind == routePromotion && len(c.stopped) != 0 {
		kind = routeHADeferred
	}
	err := s.resyncSlotMappings(c, slots...)
	i := 0
	if err != nil {
		i = 1
	}
	s.observations.failover.routes[kind][i].Observe(time.Since(start))
	return err
}
