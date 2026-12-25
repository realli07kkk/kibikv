package redis

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestSentinelPrimaryAgreement(t *testing.T) {
	n := PrimaryObservation{"node:1", "new", 4}
	old := PrimaryObservation{"node:2", "old", 3}
	for name, votes := range map[string][]primaryVote{
		"majority":            {{"a", n}, {"b", n}, {"c", old}},
		"missing":             {{"a", n}, {}, {}},
		"newer unknown":       {{"a", old}, {"b", old}, {"c", PrimaryObservation{Epoch: 4}}},
		"newer unknown first": {{"c", PrimaryObservation{Epoch: 4}}, {"a", old}, {"b", old}},
		"latest conflict":     {{"a", n}, {"b", n}, {"c", PrimaryObservation{Epoch: 4}}},
		"newer minority":      {{"a", old}, {"b", old}, {"c", n}},
		"duplicate":           {{"a", n}, {"a", n}, {"b", n}},
		"conflict":            {{"a", n}, {"b", n}, {"c", PrimaryObservation{"node:1", "other", 4}}},
	} {
		result, err := primaryAgreement(votes)
		if (name == "majority") != (err == nil) || err == nil && result != n {
			t.Fatal(name, result, err)
		}
	}
}

func TestSentinelPrimaryAgreementNewerUnknown(t *testing.T) {
	s := NewSentinel("orders", "")
	defer s.Cancel()
	for _, fields := range [][2]string{{"?", "master"}, {"new", "master,s_down"}} {
		var voters []string
		for _, id := range []string{"new", "old-a", "old-b"} {
			v := newRedisClientTestServer(t, func(args []string) *redistest.Resp {
				if len(args) == 2 && strings.EqualFold(args[1], "MYID") {
					return redistest.Bulk(id)
				}
				epoch, boot, flags := "3", "old", "master"
				if id == "new" {
					epoch, boot, flags = "4", fields[0], fields[1]
				}
				return sentinelStringMap("name", "orders-1", "ip", "127.0.0.1", "port", "6380", "flags", flags, "runid", boot, "config-epoch", epoch)
			})
			voters = append(voters, v.Addr())
		}
		if _, err := s.AgreedPrimary(t.Context(), voters, 1); err == nil {
			t.Fatal("unconfirmed newer primary ignored")
		}
	}
}
