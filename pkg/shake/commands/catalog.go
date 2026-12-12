package commands

import (
	"maps"
	"slices"
)

// Definition 仅说明迁移内核能识别的命令和取键规则，不代表目标权限或实际参数可用。
type Definition struct {
	Name     string `json:"name"`
	Category string `json:"category"`
	HasKeys  bool   `json:"has_keys"`
}

func Catalog() []Definition {
	out := make([]Definition, 0, len(redisCommands)+1)
	for _, k := range slices.Sorted(maps.Keys(redisCommands)) {
		cmd := redisCommands[k]
		out = append(out, Definition{Name: k, Category: cmd.group, HasKeys: len(cmd.keySpec) > 0 || k == "SORT"})
	}
	if _, found := redisCommands["SORT"]; !found {
		out = append(out, Definition{Name: "SORT", Category: "GENERIC", HasKeys: true})
	}
	return out
}
