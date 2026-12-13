//go:build cgo && cgo_jemalloc

// Package jemalloc 只为 Proxy 的堆外缓冲区提供成对的分配与释放。
package jemalloc

/*
#cgo CFLAGS: -std=gnu99 -D_REENTRANT
#cgo darwin CPPFLAGS: -I${SRCDIR}/darwin
#cgo linux CPPFLAGS: -D_GNU_SOURCE -I${SRCDIR}/../../scripts/tmp/proxy-jemalloc/include
#cgo CPPFLAGS: -I${SRCDIR}/../../third_party/jemalloc-5.2.1/include
#cgo LDFLAGS: -lm
#cgo linux LDFLAGS: -ldl -lrt

#include <jemalloc/jemalloc.h>
#if JEMALLOC_VERSION_MAJOR != 5 || JEMALLOC_VERSION_MINOR != 2 || JEMALLOC_VERSION_BUGFIX != 1
#error "KibiKV Proxy requires jemalloc 5.2.1 headers"
#endif
*/
import "C"
import "unsafe"

// Alloc 返回未初始化的内存。分配失败时由调用方回退至 Go 堆。
func Alloc(bytes int) unsafe.Pointer {
	if bytes < 0 {
		return nil
	}
	return C.je_malloc(C.size_t(bytes))
}

// Free 只接受 Alloc 的原始返回值，不能传入切片偏移地址或 Go 指针。
func Free(base unsafe.Pointer) {
	C.je_free(base)
}
