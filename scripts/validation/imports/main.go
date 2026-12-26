// Command imports 核对当前工具链实际选择的生产包与测试包边界。
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	module = "github.com/realli07kkk/kibikv/"
	proxy  = module + "pkg/proxy"
	models = module + "pkg/models"
)

type pkg struct {
	ImportPath, Dir                              string
	Imports, TestImports, XTestImports           []string
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
	Incomplete                                   bool
}
type graph map[string]pkg
type edge struct{ from, to string }
type exception struct {
	edge
	reason, issue, until string
}

// 仅允许现有包内测试从明确的两个入口装配集成环境。无生产豁免。
var allow = []exception{
	{edge{proxy, models + "/etcd"}, "在线注册测试读取真实协调器", "KIBI-0017", "迁出 online_integration_test.go 后移除"},
	{edge{proxy, proxy + "/etcdonline"}, "在线注册测试构造驱动", "KIBI-0017", "迁出 online_integration_test.go 后移除"},
}

func contains(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}
func blocked(origin, path string) bool {
	if origin == models && path == proxy {
		return true
	}
	for _, root := range []string{models + "/etcd", proxy + "/etcdonline", module + "pkg/topom", module + "cmd", module + "deploy", "go.etcd.io/etcd/client", "github.com/coreos/etcd/clientv3"} {
		if contains(path, root) {
			return true
		}
	}
	return false
}

