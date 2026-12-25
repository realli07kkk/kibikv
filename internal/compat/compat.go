// Package compat 管理品牌迁移时需要兼容的进程入口。协议字段和持久化格式在各自包内定义。
package compat

import (
	"os"
	"path/filepath"
)

// ImplicitProduct 是旧集群省略 product_name 时的隔离键。只有新生成的示例显式使用新集群名。
const ImplicitProduct = "codis-demo"

// Env 优先读取非空的新变量。空值不能覆盖已有的认证和 TLS 设置。
func Env(name, legacy string) string {
	_, value := NamedEnv(name, legacy)
	return value
}

// NamedEnv 同时返回选中的变量名，错误提示只用名称，不包含凭据。
func NamedEnv(name, legacy string) (key, value string) {
	if v := os.Getenv(name); v != "" {
		return name, v
	}
	return legacy, os.Getenv(legacy)
}

// CoreEnv 按当前名称、上代 KibiKV 名称、Codis 名称选择首个非空值。
func CoreEnv(suffix string) string {
	if v := os.Getenv("KIBIKV_CORE_" + suffix); v != "" {
		return v
	}
	return Env("KIBIKV_DASHBOARD_"+suffix, "CODIS_DASHBOARD_"+suffix)
}

// Binary 仅当指定文件缺失时，才尝试同目录的另一名称。不搜索 PATH，
// 不绕过已有文件的权限检查或失效链接，也不覆盖自定义文件名。
func Binary(path, component string) string {
	var other string
	switch filepath.Base(path) {
	case "kibikv-" + component:
		other = "codis-" + component
	case "codis-" + component:
		other = "kibikv-" + component
	default:
		return path
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		alt := filepath.Join(filepath.Dir(path), other)
		if _, err := os.Lstat(alt); err == nil {
			return alt
		}
	}
	return path
}
