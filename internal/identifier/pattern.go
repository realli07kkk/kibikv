// Package identifier 校验只含 ASCII 的有界名称。
package identifier

import "regexp"

type Pattern struct {
	min, max int
	re       *regexp.Regexp
}

// MustCompile 只接收程序内的固定字符规则。将字节数和字符集分开判断，
// 避免正则编译器在每个进程启动时展开大量可选重复项。
func MustCompile(min, max int, body string) Pattern {
	if min < 1 || max < min {
		panic("invalid identifier length")
	}
	return Pattern{min, max, regexp.MustCompile("^(?:" + body + ")$")}
}

func (p Pattern) MatchString(s string) bool {
	return len(s) >= p.min && len(s) <= p.max && p.re.MatchString(s)
}
