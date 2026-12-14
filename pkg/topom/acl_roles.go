package topom

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func cloneACLRoles(in []*models.ACLRole) []*models.ACLRole {
	if in == nil {
		return nil
	}
	out := make([]*models.ACLRole, len(in))
	for i, r := range in {
		if r != nil {
			out[i] = &models.ACLRole{Name: r.Name, Rules: slices.Clone(r.Rules)}
		}
	}
	return out
}

func roleNames(acl *models.ACL) []string {
	var names []string
	if acl != nil {
		for _, role := range acl.Roles {
			if role != nil {
				names = append(names, role.Name)
			}
		}
	}
	return names
}
func removedACLRoles(before, after *models.ACL) []string {
	keep := roleNames(after)
	return slices.DeleteFunc(roleNames(before), func(name string) bool { return slices.Contains(keep, name) })
}

// 角色只接受选择器授权。禁止身份开关、凭据、角色嵌套和修改角色成员的指令。
func validRoleRule(rule string) bool {
	if len(rule) == 0 || len(rule) > 1024 || strings.ContainsAny(rule, "\x00\r\n\t ") {
		return false
	}
	if strings.HasPrefix(strings.ToLower(rule), "db=") {
		for _, part := range strings.Split(rule[3:], ",") {
			if _, e := strconv.ParseUint(part, 10, 31); e != nil {
				return false
			}
		}
		return true
	}
	switch rule[0] {
	case '+', '-', '~', '&', '%':
		return len(rule) > 1
	}
	switch strings.ToLower(rule) {
	case "allcommands", "nocommands", "allkeys", "resetkeys", "allchannels", "resetchannels", "alldbs", "resetdbs":
		return true
	}
	return false
}

func (s *Topom) buildACLRoles(req *ACLUpdateRequest, current *models.ACL, users []*models.ACLUser) ([]*models.ACLRole, error) {
	var roles []*models.ACLRole
	if req.Roles != nil {
		if req.ExpectedRevision == nil {
			return nil, fmt.Errorf("role changes require expected_revision")
		}
		roles = cloneACLRoles(*req.Roles)
	} else if current != nil {
		roles = cloneACLRoles(current.Roles)
	}
	if len(roles) > 128 {
		return nil, fmt.Errorf("at most 128 ACL roles")
	}
	known := map[string]bool{}
	for _, role := range roles {
		if role == nil || len(role.Name) > 96 || !aclUserNameRe.MatchString(role.Name) || known[role.Name] ||
			role.Name == "default" || role.Name == s.config.BackendAuthUsername {
			return nil, fmt.Errorf("invalid or duplicate ACL role")
		}
		if len(role.Rules) == 0 || len(role.Rules) > 256 {
			return nil, fmt.Errorf("ACL role requires 1-256 rules")
		}
		for _, rule := range role.Rules {
			if !validRoleRule(rule) {
				return nil, fmt.Errorf("invalid ACL role rule for %s", role.Name)
			}
		}
		known[role.Name] = true
	}
	slices.SortFunc(roles, func(a, b *models.ACLRole) int { return cmp.Compare(a.Name, b.Name) })
	// 兼容未启用托管角色的历史原始规则。托管后拒绝悬空引用，
	// 用户的角色和频道仍由 Valkey 原生语法表达，旧版 Proxy 无需解析角色。
	if req.Roles != nil || len(roles) > 0 {
		for _, user := range users {
			assigned := false
			for _, rule := range user.Rules {
				if !strings.HasPrefix(strings.ToLower(rule), "role=") {
					continue
				}
				if assigned {
					return nil, fmt.Errorf("use one role= list per user")
				}
				assigned = true
				seen := map[string]bool{}
				for _, name := range strings.Split(rule[5:], ",") {
					if !known[name] || seen[name] {
						return nil, fmt.Errorf("invalid ACL role membership for %s", user.Name)
					}
					seen[name] = true
				}
			}
		}
	}
	return roles, nil
}

func aclSetRoleCommand(role *models.ACLRole) aclPipelineCommand {
	// Valkey 角色不接受 reset。逐项清除旧选择器和所有根授权，再应用完整的目标。
	args := []string{"ACL", "SETROLE", role.Name, "clearselectors", "resetkeys", "resetchannels", "alldbs", "-@all"}
	args = append(args, role.Rules...)
	return aclPipelineCommand{args: args, desc: "ACL SETROLE " + role.Name}
}

// 账号名称不允许冒号。沿用旧待恢复记录的数组格式，旧 Dashboard 也不会把角色当用户删除。
const pendingRolePrefix = "role:"

func (s *Topom) checkNewACLRoles(addr string, added []string) error {
	if len(added) == 0 {
		return nil
	}
	existing, e := s.existingACLNames(addr, "ROLES")
	if e != nil {
		return e
	}
	for _, name := range added {
		if existing[name] && !slices.Contains(s.aclSync.pending[addr], pendingRolePrefix+name) {
			return fmt.Errorf("ACL role %s already exists outside this revision", name)
		}
	}
	return nil
}
