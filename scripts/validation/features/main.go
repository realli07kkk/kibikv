// Command features 从 Go 模型导出部署侧只读静态约束。默认只校验。
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func main() {
	write := flag.Bool("write", false, "更新部署静态规则")
	flag.Parse()
	rules := models.ManagedFeatures()
	if err := models.ValidateManagedFeatures(rules); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	data, err := json.MarshalIndent(rules, "", "  ")
	if err != nil {
		panic(err)
	}
	data = append(data, '\n')
	const path = "deploy/templates/managed-features.json"
	if *write {
		if err := os.WriteFile(path, data, 0644); err != nil {
			panic(err)
		}
		return
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, current) {
		fmt.Fprintln(os.Stderr, "静态准入规则与 Go 模型不符，请先核对能力变更，再运行 go run ./scripts/validation/features -write")
		os.Exit(1)
	}
	fmt.Println("共享 Core 四项能力静态规则一致")
}
