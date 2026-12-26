package httpx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DecodeStrictJSON 用于新增的策略接口。拒绝未知字段、重复字段和 null，避免输错
// 限定字段时将一条窄范围策略意外扩大到整个集群。
func DecodeStrictJSON(b []byte, dst any) error {
	return DecodeStrictJSONWithMap(b, dst, "")
}

// DecodeStrictJSONWithMap 仅在指定的顶层字典内按原样区分键名。结构体字段仍按
// encoding/json 的大小写兼容规则识别重复项，避免把节点 A 和 a 当成同一个字典键。
func DecodeStrictJSONWithMap(b []byte, dst any, field string) error {
	if !utf8.Valid(b) {
		return fmt.Errorf("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := checkStrictValue(dec, 0, field, false); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	dec = json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON fields: %w", err)
	}
	return nil
}

func checkStrictValue(dec *json.Decoder, depth int, field string, exact bool) error {
	if depth > 24 {
		return fmt.Errorf("JSON too deep")
	}
	t, err := dec.Token()
	if err != nil || t == nil {
		return fmt.Errorf("missing or null JSON value")
	}
	marker, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	var seen map[string]bool
	if marker == '{' {
		seen = make(map[string]bool)
	}
	for dec.More() {
		childMap := false
		if marker == '{' {
			k, e := dec.Token()
			name, ok := k.(string)
			childMap = depth == 0 && field != "" && strings.EqualFold(name, field)
			if !exact {
				// 与 encoding/json 的 Unicode 简单折叠保持一致，例如长 s 和 S。
				name = strings.Map(func(r rune) rune {
					for {
						next := unicode.SimpleFold(r)
						if next <= r {
							return next
						}
						r = next
					}
				}, name)
			}
			if e != nil || !ok || seen[name] {
				return fmt.Errorf("invalid or duplicate JSON field")
			}
			seen[name] = true
		}
		if e := checkStrictValue(dec, depth+1, field, childMap); e != nil {
			return e
		}
	}
	_, err = dec.Token()
	return err
}
