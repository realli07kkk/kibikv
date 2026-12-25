package cli

import (
	"flag"
	"github.com/realli07kkk/kibikv/internal/compat"
)

// ClusterFlags 与旧选项分别解析，避免后出现的凭据掩盖同层冲突。
type ClusterFlags struct{ name, auth String }

func (f *ClusterFlags) Bind(fs *flag.FlagSet) {
	fs.Var(&f.name, "cluster-name", "set cluster name")
	fs.Var(&f.auth, "cluster-auth", "set cluster credential")
}
func (f *ClusterFlags) Apply(name, auth *String) error {
	if err := name.MergeAlias("product_name", f.name, "cluster-name"); err != nil {
		return err
	}
	return auth.MergeAlias("product_auth", f.auth, "cluster-auth")
}
func (s *String) MergeAlias(legacy string, other String, alias string) error {
	if err := compat.MergeAlias(&s.Value, "--"+legacy, s.Provided, other.Value, "--"+alias, other.Provided); err != nil {
		return err
	}
	s.Provided = s.Provided || other.Provided
	return nil
}
