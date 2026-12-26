.DEFAULT_GOAL := build-all

# 仅发布入口实际引用的依赖及其许可信息。kibikv-console 启动时会缓存整个 assets 目录。
CONSOLE_RUNTIME_ASSETS := index.html favicon.ico brand/icon.svg brand/wordmark.svg brand/logo-light.svg css/main.css *.js \
	node_modules/@brickhouse-tech/angular-lts/angular.min.js node_modules/@brickhouse-tech/angular-lts/LICENSE \
	node_modules/echarts/dist/echarts.common.min.js node_modules/echarts/LICENSE node_modules/echarts/NOTICE \
	node_modules/echarts/licenses/LICENSE-d3 node_modules/zrender/LICENSE \
	node_modules/tslib/LICENSE.txt node_modules/tslib/CopyrightNotice.txt \
	node_modules/convert-string/convert-string.js node_modules/convert-string/README.md node_modules/convert-string/package.json \
	node_modules/convert-hex/convert-hex.js node_modules/convert-hex/README.md node_modules/convert-hex/package.json \
	node_modules/sha256/lib/sha256.js node_modules/sha256/README.md node_modules/sha256/package.json

define copy-console-assets
	@set -e; dest="$(abspath $(1))/assets"; \
	rm -rf "$$dest"; \
	cd cmd/console/assets; \
	for file in $(CONSOLE_RUNTIME_ASSETS); do \
		mkdir -p "$$dest/$$(dirname "$$file")"; \
		cp "$$file" "$$dest/$$file"; \
	done
endef

# 旧目标和命令只指向同一份新产物。相对链接允许移动整个目录。
COMPONENTS := core proxy admin ha console shake bench server
LEGACY_TARGETS := $(addprefix codis-,$(filter-out core console,$(COMPONENTS)) deps)
.PHONY: kibikv-dashboard codis-dashboard kibikv-fe codis-fe
kibikv-dashboard codis-dashboard: kibikv-core
kibikv-fe codis-fe: kibikv-console
.PHONY: $(LEGACY_TARGETS)
$(LEGACY_TARGETS): codis-%: kibikv-%

define legacy-links
	@set -e; cd "$(1)"; for component in $(2); do \
		test -x "kibikv-$$component"; \
		case "$$component" in \
			core) aliases="kibikv-dashboard codis-dashboard" ;; \
			console) aliases="kibikv-fe codis-fe" ;; \
			*) aliases="codis-$$component" ;; \
		esac; \
		for alias in $$aliases; do ln -sfn "kibikv-$$component" "$$alias"; done; \
	done
endef

VERSION_LDFLAGS = -ldflags "$$(cat bin/version.ldflags)"
# Valkey 9.2.2 is the only engine built into kibikv-server (see doc/README.md).
VALKEY9_DIR ?= extern/valkey-9.2.1
TARGET_PLATFORMS ?= darwin/arm64 linux/amd64 linux/arm64
HOST_OS := $(shell go env GOHOSTOS)
HOST_ARCH := $(shell go env GOHOSTARCH)
TARGET_OS ?= $(HOST_OS)
TARGET_ARCH ?= $(HOST_ARCH)
TARGET_LABEL := $(TARGET_OS)-$(TARGET_ARCH)
TARGET_VAR := $(subst -,_,$(TARGET_LABEL))
TARGET_DIR := bin/$(TARGET_LABEL)
NO_REDIS_DIR := bin/$(TARGET_LABEL)-no-redis
HOST_CONFIG_BIN := scripts/tmp/default-config-bin
ALLOW_CROSS_FULL_BUILD ?= 0
PROXY_JEMALLOC ?= 1
SUPPORTED_TARGET_OSES := darwin linux
SUPPORTED_TARGET_ARCHES := amd64 arm64

# 生成默认配置只需要宿主机可执行文件，不依赖目标的 C 工具链。
HOST_CONFIG_ENV := GOOS=$(HOST_OS) GOARCH=$(HOST_ARCH) CGO_ENABLED=0
ifeq ($(HOST_OS)-$(shell go env CGO_ENABLED),linux-1)
JEMALLOC_CONFIG_DEP := jemalloc-config
endif

