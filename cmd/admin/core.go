// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type cmdCore struct {
	addr string
}

func (t *cmdCore) Main(cfg *adminConfig) {
	t.addr = argumentMust(cfg.Core, "--core")

	switch cfg.Command {
	case "move-slot", "leadership", "operation", "step-down", "tasks", "task-audit", "task-change", "task-check":
		var result json.RawMessage
		var err error
		auth := rpc.NewXAuth(cfg.Cluster.Value)
		switch cfg.Command {
		case "tasks":
			err = rpc.ApiGetJson(rpc.EncodeURL(t.addr, "/api/topom/tasks/%s", auth), &result)
		case "task-audit":
			err = rpc.ApiGetJson(rpc.EncodeURL(t.addr, "/api/topom/audit/operations/%s", auth), &result)
		case "task-check":
			u, e := uuid.Parse(cfg.TaskCheck.Value)
			if e != nil || u.Version() != 7 || u.String() != cfg.TaskCheck.Value {
				log.Panicf("invalid archive id")
			}
			err = rpc.ApiGetJsonWithTimeout(rpc.EncodeURL(t.addr, "/api/topom/tasks/archive/%s/%s", auth, u.String()), &result, 30*time.Second)
		case "task-change":
			file, e := os.Open(cfg.TaskChange.Value)
			if e != nil {
				log.PanicError(e, "cannot open task file")
			}
			b, e := io.ReadAll(io.LimitReader(file, (32<<10)+1))
			file.Close()
			if e != nil || len(b) > 32<<10 || !json.Valid(b) {
				log.Panicf("invalid task file")
			}
			err = rpc.ApiPutJson(rpc.EncodeURL(t.addr, "/api/topom/tasks/%s", auth), json.RawMessage(b), &result)
		case "operation":
			if uuid.Validate(cfg.Operation.Value) != nil {
				log.Panicf("invalid operation id")
			}
			err = rpc.ApiGetJson(rpc.EncodeURL(t.addr, "/api/v1/operations/%s", cfg.Operation.Value), &result)
		case "leadership":
			err = rpc.ApiGetJson(rpc.EncodeURL(t.addr, "/api/topom/leadership/%s", auth), &result)
		case "move-slot":
			err = rpc.ApiPutJson(rpc.EncodeURL(t.addr, "/api/topom/slot-move/%s", auth), map[string]any{"expected_epoch": cfg.RecordEpoch.Value, "confirm": true, "slot": argumentIntegerMust(cfg.Sid, "--sid"), "from": argumentIntegerMust(cfg.GidFrom, "--gid-from"), "to": argumentIntegerMust(cfg.GidTo, "--gid-to")}, &result)
		case "step-down":
			err = rpc.ApiPutJson(rpc.EncodeURL(t.addr, "/api/topom/leadership/step-down/%s", auth), map[string]any{"expected_epoch": cfg.RecordEpoch.Value, "confirm": true}, &result)
		}
		if err != nil {
			log.PanicError(err, "managed Core operation failed")
		}
		fmt.Println(string(result))
	case "recovery":
		v, err := t.recoveryClient(cfg).Recovery()
		if err != nil {
			log.PanicErrorf(err, "recovery inspection failed")
		}
		b, err := json.MarshalIndent(v, "", "    ")
		if err != nil {
			log.PanicErrorf(err, "encode recovery view")
		}
		fmt.Println(string(b))
	case "recovery-ack":
		req := topom.RecoveryAck{ID: cfg.RecoveryAck.Value, Epoch: cfg.RecordEpoch.Value, Version: cfg.RecordVersion.Value}
		if err := t.recoveryClient(cfg).AckRecovery(req); err != nil {
			log.PanicErrorf(err, "acknowledge recovery record failed")
		}
		fmt.Println("OK")
	case "shutdown":
		t.handleShutdown(cfg)
	case "reload":
		t.handleReload(cfg)
	case "log-level":
		t.handleLogLevel(cfg)
	case "slots-assign", "slots-status":
		t.handleSlotsCommand(cfg)
	case "create-proxy", "online-proxy", "remove-proxy", "reinit-proxy", "proxy-status":
		t.handleProxyCommand(cfg)
	case "create-group", "remove-group", "resync-group", "group-add", "group-del",
		"group-status", "replica-groups", "promote-server":
		t.handleGroupCommand(cfg)
	case "sentinel-add", "sentinel-del", "sentinel-resync":
		t.handleSentinelCommand(cfg)
	case "sync-action":
		t.handleSyncActionCommand(cfg)
	case "slot-action":
		t.handleSlotActionCommand(cfg)
	case "rebalance":
		t.handleSlotRebalance(cfg)
	case "acl", "acl-sync", "acl-set":
		t.handleACLCommand(cfg)
	case "rdb-analysis-remote-fetch":
		t.handleRDBAnalysisRemoteFetch(cfg)
	case "pitr-create", "pitr-list", "pitr-get", "pitr-cancel", "pitr-remove":
		t.handlePitrCommand(cfg)
	default:
		t.handleOverview(cfg)
	}
}

