// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

//go:build cgo && cgo_jemalloc
// +build cgo,cgo_jemalloc

package unsafe2

import (
	"unsafe"

	"github.com/realli07kkk/kibikv/internal/jemalloc"
)

func cgo_malloc(n int) unsafe.Pointer {
	return jemalloc.Alloc(n)
}

func cgo_free(ptr unsafe.Pointer) {
	jemalloc.Free(ptr)
}
