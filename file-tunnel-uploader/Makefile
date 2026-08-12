# 命令是手敲的，取短名 ftu（daemon 那边是 file_tunnel_daemon，客户端是 ftc）
BIN_NAME := ftu
BINARY := bin/$(BIN_NAME)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build test vet fmt clean install build-linux build-linux-arm64 build-darwin build-windows

all: fmt vet test build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/ftu

# 装到 GOBIN（一般是 ~/go/bin），装完就能直接敲 ftu
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/ftu

build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-linux-amd64 ./cmd/ftu

build-linux-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-linux-arm64 ./cmd/ftu

build-darwin:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-darwin-arm64 ./cmd/ftu

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-windows-amd64.exe ./cmd/ftu

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

clean:
	rm -rf bin