// 受限接管阶段不会开放普通模型查询。显式选择集群的客户端已用该集群的
// 服务密钥签名，可以直接构造核对请求，单机仍从模型取得名称。
func (t *cmdCore) recoveryClient(cfg *adminConfig) *topom.ApiClient {
	if !cfg.Cluster.Provided {
		return t.newTopomClient()
	}
	c := topom.NewApiClient(t.addr)
	c.SetXAuth(cfg.Cluster.Value)
	return c
}

func (t *cmdCore) newTopomClient() *topom.ApiClient {
	c := topom.NewApiClient(t.addr)

	log.Debugf("call rpc model to core %s", t.addr)
	p, err := c.Model()
	if err != nil {
		log.PanicErrorf(err, "call rpc model to core %s failed", t.addr)
	}
	log.Debugf("call rpc model OK")

	// The xauth comes from the model, so the separate XPing handshake would
	// only re-validate what the first real request already checks. Skipping it
	// removes one serial round trip from every kibikv-admin command.
	c.SetXAuth(p.ProductName)

	return c
}

func (t *cmdCore) handleOverview(cfg *adminConfig) {
	var cmd = cfg.Command
	switch cmd {
	case "", "config", "model", "slots", "stats", "group", "proxy", "list-group", "list-proxy":
	default:
		cmd = ""
	}

	c := t.newTopomClient()

	// --list-group / --list-proxy only print the topology models. The
	// /api/topom/topology endpoint carries exactly those two arrays, so read
	// that instead of Stats(), whose payload also renders the 1024 slots and
	// every stats map.
	if cmd == "list-group" || cmd == "list-proxy" {
		log.Debugf("call rpc topology to core %s", t.addr)
		topology, err := c.Topology()
		if err != nil {
			log.PanicErrorf(err, "call rpc topology to core %s failed", t.addr)
		}
		log.Debugf("call rpc topology OK")

		b, err := json.MarshalIndent(listTopologyObject(cmd, topology), "", "    ")
		if err != nil {
			log.PanicErrorf(err, "json marshal failed")
		}
		fmt.Println(string(b))
		return
	}

	log.Debugf("call rpc overview to core %s", t.addr)
	o, err := c.Overview()
	if err != nil {
		log.PanicErrorf(err, "call rpc overview to core %s failed", t.addr)
	}
	log.Debugf("call rpc overview OK")

	var obj any
	switch cmd {
	default:
		obj = o
	case "config":
		obj = o.Config
	case "model":
		obj = o.Model
	case "stats":
		obj = o.Stats
	case "slots":
		if o.Stats != nil {
			obj = o.Stats.Slots
		}
	case "group":
		if o.Stats != nil {
			obj = o.Stats.Group
		}
	case "proxy":
		if o.Stats != nil {
			obj = o.Stats.Proxy
		}
	}

	b, err := json.MarshalIndent(obj, "", "    ")
	if err != nil {
		log.PanicErrorf(err, "json marshal failed")
	}
	fmt.Println(string(b))
}

