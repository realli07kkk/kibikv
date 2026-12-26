package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

func TestSharedCurrentReadBarrier(t *testing.T) {
	for _, tc := range []struct {
		name    string
		end     int64
		cancel  bool
		wantErr error
		calls   int
	}{
		{"caught-up", 105, false, nil, 2}, {"still-behind", 104, false, etcd.ErrStaleRead, 2}, {"deadline", 104, true, etcd.ErrStaleRead, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b revisionBarrier
			b.note(105)
			b.note(103)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			applied := int64(103)
			calls, commits := 0, 0
			err := b.read(ctx, 103, func(floor int64) error {
				calls++
				if floor != 105 {
					t.Fatalf("wrong revision %d", floor)
				}
				read := applied
				if calls > 1 {
					read = tc.end
				}
				if tc.cancel {
					cancel()
				}
				if read < floor {
					return etcd.ErrStaleRead
				}
				applied = read
				return nil
			})
			if err == nil {
				commits++
			} else {
				w := httptest.NewRecorder()
				operationError(w, err)
				if w.Code != 503 || w.Body.String() != "{\"error\":\"revision_unavailable\"}\n" {
					t.Fatal(w.Code, w.Body.String())
				}
			}
			if calls != tc.calls || !errors.Is(err, tc.wantErr) || (err != nil && (commits != 0 || applied != 103)) || (err == nil && (commits != 1 || applied != 105)) {
				t.Fatalf("%d %v %d %d", calls, err, applied, commits)
			}
			if b.repaired.Load() != int64(commits) || b.unavailable.Load() != 1-int64(commits) {
				t.Fatal("reread accounting")
			}
			// 读取方的外部要求和失败结果都不是已经应用的版本。
			if !errors.Is(b.read(ctx, 106, func(n int64) error { return etcd.ErrUnsafe }), etcd.ErrUnsafe) || b.confirmed.Load() != 105 {
				t.Fatal("failed read advanced revision")
			}
		})
	}
}
