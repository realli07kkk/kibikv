package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

type controlSettings struct {
	models.ClusterIdentity
	Endpoints []string `json:"core_endpoints"`
	KeyFile   string   `json:"control_key_file"`
	client    *etcd.Client
	key       consoleauth.Key
}

func loadControl(cfg *proxyConfig, name string) (*controlSettings, error) {
	f, err := os.Open(cfg.ControlFile.Value)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	var c controlSettings
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF || c.Validate() != nil || c.Name != name {
		return nil, fmt.Errorf("invalid control identity")
	}
	endpoints, err := coreclient.Endpoints(strings.Join(c.Endpoints, ","))
	if err != nil || len(endpoints) < 2 {
		return nil, fmt.Errorf("at least two valid core_endpoints required")
	}
	c.Endpoints = endpoints
	c.key, err = consoleauth.LoadKey(c.KeyFile)
	if err != nil {
		return nil, err
	}
	if _, err := consoleauth.LoadKey(compat.CoreEnv("KEY_FILE")); err != nil {
		return nil, err
	}
	connection, _, err := cfg.Etcd.BuildForPreflight()
	if err != nil {
		return nil, err
	}
	c.client, err = etcd.New(connection)
	return &c, err
}