// listTopologyObject selects the array --list-group / --list-proxy print.
// topology.Group / topology.Proxy carry exactly Stats().Group.Models /
// Stats().Proxy.Models, so the rendered JSON is unchanged.
func listTopologyObject(cmd string, topology *topom.Topology) any {
	if topology == nil {
		return nil
	}
	if cmd == "list-group" {
		return topology.Group
	}
	return topology.Proxy
}

func (t *cmdCore) handleLogLevel(cfg *adminConfig) {
	c := t.newTopomClient()

	s := argumentMust(cfg.LogLevel, "--log-level")

	var v log.LogLevel
	if !v.ParseFromString(s) {
		log.Panicf("option --log-level = %s", s)
	}

	log.Debugf("call rpc loglevel to core %s", t.addr)
	if err := c.LogLevel(v); err != nil {
		log.PanicErrorf(err, "call rpc loglevel to core %s failed", t.addr)
	}
	log.Debugf("call rpc loglevel OK")
}

func (t *cmdCore) handleShutdown(cfg *adminConfig) {
	c := t.newTopomClient()

	log.Debugf("call rpc shutdown to core %s", t.addr)
	if err := c.Shutdown(); err != nil {
		log.PanicErrorf(err, "call rpc shutdown to core %s failed", t.addr)
	}
	log.Debugf("call rpc shutdown OK")
}

func (t *cmdCore) handleReload(cfg *adminConfig) {
	c := t.newTopomClient()

	log.Debugf("call rpc reload to core %s", t.addr)
	if err := c.Reload(); err != nil {
		log.PanicErrorf(err, "call rpc reload to core %s failed", t.addr)
	}
	log.Debugf("call rpc reload OK")
}

func (t *cmdCore) handleSlotsCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch {

	case cfg.SlotsStatus.Value:

		log.Debugf("call rpc slots to core %s", t.addr)
		o, err := c.Slots()
		if err != nil {
			log.PanicErrorf(err, "call rpc slots to core %s failed", t.addr)
		}
		log.Debugf("call rpc slots OK")

		b, err := json.MarshalIndent(o, "", "    ")
		if err != nil {
			log.PanicErrorf(err, "json marshal failed")
		}
		fmt.Println(string(b))

	case cfg.SlotsAssign.Value && cfg.Offline.Value:

		beg := argumentIntegerMust(cfg.Beg, "--beg")
		end := argumentIntegerMust(cfg.End, "--end")

		slots := []*models.SlotMapping{}
		for i := beg; i <= end; i++ {
			slots = append(slots, &models.SlotMapping{
				Id: i,
			})
		}

		if !cfg.Confirm.Value {
			b, err := json.MarshalIndent(slots, "", "    ")
			if err != nil {
				log.PanicErrorf(err, "json marshal failed")
			}
			fmt.Println(string(b))
			return
		}

		log.Debugf("call rpc slots-assign to core %s", t.addr)
		if err := c.SlotsAssignOffline(slots); err != nil {
			log.PanicErrorf(err, "call rpc slots-assign to core %s failed", t.addr)
		}
		log.Debugf("call rpc slots-assign OK")

	case cfg.SlotsAssign.Value && !cfg.Offline.Value:

		beg := argumentIntegerMust(cfg.Beg, "--beg")
		end := argumentIntegerMust(cfg.End, "--end")
		gid := argumentIntegerMust(cfg.Gid, "--gid")

		slots := []*models.SlotMapping{}
		for i := beg; i <= end; i++ {
			slots = append(slots, &models.SlotMapping{
				Id: i, GroupId: gid,
			})
		}

		if !cfg.Confirm.Value {
			b, err := json.MarshalIndent(slots, "", "    ")
			if err != nil {
				log.PanicErrorf(err, "json marshal failed")
			}
			fmt.Println(string(b))
			return
		}

		log.Debugf("call rpc slots-assign to core %s", t.addr)
		if err := c.SlotsAssignGroup(slots); err != nil {
			log.PanicErrorf(err, "call rpc slots-assign to core %s failed", t.addr)
		}
		log.Debugf("call rpc slots-assign OK")

	}
}

