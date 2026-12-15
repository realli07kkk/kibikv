package cli

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

func TestConfigureCPURuntime(t *testing.T) {
	if os.Getenv("KIBIKV_TEST_RUNTIME_CPU") == "1" {
		n, automatic, err := ConfigureCPU(String{Value: "auto", Provided: true}, 17)
		if err != nil || !automatic || n != 2 || runtime.GOMAXPROCS(0) != 2 {
			t.Fatalf("runtime policy %d %t %v", n, automatic, err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConfigureCPURuntime$")
	cmd.Env = append(os.Environ(), "KIBIKV_TEST_RUNTIME_CPU=1", "GOMAXPROCS=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("子进程 %v %s", err, out)
	}
}

func TestConfigureCPUCompatibility(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	for _, tt := range []struct {
		option String
		want   int
	}{{String{}, 3}, {String{Value: "1", Provided: true}, 1}} {
		n, auto, err := ConfigureCPU(tt.option, 3)
		if err != nil || auto || n != tt.want || runtime.GOMAXPROCS(0) != tt.want {
			t.Fatalf("numeric policy %d %v %v", n, auto, err)
		}
	}
	if _, _, err := ConfigureCPU(String{Value: "unknown", Provided: true}, 3); err == nil {
		t.Fatal("未知模式未拒绝")
	}
}
