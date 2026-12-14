package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

const aclBaselinePolicy = "acl-fingerprint"

type aclFingerprint struct {
	Hash    string
	Missing int
	Roles   []aclRoleSummary
}

type aclRoleSummary struct {
	Name    string `json:"name"`
	Members int    `json:"members"`
	Missing bool   `json:"missing,omitempty"`
}

func aclDigest(c *redis.Client) (string, error) {
	raw, e := c.Do("ACL", "DIGEST")
	if e != nil {
		return "", e
	}
	digest, ok := raw.(string)
	if !ok || !aclPasswordHashRe.MatchString(digest) {
		return "", fmt.Errorf("unsupported ACL DIGEST")
	}
	return strings.ToLower(digest), nil
}

func engineReplyFields(raw any) (map[string]any, bool) {
	values, ok := raw.([]any)
	if !ok || len(values)%2 != 0 || len(values) > 256 {
		return nil, false
	}
	fields := map[string]any{}
	for i := 0; i < len(values); i += 2 {
		key, ok := values[i].(string)
		if _, dup := fields[key]; !ok || dup {
			return nil, false
		}
		fields[key] = values[i+1]
	}
	return fields, true
}

// 只请求已托管的对象。凭据哈希只参与进程内汇总，不进入日志、接口或历史。
// 角色的用户字典没有固定顺序，成员关系由每个受管用户自己的 roles 字段确认。
func readManagedACL(c *redis.Client, acl *models.ACL) (aclFingerprint, error) {
	var fp aclFingerprint
	var queue [][2]string
	for _, role := range acl.Roles {
		queue = append(queue, [2]string{"GETROLE", role.Name})
	}
	for _, user := range acl.Users {
		queue = append(queue, [2]string{"GETUSER", user.Name})
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	invalid := fmt.Errorf("invalid managed ACL metadata")
	for batch := range slices.Chunk(queue, 64) {
		for _, q := range batch {
			if e := c.Send("ACL", q[0], q[1]); e != nil {
				return fp, e
			}
		}
		if e := c.Flush(); e != nil {
			return fp, e
		}
		for _, q := range batch {
			raw, e := c.Receive()
			if e != nil {
				return fp, e
			}
			if raw == nil {
				fp.Missing++
				if q[0] == "GETROLE" {
					fp.Roles = append(fp.Roles, aclRoleSummary{Name: q[1], Missing: true})
				}
				continue
			}
			fields, ok := engineReplyFields(raw)
			if !ok || fields["commands"] == nil || fields["keys"] == nil || fields["channels"] == nil {
				return fp, invalid
			}
			if q[0] == "GETROLE" {
				members, ok := fields["users"].([]any)
				if !ok {
					return fp, invalid
				}
				fp.Roles = append(fp.Roles, aclRoleSummary{Name: q[1], Members: len(members)})
				delete(fields, "users")
			} else {
				if fields["passwords"] == nil || fields["flags"] == nil {
					return fp, invalid
				}
				for _, key := range []string{"roles", "passwords", "flags"} {
					if fields[key] == nil {
						continue
					}
					list, ok := fields[key].([]any)
					if !ok {
						return fp, invalid
					}
					var names []string
					for _, value := range list {
						text, ok := value.(string)
						if !ok {
							return fp, invalid
						}
						names = append(names, text)
					}
					slices.Sort(names)
					fields[key] = names
				}
			}
			if enc.Encode(q) != nil || enc.Encode(fields) != nil {
				return fp, invalid
			}
		}
	}
	fp.Hash = hex.EncodeToString(h.Sum(nil))
	return fp, nil
}

func hasManagedACL(snap *topoSnapshot) bool {
	return snap != nil && snap.acl != nil && snap.acl.Revision > 0 && (len(snap.acl.Users) > 0 || len(snap.acl.Roles) > 0)
}

// 仅在整量发布或重推已确认后采集同一修订的内核规范化表示。
// 旧内核或不具备诊断权限时保留原发布结果，巡检显式显示无基线。
func (s *Topom) rememberManagedACL(snap *topoSnapshot) {
	if !hasManagedACL(snap) {
		return
	}
	ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 2*time.Second)
	defer cancel()
	for _, node := range engineNodes(snap) {
		if ctx.Err() != nil {
			return
		}
		c, _, _ := s.openEngineNode(ctx, node)
		if c == nil {
			continue
		}
		defer c.Close()
		before, e := aclDigest(c)
		if e != nil {
			return
		}
		fp, e := readManagedACL(c, snap.acl)
		if e != nil || fp.Missing != 0 {
			return
		}
		if after, e := aclDigest(c); e != nil || after != before {
			return
		}
		raw, _ := json.Marshal(fp.Hash)
		rec := &models.PolicyHistory{Policy: models.Policy{Kind: aclBaselinePolicy, Revision: snap.acl.Revision, UpdatedAt: time.Now().Unix(), Rules: raw}}
		s.mu.Lock()
		if latest := s.topo.Load(); s.online && !s.closed && latest != nil && latest.acl.Revision == snap.acl.Revision {
			if _, e := s.store.SavePolicy(rec); e != nil {
				log.Warnf("ACL fingerprint revision %d not confirmed", snap.acl.Revision)
			}
		}
		s.mu.Unlock()
		return
	}
}
func (s *Topom) managedACLBaseline(rev int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, e := s.store.LoadPolicy(aclBaselinePolicy)
	var hash string
	if e != nil || rec.Revision != rev || json.Unmarshal(rec.Rules, &hash) != nil || !aclPasswordHashRe.MatchString(hash) {
		return ""
	}
	return hash
}
