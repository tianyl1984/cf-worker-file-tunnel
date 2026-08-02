BINARY := bin/daemon
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build run test vet fmt lint clean build-linux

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

clean:
	rm -rf bin
