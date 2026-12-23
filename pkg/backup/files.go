package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	rdbmodel "github.com/hdt3213/rdb/model"
	"github.com/hdt3213/rdb/parser"
)

func dataFile(id string, group int) string { return fmt.Sprintf("%s-group-%d.rdb", id, group) }
func remoteName(product, id string, group int) string {
	return fmt.Sprintf("%s/%s/group-%d.rdb", product, id, group)
}

const maxMetadata = 8 << 20

func regular(root *os.Root, name string) (*os.File, int64, error) {
	st, e := root.Lstat(name)
	if e != nil || !st.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("expected a regular file")
	}
	f, e := root.Open(name)
	if e != nil {
		return nil, 0, e
	}
	info, e := f.Stat()
	if e != nil || !os.SameFile(st, info) || !info.Mode().IsRegular() {
		f.Close()
		return nil, 0, fmt.Errorf("file changed")
	}
	return f, info.Size(), nil
}

func (m *Manager) input(ctx context.Context, g Group) (io.ReadCloser, int64, error) {
	if m.cfg.BackupSourceDirectory != "" {
		root, e := os.OpenRoot(m.cfg.BackupSourceDirectory)
		if e != nil {
			return nil, 0, e
		}
		defer root.Close()
		dir := strconv.Itoa(g.ID)
		st, e := root.Lstat(dir)
		if e != nil || !st.IsDir() {
			return nil, 0, fmt.Errorf("source missing")
		}
		return regular(root, filepath.Join(dir, "dump.rdb"))
	}
	if m.hooks.Remote == nil || g.Primary == "" {
		return nil, 0, fmt.Errorf("source unavailable")
	}
	return m.hooks.Remote(ctx, g)
}

// 完整解码包含文件尾的输入，在解析时核对原始键的 slot 归属，不保留任何键或值。
func (m *Manager) inspect(ctx context.Context, f *os.File, file *File, topology Topology) bool {
	var head [9]byte
	var tail [8]byte
	if _, e := f.ReadAt(head[:], 0); e != nil {
		return false
	}
	file.Format = string(head[:])
	if _, e := f.ReadAt(tail[:], file.Size-8); e != nil {
		return false
	}
	file.CRC = binary.LittleEndian.Uint64(tail[:]) != 0 && (strings.HasPrefix(file.Format, "VALKEY") || file.Format >= "REDIS0005")
	h := sha256.New()
	reader := ctxReader{ctx, io.NewSectionReader(f, 0, file.Size)}
	decoder := parser.NewDecoder(bufio.NewReaderSize(io.TeeReader(reader, h), 1<<20)).WithSpecialOpCode()
	file.Keys, file.OffSlot, file.Snapshot = 0, 0, 0
	ctime := false
	err := decoder.Parse(func(obj rdbmodel.RedisObject) bool {
		if ctx.Err() != nil {
			return false
		}
		switch o := obj.(type) {
		case *rdbmodel.AuxObject:
			if o.GetKey() == "ctime" {
				v, e := strconv.ParseInt(o.Value, 10, 64)
				if e != nil || v < 1 || ctime {
					v = 0
				}
				ctime = true
				file.Snapshot = v
			}
		case *rdbmodel.DBSizeObject, *rdbmodel.FunctionsObject:
		default:
			file.Keys++
			slot := m.hooks.Slot(obj.GetKey())
			if slot < 0 || slot >= len(topology.Slots) || topology.Slots[slot] != file.Group {
				file.OffSlot++
			}
		}
		return true
	})
	if err != nil || ctx.Err() != nil || int64(decoder.GetReadCount()) != file.Size {
		return false
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if file.SHA256 != "" && file.SHA256 != digest {
		return false
	}
	file.SHA256 = digest
	return true
}

func (m *Manager) capture(ctx context.Context, s *Set, i int, budget int64) File {
	g := s.Topology.Groups[i]
	fail := func(msg string) File { return File{Group: g.ID, Error: msg} }
	limit := min(m.cfg.BackupMaxFileBytes.Int64(), budget)
	if limit <= 0 {
		return fail("size_limit")
	}
	src, n, e := m.input(ctx, g)
	if e != nil {
		return fail("source")
	}
	defer src.Close()
	if n > limit {
		return fail("size_limit")
	}
	name := dataFile(s.ID, g.ID)
	tmp := name + ".part"
	dst, e := m.root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return fail("storage")
	}
	defer m.root.Remove(tmp)
	defer dst.Close()
	got, e := io.Copy(dst, io.LimitReader(ctxReader{ctx, src}, limit+1))
	if got > limit {
		return fail("size_limit")
	}
	if e != nil || n >= 0 && got != n || got < 10 {
		return fail("incomplete")
	}
	file := File{Group: g.ID, Size: got, Collected: time.Now().Unix()}
	if dst.Sync() != nil {
		return fail("storage")
	}
	if !m.inspect(ctx, dst, &file, s.Topology) {
		return fail("invalid_rdb")
	}
	if s.Fresh {
		p := s.Files[i].Persistence
		if !p.matches(file.Snapshot) || m.hooks.ConfirmFresh != nil && !m.hooks.ConfirmFresh(ctx, g, p) {
			return fail("stale_export")
		}
	}
	if dst.Close() != nil || m.root.Rename(tmp, name) != nil {
		return fail("storage")
	}
	return file
}

