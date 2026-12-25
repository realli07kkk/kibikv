package redis

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PrimaryObservation 同时绑定 Sentinel 给出的配置版本、地址及实际进程标识。
// 只供撤销旧许可和核对使用，不创建提升许可。
type PrimaryObservation struct {
	Addr, Boot string
	Epoch      int64
}

type primaryVote struct {
	voter    string
	observed PrimaryObservation
}

func primaryAgreement(votes []primaryVote) (PrimaryObservation, error) {
	var empty PrimaryObservation
	seen := map[string]bool{}
	latest := PrimaryObservation{Epoch: -1}
	for _, vote := range votes {
		if vote.voter == "" {
			continue
		}
		if seen[vote.voter] {
			return empty, errors.New("duplicate Sentinel identity")
		}
		seen[vote.voter] = true
		if vote.observed.Epoch < 0 {
			return empty, errors.New("invalid Sentinel epoch")
		}
		if vote.observed.Epoch > latest.Epoch {
			latest = vote.observed
		}
	}
	if latest.Addr == "" || latest.Boot == "" || latest.Epoch < 0 {
		return empty, errors.New("missing Sentinel primary")
	}
	count := 0
	for _, vote := range votes {
		if vote.voter == "" || vote.observed.Epoch < latest.Epoch {
			continue
		}
		if vote.observed != latest {
			return empty, errors.New("conflicting Sentinel primary")
		}
		count++
	}
	if count <= len(votes)/2 {
		return empty, errors.New("no majority at latest Sentinel epoch")
	}
	return latest, nil
}

// AgreedPrimary 额外核对同一组在最高配置版本上的多数一致结论。
// 保留原 MastersWithEpoch 的兼容算法，避免改变单机订阅语义。
func (s *Sentinel) AgreedPrimary(ctx context.Context, servers []string, gid int) (PrimaryObservation, error) {
	if gid < 1 || len(servers) < 3 || len(servers) > 32 || s.IsCanceled() {
		return PrimaryObservation{}, errors.New("invalid Sentinel group")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.Context, cancel)
	defer stop()
	votes := make([]primaryVote, len(servers))
	var wg sync.WaitGroup
	for i, addr := range servers {
		wg.Go(func() {
			var vote primaryVote
			err := s.dispatch(ctx, addr, time.Second, func(c *Client) error {
				id, err := c.Do("SENTINEL", "MYID")
				if err != nil {
					return err
				}
				vote.voter, _ = id.(string)
				raw, err := c.Do("SENTINEL", "MASTER", s.NodeName(gid))
				fields, err := replyStringMap(raw, err)
				if err != nil {
					return err
				}
				// 即使新主身份尚未确认，也不能忽略已观察到的更高配置版本。
				epoch, err := strconv.ParseInt(fields["config-epoch"], 10, 64)
				if err != nil || epoch < 0 || fields["name"] != s.NodeName(gid) {
					vote.observed.Epoch = -1
					return nil
				}
				vote.observed.Epoch = epoch
				port, err := strconv.ParseUint(fields["port"], 10, 16)
				if err != nil || port == 0 || fields["ip"] == "" || fields["runid"] == "" || fields["runid"] == "?" || strings.TrimSpace(fields["flags"]) != "master" {
					return nil
				}
				vote.observed = PrimaryObservation{net.JoinHostPort(fields["ip"], fields["port"]), fields["runid"], epoch}
				return nil
			})
			if err == nil {
				votes[i] = vote
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return PrimaryObservation{}, ctx.Err()
	}
	return primaryAgreement(votes)
}
