package redis

import (
	"testing"
	"time"
)

func TestOTelSentinelPairs(t *testing.T) {
	s := NewSentinel("test", "")
	defer s.Cancel()
	pending := map[int]sentinelTiming{}
	results := map[string]time.Duration{}
	now := time.Now()
	event := func(channel, description string, ms int) {
		s.observeTiming(pending, channel, description, now.Add(time.Duration(ms)*time.Millisecond), func(k string, v time.Duration) { results[k] += v })
	}
	event("+sdown", "master other-1 addr 99", 0)
	event("+sdown", "replica test-1 addr 99", 0)
	event("+odown", "master test-1 addr 99", 1)
	event("+sdown", "master test-1 addr 99", 2)
	event("+odown", "master test-1 addr 99", 5)
	event("+try-failover", "master test-1 addr 99", 6)
	event("-sdown", "master test-1 addr 99", 9)
	event("+elected-leader", "master test-1 addr 99", 12)
	event("+elected-leader", "master test-1 addr 99", 13)
	event("+try-failover", "master test-2 addr 99", 13)
	event("-failover-abort-not-elected", "master test-2 addr 99", 21)
	if len(pending) != 0 || results["detection"] != 3*time.Millisecond || results["election"] != 6*time.Millisecond || results["not_elected"] != 8*time.Millisecond {
		t.Fatal(pending, results)
	}
}
