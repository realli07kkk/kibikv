//go:build darwin && cgo

package telemetry

/*
#include <mach/mach.h>
static long long resident_bytes(void) {
 mach_task_basic_info_data_t info;
 mach_msg_type_number_t n = MACH_TASK_BASIC_INFO_COUNT;
 if (task_info(mach_task_self(), MACH_TASK_BASIC_INFO, (task_info_t)&info, &n) != KERN_SUCCESS) return 0;
 return info.resident_size;
}
*/
import "C"

import "github.com/realli07kkk/kibikv/pkg/utils"

// getrusage 的最大值不能表示当前驻留内存。
func residentBytes(_ *utils.Usage) int64 { return int64(C.resident_bytes()) }
