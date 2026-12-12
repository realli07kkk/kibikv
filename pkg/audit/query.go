package audit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Query struct {
	Before, Kind, User, Operation, IP, KeyID, Outcome string
	From, To                                          int64
	DB                                                int
	Limit                                             int
}
type Page struct {
	Records    []Record `json:"records"`
	Next       string   `json:"next,omitempty"`
	Incomplete bool     `json:"incomplete"`
}
type Source struct {
	Status
	Node      string `json:"node"`
	Token     string `json:"token,omitempty"`
	State     string `json:"state"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}
type Result struct {
	Page
	Sources []Source `json:"sources"`
}

func Parse(params url.Values) (Query, error) {
	q := Query{Before: params.Get("before"), Kind: params.Get("kind"), User: params.Get("user"), Operation: params.Get("operation"), IP: params.Get("ip"), KeyID: params.Get("key_id"), Outcome: params.Get("outcome"), DB: -1, Limit: 100}
	if q.Before != "" && !segmentName.MatchString(q.Before+".jsonl") || q.Kind != "" && q.Kind != "admin" && q.Kind != "request" || len(q.User) > 256 || len(q.Operation) > 256 || len(q.KeyID) > 64 || len(q.IP) > 64 || len(q.Outcome) > 32 {
		return Query{}, fmt.Errorf("invalid audit filters")
	}
	var err error
	if v := params.Get("db"); v != "" {
		q.DB, err = strconv.Atoi(v)
		if err != nil || q.DB < 0 || q.DB > 1<<31-1 {
			return Query{}, fmt.Errorf("invalid audit database")
		}
	}
	if v := params.Get("limit"); v != "" {
		q.Limit, err = strconv.Atoi(v)
		if err != nil || q.Limit < 1 || q.Limit > 256 {
			return Query{}, fmt.Errorf("invalid audit limit")
		}
	}
	for k, out := range map[string]*int64{"from": &q.From, "to": &q.To} {
		if v := params.Get(k); v != "" {
			*out, err = strconv.ParseInt(v, 10, 64)
			if err != nil || *out < 0 {
				return Query{}, fmt.Errorf("invalid audit timestamp")
			}
		}
	}
	if q.To != 0 && q.To < q.From {
		return Query{}, fmt.Errorf("invalid audit range")
	}
	return q, nil
}
func (q Query) Params() string {
	v := url.Values{"before": {q.Before}, "kind": {q.Kind}, "user": {q.User}, "operation": {q.Operation}, "ip": {q.IP}, "key_id": {q.KeyID}, "outcome": {q.Outcome}, "limit": {strconv.Itoa(q.Limit)}, "from": {strconv.FormatInt(q.From, 10)}, "to": {strconv.FormatInt(q.To, 10)}}
	if q.DB >= 0 {
		v.Set("db", strconv.Itoa(q.DB))
	}
	return v.Encode()
}
func (q Query) match(r Record) bool {
	return (q.Before == "" || r.ID < q.Before) && r.At >= q.From && (q.To == 0 || r.At <= q.To) && (q.Kind == "" || r.Kind == q.Kind) && (q.User == "" || q.User == r.User) && (q.Operation == "" || strings.EqualFold(q.Operation, r.Operation)) && (q.IP == "" || q.IP == r.IP) && (q.KeyID == "" || q.KeyID == r.KeyID) && (q.Outcome == "" || q.Outcome == r.Outcome) && (q.DB < 0 || q.DB == int(r.DB))
}

// 只读取该进程管理的常规文件，边界跨越轮转、并发追加或损坏行时显式标记。
func (l *Log) read(name string) ([]byte, error) {
	path := filepath.Join(l.dir, name)
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("missing audit segment")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	const max = 16 << 20
	st, err := f.Stat()
	if err != nil || !os.SameFile(st, info) || info.Size() > max {
		return nil, fmt.Errorf("invalid audit segment")
	}
	b := make([]byte, info.Size())
	if _, err := io.ReadFull(f, b); err != nil {
		return nil, err
	}
	return b, nil
}
func (l *Log) Query(ctx context.Context, q Query) Page {
	var p Page
	if l == nil {
		return p
	}
	if !l.queryMu.TryLock() {
		p.Incomplete = true
		return p
	}
	defer l.queryMu.Unlock()
	names, err := l.files()
	if err != nil {
		p.Incomplete = true
		return p
	}
	q.From = max(q.From, time.Now().Add(-time.Duration(l.cfg.AuditDays)*24*time.Hour).UnixMilli())
	scanned := 0
	for i, name := range names {
		first := strings.TrimSuffix(name, ".jsonl")
		if q.Before != "" && first >= q.Before {
			continue
		}
		b, e := l.read(name)
		if e != nil {
			p.Incomplete = true
			continue
		}
		scanned += len(b)
		b = bytes.TrimSuffix(b, []byte{'\n'})
		for len(b) > 0 {
			if ctx.Err() != nil {
				p.Incomplete = true
				return p
			}
			j := bytes.LastIndexByte(b, '\n')
			line := b[j+1:]
			b = b[:max(0, j)]
			var r Record
			if len(line) > 16384 || json.Unmarshal(line, &r) != nil || !segmentName.MatchString(r.ID+".jsonl") || r.Product != l.product || r.Node != l.node {
				p.Incomplete = true
				continue
			}
			if q.match(r) {
				p.Records = append(p.Records, r)
				if len(p.Records) >= q.Limit {
					if len(b) > 0 || i < len(names)-1 {
						p.Next = r.ID
					}
					return p
				}
			}
		}
		if scanned >= 16<<20 && i < len(names)-1 {
			p.Next = first
			break
		}
	}
	return p
}

// 合并时以最浅的检索边界为准，避免一个节点先翻页导致另一节点漏数。
func (p *Page) Merge(v Page, limit int) {
	p.Incomplete = p.Incomplete || v.Incomplete
	p.Next = max(p.Next, v.Next)
	p.Records = append(p.Records, v.Records...)
	slices.SortFunc(p.Records, func(a, b Record) int { return cmp.Compare(b.ID, a.ID) })
	if len(p.Records) > limit {
		p.Next = max(p.Next, p.Records[limit-1].ID)
	}
	p.Records = slices.DeleteFunc(p.Records, func(r Record) bool { return r.ID < p.Next })
}
func Write(w http.ResponseWriter, v Result, export bool) {
	w.Header().Set("Cache-Control", "no-store")
	if export {
		w.Header().Set("X-Codis-Audit-Incomplete", strconv.FormatBool(v.Incomplete))
		w.Header().Set("X-Codis-Audit-Next", v.Next)
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=kibikv-audit.jsonl")
		enc := json.NewEncoder(w)
		for _, r := range v.Records {
			if enc.Encode(r) != nil {
				return
			}
		}
	} else {
		_ = json.NewEncoder(w).Encode(v)
	}
}
