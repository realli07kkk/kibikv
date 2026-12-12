package topom

import (
	"time"

	rdbmodel "github.com/hdt3213/rdb/model"
)

// 单任务保留预算内的前缀汇总。联合分析须先合并再取 TopN，避免局部排名漏掉大前缀。
type rdbProfile struct {
	at       time.Time
	ttl      [7]RDBAnalysisSummary
	longest  map[string]rdbElement
	prefixes []RDBAnalysisSummary
}

type rdbElement struct {
	Group  int    `json:"group"`
	DB     int    `json:"db"`
	Key    string `json:"key"`
	Type   string `json:"type"`
	Length int    `json:"length"`
}

func newRDBProfile(at time.Time) *rdbProfile {
	p := &rdbProfile{at: at, longest: map[string]rdbElement{}}
	for i, name := range []string{"persistent", "expired", "1h", "1d", "7d", "30d", "later"} {
		p.ttl[i].Name = name
	}
	return p
}

func (p *rdbProfile) add(o rdbmodel.RedisObject, e RDBAnalysisKeyEntry) {
	bucket := 0
	if expiry := o.GetExpiration(); expiry != nil {
		d := expiry.Sub(p.at)
		switch {
		case d <= 0:
			bucket = 1
		case d <= time.Hour:
			bucket = 2
		case d <= 24*time.Hour:
			bucket = 3
		case d <= 7*24*time.Hour:
			bucket = 4
		case d <= 30*24*time.Hour:
			bucket = 5
		default:
			bucket = 6
		}
	}
	p.ttl[bucket].KeyCount++
	p.ttl[bucket].Size += e.Size
	if n := longestRDBElement(o); n >= 0 {
		p.consider(rdbElement{DB: e.DB, Key: e.Key, Type: e.Type, Length: n})
	}
}

func (p *rdbProfile) consider(e rdbElement) {
	if prev, ok := p.longest[e.Type]; !ok || prev.Length < e.Length || prev.Length == e.Length && prev.Key > e.Key {
		p.longest[e.Type] = e
	}
}

// 只记录长度和所属键。复合对象的字段名和字段值分别计长，永不保留字段内容。
func longestRDBElement(o rdbmodel.RedisObject) int {
	n := -1
	fields := func(m map[string][]byte) {
		for k, v := range m {
			n = max(n, len(k), len(v))
		}
	}
	switch o := o.(type) {
	case *rdbmodel.StringObject:
		n = len(o.Value)
	case *rdbmodel.ListObject:
		for _, v := range o.Values {
			n = max(n, len(v))
		}
	case *rdbmodel.SetObject:
		for _, v := range o.Members {
			n = max(n, len(v))
		}
	case *rdbmodel.ZSetObject:
		for _, e := range o.Entries {
			if e != nil {
				n = max(n, len(e.Member))
			}
		}
	case *rdbmodel.HashObject:
		fields(o.Hash)
	case *rdbmodel.PathHashObject:
		for path, m := range o.Paths {
			n = max(n, len(path))
			fields(m)
		}
	case *rdbmodel.StreamObject:
		for _, e := range o.Entries {
			if e == nil {
				continue
			}
			for _, msg := range e.Msgs {
				if msg != nil && !msg.Deleted {
					for k, v := range msg.Fields {
						n = max(n, len(k), len(v))
					}
				}
			}
		}
	}
	return n
}
