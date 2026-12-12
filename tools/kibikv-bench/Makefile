BIN_NAME := kibikv-bench
OUT_DIR ?= bin
LDFLAGS ?= -s -w
GIT_COMMIT := $(shell git rev-parse --verify HEAD 2>/dev/null || printf unknown)

.PHONY: build build-linux-amd64 build-linux-arm64 build-darwin-arm64 test race vet fmt clean

build:
	@mkdir -p $(OUT_DIR)
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS) -X main.GitCommit=$(GIT_COMMIT)" -o $(OUT_DIR)/$(BIN_NAME) ./cmd/kibikv-bench
	@ln -sfn $(BIN_NAME) $(OUT_DIR)/codis-bench

build-linux-amd64:
	@mkdir -p $(OUT_DIR)/linux-amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS) -X main.GitCommit=$(GIT_COMMIT)" -o $(OUT_DIR)/linux-amd64/$(BIN_NAME) ./cmd/kibikv-bench
	@ln -sfn $(BIN_NAME) $(OUT_DIR)/linux-amd64/codis-bench

build-linux-arm64:
	@mkdir -p $(OUT_DIR)/linux-arm64
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "$(LDFLAGS) -X main.GitCommit=$(GIT_COMMIT)" -o $(OUT_DIR)/linux-arm64/$(BIN_NAME) ./cmd/kibikv-bench
	@ln -sfn $(BIN_NAME) $(OUT_DIR)/linux-arm64/codis-bench

build-darwin-arm64:
	@mkdir -p $(OUT_DIR)/darwin-arm64
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS) -X main.GitCommit=$(GIT_COMMIT)" -o $(OUT_DIR)/darwin-arm64/$(BIN_NAME) ./cmd/kibikv-bench
	@ln -sfn $(BIN_NAME) $(OUT_DIR)/darwin-arm64/codis-bench

test:
	go test -v -count=1 ./...

race:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w ./cmd ./internal

clean:
	rm -rf $(OUT_DIR)