func (t *cmdCore) handleACLCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch cfg.Command {
	case "acl":
		log.Debugf("call rpc acl get to core %s", t.addr)
		view, err := c.GetACL()
		if err != nil {
			log.PanicErrorf(err, "call rpc acl get to core %s failed", t.addr)
		}
		b, err := json.MarshalIndent(view, "", "    ")
		if err != nil {
			log.PanicErrorf(err, "json marshal failed")
		}
		fmt.Println(string(b))

	case "acl-sync":
		log.Debugf("call rpc acl sync to core %s", t.addr)
		view, err := c.SyncACL()
		if err != nil {
			log.PanicErrorf(err, "call rpc acl sync to core %s failed", t.addr)
		}
		pretty, err := json.MarshalIndent(view, "", "    ")
		if err != nil {
			log.PanicErrorf(err, "json marshal failed")
		}
		fmt.Println(string(pretty))

	case "acl-set":
		path := argumentMust(cfg.ACLSet, "--acl-set")
		b, err := os.ReadFile(path)
		if err != nil {
			log.PanicErrorf(err, "read acl file failed")
		}
		req := &topom.ACLUpdateRequest{}
		if err := httpx.DecodeACLJSON(bytes.NewReader(b), req); err != nil {
			log.PanicErrorf(err, "decode acl file failed")
		}
		if !cfg.Confirm.Value {
			pretty, err := json.MarshalIndent(redactACLUpdateRequest(req), "", "    ")
			if err != nil {
				log.PanicErrorf(err, "json marshal failed")
			}
			fmt.Println(string(pretty))
			return
		}
		log.Debugf("call rpc acl set to core %s", t.addr)
		view, err := c.SetACL(req)
		if err != nil {
			log.PanicErrorf(err, "call rpc acl set to core %s failed", t.addr)
		}
		pretty, err := json.MarshalIndent(view, "", "    ")
		if err != nil {
			log.PanicErrorf(err, "json marshal failed")
		}
		fmt.Println(string(pretty))
	}
}

func redactACLUpdateRequest(req *topom.ACLUpdateRequest) *topom.ACLUpdateRequest {
	if req == nil {
		return nil
	}
	redactRules := func(rules []string) []string {
		out := slices.Clone(rules)
		for i, rule := range out {
			token := strings.TrimSpace(rule)
			if token != "" && strings.ContainsAny(token[:1], "><!#") {
				out[i] = "<redacted>"
			}
		}
		return out
	}
	redacted := &topom.ACLUpdateRequest{
		ExpectedRevision: req.ExpectedRevision,
		Enabled:          req.Enabled,
		Users:            make([]*topom.ACLUserUpdate, 0, len(req.Users)),
	}
	if req.Roles != nil {
		roles := make([]*models.ACLRole, len(*req.Roles))
		for i, role := range *req.Roles {
			if role != nil {
				roles[i] = &models.ACLRole{Name: role.Name, Rules: redactRules(role.Rules)}
			}
		}
		redacted.Roles = &roles
	}
	for _, user := range req.Users {
		if user == nil {
			redacted.Users = append(redacted.Users, nil)
			continue
		}
		dup := &topom.ACLUserUpdate{
			Name:    user.Name,
			Enabled: user.Enabled,
			Rules:   redactRules(user.Rules),
		}
		if user.DB != nil {
			db := *user.DB
			dup.DB = &db
		}
		for range user.PasswordHashes {
			dup.PasswordHashes = append(dup.PasswordHashes, "<redacted>")
		}
		if user.NewPassword != "" {
			dup.NewPassword = "<redacted>"
		}
		redacted.Users = append(redacted.Users, dup)
	}
	return redacted
}

