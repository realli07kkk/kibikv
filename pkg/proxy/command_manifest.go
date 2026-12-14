package proxy

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
)

// 由 TestValkeyCommandContract 对照内核 JSON 验证。读取元数据不改变 Proxy 允许的操作。
//
//go:embed testdata/valkey_commands.tsv
var valkeyCommandTable string

// ValkeyCommandArities 返回数据节点应声明的命令及参数个数，排除本地扩展和 Sentinel 进程专用项。
func ValkeyCommandArities() (map[string]int64, error) {
	header, body, ok := strings.Cut(valkeyCommandTable, "\n")
	if !ok || header != "command\troute\taccess\tarity\tspec_sha256" {
		return nil, fmt.Errorf("invalid Valkey command manifest")
	}
	out := make(map[string]int64)
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 5 || f[0] == "" {
			return nil, fmt.Errorf("invalid Valkey command row")
		}
		if f[4] == "proxy" || f[0] == "SENTINEL" || strings.HasPrefix(f[0], "SENTINEL|") {
			continue
		}
		n, e := strconv.ParseInt(f[3], 10, 32)
		if e != nil || n == 0 || out[f[0]] != 0 {
			return nil, fmt.Errorf("invalid Valkey command arity")
		}
		out[f[0]] = n
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty Valkey command manifest")
	}
	return out, nil
}
