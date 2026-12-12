package httpx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// DecodeStrictJSON 用于新增的策略接口。拒绝未知字段、重复字段和 null，避免输错
// 限定字段时将一条窄范围策略意外扩大到整个产品。
func DecodeStrictJSON(b []byte, dst any) error {
	if !utf8.Valid(b) {
		return fmt.Errorf("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := checkStrictValue(dec, 0); err != nil {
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

func checkStrictValue(dec *json.Decoder, depth int) error {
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
		if marker == '{' {
			k, e := dec.Token()
			name, ok := k.(string)
			name = strings.ToLower(name)
			if e != nil || !ok || seen[name] {
				return fmt.Errorf("invalid or duplicate JSON field")
			}
			seen[name] = true
		}
		if e := checkStrictValue(dec, depth+1); e != nil {
			return e
		}
	}
	_, err = dec.Token()
	return err
}
