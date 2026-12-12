// Package audit 只接收结构化的公开元数据，不接收请求参数或完整异常。
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/bytesize"
)

type Settings struct {
	AuditEnabled   bool           `toml:"audit_enabled" json:"audit_enabled"`
	AuditDirectory string         `toml:"audit_directory" json:"-"`
	AuditFileBytes bytesize.Int64 `toml:"audit_file_bytes" json:"audit_file_bytes"`
	AuditKeepFiles int            `toml:"audit_keep_files" json:"audit_keep_files"`
	AuditDays      int            `toml:"audit_days" json:"audit_days"`
	AuditQueue     int            `toml:"audit_queue" json:"audit_queue"`
}

func (c Settings) ValidateAudit() error {
	if !c.AuditEnabled {
		return nil
	}
	if strings.TrimSpace(c.AuditDirectory) == "" || c.AuditFileBytes.Int64() < 1<<20 || c.AuditFileBytes.Int64() > 16<<20 || c.AuditKeepFiles < 1 || c.AuditKeepFiles > 64 || c.AuditDays < 1 || c.AuditDays > 365 || c.AuditQueue < 64 || c.AuditQueue > 65536 {
		return fmt.Errorf("invalid audit storage, retention or queue")
	}
	return nil
}

type Record struct {
	ID        string `json:"id"`
	At        int64  `json:"at_ms"`
	Product   string `json:"product"`
	Node      string `json:"node"`
	Kind      string `json:"kind"`
	User      string `json:"user"`
	IP        string `json:"ip,omitempty"`
	ClientID  int64  `json:"client_id,string,omitempty"`
	DB        int32  `json:"db"`
	Operation string `json:"operation"`
	Write     bool   `json:"write,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	KeyCount  int    `json:"key_count,omitempty"`
	Slot      int    `json:"slot"`
	Outcome   string `json:"outcome"`
	Code      string `json:"code,omitempty"`
	Duration  int64  `json:"duration_us"`
	Before    string `json:"before,omitempty"`
	After     string `json:"after,omitempty"`
	Gap       uint64 `json:"gap,omitempty"`
}

type Status struct {
	Enabled      bool   `json:"enabled"`
	Queued       int    `json:"queued"`
	Capacity     int    `json:"capacity"`
	Dropped      uint64 `json:"dropped"`
	Written      uint64 `json:"written"`
	Failures     uint64 `json:"failures"`
	StorageError bool   `json:"storage_error"`
}

type Log struct {
	cfg                             Settings
	dir, product, node, suffix      string
	queue                           chan Record
	done                            chan struct{}
	lifecycle                       sync.RWMutex
	closed                          bool
	dropped, gap, written, failures atomic.Uint64
	failed                          atomic.Bool
	queryMu                         sync.Mutex

	// 以下字段只由写协程访问。
	lastID     int64
	file       *os.File
	size       int64
	lastPruned time.Time
}

func Open(cfg Settings, product, node string) *Log {
	if !cfg.AuditEnabled || cfg.ValidateAudit() != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(product + "\x00" + node))
	l := &Log{cfg: cfg, product: product, node: node, suffix: fmt.Sprintf("%x", sum[:8]), dir: filepath.Join(cfg.AuditDirectory, fmt.Sprintf("%x", sum[:16])),
		queue: make(chan Record, cfg.AuditQueue), done: make(chan struct{})}
	go l.run()
	return l
}
func (l *Log) Status() Status {
	if l == nil {
		return Status{}
	}
	return Status{Enabled: true, Queued: len(l.queue), Capacity: cap(l.queue), Dropped: l.dropped.Load(), Failures: l.failures.Load(), Written: l.written.Load(), StorageError: l.failed.Load()}
}

func (l *Log) Drop(n uint64) {
	if l != nil {
		l.dropped.Add(n)
		l.gap.Add(n)
	}
}
func (l *Log) Emit(r Record) {
	if l == nil {
		return
	}
	if !l.lifecycle.TryRLock() {
		l.Drop(1)
		return
	}
	defer l.lifecycle.RUnlock()
	if l.closed {
		l.Drop(1)
		return
	}
	select {
	case l.queue <- r:
	default:
		l.Drop(1)
	}
}

func (l *Log) Close() {
	if l == nil {
		return
	}
	l.lifecycle.Lock()
	if !l.closed {
		l.closed = true
		close(l.queue)
	}
	l.lifecycle.Unlock()
	<-l.done
}

var segmentName = regexp.MustCompile(`^[0-9]{19}-[a-f0-9]{16}\.jsonl$`)

func (l *Log) files() ([]string, error) {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && segmentName.MatchString(e.Name()) && strings.HasSuffix(e.Name(), "-"+l.suffix+".jsonl") {
			names = append(names, e.Name())
		}
	}
	slices.Reverse(names)
	return names, nil
}
func (l *Log) prune(now time.Time) error {
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	names, err := l.files()
	if err != nil {
		return err
	}
	cutoff := now.Add(-time.Duration(l.cfg.AuditDays) * 24 * time.Hour)
	for i, name := range names {
		path := filepath.Join(l.dir, name)
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if i < l.cfg.AuditKeepFiles && !st.ModTime().Before(cutoff) {
			continue
		}
		if l.file != nil && l.file.Name() == path {
			if err = l.closeFile(); err != nil {
				return err
			}
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	l.lastPruned = now
	return nil
}
func (l *Log) closeFile() error {
	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	l.size = 0
	e := f.Sync()
	if err := f.Close(); e == nil {
		e = err
	}
	return e
}
func (l *Log) flush(b []byte, id string, now time.Time) error {
	if l.file == nil || l.size+int64(len(b)) > l.cfg.AuditFileBytes.Int64() {
		if err := l.closeFile(); err != nil {
			return err
		}
		if err := os.MkdirAll(l.dir, 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(l.dir, id+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		l.file = f
		if err = l.prune(now); err != nil {
			return err
		}
	}
	if l.file == nil {
		return fmt.Errorf("audit file unavailable")
	}
	n, e := l.file.Write(b)
	l.size += int64(n)
	return e
}

func (l *Log) failure(n uint64) {
	l.failures.Add(1)
	l.failed.Store(true)
	l.Drop(n)
	_ = l.closeFile()
}

func (l *Log) run() {
	defer close(l.done)
	defer func() {
		if err := l.closeFile(); err != nil {
			l.failures.Add(1)
			l.failed.Store(true)
		}
	}()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	if err := l.prune(time.Now()); err != nil {
		l.failure(0)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for {
		select {
		case now := <-tick.C:
			if now.Sub(l.lastPruned) >= time.Hour || l.failed.Load() {
				if err := l.prune(now); err != nil {
					l.failure(0)
				}
			}
		case r, ok := <-l.queue:
			if !ok {
				return
			}
			now := time.Now()
			buf.Reset()
			lost := l.gap.Swap(0)
			n := min(64, 1+len(l.queue))
			var first string
			for i := range n {
				if i > 0 {
					r = <-l.queue
				}
				l.lastID = max(l.lastID+1, now.UnixNano())
				r.ID = fmt.Sprintf("%019d-%s", l.lastID, l.suffix)
				if i == 0 {
					first = r.ID
					r.Gap = lost
				}
				r.Node = l.node
				r.Product = l.product
				_ = enc.Encode(r)
			}
			if int64(buf.Len()) > l.cfg.AuditFileBytes.Int64() || l.flush(buf.Bytes(), first, now) != nil {
				l.gap.Add(lost)
				l.failure(uint64(n))
				// 故障期间限制重试速率，业务路径仍然只尝试一次入队。
				for range len(l.queue) {
					<-l.queue
					l.Drop(1)
				}
				time.Sleep(100 * time.Millisecond)
			} else {
				l.written.Add(uint64(n))
				l.failed.Store(false)
			}
		}
	}
}
