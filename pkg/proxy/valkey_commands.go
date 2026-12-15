// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

// 单键访问标记由 commandgen 从实际内核定义生成。
func registerValkeyCommandOps(table map[string]OpInfo) {
	for name, flag := range valkeyCommandSpecs {
		table[name] = OpInfo{Name: name, Flag: flag}
	}
}