TARGET_CC_VAR := PLATFORM_CC_$(TARGET_VAR)
TARGET_CXX_VAR := PLATFORM_CXX_$(TARGET_VAR)
TARGET_CGO_ENABLED_VAR := PLATFORM_CGO_ENABLED_$(TARGET_VAR)
# 保持已有平台构建参数名兼容，参数只传给 Valkey。
TARGET_VALKEY_MAKE_ARGS_VAR := PLATFORM_REDIS_MAKE_ARGS_$(TARGET_VAR)
TARGET_CC := $($(TARGET_CC_VAR))
TARGET_CXX := $($(TARGET_CXX_VAR))
TARGET_CGO_ENABLED := $(or $($(TARGET_CGO_ENABLED_VAR)),$(CGO_ENABLED),1)
TARGET_VALKEY_MAKE_ARGS := $($(TARGET_VALKEY_MAKE_ARGS_VAR))
GO_BUILD_ENV = GOOS=$(TARGET_OS) GOARCH=$(TARGET_ARCH) CGO_ENABLED=$(TARGET_CGO_ENABLED) $(if $(TARGET_CC),CC="$(TARGET_CC)")
# Optional PGO profile passed to the two hot-path binaries (kibikv-proxy,
# kibikv-shake). `go build` defaults to -pgo=auto, which already picks up
# cmd/proxy/default.pgo and cmd/shake/default.pgo when those files exist; set
# PGO_PROFILE=/path/to/cpu.pprof to pass an explicit Linux profile instead:
#   make kibikv-proxy PGO_PROFILE=/tmp/proxy.cpu.pprof
# A real profile comes from a Linux load test, e.g.
#   go test -run XXX -bench BenchmarkHotKeyCache -cpuprofile /tmp/proxy.cpu.pprof ./pkg/proxy
# Generated profiles are build inputs, not sources: do not commit one unless it
# is intentionally shipped as cmd/<binary>/default.pgo.
PGO_PROFILE ?=
PGO_FLAG = $(if $(strip $(PGO_PROFILE)),-pgo=$(strip $(PGO_PROFILE)))
# PYTHON=python3 is explicit: upstream skips the commands.def generation rule entirely when
# it cannot find an interpreter, which would silently build against a stale commands.def.
VALKEY_BUILD_ENV = $(if $(TARGET_CC),CC="$(TARGET_CC)") $(if $(TARGET_CXX),CXX="$(TARGET_CXX)") PYTHON=python3 $(TARGET_VALKEY_MAKE_ARGS)

.PHONY: build-all host-build-all build-host kibikv-deps jemalloc-config jemalloc-source-restore validate-target-platform check-target-platforms check-target-platform default-configs build-platforms release-platforms build-platform build-platform-artifact build-no-redis-platform kibikv-core kibikv-proxy kibikv-admin kibikv-ha kibikv-console kibikv-shake kibikv-server kibikv-bench server-configs check-server-toolchain check-pgo pgo-info clean-gotest clean distclean gotest gobench lint demo

build-all: host-build-all

host-build-all: kibikv-server kibikv-core kibikv-proxy kibikv-admin kibikv-ha kibikv-console kibikv-shake kibikv-bench clean-gotest
	@rm -rf bin/licenses
	@python3 scripts/package_licenses.py bin

build-host: host-build-all

build-platforms: kibikv-deps
	@$(MAKE) --no-print-directory check-target-platforms
	@set -e; \
	for platform in $(TARGET_PLATFORMS); do \
		os=$${platform%/*}; \
		arch=$${platform#*/}; \
		$(MAKE) --no-print-directory build-platform-artifact TARGET_OS=$$os TARGET_ARCH=$$arch; \
	done
	@$(MAKE) --no-print-directory clean-gotest

release-platforms: build-platforms

kibikv-deps:
	@mkdir -p bin config scripts/tmp && bash version

