package proxy

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/shake/commands"
)

// 在升级时将内核参数、key_specs、读写标志和实际路由一起纳入评审。
// 只在开发者主动要求时更新清单，正常测试不写文件。
func TestValkeyCommandContract(t *testing.T) {
	files, err := filepath.Glob("../../extern/valkey-9.2.1/src/commands/*.json")
	if err != nil || len(files) == 0 {
		t.Fatal("missing Valkey command metadata", err)
	}
	var lines []string
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var defs map[string]struct {
			Container string
			Arity     int
			Flags     []string         `json:"command_flags"`
			Keys      []map[string]any `json:"key_specs"`
		}
		if err := json.Unmarshal(body, &defs); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for name, d := range defs {
			if d.Container != "" {
				continue
			}
			policy := CommandRouting(name)
			flag := "-"
			if v, ok := opTable[name]; ok {
				op, f, err := getOpInfo(redisMultiBulk(strings.ToLower(name)))
				if err != nil || op != name || f != v.Flag {
					t.Errorf("unreachable policy %s", name)
				}
				if policy != "denied" {
					switch {
					case !f.IsReadOnly():
						flag = "write"
					case f.IsMasterOnly():
						flag = "primary"
					default:
						flag = "read"
					}
				}
			}
			if f, ok := modernSingleKey[name]; ok {
				if len(d.Keys) != 1 || slices.Contains(d.Flags, "WRITE") == f.IsReadOnly() {
					t.Errorf("invalid flags or keys for %s", name)
				}
			}
			if policy == "key" {
				if len(d.Keys) != 1 {
					t.Errorf("%s: wrong key count %d", name, len(d.Keys))
					continue
				}
				layout, _ := json.Marshal([]any{d.Keys[0]["begin_search"], d.Keys[0]["find_keys"]})
				if string(layout) != `[{"index":{"pos":1}},{"range":{"lastkey":0,"limit":0,"step":1}}]` {
					t.Errorf("unexpected single-key layout: %s %s", name, layout)
				}
			}
			for _, k := range d.Keys {
				find, _ := k["find_keys"].(map[string]any)
				if find["keynum"] != nil && policy != "same_tag" && policy != "script" && policy != "denied" {
					t.Errorf("unreviewed key count for %s", name)
				}
			}
			sig, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s\t%d\t%x", name, policy, flag, d.Arity, sha256.Sum256(sig)))
		}
	}
	slices.Sort(lines)
	want := "command\troute\taccess\tarity\tspec_sha256\n" + strings.Join(lines, "\n") + "\n"
	const filename = "testdata/valkey_commands.tsv"
	if compat.Env("KIBIKV_UPDATE_COMMAND_MATRIX", "CODIS_UPDATE_COMMAND_MATRIX") == "1" && !t.Failed() {
		if err := os.WriteFile(filename, []byte(want), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filename)
	if err != nil || string(got) != want {
		t.Errorf("命令清单与内核或 Proxy 不符，请检查差异后执行 KIBIKV_UPDATE_COMMAND_MATRIX=1 go test ./pkg/proxy -run '^TestValkeyCommandContract$' -count=1 (%v)", err)
	}
}

func TestModernCommandsShakeKeys(t *testing.T) {
	for name := range modernSingleKey {
		_, group, keys, _ := commands.CalcKeys([]string{name, "account:{user}"})
		if group == "unknown" || !slices.Equal(keys, []string{"account:{user}"}) {
			t.Errorf("shake %s -> %s %v", name, group, keys)
		}
	}
	for _, args := range [][]string{
		{"SINTERCARD", "2", "{t}:a", "{t}:b", "LIMIT", "1"},
		{"LMPOP", "2", "{t}:a", "{t}:b", "LEFT"},
		{"ZMPOP", "2", "{t}:a", "{t}:b", "MAX"},
		{"ZINTER", "2", "{t}:a", "{t}:b", "WITHSCORES"},
		{"ZDIFFSTORE", "{t}:dest", "2", "{t}:a", "{t}:b"},
	} {
		_, _, keys, _ := commands.CalcKeys(args)
		want := []string{"{t}:a", "{t}:b"}
		if args[0] == "ZDIFFSTORE" {
			want = append([]string{"{t}:dest"}, want...)
		}
		if !slices.Equal(keys, want) {
			t.Errorf("%q -> %q", args, keys)
		}
	}
}