func list(dir, tags string, paths ...string) (graph, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("空包集合")
	}
	args := []string{"list", "-mod=readonly", "-deps", "-json=Dir,ImportPath,Imports,TestImports,XTestImports,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Incomplete"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.Command("go", append(args, paths...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=")
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	g := graph{}
	dec := json.NewDecoder(bytes.NewReader(b))
	for {
		var p pkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if p.Incomplete || p.ImportPath == "" {
			return nil, fmt.Errorf("不完整包 %q", p.ImportPath)
		}
		g[p.ImportPath] = p
	}
	return g, nil
}

func load(dir, tags string, roots []string) (graph, error) {
	g, err := list(dir, tags, roots...)
	if err != nil {
		return nil, err
	}
	// 用原始包的测试边，不把 go list -test 的合成包误当成生产依赖。
	var extra []string
	for _, root := range roots {
		p := g[root]
		for _, name := range slices.Concat(p.TestImports, p.XTestImports) {
			if _, ok := g[name]; !ok && name != "C" {
				extra = append(extra, name)
			}
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		added, err := list(dir, tags, slices.Compact(extra)...)
		if err != nil {
			return nil, err
		}
		for k, v := range added {
			g[k] = v
		}
	}
	return g, nil
}

// 要求发布图中真正编入绑定。环境中的 GOFLAGS 不参与显式两套构建。
func checkBuild(g graph, tags string) error {
	const allocator = module + "internal/jemalloc"
	tagged := slices.Contains(strings.FieldsFunc(tags, func(c rune) bool { return c == ',' || c == ' ' }), "cgo_jemalloc")
	linked := slices.Contains(g[module+"pkg/utils/unsafe2"].Imports, allocator)
	if tagged != linked || tagged && len(g[allocator].CgoFiles) == 0 {
		return fmt.Errorf("cgo_jemalloc 目标与实际构建不符，请检查 CGO_ENABLED 和本机工具链")
	}
	return nil
}

// 按路径顺序广度优先，每个目标只报告第一条最短链。
func check(g graph, roots []string, exceptions []exception) ([]string, error) {
	if len(roots) == 0 {
		return nil, fmt.Errorf("空检查起点")
	}
	allowed := map[edge]bool{}
	for _, x := range exceptions {
		if _, duplicate := allowed[x.edge]; duplicate || x.from != proxy || (x.to != models+"/etcd" && x.to != proxy+"/etcdonline") || x.reason == "" || x.issue == "" || x.until == "" {
			return nil, fmt.Errorf("测试例外无效或过宽 %v", x.edge)
		}
		allowed[x.edge] = false
	}
	var failures []string
	for _, root := range roots {
		p, ok := g[root]
		if !ok {
			return nil, fmt.Errorf("缺少起点 %s", root)
		}
		for i, first := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
			mode := []string{"生产", "包内测试", "外部测试"}[i]
			// 经测试驱动可达的路径不能掩盖另一条从普通辅助包到达的违规链。
			visited := [2]map[string]bool{{root: true, "C": true}, {root: true, "C": true}}
			q := [][]string{{root}}
			for len(q) > 0 {
				path := q[0]
				q = q[1:]
				from := path[len(path)-1]
				deps := g[from].Imports
				if len(path) == 1 {
					deps = first
				}
				deps = slices.Clone(deps)
				slices.Sort(deps)
				for _, to := range deps {
					driver := 0
					if i == 1 {
						firstHop := to
						if len(path) > 1 {
							firstHop = path[1]
						}
						if _, allowedDriver := allowed[edge{root, firstHop}]; allowedDriver {
							driver = 1
						}
					}
					seen := visited[driver]
					if seen[to] {
						continue
					}
					next, ok := g[to]
					if !ok || next.Incomplete {
						return nil, fmt.Errorf("%s 图不完整 %s -> %s", mode, from, to)
					}
					if key := (edge{from, to}); i == 1 && len(path) == 1 {
						if _, ok := allowed[key]; ok {
							site, err := location(p, to, i, true)
							if err != nil {
								return nil, err
							}
							if !strings.HasPrefix(site, "pkg/proxy/online_integration_test.go:") || strings.Contains(site, ",") {
								return nil, fmt.Errorf("测试例外来源变化 %s -> %s", site, to)
							}
							allowed[key] = true
						}
					}
					seen[to] = true
					chain := append(slices.Clone(path), to)
					driverEdge := driver == 1 && (to == models+"/etcd" || to == proxy+"/etcdonline" || contains(to, "go.etcd.io/etcd/client"))
					if blocked(root, to) && !driverEdge {
						source, err := location(g[from], to, i, len(path) == 1)
						if err != nil {
							return nil, err
						}
						failures = append(failures, fmt.Sprintf("%s %s (%s)，请通过 models.Client 或 OnlineRegistry 由入口装配", mode, strings.Join(chain, " -> "), source))
						continue
					}
					q = append(q, chain)
				}
			}
		}
	}
	for _, x := range exceptions {
		if !allowed[x.edge] {
			return nil, fmt.Errorf("测试例外已过期 %v", x.edge)
		}
	}
	slices.Sort(failures)
	return failures, nil
}

func location(p pkg, to string, mode int, first bool) (string, error) {
	files := slices.Concat(p.GoFiles, p.CgoFiles)
	if first && mode == 1 {
		files = p.TestGoFiles
	} else if first && mode == 2 {
		files = p.XTestGoFiles
	}
	var sites []string
	fs := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fs, filepath.Join(p.Dir, name), nil, parser.ImportsOnly)
		if err != nil {
			return "", err
		}
		for _, imp := range f.Imports {
			if v, _ := strconv.Unquote(imp.Path.Value); v == to {
				sites = append(sites, fmt.Sprintf("%s/%s:%d", strings.TrimPrefix(p.ImportPath, module), name, fs.Position(imp.Pos()).Line))
			}
		}
	}
	if len(sites) > 0 {
		slices.Sort(sites)
		return strings.Join(sites, ","), nil
	}
	return "", fmt.Errorf("源文件与构建图不一致 %s -> %s", p.ImportPath, to)
}

func main() {
	tags := flag.String("tags", "", "额外构建标签")
	flag.Parse()
	info, err := exec.Command("go", "env", "GOOS", "GOARCH", "CGO_ENABLED").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("KIBI-0017 %s GOFLAGS=cleared tags=%q\n", strings.Join(strings.Fields(string(info)), " "), *tags)
	roots := []string{models, proxy}
	g, err := load(".", *tags, roots)
	if err == nil {
		err = checkBuild(g, *tags)
	}
	if err == nil {
		var failures []string
		failures, err = check(g, roots, allow)
		if err == nil && len(failures) > 0 {
			err = fmt.Errorf("%s", strings.Join(failures, "\n"))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("通过 %s 和 %s，生产、包内测试、外部测试分开核对。%d 个包，%d 条测试接线。\n", models, proxy, len(g), len(allow))
}
