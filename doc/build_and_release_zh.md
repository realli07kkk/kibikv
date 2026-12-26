# 构建与发布指南

本仓库用 Go modules 管理 Go 依赖，`make` 是唯一的常规构建入口：它负责编译 Go 二进制、内嵌的 Valkey 9.2.2 KibiKV Server、前端资源和默认配置。本文说明常用命令、Go modules 约定、`kibikv-server` 的编译依赖与排障、多平台发布布局，以及测试和路径约定。

## 共享 Core 的隔离验收

`make check-managed-ha` 枚举当前版本可找到的包和测试，不代替实跑。`make test-managed-ha` 使用[本机清单](../scripts/validation/managed_ha.json)保留已有前缀选例，同时按包、完整名称、必要子测试和部署渲染用例核对本轮结果。缺少、跳过、重复冲突、缓存、执行中断或输入变化均不算通过。[证据及排障](../scripts/validation/README.md#共享-core-本机专项)按本机子条件记账。

在 macOS 或 Linux 完成本机编译后，显式指定两个可执行文件，运行 `KIBIKV_ETCD_SERVER_BINARY=/absolute/path/etcd KIBIKV_TEST_KIBIKV_SERVER="$PWD/bin/kibikv-server" make test-managed-ha`。缺少引擎或 etcd 时目标会失败。该目标运行竞态测试和部署渲染，包含[共享任务接管](managed_core_zh.md#本地验证)、原生多地址 Admin、[独立进程在线 slot 迁移](managed_core_zh.md#多入口在线-slot-迁移)、实际 RDB 文件回读、临时编译的 Shake 中断、Console 控制器、TLS 换根和受限恢复。需提供 Node.js 执行控制器用例。Server 必须从同版源码构建，旧二进制即使显示相同的 Valkey 版本也可能不支持 `kibikv-control-grant`。使用临时目录、回环监听和本轮创建的子进程，不能替代生产断电验收。详见[验证范围](managed_core_zh.md#本地验证与生产准入)。

打包仍检查兼容的独立 HA 二进制。共享节点用 [managed-core 模板](../deploy/templates/managed-core.service.template)，只依赖 Core 和目标机上的受管配置。部署渲染不会签发密钥、切换目录模式或安装服务。

## 跨版本本地回归

沿用上一节的两个临时依赖，执行 `make check-compat`。需要本机可读的完整提交 `0f3636507a6b1b3737bb3674dffb739651a4cd9d`、Go 工具链、模块缓存、Git、tar、Python 3 和回环监听。该组合仅为变更前快照与当前检出的同代回归，不推导其他发行版或生产支持范围。执行器归档固定提交，在临时目录用原产品源码编译两个版本。只有测试驱动共用。[兼容样本与命令](../scripts/validation/README.md#跨版本本机专项)维护对照、失败条件及复测步骤。

`go run -mod=readonly ./scripts/validation/features` 核对能力静态投影。评审登记变更后加 `-write` 更新部署投影，再执行模型测试、部署测试和混合版本检查。能力阶段和默认值不得随生成物自动改变。

## 常用命令

`make check-imports` 用本机默认构建与 `cgo_jemalloc` 各取一次完整依赖图。先备好模块缓存，Linux 发布标签遵守下文平台探测要求。解析时禁用模块代理和 workspace 替换、禁止改写 `go.mod`。使用 `go run ./scripts/validation/imports -tags 标签` 可复核单一构建。取图时清空 GOFLAGS，发布标签要求实际链接 CGO 绑定。输出含 GOOS、GOARCH、CGO、GOFLAGS、范围、违规最短链和导入位置。缺包、过期的测试例外和不完整构建都返回失败。详见[代码地图](architecture_zh.md#代码地图)。

更新内嵌命令元数据时，先审核 [静态单键清单](../pkg/proxy/internal/commandgen/reviewed.go)，再运行 `go generate -mod=readonly ./pkg/proxy`，核对 `single_key_gen.go` 和命令兼容测试。普通构建使用已提交的生成表。验证分片还需在 `tools/kibikv-bench` 内执行 `go test -mod=readonly ./...`。有新引擎产物时，用 `KIBIKV_TEST_KIBIKV_SERVER` 指定本次构建的绝对路径以运行真实进程测试。参考[故障场景](runtime_and_recovery_zh.md)。

`make` 的默认目标是 `build-all`。本机构建包含 `kibikv-server`、`kibikv-core`、`kibikv-proxy`、`kibikv-admin`、`kibikv-ha`、`kibikv-console`、`kibikv-shake` 和 `kibikv-bench`。完整产物包含兼容命令与许可文件。`make kibikv-dashboard`、`make kibikv-fe` 和已有的 `codis-*` 目标转到对应的新目标，详见[兼容入口和升级说明](kibikv_rename_migration_zh.md)。

| 命令 | 作用 |
| --- | --- |
| `make` / `make build-all` / `make build-host` | host build，产物平铺在根 `bin/`，并刷新 `config/` 下的默认配置 |
| `make gotest` | 用版本 ldflags 执行 `go test ./cmd/... ./pkg/... ./internal/...` |
| `make test-valkey-slots` | 先执行 `kibikv-server` 构建，再用 Tcl 运行[内核 slot 与迁移契约](valkey_kibikv_server_zh.md#内核升级核对)。需要 Tcl 8.5、8.6 或 9.0 和本机回环端口 |
| `make gobench` | 在 `./pkg/...` 上跑 benchmark（`-gcflags -l -bench=. -v`） |
| `make kibikv-core` | 只构建 core，并用新二进制重写 `config/core.toml` |
| `make kibikv-proxy` | 只构建 proxy（带 `cgo_jemalloc`），并重写 `config/proxy.toml`；Linux 上会先跑 `jemalloc-config` |
| `make kibikv-shake` | 构建数据迁移 worker `bin/kibikv-shake` |
| `make kibikv-bench` | 通过独立模块构建 `bin/kibikv-bench` |
| `make kibikv-console` | 构建控制台网关，复制 `CONSOLE_RUNTIME_ASSETS` 列出的静态文件。日常构建无需图形工具 |
| `make kibikv-server` | 构建内嵌 Valkey 9.2.2，产出 `bin/kibikv-server` 与 `valkey-*` helper，并重写 `config/valkey.conf`、`config/sentinel.conf` |
| `make build-platforms` / `make release-platforms` | 按 `TARGET_PLATFORMS` 矩阵构建平台产物到 `bin/<os>-<arch>/` |
| `make build-no-redis-platform` | 只构建 Go 入口与 Console assets 到 `bin/<os>-<arch>-no-redis/`，不含 KibiKV Server |
| `make clean` | 删除 `bin/`、`scripts/tmp/` 和 `pkg/topom/gotest.tmp` |
| `make distclean` | 在 `clean` 基础上清理内嵌 Valkey 9.2.2 及其 jemalloc 构建输出 |

几个容易踩到的行为：

- `make kibikv-proxy` 和 `make kibikv-core` 会顺带刷新对应默认配置文件，配置文件格式属于对外契约，不要随手改动。
- `make kibikv-server` 生成 `config/valkey.conf` 时会在 `databases` 行后注入 `codis-enabled yes`（1024 slot 模式）和 `codis-migration-auth-user` / `codis-migration-auth-pass` 空占位，并校验注入结果；`config/sentinel.conf` 由 Valkey 9.2.2 的 `sentinel.conf` 注释掉 `sentinel` 行后生成。这两份文件是生成物，改配置模板请改 `extern/valkey-9.2.1` 下的原始文件。
- Go 单组件 target 依赖 `kibikv-deps`，创建 `bin/`、`config/`、`scripts/tmp/` 并用 `version` 脚本生成 `bin/version` 与 `bin/version.ldflags`。`kibikv-server` target 直接构建内嵌 Valkey 9.2.2。

绕过 make 直接构建单个组件也能跑通，代价是不会刷新默认配置，适合快速验证：

```bash
go test ./cmd/... ./pkg/...
go build -o bin/kibikv-core ./cmd/core
# 仅 Linux 首次构建或清理后需要先生成 Proxy 的平台头文件
if [ "$(go env GOHOSTOS)" = linux ]; then make jemalloc-config; fi
go build -tags cgo_jemalloc -o bin/kibikv-proxy ./cmd/proxy
```

## Go modules 约定

根模块为 `github.com/realli07kkk/kibikv`，独立压测模块为 `github.com/realli07kkk/kibikv/tools/kibikv-bench`。`version` 注入 `github.com/realli07kkk/kibikv/pkg/utils` 的版本与编译时间，独立工具通过自己的 Makefile 注入 `main.GitCommit`。

[用户文档站](../site/README.md)在 `site/` 内单独锁定 Hugo Module 和 OINK。根目录 `make`、`make gotest` 与 KibiKV 发行包不依赖 Hugo，也不生成站点。修改用户可见行为时按[两套文档的维护机制](README.md#两套文档的维护机制)检查工程文档和用户指南。修改站点或共享输入后，在仓库根执行 `python3 site/check.py`。站点单独构建，发布时只交付新生成的静态目录。

依赖从 `go.mod` / `go.sum` 解析。模块声明 `go 1.26.1`，推荐工具链由 `toolchain go1.27.5` 指定。旧的 `vendor/` 与 `Godeps/` 路径已退休。

- **不要跑全量 `go mod tidy`。** 它会顺着既有第三方依赖（包括其测试依赖）的链路重写 `go.mod` / `go.sum`，产生大量与本意无关的改动。更新依赖时让构建或测试命令驱动最小的机械变化即可，例如先跑 `go build ./cmd/...` 再补它明确报缺的条目。
- **不要顺手升级依赖版本。** 版本偏离必须有可复现的现代 Go 编译原因；能编译就保持原状。
- **`version.go` 归 git。** `pkg/utils/version.go` 提交到仓库，只放 `unknown version` / `unknown datetime` 兜底值，保证 clean checkout 下裸 `go test` 不会因缺少生成文件失败；真实版本信息由 `version` 脚本写成 `-X` 形式塞进 `bin/version.ldflags`，Makefile 通过 `VERSION_LDFLAGS` 注入到每个 build/test 命令。版本信息不能变成运行期外部依赖。
- **Proxy 的 jemalloc 绑定位于根模块。** `pkg/utils/unsafe2` 在 `cgo_jemalloc` 下调用 `internal/jemalloc`，使用 `je_malloc` 和 `je_free`。省略标签时，CGO 构建走系统分配器，禁用 CGO 时走 Go 堆。
- **RDB 解析同样是本地 fork。** `replace github.com/hdt3213/rdb => ./third_party/rdb` 引入了 Redis 8 RDB version 13、stream IDMP、Valkey v81（魔数 `VALKEY`）、`HASH_2` 与 Path Hash 解析，升级该库时要连同本地补丁一起考虑。

## Proxy 的 jemalloc 5.2.1

[上游 C 源码](../third_party/jemalloc-5.2.1/README)取自 [5.2.1](https://github.com/jemalloc/jemalloc/tree/ea6b3e973b477b8061e0076bb257dbd7f3faa756)。`internal/jemalloc/*.c` 各自引入一个上游编译单元，macOS 禁用 zone allocator，不注册系统默认分配器。修改版本时同步核对 [Makefile.in](../third_party/jemalloc-5.2.1/Makefile.in) 的 `C_SRCS`、前缀 `je_`、头文件与随包 [COPYING](../third_party/jemalloc-5.2.1/COPYING)。这套依赖与存储引擎内置的 jemalloc 分开。

- Linux 原生构建由 Make 自动执行 `make jemalloc-config`，使用 autoconf 和本机 C 工具链在 `scripts/tmp/proxy-jemalloc` 内生成配置，`make clean` 会删除该目录。直接用 Go 执行带标签的构建或测试时，先在目标环境运行这一准备步骤。
- macOS 直接使用 `internal/jemalloc/darwin/` 中的上游生成头文件。更新时在 macOS 执行 `make jemalloc-config`，从临时副本的 `include/` 同步 `jemalloc/jemalloc.h` 和 `jemalloc/internal/` 下的 `jemalloc_internal_defs.h`、`jemalloc_preamble.h`、`private_namespace.h`，保留按架构选择 `LG_PAGE` 的条件（amd64 为 12，arm64 为 14），确保未启用 `JEMALLOC_ZONE`，去除行尾空白并复测。
- 验证命令为 `go test -tags cgo_jemalloc ./internal/jemalloc ./pkg/utils/unsafe2 ./pkg/proxy/redis`。完整发行构建始终启用此标签，`PROXY_JEMALLOC=0` 仅切换 `build-no-redis-platform` 中的目标 Proxy。

## 编译 kibikv-server（内嵌 Valkey 9.2.2）

`make kibikv-server` 进入 `extern/valkey-9.2.1` 用 `make -j4` 构建上游 Valkey 9.2.2，然后拷贝 `valkey-server`、`valkey-benchmark`、`valkey-cli`、`valkey-sentinel`、`valkey-check-aof`、`valkey-check-rdb` 到 `bin/`，并断言 `bin/kibikv-server --version` 含 `v=9.2.2`。Redis 8 内嵌引擎已停用。升级旧工作区时，先用 `make clean` 清理旧产物，再执行 `make build-all`。

### 依赖工具链

除 Go 之外还需要 C/C++ 编译器（`fast_float` 是 C++17）、autotools（jemalloc 的 `autogen.sh`/`configure` 链路）和 `python3`（生成 `src/commands.def`；上游在没有解释器时会静默跳过该规则，Makefile 因此强制检查并统一注入 `PYTHON=python3`）。Makefile 在构建前用 `which` 做前置检查，缺失时直接给出安装提示：

```bash
# Rocky / EL
dnf install -y gcc gcc-c++ autoconf automake libtool python3

# Debian / Ubuntu
apt install -y gcc g++ make autoconf automake libtool python3
```

启用 Valkey TLS（`BUILD_TLS=yes` 或 `BUILD_TLS=module`）时，安装 OpenSSL 开发包 `openssl-devel` 或 `libssl-dev`，用于构建 `deps/libvalkey` 的 TLS 支持并链接 TLS 依赖。

### jemalloc 自动构建链路

`extern/valkey-9.2.1/deps/jemalloc` 只提交源码与生成好的 `configure`；它自己的 `.gitignore` 忽略 `/lib/`、`config.stamp` 等生成物，所以 `lib/libjemalloc.a` 永远不会被 git 跟踪。`deps/Makefile` 的 `jemalloc` target 因此在产物缺失时补全整条链路：

```bash
cd extern/valkey-9.2.1/deps/jemalloc
[ -f configure ] || ./autogen.sh
./configure --with-version=5.3.0-0-g0 --with-jemalloc-prefix=je_ --with-lg-quantum=3 \
  --disable-cache-oblivious --disable-cxx
make lib/libjemalloc.a
```

`configure` 缺失时才需要先跑 `./autogen.sh`（依赖 autoconf/automake/libtool）；`deps/Makefile` 直接执行上面那条 `configure`（参数以它为准）再 `make lib/libjemalloc.a`。`deps/Makefile` 同时编译 8 个内嵌依赖：`libvalkey`、`lz4`、`linenoise`、`lua`、`hdr_histogram`、`fpconv`、`fast_float`、`jemalloc`（仓库内嵌的这些依赖子目录不带各自的上游 Makefile）。

### Linux 构建排障

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| `jemalloc/jemalloc.h: No such file` 或 `#error "Newer version of jemalloc required"` | jemalloc 生成物缺失，或 `VERSION` 是占位值导致版本宏为 0 | 跑 `make distclean` 后重编，让 configure → make 重新生成头文件与静态库 |
| 运行期 jemalloc 相关断言，或 jemalloc 要求的 quantum 不一致 | configure 漏了 `--with-lg-quantum=3`（上游 `deps/README.md` 的要求） | 不要在 jemalloc 目录手跑裸 `./configure`，统一走 `deps/Makefile` |
| `+inf`、`+1.5` 之类带正号的浮点解析失败 | `fast_float_strtod.cpp` 编译时缺 `-DFASTFLOAT_ALLOWS_LEADING_PLUS` | 保留该宏，不要简化成默认 C++17 参数 |
| `make distclean` 之后重新构建仍复用旧产物 | deps 下的 `clean` / `distclean` 退化成 no-op | `clean` 必须清掉所有 `.o` / `.a`，`distclean` 额外清 jemalloc 生成物 |
| `BUILD_TLS=yes` 或 `BUILD_TLS=module` 时链接失败 | `deps/libvalkey` 未带 TLS 编译，或系统无 OpenSSL 头文件 | `deps/Makefile` 在 `BUILD_TLS` 为 yes/module 时给 libvalkey 传 `USE_TLS=1`；缺 OpenSSL 开发包时先装再编 |
| 新增的 KibiKV 命令 JSON 编译后不生效 | 上游 `commands.def` 生成规则只在检测到解释器时执行（`src/Makefile:833`） | 安装 `python3`；Makefile 的 `check-server-toolchain` 已强制检查并注入 `PYTHON=python3` |
| 改了 Valkey 构建文件却不出现在 `git status` | 根 `.gitignore` 的 `makefile` 规则会误伤 `Makefile`（`core.ignorecase=true` 的 macOS 更明显） | `extern/valkey-9.2.1/Makefile` 与 `src/Makefile` 必须保持 tracked/unignored；根 `.gitignore` 已有 `!extern/valkey-9.2.1/**/Makefile` 例外 |

## 多平台发布

默认 `make` 始终是 host build，多平台产物必须显式触发，避免普通开发机因为缺交叉工具链而无法构建。

```bash
make build-platforms                                  # 默认矩阵 darwin/arm64 linux/amd64 linux/arm64
make build-platforms TARGET_PLATFORMS="darwin/arm64"  # 只构建一个平台
make build-no-redis-platform TARGET_OS=darwin TARGET_ARCH=arm64
```

- 每个平台的 `bin/<os>-<arch>/` 包含上述八个组件、`assets/`、Valkey 工具及四份默认配置。`bin/<os>-<arch>-no-redis/` 保留七个 Go 组件、静态资源和配置。复制时保留 `codis-*` 相对符号链接。
- **平台校验**：`TARGET_OS` 只接受 `darwin` / `linux`，`TARGET_ARCH` 只接受 `amd64` / `arm64`，label 还要过字符白名单检查。校验发生在 `rm -rf bin/<label>` 之前，任何直接调用产物写入 target 的方式都绕不过去。
- **交叉构建 fail-fast**：完整发行构建或启用 CGO 的目标与 host 不一致时，必须显式设置 `ALLOW_CROSS_FULL_BUILD=1` 并提供目标编译器（`PLATFORM_CC_<os>_<arch>`，必要时 `PLATFORM_CXX_<os>_<arch>`），否则命令直接失败并打印 host、target 和缺失条件，不会把 host 的 Valkey 产物复制成 target 产物。
- **配置生成在 host 侧**：`default-configs` 先用 host 可执行程序生成配置到 `scripts/tmp/default-config-bin`，平台构建只复制配置，绝不在 host 上运行目标平台二进制。
- **产物平台自检**：构建结束对 `kibikv-core`、`kibikv-proxy`、`kibikv-server` 跑 `file`，按目标平台匹配 Mach-O / ELF 与架构特征，不匹配即失败。

这层能力的边界需要写清楚：

1. 不保证在任意 host 上完整交叉构建任意 target；完整跨平台产物仍依赖目标平台构建环境或明确配置好的 C/cgo cross toolchain。
2. 不改变运行期协议、proxy 路由、core 行为或 Valkey 数据格式。
3. 不负责 CI 发布流水线、release 包上传或生产部署编排。
4. 完整平台产物包含 C/C++ 构建的 Valkey Server 和使用 `cgo_jemalloc` 的 proxy。完整平台产物要求 CGO。目标为 Linux 且使用 jemalloc 时必须在同一 OS 和架构上执行配置探测。仅构建 Go 组件时可用 `PROXY_JEMALLOC=0` 切换至系统分配器，或用 `CGO_ENABLED=0` 回退 Go 堆并跳过 C 工具链检查。生成默认配置的宿主程序统一禁用 CGO。

两个不要：不要为了通用 C 交叉编译去改 `extern/valkey-9.2.1/src/Makefile`（平台检测归上游维护）；不要把不同平台的产物平铺进根 `bin/` 的文件名空间。

## 部署前离线检查

[`kibikv-admin --deployment-preflight`](../cmd/admin/deployment.go) 是独立的本机命令。用法、档位和排障见[用户指南](../site/content/docs/deployment/preflight.md)。仅接受一份 Core 或 Proxy 配置。命令分派早于遥测与管理客户端初始化。报告只输出固定检查名、等级和处理提示，避免把 TOML 原文、文件路径、凭据和 SDK 错误写入日志。

组件沿用各自的默认值与 `Validate`。开发档保留额外字段兼容性，预发和生产档通过 `LoadStrict` 拒绝未识别字段。etcd 沿用 [Args.Build](../cmd/internal/coordinator/args.go) 的实际启动优先级。检查 TLS、密钥和 S3 设置时复用运行时加载器，不拨号、不运行备份或外部工具。存量集群不要改名，遇到示例名称时通过 `--product` 明确核对命名空间。命令不会推断启动时另行覆盖的参数，实际使用的集群、目录、凭据和环境应与检查一致。

### Ansible 角色

[默认变量](../ansible/group_vars/all) 按角色独立选择档位。开发档继续渲染旧模板。其他档位由操作者在控制端提供完整 TOML，在目标端预置身份、证书、连接文件和数据目录。以下示例只列文件位置，实际监听地址和集群名还要与清单一致。

```yaml
product_name: orders
kibikv_core_profile: production
kibikv_core_config_src: /secure/inventory/orders/core.toml
kibikv_core_etcd_config: /etc/kibikv/etcd.toml
kibikv_core_environment:
  KIBIKV_PROXY_ADMIN_TLS_CA_FILE: /etc/kibikv/tls/proxy-ca.pem
  KIBIKV_PROXY_ADMIN_TLS_CERT_FILE: /etc/kibikv/tls/core-client.pem
  KIBIKV_PROXY_ADMIN_TLS_KEY_FILE: /etc/kibikv/tls/core-client.key
kibikv_proxy_profile: production
kibikv_proxy_config_src: /secure/inventory/orders/proxy.toml
kibikv_proxy_environment:
  KIBIKV_CORE_KEY_FILE: /etc/kibikv/keys/codis-proxy.key
  KIBIKV_CORE_TLS_CA_FILE: /etc/kibikv/tls/core-ca.pem
```

预发和生产档的管理脚本以安装根目录 `kibikv_install_dir` 为工作目录。候选文件参数、服务配置中按工作目录解析的路径和身份环境变量均以此为基准，建议使用绝对路径。开发档保留调用者的工作目录。需要在线注册的 Proxy 另设 `kibikv_proxy_etcd_config`。预发和生产档用同一管理脚本对待安装文件执行 `copy.validate`，并在 `start`、`start-foreground`、`restart` 之前复验现有文件，防止只更换证书或权限时跳过检查。首次检查失败时不停止旧进程。角色会先更新二进制和管理脚本，校验失败不代表整个部署事务已回滚。手动执行 `preflight [FILE]` 不替换文件，开发档的独立 Proxy 主机需要自行提供同版本 Admin。

Core 管理脚本的手工 `remove-lock` 传入连接文件时，会先执行在线 `--etcd-preflight`。直接访问协调器的 Admin 不能从 Core 配置补全地址，连接文件必须明确列出端点。原有的人工核对、指定 `create_revision` 仍然必要。离线部署检查本身不触发此流程。

### systemd 示例

两套集群目录保留原渲染入口，共用 [render.py](../deploy/render.py)。集群 JSON 可设置 `deployment_profile`。开发档输出权限为 0600 的 TOML。其他档位拒绝非空 `product_auth`，只生成单元和运维脚本，引用独立提供的 `*.protected.toml`、`*.env` 与需要的 `etcd.toml`。启动前同一进程环境中的 `ExecStartPre` 使用与 `ExecStart` 一致的路径。systemd 重启时旧进程可能已停止，替换前仍需单独执行候选配置预检。给管理脚本另配管理工具的子密钥与 TLS 身份。

预发和生产档中，两个命令始终传入实例目录下的 `--etcd-config` 路径。Core 需要该文件。Proxy 注册只看 `proxy.protected.toml` 的 `etcd_register_online`，集群 JSON 的同名字段只用于生成开发档配置。按 [Proxy 启动分支](../cmd/proxy/main.go)，单独指定连接文件不会启用注册或发现。Proxy 未注册且未通过 `--etcd` 发现 Core 时，预检和启动都不读取该文件。切换注册状态前重新预检。

检查入口为 `go test -mod=readonly ./cmd/admin -run '^TestDeployment'` 和 `python3 -B -m unittest deploy.test_render`。[渲染测试](../deploy/test_render.py)用 Go 构建临时 Admin，以 OpenSSL 生成测试证书，交叉验证 JSON 和受保护 TOML 的四种注册组合及缺少连接文件时的结果。在已安装 Jinja2 的 Ansible 环境执行 `python3 -B ansible/test_preflight.py`，用替身程序检查脚本的退出顺序和参数。以上两种部署入口均只覆盖 Core 与 Proxy。主机隔离、Console 登录、Server 与 Sentinel、etcd 多数派、文件系统挂载和实际恢复能力另行核对。

## 发布检查

- 完整本机构建、平台构建和不含引擎的平台构建都会调用 [package_licenses.py](../scripts/package_licenses.py)。保留每个发行目录的 `LICENSE`、`MIT-LICENSE.txt`、`wandoujia_license.txt`、`AUTHORS.md`、`THIRD_PARTY_NOTICES.md`、`licenses/` 及前端运行依赖中的授权文本。单组件目标用于开发，请用完整产物准备发行。
- 从当前版本重新构建并将完整发行包部署到空目录。覆盖旧文件会留下已移除的前端资源或分配器封装。旧包和历史源码仍受其当时随附组件的授权约束。
- 检查 `licenses/go/modules.tsv`、[第三方分发声明](../THIRD_PARTY_NOTICES.md)和 [Console 资源](../cmd/console/assets/README.md)。控制台使用 Apache ECharts。保留 `assets/node_modules/` 中的图表脚本、`LICENSE`、`NOTICE` 和子组件声明。
- CI 在完整构建后运行 `python3 -B scripts/validation/build/run_build_contract.py --only binaries-version`。该检查也会验证分发许可、Go 模块清单，并扫描 `bin/` 下其他平台子目录中的旧组件。
- 现有 [Travis 配置](../.travis.yml)将发布条件限制到 `realli07kkk/kibikv` 的标签，并要求配置 `KIBIKV_RELEASE_TOKEN`。改名前的仓库和普通分支不会因此发布。不要将令牌写入仓库。

## 测试约定

- `make gotest` 覆盖 `./cmd/... ./pkg/... ./internal/...`。独立压测模块需另行执行 `make -C tools/kibikv-bench test vet`。启动本机 etcd 集成测试时，将 `KIBIKV_ETCD_SERVER_BINARY` 指向独立的 etcd 3.7.x 可执行文件。[集成测试入口](../pkg/internal/testetcd/server.go)兼容旧变量 `CODIS_ETCD_SERVER_BINARY`。均未设置时跳过，明确指定的路径缺失、为目录或不可执行时直接失败，不搜索 PATH。
- 运行跨组件回归前执行 `make kibikv-server`，再执行 `KIBIKV_TEST_KIBIKV_SERVER="$PWD/bin/kibikv-server" make gotest`。仅使用当前仓库构建的 Valkey 9.2.2，无需另外下载、安装或启动 Redis。未设置变量时，通信集成用例跳过，迁移、Shake 及 `K5_MEASURE=1` 吞吐测试使用仓库 `bin/kibikv-server`，产物缺失时跳过。显式路径无效、实际文件名不符或版本错误时测试失败。
- 改代理、拓扑、store 等核心包时先跑目标包缩小反馈，例如 `go test ./pkg/proxy -run TestName`，确认通过后再按风险扩大范围。
- 涉及外部 binary 的 `os/exec` 测试不要硬编码 `/bin/xxx`：darwin 上 `/bin/true`、`/bin/false` 常落在 `/usr/bin/`。用 `exec.LookPath` 或多路径 fallback helper 取可执行文件位置。
- 需要模拟 Redis 协议时优先复用 `pkg/proxy/redis/redistest` 的共享 fake server：它负责 TCP 监听、RESP 编解码、命令 deep copy 与 `CountCommand`，默认返回 `OK`；`redistest.Array` / `Bulk` / `Int` / `String` / `Error` / `OK` 统一构造测试响应。
- 共享 helper 的职责停在 transport 层。业务语义留在各测试包自己的 handler 里，例如 `INFO` 返回哪些字段、`SLOTSMGRT-EXEC-WRAPPER` 返回哪个 code。两个以上包都需要同一套协议模拟时抽共享 helper，而不是复制一份"稍微改名"的 fake server；helper 要保持小而稳定，不把单个场景的状态塞进通用 struct。历史测试里包内 fake server 可以保留 handler 覆盖模式，不必为了统一强行迁走。
- 测试优先用 fake 替代外部服务：需要 Redis 协议时用 fake server，需要 coordinator 时用 fake store，避免单测依赖本机正在运行的 Redis 或 coordinator 实例。
- Linux 真机验证遵循[统一 SOP](validation/linux_validation_sop_zh.md)。本地端到端调试见[脚本开发索引](../scripts/validation/README.md)，历次结果见[真机验证索引](validation/README.md)。

## 真机验证脚本

[ENV-05 Linux amd64](validation/env05_linux_regression_zh.md#验证基线与计数)的宿主构建、默认配置和 CLI 契约通过。首轮 `gate/gotest` 的并发 slot 迁移用例未达到最低切换次数，修正测试协调后完整检查通过。[依赖审计](validation/env05_linux_regression_zh.md#传输加密与依赖)当时保留 AngularJS high 例外。[后续补验](validation/env05_linux_regression_zh.md#部署与观测)覆盖 Linux amd64 发行包、arm64 无内核交叉包、Ansible、systemd 模板和两版 Proxy 滚动回退。arm64 原生运行和完整交叉构建仍需对应工具链。发布 Sentinel 模板去除样例主库时同时忽略指令大小写，防止遗留未定义主库的参数。

[`../scripts/validation/build/run_build_contract.py`](../scripts/validation/build/run_build_contract.py) 校验本文提到的构建目标与 CLI 契约，共 8 个 case：`build-all`（`make build-all`）、`binaries-version`（每个产物 `--version`，并断言 `kibikv-server` 是 Valkey 9.2.2、产物名是 `valkey-cli` / `valkey-check-aof`）、`default-config-core` / `default-config-proxy`（`--default-config` 输出与 `config/core.toml`、`config/proxy.toml` 逐行一致）、`help-no-legacy-coordinator`（各组件 `--help` 不出现旧 coordinator 选项 token）、`legacy-option-rejected`（`--filesystem` / `--zookeeper` 在解析阶段被拒并给出旧线 SHA）、`platform-no-redis-host`（host 平台 `make build-no-redis-platform` 的产物清单）、`gotest`（可选，需 `--with-gotest`）。它只做 host 平台：跨平台产物仍依赖目标工具链（`ALLOW_CROSS_FULL_BUILD=1` + `PLATFORM_CC_<os>_<arch>`），不覆盖运行期行为、性能与交叉 C 工具链构建。

`binaries-version` 核对 `Valkey`、`v=9.2.2` 和工具名称。[功能验证脚本](../scripts/validation/valkey/run_functional_gate.py) 检查 `bin/kibikv-server`、`bin/valkey-cli`、`bin/valkey-benchmark` 和 `config/valkey.conf`，再用临时 etcd 集群验证同步与半异步迁移。

功能验证脚本在 `make gotest` 中传入仓库 Server 路径和找到的 etcd 可执行文件。用 `--etcd-bin` 明确指定本地 etcd，按需用 `KIBIKV_TEST_TLS_SERVER` 提供单独启用 TLS 的同版本 Valkey。测试使用 `-count=1 -json`，证据只计顶层用例，并列出跳过和失败的测试。CI 通过 `python3 -B -m unittest -b scripts/validation/*/test_*.py` 运行脚本单测，包含分发许可检查。

[依赖审计](../scripts/validation/security/run_dependency_audit.py)检查根模块和前端。访问 Go 漏洞库失败时仅重试一次，仍无法读取则标记阻塞。Console 改用 [AngularJS 的社区维护版](https://github.com/brickhouse-tech/angular.js)，精确版本与完整性见[锁文件](../cmd/console/assets/package-lock.json)。新构建必须整目录替换静态资源，保留许可并清除旧缓存。npm 高危和严重项均判失败，历史例外已撤销。此次根模块升级对应 [Go 1.27.5 发布说明](https://go.dev/doc/devel/release#go1.27.5) 和 [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051)。用更新后的工具链和 `golang.org/x/net v0.64.0` 重新构建已有二进制，再复核审计结果。

`kibikv-admin` 和 `kibikv-bench` 都支持 `--version`。构建契约同时核对组件、兼容链接和随包声明。吞吐与延迟的验证见[性能脚本](../scripts/validation/perf/run_benchmark.py)，构建检查无法代替真机测量。

参数与证据格式见[脚本索引](../scripts/validation/README.md#运行约定)，旧平台构建结果见[真机环境记录](validation/README.md#真机环境记录)。

## 目录与路径约定

| 路径 | 用途 |
| --- | --- |
| `cmd/` | 可执行入口 `core`、`proxy`、`admin`、`ha`、`console`、`shake` |
| `tools/kibikv-bench/` | 独立压测工具及测试 |
| `assets/brand/` | 已提交的[图标母版、矢量字标、导出资源及生成步骤](../assets/brand/README.md) |
| `pkg/` | 核心 Go 包（proxy、topom、models、utils 等） |
| `config/` | 运行期默认配置，构建时刷新 `core.toml`、`proxy.toml`、`valkey.conf` 和 `sentinel.conf` |
| `doc/` | 文档与图片 |
| `extern/valkey-9.2.1/` | 内嵌 Valkey 9.2.2 源码（当前引擎），必须被 git 跟踪 |
| `third_party/` | jemalloc 5.2.1 的 C 源文件和 `rdb` 本地替换模块 |
| `bin/` | 构建产物，`make clean` 直接删除，不要手工编辑 |
| `scripts/tmp/` | 构建中间产物（含 host 侧默认配置生成用的二进制） |
| `admin/` | 本地快速启动脚本 |
| `deploy/`、`ansible/` | 部署材料 |

- 内嵌引擎只保留 `extern/valkey-9.2.1/`。根 `.gitignore` 中的 `!extern/valkey-9.2.1/**/Makefile` 例外确保 Git 能跟踪构建文件。
- `extern/` 下的生成物（`.o`、`.a`、jemalloc 的 `Makefile` / `lib/`）不要提交，也不要手改；需要重建时用 `make clean` / `make distclean` 再走正常构建。
- 重新生成 `config/core.toml` 用 `go run ./cmd/core --default-config`，它直接打印带注释的 `DefaultConfig` 常量；不要用 `Config.String()`，后者会丢掉注释压成裸 key 列表。

## 相关文档

- [architecture_zh.md](architecture_zh.md)：仓库分层、模块职责与关键代码位置。
- [valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)：当前引擎（Valkey 9.2.2）在 KibiKV 下的改造点、配置面与迁移命令。
- [tutorial_zh.md](tutorial_zh.md)：从零搭一套可运行的 KibiKV 集群。
