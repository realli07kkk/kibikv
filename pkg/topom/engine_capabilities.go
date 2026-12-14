package topom

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// TestEmbeddedValkeyCapabilities 同时校验内核版本头、命令契约和真实数据进程。
const embeddedValkeyVersion = "9.2.2"

var engineCommands = sync.OnceValues(proxy.ValkeyCommandArities)

// 仅输出已审核的命令名和配置项名。额外模块、重命名、未知值及原始错误均不对外回显。
type nodeCapability struct {
	engineNode
	Version         string   `json:"version"`
	Status          string   `json:"status"`
	Databases       int      `json:"databases"`
	Commands        int      `json:"commands"`
	Additional      int      `json:"additional"`
	Problems        []string `json:"problems,omitempty"`
	Missing         []string `json:"missing,omitempty"`
	Arity           []string `json:"arity,omitempty"`
	InvalidSettings []string `json:"invalid_settings,omitempty"`
	CommandDrift    []string `json:"command_drift,omitempty"`
	SettingDrift    []string `json:"setting_drift,omitempty"`
	signatures      map[string][32]byte
	settings        map[string]string
}

func (v *nodeCapability) admissionError() error {
	for _, group := range []struct {
		label string
		names []string
	}{
		{"check", v.Problems}, {"missing command", v.Missing}, {"arity mismatch", v.Arity}, {"invalid setting", v.InvalidSettings},
	} {
		if len(group.names) > 0 {
			return fmt.Errorf("%s: %s (%d)", group.label, group.names[0], len(group.names))
		}
	}
	if v.Status != "ready" && v.Status != "different" {
		return fmt.Errorf("incomplete engine check")
	}
	return nil
}

// COMMAND LIST 即使命令被改名也可能返回旧的 fullname。逐名查询实际查找表，
// 同时核对回包位置和标准名字，不能把另一条被改名到该位置的命令算作兼容。
func (v *nodeCapability) checkCommands(c *redis.Client, details bool) bool {
	expected, e := engineCommands()
	if e != nil {
		return false
	}
	names := slices.Sorted(maps.Keys(expected))
	args := make([]any, 1, len(names)+1)
	args[0] = "INFO"
	for _, n := range names {
		args = append(args, n)
	}
	raw, e := c.Do("COMMAND", args...)
	if e != nil || !v.parseCommands(names, expected, raw, details) {
		return false
	}
	if details {
		raw, e = c.Do("COMMAND", "LIST")
		all, ok := raw.([]any)
		if e != nil || !ok || len(all) < v.Commands {
			return false
		}
		v.Additional = len(all) - v.Commands
	}
	return true
}

func (v *nodeCapability) parseCommands(names []string, expected map[string]int64, raw any, details bool) bool {
	rows, ok := raw.([]any)
	if !ok || len(rows) != len(names) {
		return false
	}
	if details {
		v.signatures = make(map[string][32]byte, len(names))
	}
	for i, r := range rows {
		name := names[i]
		if r == nil {
			v.Missing = append(v.Missing, name)
			continue
		}
		row, ok := r.([]any)
		if !ok || len(row) < 10 || len(row) > 16 {
			return false
		}
		full, ok := row[0].(string)
		arity, numeric := row[1].(int64)
		if !ok || len(full) == 0 || len(full) > 256 || !numeric || arity == 0 {
			return false
		}
		for _, idx := range []int{2, 6, 7, 8, 9} {
			if _, ok := row[idx].([]any); !ok {
				return false
			}
		}
		for _, idx := range []int{3, 4, 5} {
			if _, ok := row[idx].(int64); !ok {
				return false
			}
		}
		if strings.ToUpper(full) != name {
			v.Missing = append(v.Missing, name)
			continue
		}
		v.Commands++
		if arity != expected[name] {
			v.Arity = append(v.Arity, name)
		}
		// 父命令的子命令集合顺序不固定。逐项比较 arity、标志、键位置、ACL 和 key_specs。
		if details {
			data, e := json.Marshal(row[1:9])
			if e != nil {
				return false
			}
			v.signatures[name] = sha256.Sum256(data)
		}
	}
	return true
}

func (v *nodeCapability) bootSettings(c *redis.Client, dbs int, details bool) {
	expected := map[string]string{"codis-enabled": "yes", "cluster-enabled": "no", "forkless-infrastructure-enabled": "no", "databases": strconv.Itoa(dbs)}
	keys := slices.Sorted(maps.Keys(expected))
	args := []any{"GET"}
	for _, k := range keys {
		args = append(args, k)
	}
	raw, err := c.Do("CONFIG", args...)
	settings, ok := engineReplyFields(raw)
	if err != nil || !ok || len(settings) > len(keys) {
		v.Problems = append(v.Problems, "config_get")
		return
	}
	for _, k := range keys {
		value, ok := settings[k].(string)
		if !ok || value != expected[k] {
			v.InvalidSettings = append(v.InvalidSettings, k)
		}
		if k == "databases" {
			if n, e := strconv.ParseInt(value, 10, 32); e == nil && n > 0 {
				v.Databases = int(n)
			}
		}
		if details {
			v.settings[k] = value
		}
	}
}

func (s *Topom) nodeCapabilities(c *redis.Client, info map[string]string, slotsOK, details bool) *nodeCapability {
	v := &nodeCapability{Status: "ready"}
	if info["server_name"] != valkeyServerName {
		v.Problems = append(v.Problems, "server_name")
	}
	if !slotsOK {
		v.Problems = append(v.Problems, "slotsinfo")
	}
	if info["run_id"] == "" {
		v.Problems = append(v.Problems, "run_id")
	}
	if info["loading"] != "0" {
		v.Problems = append(v.Problems, "loading")
	}
	if version := info["valkey_version"]; len(version) <= 32 && version != "" && strings.Trim(version, "0123456789.") == "" {
		v.Version = version
	}
	if v.Version != embeddedValkeyVersion {
		v.Problems = append(v.Problems, "valkey_version")
	}
	if !v.checkCommands(c, details) {
		v.Problems = append(v.Problems, "command_metadata")
		v.signatures = nil
	}
	if details {
		v.settings = map[string]string{}
	}
	v.bootSettings(c, s.config.ValkeyAdmissionDatabases, details)
	meta, current, err := valkeyConfig(c)
	if err != nil {
		v.Problems = append(v.Problems, "managed_config")
	} else {
		for _, key := range slices.Sorted(maps.Keys(valkeySettings)) {
			m, ok := meta[key]
			value, valid := current[key]
			if !ok || m.Type != valkeySettings[key].Type || !valid {
				v.InvalidSettings = append(v.InvalidSettings, key)
				continue
			}
			if details {
				data, _ := json.Marshal(m)
				v.settings[key] = string(data) + "\x00" + value
			}
		}
	}
	if v.admissionError() != nil {
		v.Status = "incompatible"
	}
	return v
}

func (v *nodeCapability) compare(ref *nodeCapability) {
	if ref == nil || ref == v || ref.Status == "unavailable" || v.Status == "unavailable" {
		return
	}
	for key, sig := range v.signatures {
		if want, ok := ref.signatures[key]; ok && want != sig {
			v.CommandDrift = append(v.CommandDrift, key)
		}
	}
	for key, value := range v.settings {
		if want, ok := ref.settings[key]; ok && want != value {
			v.SettingDrift = append(v.SettingDrift, key)
		}
	}
	slices.Sort(v.CommandDrift)
	slices.Sort(v.SettingDrift)
	if v.Status == "ready" && len(v.CommandDrift)+len(v.SettingDrift) > 0 {
		v.Status = "different"
	}
}