func (t *cmdCore) parseProxyTokens(cfg *adminConfig) []string {
	switch {

	default:

		log.Panicf("can't find specific proxy")

		return nil

	case cfg.Token.Provided:

		return []string{argumentMust(cfg.Token, "--token")}

	case cfg.Pid.Provided:

		pid := argumentIntegerMust(cfg.Pid, "--pid")

		c := t.newTopomClient()

		log.Debugf("call rpc stats to core %s", t.addr)
		s, err := c.Stats()
		if err != nil {
			log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
		}
		log.Debugf("call rpc stats OK")

		var tokens []string

		for _, p := range s.Proxy.Models {
			if p.Id == pid {
				tokens = append(tokens, p.Token)
			}
		}

		if len(tokens) != 0 {
			return tokens
		}

		if !cfg.Force.Value {
			log.Panicf("can't find specific proxy with id = %d", pid)
		}
		return nil

	case cfg.Addr.Provided:

		addr := argumentMust(cfg.Addr, "--addr")

		c := t.newTopomClient()

		log.Debugf("call rpc stats to core %s", t.addr)
		s, err := c.Stats()
		if err != nil {
			log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
		}
		log.Debugf("call rpc stats OK")

		var tokens []string

		for _, p := range s.Proxy.Models {
			if p.AdminAddr == addr {
				tokens = append(tokens, p.Token)
			}
		}

		if len(tokens) != 0 {
			return tokens
		}

		if !cfg.Force.Value {
			log.Panicf("can't find specific proxy with addr = %s", addr)
		}
		return nil

	}
}

func (t *cmdCore) handleProxyCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch cfg.Command {

	case "create-proxy":

		addr := argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc create-proxy to core %s", t.addr)
		if err := c.CreateProxy(addr); err != nil {
			log.PanicErrorf(err, "call rpc create-proxy to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-proxy OK")

	case "online-proxy":

		addr := argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc online-proxy to core %s", t.addr)
		if err := c.OnlineProxy(addr); err != nil {
			log.PanicErrorf(err, "call rpc online-proxy to core %s failed", t.addr)
		}
		log.Debugf("call rpc online-proxy OK")

	case "remove-proxy":

		force := cfg.Force.Value

		for _, token := range t.parseProxyTokens(cfg) {
			log.Debugf("call rpc remove-proxy to core %s", t.addr)
			if err := c.RemoveProxy(token, force); err != nil {
				log.PanicErrorf(err, "call rpc remove-proxy to core %s failed", t.addr)
			}
			log.Debugf("call rpc remove-proxy OK")
		}

	case "reinit-proxy":

		switch {

		default:

			for _, token := range t.parseProxyTokens(cfg) {
				log.Debugf("call rpc reinit-proxy to core %s", t.addr)
				if err := c.ReinitProxy(token); err != nil {
					log.PanicErrorf(err, "call rpc reinit-proxy to core %s failed", t.addr)
				}
				log.Debugf("call rpc reinit-proxy OK")
			}

		case cfg.All.Value:

			log.Debugf("call rpc stats to core %s", t.addr)
			s, err := c.Stats()
			if err != nil {
				log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
			}
			log.Debugf("call rpc stats OK")

			for _, p := range s.Proxy.Models {
				fmt.Printf("reinit proxy: %s\n", p.Encode())
				log.Debugf("call rpc reinit-proxy to core %s", t.addr)
				if err := c.ReinitProxy(p.Token); err != nil {
					log.PanicErrorf(err, "call rpc reinit-proxy to core %s failed", t.addr)
				}
				log.Debugf("call rpc reinit-proxy OK")
			}

		}

	case "proxy-status":

		log.Debugf("call rpc stats to core %s", t.addr)
		s, err := c.Stats()
		if err != nil {
			log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
		}
		log.Debugf("call rpc stats OK")

		var format string
		var wpid int
		for _, p := range s.Proxy.Models {
			wpid = max(wpid, len(strconv.Itoa(p.Id)))
		}
		format += fmt.Sprintf("proxy-%%0%dd [T] %%s", wpid)

		var waddr1, waddr2 int
		for _, p := range s.Proxy.Models {
			waddr1 = max(waddr1, len(p.AdminAddr))
			waddr2 = max(waddr2, len(p.ProxyAddr))
		}
		format += fmt.Sprintf(" [A] %%-%ds", waddr1)
		format += fmt.Sprintf(" [P] %%-%ds", waddr2)

		for _, p := range s.Proxy.Models {
			var xfmt string
			switch stats := s.Proxy.Stats[p.Token]; {
			case stats == nil:
				xfmt = "[?] " + format
			case stats.Error != nil:
				xfmt = "[E] " + format
			case stats.Timeout || stats.Stats == nil:
				xfmt = "[T] " + format
			default:
				xfmt = "[ ] " + format
			}
			fmt.Printf(xfmt, p.Id, p.Token, p.AdminAddr, p.ProxyAddr)
			fmt.Println()
		}
	}
}

