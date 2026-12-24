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
		v3.OpGet(resourceRefs(e.plan.ID)+"/", v3.WithPrefix(), v3.WithLimit(8192))).Commit()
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
	s := &Snapshot{term: t, revision: r.Header.Revision, data: map[string][]byte{}, versions: map[string]int64{}, Bindings: map[string]ResourceOwner{}}
	var verify []v3.Cmp
	for i, resp := range r.Responses {
		scan := resp.GetResponseRange()
		if scan.More {
			return nil, ErrUnsafe
		}
		for _, kv := range scan.Kvs {
			key := string(kv.Key)
			if i == 0 {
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

// ID 自带首次签发时间。终态缺失也不能使过期请求重获执行资格。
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
	return rec, nil
}

const maxReceipts = 65536

func (e *Election) Submit(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, gid int, valid func() bool) (models.OperationReceipt, error) {
	var empty models.OperationReceipt
	if t.ClusterIdentity != e.plan.ClusterIdentity || t.Phase != models.Ready || s == nil || valid == nil || t != s.term || op.ClusterIdentity != t.ClusterIdentity || op.Actor == "" || op.Role == "" || op.Digest == "" {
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
		if err != nil || n < 0 || n >= maxReceipts {
			return empty, ErrUnsafe
		}
	}
	cond := append(e.fence(t), absent(models.FailoverPath(t.Name)), absent(key), sameRevision(countKey, rev))
	cond = append(cond, v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	var change v3.Op
	switch op.Action {
	case "step-down":
		change = v3.OpDelete(models.LockPath(t.Name))
	case "group/create", "group/remove":
		if !e.plan.MetadataWrites || gid < 1 || gid > models.MaxGroupId {
			return empty, ErrUnsafe
		}
		target := models.GroupPath(t.Name, gid)
		cond = append(cond, sameRevision(target, s.versions[target]))
		if op.Action == "group/create" {
			if s.versions[target] != 0 {
				return empty, ErrConflict
			}
			g := models.Group{Id: gid, Servers: []*models.GroupServer{}}
			change = v3.OpPut(target, string(g.Encode()))
		} else {
			var g models.Group
			if json.Unmarshal(s.data[target], &g) != nil || g.Id != gid || len(g.Servers) != 0 || g.PitrJobID != "" || g.Promoting.State != "" || g.Election != nil {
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
	op.Epoch, op.State, op.Revision = t.Epoch, "committed", 0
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
	resp, err := e.c.client.Txn(ctx).If(cond...).Then(change, v3.OpPut(key, string(b)), v3.OpPut(countKey, strconv.FormatInt(n+1, 10))).Commit()
	if err != nil {
		return empty, fmt.Errorf("%w: %s", models.ErrResultUnknown, op.ID)
	}
	if !resp.Succeeded {
		return empty, ErrConflict
	}
	op.Revision = resp.Header.Revision
	return op, nil
}

// ConfirmAdmission 只为已绑定的原进程记账。即使部分入口已签收，也要等全部通过后
// 才能发布 Ready。新任期不能沿用旧回执，失败后按相同身份与摘要重新核对。
func (e *Election) ConfirmAdmission(ctx context.Context, term models.Term, s *Snapshot, actual *models.Proxy, digest string, valid func() bool) error {
	if s == nil || actual == nil || !term.SameOwner(s.term) || term.ClusterIdentity != e.plan.ClusterIdentity || term.Phase != models.Recovering || actual.ControlProtocol != models.LeaseProtocol || actual.StopDigest == "" || len(digest) != 64 || valid == nil {
		return ErrUnsafe
	}
	key := models.ProxyPath(term.Name, actual.Token)
	b := s.Bindings[actual.AdminAddr]
	var proxy models.Proxy
	if b.Target != key || !b.Resource.MatchesProxy(actual, term.Name) || json.Unmarshal(s.data[key], &proxy) != nil || !b.Resource.MatchesProxy(&proxy, term.Name) {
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
