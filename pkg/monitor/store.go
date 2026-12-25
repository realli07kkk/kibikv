// Package monitor 提供单集群、有界、按时间检索的本地历史。
// 一次采集写一份独立压缩快照。读磁盘、压缩和查询不持有拓扑锁。
package monitor

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxFrameSize = 4 << 20
	maxFileSize  = 1 << 20
	maxFrames    = 20000
	maxSeries    = 4096
	maxEvents    = 128
	fullSeconds  = 6 * 3600
	archiveStep  = 300
)

type Event struct {
	At       int64  `json:"at"`
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Detail   string `json:"detail"`
}

type Frame struct {
	GroupRuns   map[int]string                `json:"group_runs,omitempty"`
	Topology    string                        `json:"topology,omitempty"`
	At          int64                         `json:"at"`
	Values      map[string]map[string]float64 `json:"values"`
	Events      []Event                       `json:"events,omitempty"`
	Diagnostics json.RawMessage               `json:"diagnostics,omitempty"`
	Dropped     int                           `json:"dropped,omitempty"`
}

func NewFrame(at int64) *Frame { return &Frame{At: at, Values: make(map[string]map[string]float64)} }

func (f *Frame) Set(resource, metric string, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) || len(resource) > 256 || len(metric) > 96 {
		f.Dropped++
		return
	}
	m := f.Values[resource]
	if m == nil {
		if len(f.Values) >= maxSeries {
			f.Dropped++
			return
		}
		m = make(map[string]float64)
		f.Values[resource] = m
	}
	if _, ok := m[metric]; !ok && len(m) >= 128 {
		f.Dropped++
		return
	}
	m[metric] = v
}

func (f *Frame) Event(kind, resource, detail string) {
	if len(f.Events) >= maxEvents || len(detail) > 512 {
		f.Dropped++
		return
	}
	f.Events = append(f.Events, Event{f.At, kind, resource, detail})
}

type entry struct {
	at, size int64
	tier     int
	path     string
}
type Storage struct {
	Frames        int   `json:"frames"`
	Bytes         int64 `json:"bytes"`
	Oldest        int64 `json:"oldest"`
	Latest        int64 `json:"latest"`
	RetentionDays int   `json:"retention_days"`
	Budget        int64 `json:"budget"`
}

type Store struct {
	mu             sync.RWMutex
	writeMu        sync.Mutex
	dir            string
	days           int
	capacity, used int64
	files          []entry
	readers        chan struct{}
}

func Open(dir, product string, days int, capacity int64, now time.Time) (*Store, error) {
	if dir == "" || product == "" || days < 1 || days > 30 || capacity < maxFileSize {
		return nil, fmt.Errorf("invalid history settings")
	}
	key := sha256.Sum256([]byte(product))
	dir = filepath.Join(dir, fmt.Sprintf("codis-history-%x", key[:12]))
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	list, e := os.ReadDir(dir)
	if e != nil {
		return nil, e
	}
	s := &Store{dir: dir, days: days, capacity: capacity, readers: make(chan struct{}, 2)}
	for _, f := range list {
		if !f.Type().IsRegular() {
			continue
		}
		name := f.Name()
		parts := strings.Split(name, ".")
		if len(parts) != 3 || parts[2] != "gz" {
			continue
		}
		at, e := strconv.ParseInt(parts[0], 10, 64)
		if e != nil || at <= 0 {
			continue
		}
		tier, e := strconv.Atoi(parts[1])
		if e != nil || tier < 0 || tier > 2 || name != fileName(at, tier) {
			continue
		}
		info, e := f.Info()
		if e != nil {
			return nil, e
		}
		s.files = append(s.files, entry{at, info.Size(), tier, filepath.Join(dir, name)})
		s.used += info.Size()
	}
	slices.SortFunc(s.files, func(a, b entry) int {
		if a.at < b.at {
			return -1
		}
		if a.at > b.at {
			return 1
		}
		return a.tier - b.tier
	})
	if e := s.prune(now.Unix()); e != nil {
		return nil, e
	}
	return s, nil
}

