//go:build !darwin || !cgo

package telemetry

import (
	"runtime"

	"github.com/realli07kkk/kibikv/pkg/utils"
)

func residentBytes(u *utils.Usage) int64 {
	if runtime.GOOS == "linux" {
		return u.MemTotal()
	}
	return 0
}