# 只在临时副本生成平台头文件，避免修改上游源码或覆盖工作区改动。
jemalloc-config: validate-target-platform
	@if [ "$(TARGET_OS)/$(TARGET_ARCH)" != "$(HOST_OS)/$(HOST_ARCH)" ]; then \
		echo "jemalloc-config requires native $(TARGET_OS)/$(TARGET_ARCH) probes; use a target host or build-no-redis-platform PROXY_JEMALLOC=0"; exit 2; \
	fi
	@mkdir -p scripts/tmp
	@rm -rf scripts/tmp/proxy-jemalloc
	@cp -R third_party/jemalloc-5.2.1 scripts/tmp/proxy-jemalloc
	@cd scripts/tmp/proxy-jemalloc && $(if $(TARGET_CC),CC="$(TARGET_CC)") ./autogen.sh --disable-zone-allocator --with-jemalloc-prefix=je_ \
		--with-version=5.2.1-0-gea6b3e973b477b8061e0076bb257dbd7f3faa756
	@$(MAKE) --no-print-directory -C scripts/tmp/proxy-jemalloc include/jemalloc/internal/private_namespace.h

# 为旧构建脚本保留目标。源码已无需还原。
jemalloc-source-restore:
	@:

validate-target-platform:
	@if [ -z "$(TARGET_OS)" ] || [ -z "$(TARGET_ARCH)" ]; then \
		echo "TARGET_OS and TARGET_ARCH are required"; \
		exit 2; \
	fi
	@case "$(TARGET_OS)" in \
		darwin|linux) ;; \
		*) echo "unsupported TARGET_OS=$(TARGET_OS); supported: $(SUPPORTED_TARGET_OSES)"; exit 2 ;; \
	esac
	@case "$(TARGET_ARCH)" in \
		amd64|arm64) ;; \
		*) echo "unsupported TARGET_ARCH=$(TARGET_ARCH); supported: $(SUPPORTED_TARGET_ARCHES)"; exit 2 ;; \
	esac
	@case "$(TARGET_LABEL)" in \
		*[!A-Za-z0-9._-]*|*..*) echo "unsafe target platform label: $(TARGET_LABEL)"; exit 2 ;; \
	esac

check-target-platforms:
	@if [ -z "$(strip $(TARGET_PLATFORMS))" ]; then \
		echo "TARGET_PLATFORMS must not be empty"; \
		exit 2; \
	fi
	@set -e; \
	for platform in $(TARGET_PLATFORMS); do \
		os=$${platform%/*}; \
		arch=$${platform#*/}; \
		$(MAKE) --no-print-directory check-target-platform TARGET_OS=$$os TARGET_ARCH=$$arch; \
	done

check-target-platform: validate-target-platform
	@if [ "$(TARGET_OS)/$(TARGET_ARCH)" != "$(HOST_OS)/$(HOST_ARCH)" ]; then \
		if [ "$(ALLOW_CROSS_FULL_BUILD)" != "1" ]; then \
			echo "full platform build for $(TARGET_OS)/$(TARGET_ARCH) from host $(HOST_OS)/$(HOST_ARCH) requires explicit C/cgo cross toolchain"; \
			echo "set ALLOW_CROSS_FULL_BUILD=1 and $(TARGET_CC_VAR)=<target-cc>, or narrow TARGET_PLATFORMS"; \
			exit 2; \
		fi; \
		if [ -z "$(TARGET_CC)" ]; then \
			echo "missing target C compiler for $(TARGET_OS)/$(TARGET_ARCH): set $(TARGET_CC_VAR)=<target-cc>"; \
			exit 2; \
		fi; \
	fi

# Linux 配置会运行本机探测程序，不能把宿主机头文件用于另一目标。
.PHONY: target-jemalloc
target-jemalloc: validate-target-platform
	@if [ "$(TARGET_CGO_ENABLED)" != 1 ]; then echo "jemalloc requires CGO_ENABLED=1"; exit 2; fi
ifeq ($(TARGET_OS),linux)
	@$(MAKE) --no-print-directory jemalloc-config
endif