func (m *Manager) verified(ctx context.Context, id string, file File) (*os.File, error) {
	invalid := fmt.Errorf("backup file missing or checksum mismatch")
	if file.SHA256 == "" {
		return nil, invalid
	}
	f, size, e := regular(m.root, dataFile(id, file.Group))
	if e != nil {
		return nil, invalid
	}
	h := sha256.New()
	if size == file.Size {
		n, e := io.Copy(h, ctxReader{ctx, io.NewSectionReader(f, 0, size)})
		if e == nil && n == size && hex.EncodeToString(h.Sum(nil)) == file.SHA256 {
			return f, nil
		}
	}
	f.Close()
	return nil, invalid
}

func (m *Manager) Download(ctx context.Context, id string, group int) (*os.File, File, error) {
	m.mu.Lock()
	s := m.sets[id]
	var v File
	if s != nil && !m.stopped {
		for _, f := range s.Files {
			if f.Group == group && f.Error == "" {
				v = f
				break
			}
		}
	}
	m.mu.Unlock()
	if v.SHA256 == "" {
		return nil, File{}, fmt.Errorf("backup file unavailable")
	}
	f, e := m.verified(ctx, id, v)
	return f, v, e
}

func (m *Manager) save(s *Set) error {
	data, e := json.Marshal(s)
	if e != nil || len(data) > maxMetadata {
		return fmt.Errorf("invalid backup metadata")
	}
	return m.saveFile(s.ID+".json", data)
}

// 清理依据必须来自仍能在重启后读取的清单。按加载时的方式重新计算汇总，
// 再对比结构化内容，避免历史版本字段省略或缩进差异影响判断。
func (m *Manager) matchingCatalog(s *Set) os.FileInfo {
	f, size, err := regular(m.root, s.ID+".json")
	if err != nil {
		return nil
	}
	defer f.Close()
	if size <= 0 || size > maxMetadata {
		return nil
	}
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, size+1))
	var disk Set
	if err != nil || int64(len(data)) != size || json.Unmarshal(data, &disk) != nil {
		return nil
	}
	disk.recalc()
	want, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	got, err := json.Marshal(&disk)
	if err != nil || !bytes.Equal(want, got) {
		return nil
	}
	return st
}

type replacementCheck struct {
	catalog os.FileInfo
	files   []os.FileInfo
}

func (m *Manager) checkReplacement(ctx context.Context, s *Set) replacementCheck {
	checked := replacementCheck{catalog: m.matchingCatalog(s)}
	if checked.catalog == nil {
		return checked
	}
	for _, file := range s.Files {
		st, err := m.root.Lstat(dataFile(s.ID, file.Group))
		if err != nil || !st.Mode().IsRegular() {
			break
		}
		f, err := m.verified(ctx, s.ID, file)
		if err != nil {
			break
		}
		f.Close()
		checked.files = append(checked.files, st)
	}
	return checked
}

func (m *Manager) unchanged(name string, before os.FileInfo) bool {
	now, err := m.root.Lstat(name)
	return err == nil && os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
}

func (m *Manager) saveFile(name string, data []byte) error {
	tmp := name + ".part"
	f, e := m.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer m.root.Remove(tmp)
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = m.root.Rename(tmp, name); e != nil {
		return e
	}
	dir, e := m.root.Open(".")
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}

func (m *Manager) load() error {
	d, e := m.root.Open(".")
	if e != nil {
		return e
	}
	defer d.Close()
	entries, e := d.ReadDir(-1)
	if e != nil {
		return e
	}
	for _, entry := range entries {
		name := entry.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		u, err := uuid.Parse(id)
		if err != nil || u.String() != id {
			continue
		}
		f, n, e := regular(m.root, name)
		if e != nil {
			return e
		}
		b, e := io.ReadAll(io.LimitReader(f, maxMetadata+1))
		f.Close()
		var s Set
		if e != nil || n > maxMetadata || json.Unmarshal(b, &s) != nil || s.ID != id || s.Product != m.product || !s.Topology.valid() || len(s.Files) != len(s.Topology.Groups) {
			return fmt.Errorf("invalid backup catalog")
		}
		dirty := false
		if s.State == "running" {
			s.State = "review"
			s.Error = "interrupted"
			if s.Operation == "collect" || snapshotOperation(s.Operation) {
				s.Changed = true
			}
			dirty = true
		}
		_ = m.root.Remove(name + ".part")
		for i, file := range s.Files {
			if file.Group != s.Topology.Groups[i].ID || file.Size < 0 || file.Size > 1<<60 {
				return fmt.Errorf("invalid backup group")
			}
			key := dataFile(id, file.Group)
			_ = m.root.Remove(key + ".part")
			st, e := m.root.Lstat(key)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			if file.SHA256 == "" && e == nil && st.Mode().IsRegular() && s.State == "review" {
				// 数据文件已原子落盘，但更新清单前退出。仅在核验成功时重新登记，仍需人工复核。
				f, n, e := regular(m.root, key)
				if e != nil {
					return e
				}
				candidate := File{Group: file.Group, Size: n, Collected: st.ModTime().Unix(), Persistence: file.Persistence}
				valid := m.inspect(context.Background(), f, &candidate, s.Topology)
				f.Close()
				if !valid {
					return fmt.Errorf("invalid interrupted backup")
				}
				if s.Fresh && !file.Persistence.matches(candidate.Snapshot) {
					candidate.Error = "stale_export"
				}
				s.Files[i] = candidate
				dirty = true
			} else if file.SHA256 != "" && (e != nil || !st.Mode().IsRegular() || st.Size() != file.Size) {
				s.Files[i].Error = "corrupt"
				s.State = "failed"
				s.Error = "corrupt"
				dirty = true
			}
		}
		s.recalc()
		if dirty {
			s.Revision++
			if e = m.save(&s); e != nil {
				return e
			}
		}
		m.sets[s.ID] = &s
	}
	return nil
}