func fileName(at int64, tier int) string { return fmt.Sprintf("%d.%d.gz", at, tier) }

func (s *Store) Status() Storage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	x := Storage{Frames: len(s.files), Bytes: s.used, RetentionDays: s.days, Budget: s.capacity}
	if x.Frames > 0 {
		x.Oldest = s.files[0].at
		x.Latest = s.files[x.Frames-1].at
	}
	return x
}

// 前六小时保留原始粒度，较早只留每五分钟首个样本和事件时刻，最后执行容量硬限制。
func (s *Store) prune(now int64) error {
	var err error
	// 先按时间淘汰，避免常规降采样期间误删仍有空间保留的老归档。
	remove := func(x entry) bool {
		if e := os.Remove(x.path); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = e
			return false
		}
		s.used -= x.size
		return true
	}
	s.files = slices.DeleteFunc(s.files, func(x entry) bool {
		return (x.at < now-int64(s.days)*86400 || x.at < now-fullSeconds && x.tier == 0) && remove(x)
	})
	for len(s.files) > maxFrames || s.used > s.capacity {
		if !remove(s.files[0]) {
			break
		}
		s.files[0] = entry{}
		s.files = s.files[1:]
	}
	return err
}

func encode(f *Frame) ([]byte, error) {
	data, err := json.Marshal(f)
	if err != nil || len(data) > maxFrameSize {
		return nil, fmt.Errorf("history frame too large or invalid")
	}
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	if _, e := z.Write(data); e != nil {
		return nil, e
	}
	if e := z.Close(); e != nil {
		return nil, e
	}
	if b.Len() > maxFileSize {
		return nil, fmt.Errorf("history frame exceeds compressed size limit")
	}
	return b.Bytes(), nil
}

func (s *Store) Append(f *Frame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if f == nil || f.At <= 0 {
		return fmt.Errorf("missing history timestamp")
	}
	last := s.Status().Latest
	if f.At <= last {
		return fmt.Errorf("non-increasing history timestamp")
	}
	tier := 0
	if last == 0 || f.At/archiveStep != last/archiveStep {
		tier = 1
	}
	if len(f.Events) > 0 {
		tier = 2
	}
	b, e := encode(f)
	if e != nil {
		return e
	}
	tmp, e := os.CreateTemp(s.dir, ".pending-")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	if _, e = tmp.Write(b); e == nil {
		e = tmp.Sync()
	}
	closeErr := tmp.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	path := filepath.Join(s.dir, fileName(f.At, tier))
	if e = os.Rename(tmp.Name(), path); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files = append(s.files, entry{f.At, int64(len(b)), tier, path})
	s.used += int64(len(b))
	return s.prune(f.At)
}

func read(x entry) (*Frame, error) {
	if x.size > maxFileSize {
		return nil, fmt.Errorf("oversize history file")
	}
	fh, e := os.Open(x.path)
	if e != nil {
		return nil, e
	}
	defer fh.Close()
	z, e := gzip.NewReader(io.LimitReader(fh, maxFileSize+1))
	if e != nil {
		return nil, e
	}
	defer z.Close()
	data, e := io.ReadAll(io.LimitReader(z, maxFrameSize+1))
	if e != nil {
		return nil, e
	}
	var f Frame
	if len(data) > maxFrameSize || json.Unmarshal(data, &f) != nil || f.At != x.at || len(f.Values) > maxSeries {
		return nil, fmt.Errorf("corrupt history frame")
	}
	return &f, nil
}

func (s *Store) Snapshot(at int64) (*Frame, error) {
	s.mu.RLock()
	i := len(s.files)
	if at > 0 {
		i, _ = slices.BinarySearchFunc(s.files, at+1, func(x entry, t int64) int {
			if x.at < t {
				return -1
			}
			if x.at > t {
				return 1
			}
			return 0
		})
	}
	if i == 0 {
		s.mu.RUnlock()
		return nil, fmt.Errorf("no history frame")
	}
	x := s.files[i-1]
	s.mu.RUnlock()
	return read(x)
}