default-configs: kibikv-deps
	@mkdir -p $(HOST_CONFIG_BIN) config
	$(HOST_CONFIG_ENV) go build $(VERSION_LDFLAGS) -o $(HOST_CONFIG_BIN)/kibikv-core ./cmd/core
	@$(HOST_CONFIG_BIN)/kibikv-core --default-config > config/core.toml
	$(HOST_CONFIG_ENV) go build $(VERSION_LDFLAGS) -o $(HOST_CONFIG_BIN)/kibikv-proxy ./cmd/proxy
	@$(HOST_CONFIG_BIN)/kibikv-proxy --default-config > config/proxy.toml
	@$(MAKE) --no-print-directory server-configs

build-platform: build-platform-artifact

build-platform-artifact: kibikv-deps check-server-toolchain check-pgo
	@$(MAKE) --no-print-directory check-target-platform TARGET_OS=$(TARGET_OS) TARGET_ARCH=$(TARGET_ARCH)
	@$(MAKE) --no-print-directory target-jemalloc
	@$(MAKE) --no-print-directory default-configs
	@echo "building $(TARGET_LABEL) into $(TARGET_DIR)"
	@rm -rf $(TARGET_DIR)
	@mkdir -p $(TARGET_DIR)
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-core ./cmd/core
	$(GO_BUILD_ENV) go build $(PGO_FLAG) -tags "cgo_jemalloc" $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-proxy ./cmd/proxy
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-admin ./cmd/admin
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-ha ./cmd/ha
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-console ./cmd/console
	$(GO_BUILD_ENV) go build $(PGO_FLAG) $(VERSION_LDFLAGS) -o $(TARGET_DIR)/kibikv-shake ./cmd/shake
	$(MAKE) --no-print-directory -C tools/kibikv-bench build GOOS=$(TARGET_OS) GOARCH=$(TARGET_ARCH) OUT_DIR="$(abspath $(TARGET_DIR))"
	$(call copy-console-assets,$(TARGET_DIR))
	@$(MAKE) --no-print-directory --quiet -C $(VALKEY9_DIR) TARGET_OS= TARGET_ARCH= clean
	$(VALKEY_BUILD_ENV) $(MAKE) -j4 -C $(VALKEY9_DIR)/ TARGET_OS= TARGET_ARCH=
	@cp -f $(VALKEY9_DIR)/src/valkey-server $(TARGET_DIR)/kibikv-server
	@cp -f $(VALKEY9_DIR)/src/valkey-benchmark $(TARGET_DIR)/
	@cp -f $(VALKEY9_DIR)/src/valkey-cli $(TARGET_DIR)/
	@cp -f $(VALKEY9_DIR)/src/valkey-sentinel $(TARGET_DIR)/
	@cp -f $(VALKEY9_DIR)/src/valkey-check-aof $(TARGET_DIR)/
	@cp -f $(VALKEY9_DIR)/src/valkey-check-rdb $(TARGET_DIR)/
	@cp -f config/core.toml config/proxy.toml config/valkey.conf config/sentinel.conf $(TARGET_DIR)/
	@ln -sfn core.toml $(TARGET_DIR)/dashboard.toml
	$(call legacy-links,$(TARGET_DIR),$(COMPONENTS))
	@python3 scripts/package_licenses.py $(TARGET_DIR)
	@test -x $(TARGET_DIR)/kibikv-core
	@test -x $(TARGET_DIR)/kibikv-proxy
	@test -x $(TARGET_DIR)/kibikv-admin
	@test -x $(TARGET_DIR)/kibikv-ha
	@test -x $(TARGET_DIR)/kibikv-console
	@test -x $(TARGET_DIR)/kibikv-shake
	@test -x $(TARGET_DIR)/kibikv-server
	@set -e; \
	case "$(TARGET_OS)/$(TARGET_ARCH)" in \
		darwin/amd64) artifact_pattern='Mach-O .*x86_64' ;; \
		darwin/arm64) artifact_pattern='Mach-O .*arm64' ;; \
		linux/amd64) artifact_pattern='ELF .*x86-64' ;; \
		linux/arm64) artifact_pattern='ELF .*(aarch64|ARM64|ARM aarch64)' ;; \
		*) echo "missing artifact file check for $(TARGET_OS)/$(TARGET_ARCH)"; exit 2 ;; \
	esac; \
	for artifact in $(addprefix $(TARGET_DIR)/kibikv-,$(COMPONENTS)); do \
		artifact_info=$$(file $$artifact); \
		echo "$$artifact_info"; \
		echo "$$artifact_info" | grep -Eq "$$artifact_pattern" || { \
			echo "$$artifact does not match $(TARGET_OS)/$(TARGET_ARCH)"; \
			exit 2; \
		}; \
	done

