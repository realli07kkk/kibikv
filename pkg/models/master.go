package models

const (
	MasterSentinel  = "sentinel"
	MasterPromotion = "promotion"
)

type MasterCandidate struct {
	Addr     string         `json:"address"`
	Evidence MasterEvidence `json:"evidence"`
}

// MasterEvidence 只描述组主库。Epoch 来自 Sentinel 的 config-epoch，允许为 0。
// Generation 仅在明确移除监控且物理升主已核实后推进，保留旧选举的下界。
// 两者均与 Dashboard 的下发任期和序号无关。零值兼容不传证据的旧版本。
type MasterEvidence struct {
	Source     string `json:"source"`
	Epoch      int64  `json:"epoch"`
	Generation uint64 `json:"generation,omitempty"`
}

func (e MasterEvidence) Valid() bool {
	return e == (MasterEvidence{}) || e.Epoch >= 0 && (e.Source == MasterSentinel || e.Source == MasterPromotion && e.Generation > 0)
}

func (e MasterEvidence) Election(epoch int64) MasterEvidence {
	return MasterEvidence{Source: MasterSentinel, Epoch: epoch, Generation: e.Generation}
}

func (e MasterEvidence) Promotion() MasterEvidence {
	return MasterEvidence{Source: MasterPromotion, Epoch: e.Epoch, Generation: e.Generation + 1}
}

// 同代际冲突或监控重建后迟到的旧报告均不得移动主库。
func (e MasterEvidence) Supersedes(old MasterEvidence) bool {
	if !e.Valid() || e.Source == "" {
		return false
	}
	if old.Source == "" {
		return true
	}
	if e.Generation != old.Generation {
		return e.Generation > old.Generation && e.Epoch >= old.Epoch
	}
	return e.Source == MasterSentinel && e.Epoch > old.Epoch
}

// ValidMasterState 接受没有选举字段的历史记录。待应用的候选必须仍属于该组，
// 且来自同一提升代次内的更新选举。恢复时不能据损坏的记录向另一地址切主。
func (g *Group) ValidMasterState() bool {
	if !g.Master.Valid() || g.MasterPending && (g.Master.Source == "" || len(g.Servers) == 0) {
		return false
	}
	e := g.Election
	if e == nil {
		return true
	}
	if e.Addr == "" || e.Evidence.Source != MasterSentinel || e.Evidence.Generation != g.Master.Generation ||
		!e.Evidence.Supersedes(g.Master) || g.Promoting.State != ActionNothing || g.PitrJobID != "" {
		return false
	}
	for i, node := range g.Servers {
		if node != nil && node.Addr == e.Addr {
			return i > 0
		}
	}
	return false
}
