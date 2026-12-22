package telemetry

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils"
)

// 以进程自己的用户态和内核态 CPU 时间作差，排除已退出的子进程。
type processSample struct {
	at  time.Time
	cpu time.Duration
}

func (p *processSample) collect(m *Snapshot) {
	usage, err := utils.GetUsage()
	if err != nil {
		return
	}
	total := usage.Utime + usage.Stime
	m.Counter("kibikv_process_cpu_microseconds_total", total.Microseconds())
	if !p.at.IsZero() && m.now.After(p.at) && total >= p.cpu {
		m.Gauge("kibikv_process_cpu_cores", float64(total-p.cpu)/float64(m.now.Sub(p.at)))
	}
	p.cpu, p.at = total, m.now
	if n := residentBytes(usage); n > 0 {
		m.Gauge("kibikv_process_rss_bytes", float64(n))
	}
}
