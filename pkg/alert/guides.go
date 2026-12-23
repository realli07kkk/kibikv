package alert

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Links 仅由管理员配置。三项独立可选，生成链接不访问目标。
type Links struct {
	Docs, Console, Grafana string
}

func (l Links) Validate() error {
	for _, raw := range []string{l.Docs, l.Console, l.Grafana} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || len(raw) > 320 || u.Scheme != "https" && u.Scheme != "http" ||
			u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\ \t\r\n") ||
			strings.ContainsAny(u.Path, "\\\r\n\t") || strings.Contains("/"+u.Path+"/", "/../") {
			return errors.New("expected a public HTTP(S) base URL without credentials, query or fragment")
		}
	}
	return nil
}

// Guide 由响应和通知临时附加，绝不把部署 URL 或旧面板号写进本地状态。
type Guide struct {
	Title     string `json:"title"`
	Advice    string `json:"advice"`
	Manual    string `json:"manual"`
	Page      string `json:"page"`
	Unit      string `json:"unit,omitempty"`
	Condition string `json:"condition,omitempty"`
	Docs      string `json:"docs,omitempty"`
	Console   string `json:"console,omitempty"`
	Grafana   string `json:"grafana,omitempty"`
}

type panelRef struct {
	UID   string `json:"uid"`
	Panel int    `json:"panel"`
	Unit  string `json:"unit"`
}

//go:embed guides.json
var guideData []byte

//go:embed panels_gen.json
var panelData []byte

var guides map[string]Guide
var panels map[string]panelRef

func init() {
	if err := json.Unmarshal(guideData, &guides); err != nil {
		panic(err)
	}
	if err := json.Unmarshal(panelData, &panels); err != nil {
		panic(err)
	}
}

func (l Links) guide(product string, a Incident, at int64, rule *Rule) *Guide {
	if a.Metric == "" {
		return nil
	}
	scope, resource, _ := strings.Cut(a.Resource, "/")
	key := scope + "." + a.Metric
	// 事件没有活动实例，资源前缀可能与指标类相同。
	if a.ID == 0 {
		key = "event." + a.Metric
	}
	g, ok := guides[key]
	if !ok {
		g = Guide{Title: "自定义告警", Advice: "核对规则、采样覆盖与最近变更，先确认实际业务影响。", Manual: "monitoring", Page: "overview/alerts"}
	}
	if scope == "group" && g.Page == "groups" {
		if id, err := strconv.Atoi(resource); err == nil && id > 0 {
			g.Page += "/" + strconv.Itoa(id)
		}
	}
	if l.Console != "" {
		g.Console = strings.TrimRight(l.Console, "/") + "/#/" + url.PathEscape(product) + "/" + g.Page
	}
	if l.Docs != "" {
		g.Docs = strings.TrimRight(l.Docs, "/") + "/docs/troubleshooting/" + g.Manual + "/"
	}
	if rule != nil && rule.Event == "" {
		op := map[string]string{"gt": ">", "ge": "≥", "lt": "<", "le": "≤", "eq": "="}[rule.Op]
		g.Condition = fmt.Sprintf("%s %s %g", rule.Metric, op, rule.Threshold)
		if rule.For != 0 {
			g.Condition += fmt.Sprintf("，持续 %d 秒", rule.For)
		}
	}
	if p, ok := panels[key]; ok {
		g.Unit = p.Unit
		if l.Grafana != "" && at > 0 {
			// 在首次异常前留五分钟基线。历史链接对齐该条记录，不使用点击时刻。
			start := at
			if a.Since > 0 && a.Since <= at {
				start = a.Since
			}
			q := url.Values{"from": {strconv.FormatInt(max(0, start-300)*1000, 10)},
				"to": {strconv.FormatInt((at+60)*1000, 10)}, "var-product": {product},
				"viewPanel": {strconv.Itoa(p.Panel)}}
			if scope != "cluster" {
				q.Set("var-"+scope, resource)
			}
			g.Grafana = strings.TrimRight(l.Grafana, "/") + "/d/" + p.UID + "?" + q.Encode()
		}
	}
	return &g
}

func (g *Guide) message() string {
	if g == nil {
		return ""
	}
	lines := []string{g.Title}
	if g.Condition != "" {
		lines = append(lines, "规则 "+g.Condition)
	}
	lines = append(lines, g.Advice)
	for _, entry := range []struct{ name, link string }{{"故障窗口", g.Grafana}, {"控制台", g.Console}, {"排障手册", g.Docs}} {
		if entry.link != "" {
			lines = append(lines, entry.name+" "+entry.link)
		}
	}
	return "\n" + strings.Join(lines, "\n")
}
