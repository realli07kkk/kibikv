package identifier

import (
	"regexp"
	"strings"
	"testing"
)

func TestIdentifierBoundaries(t *testing.T) {
	for _, tc := range []struct {
		min, max       int
		body, previous string
	}{
		{1, 96, "[a-z][a-z0-9_]*", "^[a-z][a-z0-9_]{0,95}$"},
		{1, 128, "[a-zA-Z0-9_]+", "^[a-zA-Z0-9_]{1,128}$"},
		{8, 64, "[a-zA-Z0-9_-]+", "^[a-zA-Z0-9_-]{8,64}$"},
		{20, 64, "[a-zA-Z0-9_-]+", "^[a-zA-Z0-9_-]{20,64}$"},
	} {
		old, current := regexp.MustCompile(tc.previous), MustCompile(tc.min, tc.max, tc.body)
		for _, n := range []int{0, 1, tc.min - 1, tc.min, tc.max - 1, tc.max, tc.max + 1} {
			s := strings.Repeat("a", n)
			for _, key := range []string{s, "_" + s, s + "1", s + "-", s + "\n", s + "\x00", s + "中", s + "\xff"} {
				if current.MatchString(key) != old.MatchString(key) {
					t.Fatalf("%s 对 %q 的判断改变", tc.previous, key)
				}
			}
		}
	}
}