func (t *cmdCore) handleGroupCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch cfg.Command {

	case "create-group":

		gid := argumentIntegerMust(cfg.Gid, "--gid")

		log.Debugf("call rpc create-group to core %s", t.addr)
		if err := c.CreateGroup(gid); err != nil {
			log.PanicErrorf(err, "call rpc create-group to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-group OK")

	case "remove-group":

		gid := argumentIntegerMust(cfg.Gid, "--gid")

		log.Debugf("call rpc remove-group to core %s", t.addr)
		if err := c.RemoveGroup(gid); err != nil {
			log.PanicErrorf(err, "call rpc remove-group to core %s failed", t.addr)
		}
		log.Debugf("call rpc remove-group OK")

	case "resync-group":

		switch {

		case cfg.All.Value:

			stats, err := c.Stats()
			if err != nil {
				log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
			}
			log.Debugf("call rpc stats OK")

			for _, g := range stats.Group.Models {
				log.Debugf("call rpc resync-group [%d] to core %s", g.Id, t.addr)
				if err := c.ResyncGroup(g.Id); err != nil {
					log.PanicErrorf(err, "call rpc resync-group to core %s failed", t.addr)
				}
			}
			log.Debugf("call rpc resync-group OK")

		default:

			gid := argumentIntegerMust(cfg.Gid, "--gid")

			log.Debugf("call rpc resync-group to core %s", t.addr)
			if err := c.ResyncGroup(gid); err != nil {
				log.PanicErrorf(err, "call rpc resync-group to core %s failed", t.addr)
			}
			log.Debugf("call rpc resync-group OK")

		}

	case "group-add":

		gid, addr := argumentIntegerMust(cfg.Gid, "--gid"), argumentMust(cfg.Addr, "--addr")
		var dc string
		if cfg.Datacenter.Provided {
			dc = cfg.Datacenter.Value
		}

		log.Debugf("call rpc group-add-server to core %s", t.addr)
		if err := c.GroupAddServer(gid, dc, addr); err != nil {
			log.PanicErrorf(err, "call rpc group-add-server to core %s failed", t.addr)
		}
		log.Debugf("call rpc group-add-server OK")

	case "group-del":

		gid, addr := argumentIntegerMust(cfg.Gid, "--gid"), argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc group-del-server to core %s", t.addr)
		if err := c.GroupDelServer(gid, addr); err != nil {
			log.PanicErrorf(err, "call rpc group-del-server to core %s failed", t.addr)
		}
		log.Debugf("call rpc group-del-server OK")

	case "replica-groups":

		gid, addr := argumentIntegerMust(cfg.Gid, "--gid"), argumentMust(cfg.Addr, "--addr")
		value := cfg.Enable.Value

		log.Debugf("call rpc replica-groups to core %s", t.addr)
		if err := c.EnableReplicaGroups(gid, addr, value); err != nil {
			log.PanicErrorf(err, "call rpc replica-groups to core %s failed", t.addr)
		}
		log.Debugf("call rpc replica-groups to core OK")

	case "promote-server":

		gid, addr := argumentIntegerMust(cfg.Gid, "--gid"), argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc group-promote-server to core %s", t.addr)
		if err := c.GroupPromoteServer(gid, addr); err != nil {
			log.PanicErrorf(err, "call rpc group-promote-server to core %s failed", t.addr)
		}
		log.Debugf("call rpc group-promote-server OK")

		fallthrough

	case "group-status":

		log.Debugf("call rpc stats to core %s", t.addr)
		s, err := c.Stats()
		if err != nil {
			log.PanicErrorf(err, "call rpc stats to core %s failed", t.addr)
		}
		log.Debugf("call rpc stats OK")

		var format string
		var wgid, widx int
		for _, g := range s.Group.Models {
			wgid = max(wgid, len(strconv.Itoa(g.Id)))
			for i, _ := range g.Servers {
				widx = max(widx, len(strconv.Itoa(i)))
			}
		}
		format += fmt.Sprintf("group-%%0%dd [%%0%dd]", wgid, widx)

		var waddr int
		for _, g := range s.Group.Models {
			for _, x := range g.Servers {
				waddr = max(waddr, len(x.Addr))
			}
		}
		format += fmt.Sprintf(" %%-%ds", waddr)

		for _, g := range s.Group.Models {
			for i, x := range g.Servers {
				var addr = x.Addr
				switch stats := s.Group.Stats[addr]; {
				case stats == nil:
					fmt.Printf("[?] "+format, g.Id, i, addr)
				case stats.Error != nil:
					fmt.Printf("[E] "+format, g.Id, i, addr)
				case stats.Timeout || stats.Stats == nil:
					fmt.Printf("[T] "+format, g.Id, i, addr)
				default:
					var master string
					if s, ok := stats.Stats["master_addr"]; ok {
						master = s + ":" + stats.Stats["master_link_status"]
					} else {
						master = "NO:ONE"
					}
					var expect string
					if i == 0 {
						expect = "NO:ONE"
					} else {
						expect = g.Servers[0].Addr + ":up"
					}
					if master == expect {
						fmt.Printf("[ ] "+format, g.Id, i, addr)
					} else {
						fmt.Printf("[X] "+format, g.Id, i, addr)
					}
					fmt.Printf("      ==> %s", master)
				}
				fmt.Println()
			}
		}
	}
}

