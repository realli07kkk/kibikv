//go:build cgo && cgo_jemalloc

package jemalloc

import (
	"sync"
	"testing"
	"unsafe"
)

func TestAllocation(t *testing.T) {
	if Alloc(-1) != nil {
		t.Fatal("negative allocation accepted")
	}
	Free(nil)
	for _, n := range []int{0, 1, 63, 4096, 16384, 65537, 1 << 20} {
		p := Alloc(n)
		if p == nil {
			t.Fatalf("allocation of %d bytes failed", n)
		}
		b := unsafe.Slice((*byte)(p), n)
		for i := range b {
			b[i] = byte(i)
		}
		for i, v := range b {
			if v != byte(i) {
				t.Fatalf("block of %d bytes corrupted at %d", n, i)
			}
		}
		Free(p)
	}
}

// 连接的缓冲区可能由另一个 goroutine 回收。
func TestConcurrentFree(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 64 {
				p := Alloc(32768 + j)
				if p == nil {
					t.Error("allocation failed")
					return
				}
				*(*byte)(p) = byte(i)
				wg.Go(func() {
					if *(*byte)(p) != byte(i) {
						t.Error("block aliased")
					}
					Free(p)
				})
			}
		})
	}
	wg.Wait()
}
