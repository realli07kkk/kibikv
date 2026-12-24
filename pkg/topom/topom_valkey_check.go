// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// valkeyServerName is the INFO server "server_name" reported by the kibikv-server
// built on Valkey. Stock Redis reports "redis", Valkey builds without the KibiKV
// patch report "valkey" but lack SLOTSINFO.
const valkeyServerName = "valkey"

// verifyValkeySlotServer is the single admission check shared by group-server
// admission and slot-migration preparation (contract D12). A node qualifies only
// when INFO server reports server_name:valkey AND SLOTSINFO answers with a
// well-formed slot map. Strict profiles also require the embedded command and
// configuration baseline. SlotsInfo() validates the reply shape, so a server that
// answers SLOTSINFO with garbage or an error is rejected. It returns the run_id
// from the same INFO reply so the admission cache can detect a restart without
// another round trip.
func (s *Topom) verifyValkeySlotServer(pool *redis.Pool, addr string) (runID string, err error) {
	c, err := pool.GetClient(addr)
	if err != nil {
		return "", errors.Errorf("server %s is not reachable to verify it is a Valkey codis-server: %v", addr, err)
	}
	defer pool.PutClient(c)

	info, err := c.Info()
	if err != nil {
		return "", errors.Errorf("server %s failed to answer INFO server: %v", addr, err)
	}
	if name := info["server_name"]; name != valkeyServerName {
		return "", errors.Errorf("server %s is not a Valkey codis-server (server_name=%q)", addr, name)
	}
	if _, err := c.SlotsInfo(); err != nil {
		return "", errors.Errorf("server %s does not support SLOTSINFO: %v", addr, err)
	}
	if s.config.ValkeyStrictAdmissionEnabled {
		inspection := s.nodeCapabilities(c, info, true, false)
		if e := inspection.admissionError(); e != nil {
			return "", errors.Errorf("server %s rejected by strict Valkey admission: %v", addr, e)
		}
	}
	return info["run_id"], nil
}

// admitValkeySlotServer runs the D12 admission check for addr through the
// shared server admission cache. A forced check always talks to the node: that
// is what GroupAddServer and the first entry of SlotActionPrepare use, so the
// admission defense line keeps seeing the real node state. Otherwise a verdict
// that is still within its TTL and matches the run_id the stats collector last
// observed is reused with no RPC at all. Any failure invalidates the verdict, so
// a restarted or disconnected node is always re-checked.
func (s *Topom) admitValkeySlotServer(pool *redis.Pool, addr string, force bool) error {
	_, err := s.admittedSlotServerRunID(pool, addr, force)
	return err
}

func (s *Topom) admittedSlotServerRunID(pool *redis.Pool, addr string, force bool) (string, error) {
	if s.managed != nil {
		r := s.managed.resources[addr]
		if r.Kind != "server" {
			return "", errors.New("server outside cluster inventory")
		}
		runID, err := s.verifyValkeySlotServer(pool, addr)
		if err != nil {
			return "", err
		}
		if runID != r.BootID {
			return "", errors.New("server boot identity changed")
		}
		return runID, nil
	}
	required := 0
	if s.config.ValkeyStrictAdmissionEnabled {
		required = s.config.ValkeyAdmissionDatabases
	}
	if !force {
		runID, reachable := s.observedServerRunID(addr)
		if reachable && serverAdmission.hit(addr, time.Now(), runID, required) {
			return runID, nil
		}
		// A node the stats collector reports unreachable, or one that restarted
		// with a new run_id, must not keep its old verdict.
		if !reachable {
			serverAdmission.invalidate(addr)
		}
	}
	runID, err := s.verifyValkeySlotServer(pool, addr)
	if err != nil {
		serverAdmission.invalidate(addr)
		return "", err
	}
	serverAdmission.store(addr, time.Now(), runID, required)
	return runID, nil
}

// checkSlotActionServers applies the admission check to the source and target
// master of a slot migration, so a node that never passed group admission (for
// example a stale server entry in the coordinator store) cannot enter a
// replication, HA or migration flow. force is set by SlotActionPrepare, which
// must validate in real time; the migration loop passes false to reuse a warm
// verdict. Callers must not hold Topom.mu.
func (s *Topom) checkSlotActionServers(sid int, from, dest string, force bool) error {
	var previous string
	for _, addr := range []string{from, dest} {
		if addr == "" {
			continue
		}
		runID, err := s.admittedSlotServerRunID(s.action.redisp, addr, force)
		if err != nil {
			return errors.Errorf("slot-[%d] rejected: %v", sid, err)
		}
		if runID != "" && runID == previous {
			return errors.Errorf("slot-[%d] rejected: source and target have the same run_id", sid)
		}
		previous = runID
	}
	return nil
}
