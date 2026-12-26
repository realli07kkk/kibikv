package main

var conditionText = map[string]string{
	placementOK:          "已有完整放置方案，仍须取得预留和管理锁。",
	placementFull:        "本轮资源和候选范围内无解。请核对剩余容量和维护范围。",
	placementBusy:        "恢复名额占满。请等待已有接管结束。",
	placementLimit:       "搜索预算用尽，尚无结论。请核对布局。",
	placementUnavailable: "候选信息不全。请先恢复探测。",
	placementStale:       "试排依据已变化。请等待重新核对。",
}
