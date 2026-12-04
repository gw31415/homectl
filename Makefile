# Raspberry Pi Zero (W) は ARMv6。GOARM=6 なら Pi 2 以降 (ARMv7) の 32bit OS でも動く。
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

.PHONY: pi arm64 local test clean
pi:     ## Raspberry Pi Zero / 32bit Raspberry Pi OS
	GOOS=linux GOARCH=arm GOARM=6 $(GOBUILD) -o dist/homectl-linux-armv6 ./cmd/homectl
arm64:  ## 64bit Raspberry Pi OS など
	GOOS=linux GOARCH=arm64 $(GOBUILD) -o dist/homectl-linux-arm64 ./cmd/homectl
local:
	$(GOBUILD) -o dist/homectl ./cmd/homectl
test:
	go vet ./... && go test ./...
clean:
	rm -rf dist
