package main

import (
	"os/exec"
	"testing"
)

// 使用发布脚本本身，避免在测试中另写一份任务请求构造逻辑。
func TestManagedConsoleActions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node.js for Console controller tests")
	}
	cmd := exec.Command(node, "testdata/managed-console.cjs")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Console actions: %v\n%s", err, out)
	}
}
