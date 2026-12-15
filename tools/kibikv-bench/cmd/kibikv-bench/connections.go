package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/engine"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
)

type connectionFlags struct {
	user, password string
	ca, cert, key  string
}

func (f *connectionFlags) register(fs *flag.FlagSet, prefix, description string) {
	fs.StringVar(&f.user, prefix+"user", "", description+" AUTH username")
	fs.StringVar(&f.password, prefix+"password", "", description+" AUTH password (prefer KIBIKV_BENCH_"+strings.ToUpper(strings.ReplaceAll(prefix, "-", "_"))+"PASSWORD)")
	fs.StringVar(&f.ca, prefix+"tls-ca-file", "", description+" TLS CA file or system (enables TLS)")
	fs.StringVar(&f.cert, prefix+"tls-cert-file", "", description+" TLS client certificate")
	fs.StringVar(&f.key, prefix+"tls-key-file", "", description+" TLS client private key")
}

func configureConnections(fs *flag.FlagSet, cfg *engine.Config, client, backend connectionFlags) error {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["password"] {
		client.password = os.Getenv("KIBIKV_BENCH_PASSWORD")
	}
	secret, ok := os.LookupEnv("KIBIKV_BENCH_BACKEND_PASSWORD")
	if !set["backend-password"] {
		backend.password = secret
	}
	if !set["backend-user"] && !set["backend-password"] && !ok {
		backend.user, backend.password = client.user, client.password
	}
	clientTLS, err := cluster.ClientTLS(client.ca, client.cert, client.key)
	if err != nil {
		return fmt.Errorf("client TLS: %w", err)
	}
	backendTLS, err := cluster.ClientTLS(backend.ca, backend.cert, backend.key)
	if err != nil {
		return fmt.Errorf("backend TLS: %w", err)
	}
	cfg.Username, cfg.Password, cfg.TLS = client.user, client.password, clientTLS
	cfg.Backend = &resp.Options{Username: backend.user, Password: backend.password, TLS: backendTLS}
	return nil
}

// 保留参数顺序和重复选项，兼容 flag 支持的单/双横线、等号及分隔形式。
func commandLine(fs *flag.FlagSet, args []string) string {
	out := append([]string{"kibikv-bench"}, args...)
	for i := 1; i < len(out); i++ {
		name, _, inline := strings.Cut(out[i], "=")
		flagName := strings.TrimLeft(name, "-")
		secret := flagName == "password" || flagName == "backend-password"
		if inline {
			if secret {
				out[i] = name + "=<redacted>"
			}
			continue
		}
		f := fs.Lookup(flagName)
		if f == nil {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		i++
		if secret && i < len(out) {
			out[i] = "<redacted>"
		}
	}
	return strings.Join(out, " ")
}