func (t *cmdCore) handleSentinelCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch cfg.Command {

	case "sentinel-add":

		addr := argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc add-sentinel to core %s", t.addr)
		if err := c.AddSentinel(addr); err != nil {
			log.PanicErrorf(err, "call rpc add-sentinel to core %s failed", t.addr)
		}
		log.Debugf("call rpc add-sentinel OK")

	case "sentinel-del":

		addr := argumentMust(cfg.Addr, "--addr")

		force := cfg.Force.Value

		log.Debugf("call rpc del-sentinel to core %s", t.addr)
		if err := c.DelSentinel(addr, force); err != nil {
			log.PanicErrorf(err, "call rpc del-sentinel to core %s failed", t.addr)
		}
		log.Debugf("call rpc del-sentinel OK")

	case "sentinel-resync":

		log.Debugf("call rpc resync-sentinels to core %s", t.addr)
		if err := c.ResyncSentinels(); err != nil {
			log.PanicErrorf(err, "call rpc resync-sentinels to core %s failed", t.addr)
		}
		log.Debugf("call rpc resync-sentinels OK")

	}
}

func (t *cmdCore) handleSyncActionCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch {

	case cfg.Create.Value:

		addr := argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc create-sync-action to core %s", t.addr)
		if err := c.SyncCreateAction(addr); err != nil {
			log.PanicErrorf(err, "call rpc create-sync-action to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-sync-action OK")

	case cfg.Remove.Value:

		addr := argumentMust(cfg.Addr, "--addr")

		log.Debugf("call rpc remove-sync-action to core %s", t.addr)
		if err := c.SyncRemoveAction(addr); err != nil {
			log.PanicErrorf(err, "call rpc remove-sync-action to core %s failed", t.addr)
		}
		log.Debugf("call rpc remove-sync-action OK")

	}

}

