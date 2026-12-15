package cli

import (
	"fmt"
	"runtime"
	"strconv"
)

// ConfigureCPU 保留旧版数字和省略参数时的行为。auto 不写 GOMAXPROCS，
// 让 Go 在启动和运行期间自行处理环境变量、进程亲和性及 Linux CPU 配额。
func ConfigureCPU(option String, fallback int) (n int, automatic bool, err error) {
	if option.Provided && option.Value == "auto" {
		return runtime.GOMAXPROCS(0), true, nil
	}
	n = fallback
	if option.Provided {
		n, err = strconv.Atoi(option.Value)
		if err != nil {
			return 0, false, fmt.Errorf("option --ncpu must be an integer or auto: %w", err)
		}
	}
	runtime.GOMAXPROCS(n)
	return n, false, nil
}
