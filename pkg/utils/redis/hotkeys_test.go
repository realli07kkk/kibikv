package redis

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHotKeysDecode(t *testing.T) {
	key := "secret\x00\xff"
	raw := []any{[]any{"db", int64(3), "qps", int64(123), "key", key}}
	rows, err := parseHotKeys(raw, 10)
	if err != nil || len(rows) != 1 || rows[0].DB != 3 || rows[0].QPS != 123 || string(rows[0].Key) != key {
		t.Fatal(err, rows)
	}
	data, _ := json.Marshal(rows)
	if strings.Contains(string(data), "secret") {
		t.Fatal("key leak")
	}
	for _, row := range []any{[]any{"key", key, "db", 0, "db", 4}, []any{"key", key, "db", 0, "qps", -3}, []any{"key", key}, key} {
		if _, err := parseHotKeys([]any{row}, 1); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
	if _, err := parseHotKeys(raw, 0); err == nil {
		t.Fatal("limit ignored")
	}
}
