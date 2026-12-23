// Package sharding 定义 KibiKV 的持久化分片契约。客户端发现的 CRC16 逻辑 slot 不参与数据选路。
package sharding

import (
	"bytes"
	"hash/crc32"
)

const SlotCount = 1024

// Tag 返回第一个左括号和之后第一个右括号之间的字节，包括空标签。
// 无完整括号时返回完整键。结果与输入共用存储。
func Tag(key []byte) ([]byte, bool) {
	if i := bytes.IndexByte(key, '{'); i >= 0 {
		if j := bytes.IndexByte(key[i+1:], '}'); j >= 0 {
			return key[i+1 : i+1+j], true
		}
	}
	return key, false
}

func Hash(key []byte) uint32 {
	part, _ := Tag(key)
	return crc32.ChecksumIEEE(part)
}

func Slot(key []byte) int { return int(Hash(key) % SlotCount) }