func (t *cmdCore) handleSlotActionCommand(cfg *adminConfig) {
	c := t.newTopomClient()

	switch {

	case cfg.Create.Value:

		sid := argumentIntegerMust(cfg.Sid, "--sid")
		gid := argumentIntegerMust(cfg.Gid, "--gid")

		log.Debugf("call rpc create-slot-action to core %s", t.addr)
		if err := c.SlotCreateAction(sid, gid); err != nil {
			log.PanicErrorf(err, "call rpc create-slot-action to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-slot-action OK")

	case cfg.Remove.Value:

		sid := argumentIntegerMust(cfg.Sid, "--sid")

		log.Debugf("call rpc remove-slot-action to core %s", t.addr)
		if err := c.SlotRemoveAction(sid); err != nil {
			log.PanicErrorf(err, "call rpc remove-slot-action to core %s failed", t.addr)
		}
		log.Debugf("call rpc remove-slot-action OK")

	case cfg.CreateSome.Value:

		src := argumentIntegerMust(cfg.GidFrom, "--gid-from")
		dst := argumentIntegerMust(cfg.GidTo, "--gid-to")
		num := argumentIntegerMust(cfg.NumSlots, "--num-slots")

		log.Debugf("call rpc create-slot-action-some to core %s", t.addr)
		if err := c.SlotCreateActionSome(src, dst, num); err != nil {
			log.PanicErrorf(err, "call rpc create-slot-action-some to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-slot-action-some OK")

	case cfg.CreateRange.Value:

		beg := argumentIntegerMust(cfg.Beg, "--beg")
		end := argumentIntegerMust(cfg.End, "--end")
		gid := argumentIntegerMust(cfg.Gid, "--gid")

		log.Debugf("call rpc create-slot-action-range to core %s", t.addr)
		if err := c.SlotCreateActionRange(beg, end, gid); err != nil {
			log.PanicErrorf(err, "call rpc create-slot-action-range to core %s failed", t.addr)
		}
		log.Debugf("call rpc create-slot-action-range OK")

	case cfg.Interval.Provided:

		value := argumentIntegerMust(cfg.Interval, "--interval")

		log.Debugf("call rpc slot-action-interval to core %s", t.addr)
		if err := c.SetSlotActionInterval(value); err != nil {
			log.PanicErrorf(err, "call rpc slot-action-interval to core %s failed", t.addr)
		}
		log.Debugf("call rpc slot-action-interval OK")

	case cfg.Disabled.Provided:

		value := argumentIntegerMust(cfg.Disabled, "--disabled")

		log.Debugf("call rpc slot-action-disabled to core %s", t.addr)
		if err := c.SetSlotActionDisabled(value != 0); err != nil {
			log.PanicErrorf(err, "call rpc slot-action-disabled to core %s failed", t.addr)
		}
		log.Debugf("call rpc slot-action-disabled OK")

	}
}

func (t *cmdCore) handleSlotRebalance(cfg *adminConfig) {
	c := t.newTopomClient()

	confirm := cfg.Confirm.Value

	log.Debugf("call rpc slot-rebalance to core %s", t.addr)
	plans, err := c.SlotsRebalance(confirm)
	if err != nil {
		log.PanicErrorf(err, "call rpc slot-rebalance to core %s failed", t.addr)
	}
	log.Debugf("call rpc slot-rebalance OK")

	if len(plans) == 0 {
		fmt.Println("nothing changes")
	} else {
		var slotIds = make([]int, 0, len(plans))
		for sid := range plans {
			slotIds = append(slotIds, sid)
		}
		slices.Sort(slotIds)

		var gid, beg, end = -1, 0, -1
		for _, sid := range slotIds {
			if beg <= end {
				if sid == end+1 && plans[sid] == gid {
					end = sid
					continue
				}
				fmt.Printf("[%04d,%04d] => %d\n", beg, end, gid)
			}
			beg, end, gid = sid, sid, plans[sid]
		}
		if beg <= end {
			fmt.Printf("[%04d,%04d] => %d\n", beg, end, gid)
		}
		fmt.Println("done")
	}
}