build-no-redis-platform: kibikv-deps check-pgo
ifeq ($(TARGET_CGO_ENABLED),0)
	@$(MAKE) --no-print-directory validate-target-platform
else
	@$(MAKE) --no-print-directory check-target-platform TARGET_OS=$(TARGET_OS) TARGET_ARCH=$(TARGET_ARCH)
ifeq ($(PROXY_JEMALLOC),1)
	@$(MAKE) --no-print-directory target-jemalloc
endif
endif
	@$(MAKE) --no-print-directory default-configs
	@echo "building no-redis $(TARGET_LABEL) into $(NO_REDIS_DIR)"
	@rm -rf $(NO_REDIS_DIR)
	@mkdir -p $(NO_REDIS_DIR)
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-core ./cmd/core
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-admin ./cmd/admin
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-ha ./cmd/ha
	$(GO_BUILD_ENV) go build $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-console ./cmd/console
	$(GO_BUILD_ENV) go build $(PGO_FLAG) $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-shake ./cmd/shake
	$(MAKE) --no-print-directory -C tools/kibikv-bench build GOOS=$(TARGET_OS) GOARCH=$(TARGET_ARCH) OUT_DIR="$(abspath $(NO_REDIS_DIR))"
	$(GO_BUILD_ENV) go build $(PGO_FLAG) $(if $(filter 1-1,$(PROXY_JEMALLOC)-$(TARGET_CGO_ENABLED)),-tags "cgo_jemalloc") $(VERSION_LDFLAGS) -o $(NO_REDIS_DIR)/kibikv-proxy ./cmd/proxy
	$(call copy-console-assets,$(NO_REDIS_DIR))
	@cp -f config/core.toml config/proxy.toml config/valkey.conf config/sentinel.conf $(NO_REDIS_DIR)/
	@ln -sfn core.toml $(NO_REDIS_DIR)/dashboard.toml
	$(call legacy-links,$(NO_REDIS_DIR),$(filter-out server,$(COMPONENTS)))
	@python3 scripts/package_licenses.py $(NO_REDIS_DIR)

kibikv-core: kibikv-deps
	go build $(VERSION_LDFLAGS) -o bin/kibikv-core ./cmd/core
	@./bin/kibikv-core --default-config > config/core.toml
	$(call legacy-links,bin,core)

kibikv-proxy: kibikv-deps check-pgo $(JEMALLOC_CONFIG_DEP)
	go build $(PGO_FLAG) -tags "cgo_jemalloc" $(VERSION_LDFLAGS) -o bin/kibikv-proxy ./cmd/proxy
	@./bin/kibikv-proxy --default-config > config/proxy.toml
	$(call legacy-links,bin,proxy)

kibikv-admin: kibikv-deps
	go build $(VERSION_LDFLAGS) -o bin/kibikv-admin ./cmd/admin
	$(call legacy-links,bin,admin)

kibikv-ha: kibikv-deps
	go build $(VERSION_LDFLAGS) -o bin/kibikv-ha ./cmd/ha
	$(call legacy-links,bin,ha)

kibikv-console: kibikv-deps
	go build $(VERSION_LDFLAGS) -o bin/kibikv-console ./cmd/console
	$(call copy-console-assets,bin)
	$(call legacy-links,bin,console)

