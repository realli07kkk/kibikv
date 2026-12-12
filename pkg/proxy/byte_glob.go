package proxy

// Redis 通配符按字节工作。不能按 Unicode 字符或文件系统路径解释二进制键。
type globPart struct {
	star bool
	mask [4]uint64
}

func (p *globPart) add(b byte) { p.mask[b/64] |= 1 << (b % 64) }
func (p *globPart) invert() {
	for i := range p.mask {
		p.mask[i] = ^p.mask[i]
	}
}

type byteGlob []globPart

func compileByteGlob(pattern []byte) byteGlob {
	out := make(byteGlob, 0, len(pattern))
	for i := 0; i < len(pattern); i++ {
		var p globPart
		switch pattern[i] {
		case '*':
			if len(out) > 0 && out[len(out)-1].star {
				continue
			}
			p.star = true
		case '?':
			p.invert()
		case '[':
			i++
			invert := i < len(pattern) && pattern[i] == '^'
			if invert {
				i++
			}
			for i < len(pattern) && pattern[i] != ']' {
				switch {
				case pattern[i] == '\\' && i+1 < len(pattern):
					i++
					p.add(pattern[i])
				case i+2 < len(pattern) && pattern[i+1] == '-':
					a, b := int(pattern[i]), int(pattern[i+2])
					for k := min(a, b); k <= max(a, b); k++ {
						p.add(byte(k))
					}
					i += 2
				default:
					p.add(pattern[i])
				}
				i++
			}
			if invert {
				p.invert()
			}
		default:
			if pattern[i] == '\\' && i+1 < len(pattern) {
				i++
			}
			p.add(pattern[i])
		}
		out = append(out, p)
	}
	return out
}

// 只回退到最后一个星号，避免递归。整个查询共用预算，耗尽时调用方须返回错误。
func (g byteGlob) match(key []byte, budget *int) bool {
	if g == nil || len(g) == 1 && g[0].star {
		return true
	}
	i, j, star, at := 0, 0, -1, 0
	for j < len(key) {
		*budget--
		if *budget < 0 {
			return false
		}
		switch {
		case i < len(g) && g[i].star:
			star, at = i, j
			i++
		case i < len(g) && g[i].mask[key[j]/64]&(1<<(key[j]%64)) != 0:
			i++
			j++
		case star >= 0:
			at++
			i, j = star+1, at
		default:
			return false
		}
	}
	return i == len(g) || i+1 == len(g) && g[i].star
}
