// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"flag"
	"fmt"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
)

type shakeConfig struct {
	Version cli.Bool
	Spec    cli.String
	Inspect cli.String
}

func newShakeFlagSet(cfg *shakeConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("kibikv-shake", flag.ContinueOnError)
	fs.Var(&cfg.Version, "version", "print version")
	fs.Var(&cfg.Inspect, "inspect", "read-only preflight or verify using JSON from stdin")
	fs.Var(&cfg.Spec, "spec", "path of the migration spec.json written by kibikv-dashboard")
	return fs
}

func parseShakeArgs(args []string) (*shakeConfig, bool, error) {
	cfg := &shakeConfig{}
	parsed, help, err := cli.Parse(newShakeFlagSet(cfg), args, nil)
	if help || err != nil {
		return nil, help, err
	}
	if len(parsed.Positionals) != 0 {
		return nil, false, fmt.Errorf("unexpected argument %q", parsed.Positionals[0])
	}
	if parsed.IsSet("version") {
		if err := parsed.Only("version"); err != nil {
			return nil, false, err
		}
		return cfg, false, nil
	}
	if cfg.Inspect.Provided {
		if err := parsed.Only("inspect"); err != nil {
			return nil, false, err
		}
		if cfg.Inspect.Value != "preflight" && cfg.Inspect.Value != "verify" {
			return nil, false, fmt.Errorf("invalid inspection mode")
		}
		return cfg, false, nil
	}
	if !cfg.Spec.Provided {
		return nil, false, fmt.Errorf("--spec is required")
	}
	return cfg, false, nil
}
