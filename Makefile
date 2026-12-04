# Raspberry Pi Zero (W) は ARMv6。GOARM=6 なら Pi 2 以降 (ARMv7) の 32bit OS でも動く。
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
VPS_ARCH ?= amd64
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

.PHONY: pi arm64 vps local test clean
pi:     ## Raspberry Pi Zero / 32bit Raspberry Pi OS
	GOOS=linux GOARCH=arm GOARM=6 $(GOBUILD) -o dist/homectl-linux-armv6 ./cmd/homectl
arm64:  ## 64bit Raspberry Pi OS など
	GOOS=linux GOARCH=arm64 $(GOBUILD) -o dist/homectl-linux-arm64 ./cmd/homectl
vps:    ## VPS で動かす在宅判定の API (homectl presence serve)。arm64 の VPS なら make vps VPS_ARCH=arm64
	GOOS=linux GOARCH=$(VPS_ARCH) $(GOBUILD) -o dist/homectl-presence-linux-$(VPS_ARCH) ./cmd/homectl
local:
	$(GOBUILD) -o dist/homectl ./cmd/homectl
test:
	go vet ./... && go test ./...
clean:
	rm -rf dist
