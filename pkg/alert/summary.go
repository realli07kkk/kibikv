package alert

// Summary 供巡检使用，只返回计数和最新外发记录，不暴露规则、地址或渠道名称。
type Summary struct {
	Status       string `json:"status"`
	EnabledRules int    `json:"enabled_rules"`
	WithChannels int    `json:"with_channels"`
	Firing       int    `json:"firing"`
	Missing      int    `json:"missing"`
	EvaluatedAt  int64  `json:"evaluated_at"`
	Delivery     string `json:"delivery,omitempty"`
	RecordAt     int64  `json:"record_at,omitempty"`
	Dropped      int64  `json:"dropped"`
}

func (e *Engine) Summary() Summary {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Summary{Status: "ready", EvaluatedAt: e.last, Dropped: e.state.Dropped}
	if e.degraded {
		s.Status = "storage_error"
	}
	for _, r := range e.state.Rules {
		if !r.Disabled {
			s.EnabledRules++
			if len(r.Channels) > 0 {
				s.WithChannels++
			}
		}
	}
	for _, a := range e.state.Active {
		if a.Fired > 0 {
			s.Firing++
			if a.Missing {
				s.Missing++
			}
		}
	}
	for i := len(e.state.History) - 1; i >= 0; i-- {
		r := e.state.History[i]
		switch r.Delivery {
		case "queued", "sent", "failed", "partial", "dropped", "unknown":
			s.Delivery = r.Delivery
			s.RecordAt = r.At
			return s
		}
	}
	return s
}

// NotificationStats 不等待告警状态落盘。计数按本轮引擎启动累计。
func (e *Engine) NotificationStats() (queued int, failed, dropped int64) {
	return len(e.queue), e.failedNotifications.Load(), e.fullQueue.Load()
}