# kibikv-shake embeds the RedisShake v4.8.0 kernel (pkg/shake) and runs one data
# migration task per process on behalf of kibikv-core.
kibikv-shake: kibikv-deps check-pgo
	go build $(PGO_FLAG) $(VERSION_LDFLAGS) -o bin/kibikv-shake ./cmd/shake
	$(call legacy-links,bin,shake)

kibikv-bench: kibikv-deps
	$(MAKE) --no-print-directory -C tools/kibikv-bench build OUT_DIR="$(abspath bin)"

# check-pgo validates an explicit PGO_PROFILE. Without PGO_PROFILE the build
# keeps `go build`'s default -pgo=auto, which uses cmd/<binary>/default.pgo when
# present; nothing is required and no profile is fabricated here.
check-pgo:
	@if [ -n "$(strip $(PGO_PROFILE))" ] && [ ! -f "$(strip $(PGO_PROFILE))" ]; then \
		echo "ERROR: PGO_PROFILE=$(strip $(PGO_PROFILE)) does not exist"; \
		echo "Supply a real CPU profile, e.g. from a Linux load test: go test -run XXX -bench BenchmarkHotKeyCache -cpuprofile cpu.pprof ./pkg/proxy"; \
		exit 1; \
	fi

pgo-info:
	@echo "PGO_PROFILE=$(if $(strip $(PGO_PROFILE)),$(strip $(PGO_PROFILE)),<unset>)"
	@echo "PGO_FLAG=$(if $(strip $(PGO_PROFILE)),-pgo=$(strip $(PGO_PROFILE)),<empty, go build uses -pgo=auto>)"
	@if [ -f cmd/proxy/default.pgo ]; then echo "cmd/proxy/default.pgo: present"; else echo "cmd/proxy/default.pgo: absent (PGO inactive unless PGO_PROFILE is set)"; fi
	@if [ -f cmd/shake/default.pgo ]; then echo "cmd/shake/default.pgo: present"; else echo "cmd/shake/default.pgo: absent (PGO inactive unless PGO_PROFILE is set)"; fi

check-server-toolchain:
	@which g++ >/dev/null 2>&1 || { echo "ERROR: g++ required to build kibikv-server (fast_float C++17 dependency)."; echo "Install: dnf install -y gcc-c++ (EL/Rocky) or apt install -y g++"; exit 1; }
	@which autoconf >/dev/null 2>&1 || { echo "ERROR: autoconf required to build kibikv-server (jemalloc autogen)."; echo "Install: dnf install -y autoconf automake libtool"; exit 1; }
	@which python3 >/dev/null 2>&1 || { echo "ERROR: python3 required to build kibikv-server (commands.def generation)."; echo "Install: dnf install -y python3 or apt install -y python3"; exit 1; }

# Packaged server configs: `config/valkey.conf` is upstream valkey.conf with the original Codis
# 1024-slot mode and migration auth injected after the `databases` line.
server-configs:
	@mkdir -p config

	@awk '1; /^[[:space:]]*databases[[:space:]]+[0-9]+([[:space:]]*#.*)?$$/ && !injected { print ""; print "# Enable 1024-slot mode for KibiKV Server."; print "codis-enabled yes"; print ""; print "# Slot migration auth. Empty values keep using requirepass for backward-compatible"; print "# migration auth. Set both fields to use an ACL named user."; print "codis-migration-auth-user \"\""; print "codis-migration-auth-pass \"\""; injected=1 }' $(VALKEY9_DIR)/valkey.conf | sed -e 's/[[:blank:]]*$$//' > config/valkey.conf
	@grep -q '^codis-enabled yes$$' config/valkey.conf
	@awk '{ sub(/[[:blank:]]*$$/, ""); if (tolower($$1) == "sentinel") printf "# "; print } \
		/^protected-mode no$$/ { print ""; print "# KibiKV ships this Sentinel sample with protected mode disabled. Restrict"; print "# exposure with firewall rules or override this setting."; }' $(VALKEY9_DIR)/sentinel.conf > config/sentinel.conf

