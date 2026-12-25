package etcd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

var (
	ErrConflict  = errors.New("operation or resource conflict")
	ErrExpired   = errors.New("operation expired")
	ErrStaleRead = errors.New("snapshot is below requested revision")
	ErrUnsafe    = errors.New("operation not permitted by the current scope")
	ErrNoReceipt = errors.New("no visible receipt")
)

// 每次读取固定在同一个 etcd 事务。该对象不能向下转换为一个可写的协调器。
type Snapshot struct {
	revision int64
	term     models.Term
	data     map[string][]byte
	versions map[string]int64
	Bindings map[string]ResourceOwner
}

func (s *Snapshot) Bound(r models.Resource, key string) bool {
	o, ok := s.Bindings[r.Address]
	return ok && o.Target == key && sameResource(o.Resource, r)
}
func (s *Snapshot) BindingCount() int { return len(s.Bindings) }
func (s *Snapshot) Revision() int64   { return s.revision }
func (s *Snapshot) Read(key string, must bool) ([]byte, error) {
	b, ok := s.data[key]
	if !ok && must {
		return nil, fmt.Errorf("missing %s", key)
	}
	return b, nil
}
func (s *Snapshot) ReadPrefix(dir string) (map[string][]byte, error) {
	result := map[string][]byte{}
	for k, b := range s.data {
		if strings.HasPrefix(k, dir+"/") {
			if strings.Contains(k[len(dir)+1:], "/") || len(b) == 0 {
				return nil, fmt.Errorf("invalid child of %s", dir)
			}
			result[k] = b
		}
	}
	return result, nil
}
func (s *Snapshot) List(dir string, must bool) ([]string, error) {
	data, err := s.ReadPrefix(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for k := range data {
		out = append(out, k)
	}
	if must && len(out) == 0 {
		return nil, fmt.Errorf("missing %s", dir)
	}
	slices.Sort(out)
	return out, nil
}
func (s *Snapshot) Create(string, []byte) error { return ErrUnsafe }
func (s *Snapshot) Update(string, []byte) error { return ErrUnsafe }
func (s *Snapshot) Delete(string) error         { return ErrUnsafe }
func (s *Snapshot) Close() error                { return nil }

func (e *Election) Snapshot(ctx context.Context, t models.Term, minRevision int64) (*Snapshot, error) {
	start := e.high.Load()
	// 反向归属索引、所有拓扑、恢复记录均按同一版本读取。超出限制时不接受部分数据。
	r, err := e.c.client.Txn(ctx).If(e.fence(t)...).Then(
		v3.OpGet(models.ProductDir(e.plan.Name)+"/", v3.WithPrefix(), v3.WithLimit(16384)),
		v3.OpGet(resourceRefs(e.plan.ID)+"/", v3.WithPrefix(), v3.WithLimit(8192)), v3.OpGet(workKey(t.ClusterIdentity))).Commit()
	if err != nil {
		return nil, err
	}
	if !r.Succeeded {
		return nil, ErrNotLeader
	}
	if err = e.checkHistory(start, r.Header.Revision, r.Header.ClusterId); err != nil {
		return nil, err
	}
	if r.Header.Revision < minRevision {
		return nil, ErrStaleRead
	}
	if e.plan.Work.Enabled && len(r.Responses[2].GetResponseRange().Kvs) != 1 {
		return nil, ErrUnsafe
	}
	s := &Snapshot{term: t, revision: r.Header.Revision, data: map[string][]byte{}, versions: map[string]int64{}, Bindings: map[string]ResourceOwner{}}
	var verify []v3.Cmp
	for i, resp := range r.Responses {
		scan := resp.GetResponseRange()
		if scan.More {
			return nil, ErrUnsafe
		}
		for _, kv := range scan.Kvs {
			key := string(kv.Key)
			if i != 1 {
				if i == 2 && kv.Lease != 0 {
					return nil, ErrUnsafe
				}
				s.data[key] = storedBytes(kv.Value)
				s.versions[key] = kv.ModRevision
				continue
			}
			var o ResourceOwner
			if json.Unmarshal(kv.Value, &o) != nil || o.ClusterIdentity != e.plan.ClusterIdentity || o.State != "Bound" || kv.Lease != 0 || s.Bindings[o.Resource.Address].Resource.ID != "" {
				return nil, ErrUnsafe
			}
			keys, err := resourceKeys(o.Resource)
			if err != nil || key != resourceRefs(e.plan.ID)+"/"+o.Resource.Kind+"-"+o.Resource.ID {
				return nil, ErrUnsafe
			}
			// 主记录和每个地址别名都必须与反向索引同版。核对也带上索引版本，拒绝跨版本拼接。
			verify = append(verify, sameRevision(key, kv.ModRevision))
			for _, k := range keys {
				verify = append(verify, sameRevision(k, kv.ModRevision))
			}
			s.Bindings[o.Resource.Address] = o
		}
	}
	for batch := range slices.Chunk(verify, 96) {
		checked, err := e.c.client.Txn(ctx).If(append(e.fence(t), batch...)...).Then(v3.OpGet(models.LockPath(e.plan.Name))).Commit()
		if err != nil {
			return nil, err
		}
		if !checked.Succeeded {
			return nil, ErrUnsafe
		}
		if err = e.checkHistory(s.revision, checked.Header.Revision, checked.Header.ClusterId); err != nil {
			return nil, err
		}
	}
	var model models.Topom
	if t.ClusterIdentity != e.plan.ClusterIdentity || json.Unmarshal(s.data[models.LockPath(t.Name)], &model) != nil || !matchesLock(t, &model) {
		return nil, ErrNotLeader
	}
	return s, nil
}

func (e *Election) receiptRoot() string {
	return controlRoot + "requests/" + e.plan.ID + "/" + strconv.FormatUint(e.plan.Generation, 10) + "/"
}

// ID 自带首次签发时间。缺少最终结果也不能使过期请求重获执行资格。
func validOperationID(id string, now time.Time) error {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 7 || u.String() != id {
		return ErrConflict
	}
	sec, nsec := u.Time().UnixTime()
	age := now.Sub(time.Unix(sec, nsec))
	if age > 5*time.Minute || age < -30*time.Second {
		return ErrExpired
	}
	return nil
}

func (e *Election) Receipt(ctx context.Context, id, actor, role string) (models.OperationReceipt, error) {
	var rec models.OperationReceipt
	if !validUUID(id) {
		return rec, ErrConflict
	}
	start := e.high.Load()
	r, err := e.c.client.Txn(ctx).If(e.base()...).Then(v3.OpGet(e.receiptRoot() + id)).Commit()
	if err != nil {
		return rec, err
	}
	if err = e.checkHistory(start, r.Header.Revision, r.Header.ClusterId); err != nil {
		return rec, err
	}
	if !r.Succeeded {
		return rec, ErrControlChanged
	}
	kvs := r.Responses[0].GetResponseRange().Kvs
	if len(kvs) == 0 {
		if err := validOperationID(id, time.Now()); err != nil {
			return rec, err
		}
		return rec, ErrNoReceipt
	}
	if json.Unmarshal(kvs[0].Value, &rec) != nil || rec.ClusterIdentity != e.plan.ClusterIdentity || rec.ID != id {
		return models.OperationReceipt{}, ErrControlChanged
	}
	if rec.Actor != actor || rec.Role != role {
		return models.OperationReceipt{}, ErrNoReceipt
	}
	rec.Revision = kvs[0].ModRevision
	if rec.Action == "slot-move" {
		return e.slotReceipt(ctx, rec)
	}
	return rec, nil
}

const maxReceipts = 65536

// 留给取消、人工核对和切换。始终拒绝突破总上限。
const receiptReserve = 1024

func (e *Election) Submit(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, gid int, valid func() bool) (models.OperationReceipt, error) {
	return e.submit(ctx, t, s, op, gid, valid, nil)
}

type workMutation func(*ops.Shared) (v3.Op, error)

func (e *Election) submit(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, gid int, valid func() bool, mutate workMutation) (models.OperationReceipt, error) {
	var empty models.OperationReceipt
	recoveryAction := mutate != nil && (op.Action == "recovery/ack" || op.Action == "tasks/ack" || op.Action == "tasks/cancel")
	limitedGroup := t.Phase == models.Degraded && (op.Action == "group/create" || op.Action == "group/remove")
	if t.Phase != models.Ready && !limitedGroup && !((t.Phase == models.RecoveryOnly || t.Phase == models.Degraded) && recoveryAction) {
		return empty, ErrUnsafe
	}
	if t.ClusterIdentity != e.plan.ClusterIdentity || s == nil || valid == nil || t != s.term || op.ClusterIdentity != t.ClusterIdentity || op.Actor == "" || op.Role == "" || op.Digest == "" {
		return empty, ErrUnsafe
	}
	if old, err := e.Receipt(ctx, op.ID, op.Actor, op.Role); err == nil {
		if old.Digest != op.Digest || old.Action != op.Action {
			return empty, ErrConflict
		}
		return old, nil
	} else if !errors.Is(err, ErrNoReceipt) {
		return empty, err
	}
	if s.Quiescing(t.NodeID) && !recoveryAction {
		return empty, ErrUnsafe
	}
	cond := append(e.fence(t), absent(models.FailoverPath(t.Name)))
	var err error
	cond = append(cond, v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	var change v3.Op
	var extra []v3.Op
	var work *ops.Shared
	if mutate != nil || e.plan.Work.Enabled {
		work, err = s.Work()
		if err != nil {
			return empty, err
		}
		if mutate != nil {
			side, err := mutate(work)
			if err != nil {
				return empty, err
			}
			if side.IsPut() {
				k := models.OperationsPath(t.Name)
				cond = append(cond, sameRevision(k, s.versions[k]))
				ledger, err := s.Operations()
				if err != nil {
					return empty, err
				}
				if entry := ledger.Entries[op.Object]; entry.Kind == ops.PITR {
					k = models.GroupPath(t.Name, entry.Group)
					cond = append(cond, sameRevision(k, s.versions[k]))
				}
				extra = append(extra, side)
			}
		} else {
			work.Record(t, time.Now().Unix(), op.Actor, op.Action, strconv.Itoa(gid), op.ID)
		}
		key := workKey(t.ClusterIdentity)
		cond = append(cond, sameRevision(key, s.versions[key]))
		b, err := work.Encode(t.ClusterIdentity)
		if err != nil {
			return empty, err
		}
		if (op.Action == "tasks/create" || op.Action == "tasks/replace") && len(b) > ops.AdmissionBytes {
			return empty, ops.ErrWorkFull
		}
		change = v3.OpPut(key, string(b))
		if mutate == nil {
			extra = append(extra, change)
		}
	}
	switch op.Action {
	case "tasks/create", "tasks/replace", "tasks/cancel", "tasks/ack", "recovery/ack":
		if mutate == nil {
			return empty, ErrUnsafe
		}
	case "step-down":
		cond = append(cond, absent(movePath(t.Name)), absent(relocationKey(t.Name)))
		// 对其他候选的维护也会减少可接管容量，维护结束前不再接受本集群的主动交回。
		for candidate := range e.plan.Nodes {
			cond = append(cond, absent(maintenanceKey(t.Name, candidate)))
		}
		if running(work) {
			op.State = "waiting"
			record := handoff{ID: op.ID, Epoch: t.Epoch, Node: t.NodeID, Until: time.Now().UnixMilli() + e.plan.DrainTimeout*1000}
			body, err := json.Marshal(record)
			if err != nil {
				return empty, err
			}
			cond = append(cond, absent(transferPath(t.Name)))
			change = v3.OpPut(transferPath(t.Name), string(body))
		} else {
			change = v3.OpDelete(models.LockPath(t.Name))
			extra = append(extra, exitRecord(t, "step_down"))
		}
	case "group/create", "group/remove":
		if !e.plan.MetadataWrites || gid < 1 || gid > models.MaxGroupId {
			return empty, ErrUnsafe
		}
		target := models.GroupPath(t.Name, gid)
		cond = append(cond, sameRevision(target, s.versions[target]))
		if limitedGroup {
			for k, b := range s.data {
				if !strings.HasPrefix(k, models.SlotDir(t.Name)+"/") {
					continue
				}
				var slot models.SlotMapping
				if json.Unmarshal(b, &slot) != nil || slot.GroupId == gid || slot.Action.TargetId == gid {
					return empty, ErrUnsafe
				}
			}
		}
		if op.Action == "group/create" {
			if s.versions[target] != 0 {
				return empty, ErrConflict
			}
			g := models.Group{Id: gid, Servers: []*models.GroupServer{}}
			change = v3.OpPut(target, string(g.Encode()))
		} else {
			var g models.Group
			if json.Unmarshal(s.data[target], &g) != nil || g.Id != gid || len(g.Servers) != 0 || g.PitrJobID != "" || g.Promoting.State != "" || g.Election != nil || g.OutOfSync || g.Promoting.Planned != nil || g.Failover != nil || g.MasterPending {
				return empty, ErrConflict
			}
			for key, b := range s.data {
				if !strings.HasPrefix(key, models.SlotDir(t.Name)+"/") {
					continue
				}
				var slot models.SlotMapping
				if json.Unmarshal(b, &slot) != nil || slot.GroupId == gid || slot.Action.TargetId == gid {
					return empty, ErrConflict
				}
			}
			change = v3.OpDelete(target)
		}
	default:
		return empty, ErrUnsafe
	}
	return e.commitReceipt(ctx, t, s, op, valid, work, recoveryAction, cond, append(extra, change))
}

// 业务变更、按原号查询的回执、清理与计数必须在同一个有届次保护的事务提交。
func (e *Election) commitReceipt(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, valid func() bool, work *ops.Shared, recoveryAction bool, cond []v3.Cmp, extra []v3.Op) (models.OperationReceipt, error) {
	var empty models.OperationReceipt
	key := e.receiptRoot() + op.ID
	countKey := e.receiptRoot() + "count"
	count, err := e.c.client.Get(ctx, countKey)
	if err != nil {
		return empty, err
	}
	var n, rev int64
	if len(count.Kvs) > 0 {
		n, err = strconv.ParseInt(string(count.Kvs[0].Value), 10, 64)
		rev = count.Kvs[0].ModRevision
		if err != nil || n < 0 || n > maxReceipts {
			return empty, ErrUnsafe
		}
	}
	cond = append(cond, absent(key), sameRevision(countKey, rev))
	if n >= maxReceipts-receiptReserve || n >= 3*maxReceipts/4 && n%32 == 0 {
		expired, err := e.expiredReceipts(ctx, work, time.Now())
		if err != nil {
			return empty, err
		}
		for k, revision := range expired {
			cond = append(cond, sameRevision(k, revision))
			extra = append(extra, v3.OpDelete(k))
			n--
		}
		if n >= maxReceipts || n < 0 {
			return empty, ErrUnsafe
		}
		if n >= maxReceipts-receiptReserve && len(expired) == 0 && !recoveryAction && op.Action != "step-down" {
			return empty, ErrUnsafe
		}
	}
	op.Epoch, op.Revision = t.Epoch, 0
	if op.Action != "slot-move" && (op.Action != "step-down" || !running(work)) {
		op.State = "committed"
	}
	b, err := json.Marshal(op)
	if err != nil {
		return empty, err
	}
	if err = validOperationID(op.ID, time.Now()); err != nil {
		return empty, err
	}
	if !valid() {
		return empty, ErrNotLeader
	}
	updates := append(extra, v3.OpPut(key, string(b)), v3.OpPut(countKey, strconv.FormatInt(n+1, 10)))
	resp, err := e.c.client.Txn(ctx).If(cond...).Then(updates...).Commit()
	if err != nil {
		return empty, fmt.Errorf("%w: %s", models.ErrResultUnknown, op.ID)
	}
	if !resp.Succeeded {
		return empty, ErrConflict
	}
	if e.checkHistory(s.revision, resp.Header.Revision, resp.Header.ClusterId) != nil {
		return empty, models.ErrResultUnknown
	}
	op.Revision = resp.Header.Revision
	return op, nil
}

// ConfirmAdmission 只为已绑定的原进程记账。即使部分入口已签收，也要等全部通过后
// 才能发布 Ready。重新选主后不能沿用旧回执，失败后按相同身份与摘要重新核对。
func (e *Election) ConfirmAdmission(ctx context.Context, term models.Term, s *Snapshot, actual *models.Proxy, digest string, valid func() bool) error {
	if s == nil || actual == nil || !term.SameOwner(s.term) || term.ClusterIdentity != e.plan.ClusterIdentity || term.Phase != models.Recovering || actual.ControlProtocol != models.LeaseProtocol || actual.StopDigest == "" || len(digest) != 64 || valid == nil {
		return ErrUnsafe
	}
	key := models.ProxyPath(term.Name, actual.Token)
	b := s.Bindings[actual.AdminAddr]
	var proxy models.Proxy
	if b.Target != key || !b.Resource.MatchesProxy(actual, term.Name) || json.Unmarshal(s.data[key], &proxy) != nil || !b.Resource.MatchesProxy(&proxy, term.Name) || proxy.Stopped != nil {
		return ErrUnsafe
	}
	if proxy.AdmissionEpoch == term.Epoch && proxy.AdmissionDigest == digest {
		if proxy.StopDigest != actual.StopDigest || proxy.ReinitRequired {
			return ErrConflict
		}
		return nil
	}
	if proxy.AdmissionEpoch == term.Epoch {
		f, err := s.Failover()
		if err != nil || f == nil || f.Hold != "" || f.Phase != models.Completed || !f.OriginalEntry(&proxy) {
			return ErrConflict
		}
	}
	if proxy.AdmissionEpoch > term.Epoch || proxy.StopDigest != "" && proxy.StopDigest != actual.StopDigest {
		return ErrConflict
	}
	proxy.SlotMoveProtocol = actual.SlotMoveProtocol
	proxy.FailoverProtocol = actual.FailoverProtocol
	proxy.AdmissionEpoch, proxy.AdmissionDigest = term.Epoch, digest
	proxy.ControlProtocol, proxy.StopDigest, proxy.ReinitRequired = actual.ControlProtocol, actual.StopDigest, false
	cond := append(e.fence(term), sameRevision(key, s.versions[key]), sameRevision(models.FailoverPath(term.Name), s.versions[models.FailoverPath(term.Name)]))
	if !valid() {
		return ErrNotLeader
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(key, string(proxy.Encode()))).Commit()
	if err != nil {
		return models.ErrResultUnknown
	}
	if !r.Succeeded {
		return ErrConflict
	}
	return nil
}

// 按 UUIDv7 的签发时间回收已完成操作的摘要。删除和计数与本次受理同事务，
// 即使请求原件已清理，validOperationID 也不允许旧号重新发起。
func (e *Election) expiredReceipts(ctx context.Context, w *ops.Shared, now time.Time) (map[string]int64, error) {
	out := map[string]int64{}
	root := e.receiptRoot()
	// 游标只用于公平扫描，不作为删除依据。满额拒绝时也能在下次检查继续。
	start := root
	if p := e.receiptCursor.Load(); p != nil {
		start = *p
	}
	var revision int64
	for range 4 {
		opts := []v3.OpOption{v3.WithRange(v3.GetPrefixRangeEnd(root)), v3.WithLimit(512)}
		if revision > 0 {
			opts = append(opts, v3.WithRev(revision))
		}
		page, err := e.c.client.Get(ctx, start, opts...)
		if err != nil {
			return nil, err
		}
		if page.Header.ClusterId != e.plan.EtcdID {
			return nil, ErrControlChanged
		}
		if revision == 0 {
			revision = page.Header.Revision
		}
		for _, kv := range page.Kvs {
			key := string(kv.Key)
			if key == root+"count" {
				continue
			}
			id := strings.TrimPrefix(key, root)
			u, err := uuid.Parse(id)
			if err != nil || u.Version() != 7 || u.String() != id || kv.Lease != 0 {
				return nil, ErrUnsafe
			}
			sec, nsec := u.Time().UnixTime()
			if now.Sub(time.Unix(sec, nsec)) < 7*24*time.Hour+5*time.Minute {
				e.receiptCursor.Store(nil)
				return out, nil
			}
			var x models.OperationReceipt
			if json.Unmarshal(kv.Value, &x) != nil || x.ClusterIdentity != e.plan.ClusterIdentity || x.ID != id {
				return nil, ErrUnsafe
			}
			if (x.State != "committed" && x.State != "aborted") || strings.HasPrefix(x.Action, "tasks/") && (w == nil || w.Pending(x.Object)) {
				continue
			}
			out[key] = kv.ModRevision
			if len(out) == 32 {
				next := key + "\x00"
				e.receiptCursor.Store(&next)
				return out, nil
			}
		}
		if !page.More || len(page.Kvs) == 0 {
			e.receiptCursor.Store(nil)
			return out, nil
		}
		start = string(page.Kvs[len(page.Kvs)-1].Key) + "\x00"
		next := start
		e.receiptCursor.Store(&next)
	}
	return out, nil
}
