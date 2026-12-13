package rdbdiff

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

func indexFixture(t *testing.T, dir string, b *Budget, group int, rows ...record) Source {
	t.Helper()
	x, e := New(dir, b)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(x.Close)
	for _, r := range rows {
		if e := x.Add(r.db, r.key, r.kind, r.size); e != nil {
			t.Fatal(e)
		}
	}
	if e = x.Seal(); e != nil {
		t.Fatal(e)
	}
	return Source{x, group}
}

func TestCompareAcrossGroupsAndDBs(t *testing.T) {
	d := t.TempDir()
	b := &Budget{Limit: 1 << 20}
	long := strings.Repeat("a", 2000)
	before := []Source{
		indexFixture(t, d, b, 1, record{key: "move", size: 25}, record{key: "in-both"}, record{key: "gone", size: 35}, record{db: 1, key: "x", size: 5, kind: "hash"}, record{key: long + "a", size: 1}),
		indexFixture(t, d, b, 2, record{key: "in-both"}, record{key: "x", size: 42}),
	}
	after := []Source{
		indexFixture(t, d, b, 1, record{key: "in-both"}, record{db: 1, key: "x", size: 55, kind: "list"}, record{key: "\xff", size: 99}, record{key: long + "b", size: 5}),
		indexFixture(t, d, b, 2, record{key: "move", size: 45}, record{key: "x", size: 10}),
	}
	v, e := Compare(t.Context(), before, after, 10)
	if e != nil || v.Ambiguous != 1 || v.Shared != 3 || v.Added.Count != 2 || v.Removed.Count != 2 || v.Growth.Count != 2 || v.Moved.Count != 1 || v.Retyped.Count != 1 || v.Shrink.Count != 1 {
		t.Fatal(v, e)
	}
	if v.Growth.Top[0].Delta != 50 || v.Growth.Top[0].DB != 1 || v.Moved.Top[0].Before.Group != 1 || v.Moved.Top[0].After.Group != 2 || v.Shrink.Top[0].Delta != -32 || !v.Added.Top[0].Base64 || v.Added.Top[0].Key != "/w==" || !v.Added.Top[1].Long || v.Added.Top[1].Key == v.Removed.Top[1].Key {
		t.Fatal(v)
	}
	files, e := os.ReadDir(d)
	if e != nil || len(files) != 0 || b.Used() == 0 {
		t.Fatal(files, e, b.Used())
	}
	for _, s := range append(before, after...) {
		s.Index.Close()
	}
	if b.Used() != 0 {
		t.Fatal(b.Used())
	}
	if _, e = Compare(t.Context(), before, after, 10); !errors.Is(e, ErrIndex) {
		t.Fatal(e)
	}
}

func TestLargeExternalMergeAndCancellation(t *testing.T) {
	d := t.TempDir()
	b := &Budget{Limit: 32 << 20}
	a := indexFixture(t, d, b, 1)
	x, e := New(d, b)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	const count = chunkEntries*2 + 1
	for i := count; i > 0; i-- {
		if e = x.Add(i%9, fmt.Sprint(i), "string", int64(i)); e != nil {
			t.Fatal(e)
		}
	}
	if e = x.Seal(); e != nil || len(x.runs) < 3 {
		t.Fatal(x.runs, e)
	}
	before := []Source{a}
	after := []Source{{x, 1}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e = Compare(ctx, before, after, 1); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	v, e := Compare(t.Context(), before, after, 3)
	if e != nil || v.Added.Count != count || len(v.Added.Top) != 3 || v.Added.Top[2].Delta != count-2 {
		t.Fatal(e, v)
	}
	if _, e = x.file.WriteAt([]byte{0}, x.reserved-1); e != nil {
		t.Fatal(e)
	}
	if _, e = Compare(t.Context(), before, after, 1); !errors.Is(e, ErrIndex) {
		t.Fatal("corrupt run", e)
	}
}

func TestIndexOwnershipAndBudget(t *testing.T) {
	dir := t.TempDir()
	b := &Budget{Limit: 2 * (headerBytes + 1)}
	a := indexFixture(t, dir, b, 1, record{key: "x"})
	x, _ := New(dir, b)
	defer x.Close()
	for range 2 {
		if e := x.Add(0, "y", "", 1); e != nil {
			t.Fatal(e)
		}
	}
	if e := x.Seal(); !errors.Is(e, ErrLimit) {
		t.Fatal(e)
	}
	if !a.Index.acquire() {
		t.Fatal("acquire")
	}
	a.Index.Close()
	if b.Used() != headerBytes+1 || a.Index.acquire() {
		t.Fatal("released before last reader")
	}
	a.Index.release()
	if b.Used() != 0 {
		t.Fatal(b.Used())
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			y, e := New(dir, b)
			if e != nil {
				t.Error(e)
				return
			}
			defer y.Close()
			if e = y.Add(0, "z", "", 1); e != nil {
				t.Error(e)
			}
			if e = y.Seal(); e != nil && e != ErrLimit {
				t.Error(e)
			}
			if b.Used() > b.Limit {
				t.Error("over budget")
			}
		})
	}
	wg.Wait()
	if b.Used() != 0 {
		t.Fatal(b.Used())
	}
}

func TestWalkExtendedMetadata(t *testing.T) {
	dir := t.TempDir()
	budget := &Budget{Limit: 1 << 20}
	payload := strings.Repeat("\x00\xff", 8193)
	x, err := New(dir, budget)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	if err = x.Add(0, "a", "string", 1); err != nil {
		t.Fatal(err)
	}
	if err = x.flush(); err != nil {
		t.Fatal(err)
	}
	if err = x.Add(0, "b", payload, 2); err != nil {
		t.Fatal(err)
	}
	if err = x.Seal(); err != nil {
		t.Fatal(err)
	}
	if budget.Used() < int64(len(payload)) {
		t.Fatal("扩展元数据没有计入预算")
	}
	src := []Source{{Index: x, Group: 1}}
	count := 0
	visit := func(a, b Entry, dup bool) {
		count++
		if dup || a != b || a.Key == "b" && a.Metadata != payload {
			t.Fatal("扩展元数据读回错误")
		}
	}
	if e := Walk(t.Context(), src, src, visit); e != nil || count != 2 {
		t.Fatal(e, count)
	}
	if _, err := x.file.WriteAt([]byte{1}, x.runs[0].length); err != nil {
		t.Fatal(err)
	}
	if e := Walk(t.Context(), src, src, visit); !errors.Is(e, ErrIndex) {
		t.Fatal("未检出损坏的扩展元数据", e)
	}
	x.Close()
	if budget.Used() != 0 {
		t.Fatal(budget.Used())
	}
}
