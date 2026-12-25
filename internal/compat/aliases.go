package compat

import (
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// MergeAlias 只比较同一输入层显式提供的值，错误、迁移提醒中均不输出值。
func MergeAlias(dst *string, legacy string, supplied bool, value, alias string, present bool) error {
	if !present {
		return nil
	}
	if supplied {
		if *dst != value {
			return fmt.Errorf("%s conflicts with %s", alias, legacy)
		}
		fmt.Fprintf(os.Stderr, "duplicate cluster settings %s and %s, keep only %s after upgrading readers\n", legacy, alias, alias)
	}
	*dst = value
	return nil
}

// ClusterAliases 只在读取 TOML 时嵌入。旧模板、配置回显和持久化字段不变。
type ClusterAliases struct {
	ClusterName string `toml:"cluster_name"`
	ClusterAuth string `toml:"cluster_auth"`
}

func (a ClusterAliases) Apply(md toml.MetaData, name, auth *string) error {
	if err := ConfigAlias(md, name, "product_name", a.ClusterName, "cluster_name"); err != nil {
		return err
	}
	return ConfigAlias(md, auth, "product_auth", a.ClusterAuth, "cluster_auth")
}

func ConfigAlias(md toml.MetaData, dst *string, legacy, value, alias string) error {
	var old, new int
	for _, k := range md.Keys() {
		if len(k) != 1 {
			continue
		}
		if strings.EqualFold(k[0], legacy) {
			old++
		}
		if strings.EqualFold(k[0], alias) {
			new++
		}
	}
	if old > 1 || new > 1 {
		return fmt.Errorf("duplicate field %s or %s", legacy, alias)
	}
	return MergeAlias(dst, legacy, old == 1, value, alias, new == 1)
}
