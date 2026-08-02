# 二进制名与安装成 systemd 服务后的名字保持一致（见 install.sh）
BIN_NAME := file_tunnel_daemon
BINARY := bin/$(BIN_NAME)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build run test vet fmt lint clean build-linux install uninstall

all: fmt vet test build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/daemon

# 交叉编译到部署用的外网服务器（linux/amd64）
build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY)-linux-amd64 ./cmd/daemon

run: build
	./$(BINARY) -config config.yaml

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

# 编译并装成 systemd 服务，只能在部署机（Linux）上跑
install:
	./install.sh

uninstall:
	./install.sh --uninstall

clean:
	rm -rf bin
