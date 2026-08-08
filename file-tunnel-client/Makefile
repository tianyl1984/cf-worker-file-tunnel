# 命令是手敲的，取短名 ftc（daemon 那边是 file_tunnel_daemon，各自服务于不同场景）
BIN_NAME := ftc
BINARY := bin/$(BIN_NAME)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build test vet fmt clean install build-linux build-linux-arm64 build-darwin build-windows

all: fmt vet test build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/ftc

# 装到 GOBIN（一般是 ~/go/bin），装完就能直接敲 ftc
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/ftc

# 客户端是给人在自己机器上用的，常见平台都留个交叉编译目标
build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-linux-amd64 ./cmd/ftc

build-linux-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-linux-arm64 ./cmd/ftc

build-darwin:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-darwin-arm64 ./cmd/ftc

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-windows-amd64.exe ./cmd/ftc

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

clean:
	rm -rf bin