kibikv-server: check-server-toolchain
	@mkdir -p bin config
	@rm -f bin/kibikv-server
	$(VALKEY_BUILD_ENV) $(MAKE) -j4 -C $(VALKEY9_DIR)/ TARGET_OS= TARGET_ARCH=
	@cp -f $(VALKEY9_DIR)/src/valkey-server bin/kibikv-server
	@cp -f $(VALKEY9_DIR)/src/valkey-benchmark bin/
	@cp -f $(VALKEY9_DIR)/src/valkey-cli bin/
	@cp -f $(VALKEY9_DIR)/src/valkey-sentinel bin/
	@cp -f $(VALKEY9_DIR)/src/valkey-check-aof bin/
	@cp -f $(VALKEY9_DIR)/src/valkey-check-rdb bin/
	@$(MAKE) --no-print-directory server-configs
	@bin/kibikv-server --version | grep -q '^Valkey server v=9\.2\.2 ' || { echo "ERROR: bin/kibikv-server is not Valkey 9.2.2:"; bin/kibikv-server --version; exit 1; }
	$(call legacy-links,bin,server)

clean-gotest:
	@rm -rf ./pkg/topom/gotest.tmp

clean: clean-gotest
	@rm -rf bin
	@rm -rf scripts/tmp

distclean: clean
	@if [ -d "$(VALKEY9_DIR)" ]; then $(MAKE) --no-print-directory --quiet -C $(VALKEY9_DIR) distclean; fi

gotest: kibikv-deps
	go test $(VERSION_LDFLAGS) ./cmd/... ./pkg/... ./internal/...

.PHONY: test-managed-ha
test-managed-ha: kibikv-deps
	@test -x "$(KIBIKV_ETCD_SERVER_BINARY)" && test -x "$(KIBIKV_TEST_KIBIKV_SERVER)" || { echo "Set KIBIKV_ETCD_SERVER_BINARY and KIBIKV_TEST_KIBIKV_SERVER to executable paths"; exit 1; }
	@case "$$(go env GOOS)" in darwin|linux) ;; *) echo "Local isolation tests require Unix sockets and signals"; exit 1;; esac
	KIBIKV_ETCD_SERVER_BINARY="$(abspath $(KIBIKV_ETCD_SERVER_BINARY))" KIBIKV_TEST_KIBIKV_SERVER="$(abspath $(KIBIKV_TEST_KIBIKV_SERVER))" go test -race -count=1 -run '^Test(Catalog|Shared|Failover|Lease|OperationHandover|OperationPITR|SentinelPrimaryAgreement|SentinelPlannedFailoverValkey|SentinelElectionRoutesValkey|MasterElectionDrainsMigrationBeforePublish|MasterElectionSurvivesReload|ManagedMigration|ManagedConsole|MigrationValkeyMultipleDatabases|MigrationResumesAtDBZeroAfterSourceSwitch|Native|RotatePeerTLS|ShortStopReceipt|ShortBudget|UnknownOnlyQueriesReceipt|AddressPoolRevision)' ./cmd/core ./cmd/console ./pkg/coreclient ./pkg/ops ./pkg/backup ./pkg/alert ./pkg/failover ./pkg/models/etcd ./pkg/topom ./pkg/proxy ./pkg/utils/tlsconfig ./pkg/utils/redis
	python3 -B -m unittest discover -s deploy -p test_render.py

.PHONY: check-imports
check-imports:
	go test -mod=readonly ./scripts/validation/imports
	go run -mod=readonly ./scripts/validation/imports
	go run -mod=readonly ./scripts/validation/imports -tags cgo_jemalloc

.PHONY: test-valkey-slots
test-valkey-slots: kibikv-server
	cd $(VALKEY9_DIR) && ./runtest --single integration/kibikv-slots --clients 1

gobench: kibikv-deps
	go test $(VERSION_LDFLAGS) -gcflags -l -bench=. -v ./pkg/...

lint:
	go vet ./cmd/... ./pkg/... ./internal/...
	golangci-lint run ./cmd/... ./pkg/...

demo:
	pushd example && make
