package topom

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/models"
)

const functionPolicy = "valkey-functions"
const removedLibrary = "-"

var libraryName = identifier.MustCompile(1, 128, "[a-zA-Z0-9_]+")

func libraryDigest(code string) string {
	hash := sha256.Sum256([]byte(code))
	return hex.EncodeToString(hash[:])
}

func validLibrary(name, code string) bool {
	if !libraryName.MatchString(name) || !utf8.ValidString(code) || len(code) > 48<<10 || strings.IndexByte(code, 0) >= 0 {
		return false
	}
	header, body, ok := strings.Cut(code, "\n")
	return ok && strings.TrimSuffix(header, "\r") == "#!lua name="+name && strings.TrimSpace(body) != ""
}

type functionTargets struct {
	Default string         `json:"default,omitempty"`
	Groups  map[int]string `json:"groups,omitempty"`
}

func (t functionTargets) forGroup(id int) string {
	if hash, ok := t.Groups[id]; ok {
		return hash
	}
	return t.Default
}

type functionVersion struct {
	Revision int64  `json:"revision"`
	Updated  int64  `json:"updated_at"`
	Name     string `json:"name"`
	Action   string `json:"action"`
	All      bool   `json:"all"`
	Groups   []int  `json:"groups,omitempty"`
	Hash     string `json:"hash"`
	Rollback int64  `json:"rollback,omitempty"`
}

// 只有协调器持久化记录包含代码。同一版本中相同源码只存一份。
type functionPlan struct {
	functionVersion
	Targets map[string]functionTargets `json:"targets"`
	Sources map[string]string          `json:"sources"`
}

type functionCheck struct {
	Group  int    `json:"group"`
	Run    string `json:"run_id"`
	Before string `json:"before"`
}

type functionRequest struct {
	Action   string          `json:"action"`
	Name     string          `json:"name"`
	Source   string          `json:"source,omitempty"`
	Expected *int64          `json:"expected_revision"`
	Topology string          `json:"topology"`
	Nodes    []functionCheck `json:"nodes"`
	All      bool            `json:"all"`
	Rollback int64           `json:"rollback,omitempty"`
	Confirm  string          `json:"confirm"`
}

func (p functionPlan) valid() bool {
	if p.Sources == nil || p.Targets == nil || !libraryName.MatchString(p.Name) || len(p.Targets) > 128 {
		return false
	}
	used := map[string]bool{}
	for name, t := range p.Targets {
		if !libraryName.MatchString(name) {
			return false
		}
		valid := func(hash string) bool {
			if hash == removedLibrary {
				return true
			}
			code, ok := p.Sources[hash]
			used[hash] = true
			return ok && validLibrary(name, code) && libraryDigest(code) == hash
		}
		if t.Default != "" && !valid(t.Default) {
			return false
		}
		for gid, hash := range t.Groups {
			if gid < 1 || gid > models.MaxGroupId || !valid(hash) {
				return false
			}
		}
	}
	return len(used) == len(p.Sources) && p.Hash == p.Targets[p.Name].forGroup(firstFunctionGroup(p.functionVersion)) && p.Hash != ""
}
func firstFunctionGroup(v functionVersion) int {
	if v.All || len(v.Groups) == 0 {
		return 0
	}
	return v.Groups[0]
}

func (s *Topom) functionPlans() (*models.PolicyHistory, []functionPlan, error) {
	h, e := s.store.LoadPolicy(functionPolicy)
	bad := fmt.Errorf("invalid function revision, check coordinator")
	if e != nil {
		return nil, nil, bad
	}
	plans := make([]functionPlan, 0, 1+len(h.History))
	for i, p := range append([]models.Policy{h.Policy}, h.History...) {
		if p.Kind != functionPolicy || p.Revision != h.Revision-int64(i) {
			return nil, nil, bad
		}
		if p.Revision == 0 {
			plans = append(plans, functionPlan{Targets: map[string]functionTargets{}, Sources: map[string]string{}})
			continue
		}
		var plan functionPlan
		if len(p.Rules) > models.MaxPolicyBytes || json.Unmarshal(p.Rules, &plan) != nil || p.Revision != plan.Revision || !plan.valid() {
			return nil, nil, bad
		}
		plans = append(plans, plan)
	}
	return h, plans, nil
}

func (q functionRequest) next(h *models.PolicyHistory, plans []functionPlan) (*models.PolicyHistory, functionPlan, error) {
	current := plans[0]
	fail := func() (*models.PolicyHistory, functionPlan, error) {
		return nil, functionPlan{}, fmt.Errorf("invalid library, operation or retained revision")
	}
	if !libraryName.MatchString(q.Name) || q.Confirm != strings.ToUpper(q.Action) || (q.Action == "publish") != (q.Source != "") || (q.Action == "rollback") != (q.Rollback > 0) || q.Rollback < 0 {
		return fail()
	}
	v := functionVersion{Name: q.Name, Action: q.Action, Revision: h.Revision + 1, Updated: time.Now().Unix(), All: q.All, Rollback: q.Rollback}
	var source string
	switch q.Action {
	case "publish":
		if !validLibrary(q.Name, q.Source) {
			return fail()
		}
		v.Hash, source = libraryDigest(q.Source), q.Source
	case "rollback":
		for _, plan := range plans[1:] {
			if plan.Revision == q.Rollback && plan.Name == q.Name && plan.Hash != removedLibrary {
				v.Hash, source = plan.Hash, plan.Sources[plan.Hash]
			}
		}
		if source == "" {
			return fail()
		}
	case "remove":
		v.Hash = removedLibrary
	case "repair":
		for _, n := range q.Nodes {
			if current.Targets[q.Name].forGroup(n.Group) == "" {
				return fail()
			}
		}
		return h, current, nil
	default:
		return fail()
	}
	// 通过独立副本生成目标，确保预检还能对照上一版的托管范围。
	p := functionPlan{functionVersion: v, Targets: make(map[string]functionTargets), Sources: map[string]string{}}
	for name, old := range current.Targets {
		p.Targets[name] = old
	}
	old := current.Targets[q.Name]
	t := functionTargets{Default: old.Default, Groups: map[int]string{}}
	for gid, hash := range old.Groups {
		t.Groups[gid] = hash
	}
	for _, n := range q.Nodes {
		if q.Action == "remove" && old.forGroup(n.Group) == "" {
			return fail()
		}
		if !q.All {
			p.Groups = append(p.Groups, n.Group)
			if v.Hash == t.Default {
				delete(t.Groups, n.Group)
			} else {
				t.Groups[n.Group] = v.Hash
			}
		}
	}
	slices.Sort(p.Groups)
	if q.All {
		t = functionTargets{Default: v.Hash}
	}
	p.Targets[q.Name] = t
	keep := func(hash string) {
		if hash != "" && hash != removedLibrary {
			p.Sources[hash] = current.Sources[hash]
		}
	}
	for _, target := range p.Targets {
		keep(target.Default)
		for _, hash := range target.Groups {
			keep(hash)
		}
	}
	if source != "" {
		p.Sources[v.Hash] = source
	}
	b, e := json.Marshal(p)
	if e != nil || len(b) > models.MaxPolicyBytes || !p.valid() {
		return nil, p, fmt.Errorf("function state exceeds 64 KiB or is invalid")
	}
	return h.Next(b, v.Updated), p, nil
}
