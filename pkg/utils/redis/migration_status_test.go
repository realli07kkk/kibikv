package redis

import "testing"

func TestAsyncStatusFields(t *testing.T) {
	if v, e := parseAsyncMigration(nil); v != nil || e != nil {
		t.Fatal(v, e)
	}
	batch := []any{"emitted_msgs", "4", "keys", "3", "maxbytes", "1234", "maxbulks", "9", "timeout", "100"}
	row := []any{"host", "::1", "port", "6379", "used", "1", "timeout", "5000", "lastuse", "1580000000000", "since_lastuse", "20", "sending_msgs", "2", "blocked_clients", "1", "batched_iterator", batch}
	v, e := parseAsyncMigration(row)
	if e != nil || v.Target != "[::1]:6379" || v.Batch == nil || v.Batch.Emitted != 4 || v.Blocked != 1 {
		t.Fatal(v, e)
	}
	for _, bad := range []any{row[:17], row[2:], append([]any{"port", "1"}, row[2:]...), append(row[:17:17], batch[:8]), append(row[:17:17], 0)} {
		if _, e := parseAsyncMigration(bad); e == nil {
			t.Fatal(bad)
		}
	}
}
