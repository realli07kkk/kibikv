package main

import (
	"bytes"
	"os"
	"testing"
)

func TestGeneratedKeyTable(t *testing.T) {
	data, err := generate("../..")
	if err != nil {
		t.Fatal(err)
	}
	checked, err := os.ReadFile("../../single_key_gen.go")
	if err != nil || !bytes.Equal(checked, data) {
		t.Fatal("检查内核差异后运行 go generate ./pkg/proxy", err)
	}
}
