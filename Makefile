# Raspberry Pi Zero (W) は ARMv6。GOARM=6 なら Pi 2 以降 (ARMv7) の 32bit OS でも動く。
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

.PHONY: pi pi-mupdf arm64 local test clean
pi:     ## Raspberry Pi Zero / 32bit Raspberry Pi OS
	GOOS=linux GOARCH=arm GOARM=6 $(GOBUILD) -o dist/homectl-linux-armv6 ./cmd/homectl  # 印刷 (printer print) なし
# 印刷 (homectl printer) 込みの Pi Zero 向け。MuPDF (AGPL) はこのリポジトリに含めないので、ビルドした
# MuPDF のソース (include/ と build/release/libmupdf.a・libmupdf-third.a) を MUPDF= で渡す。
# C のクロスコンパイラは zig (musl で静的リンクした 1 バイナリになる)。MuPDF を ARMv6 向けにビルドする手順は README の「プリンタ」。
ZIG ?= zig
pi-mupdf:
	@test -f "$(MUPDF)/build/release/libmupdf.a" || { echo "MUPDF=<ビルドした MuPDF のソース> を渡す" >&2; exit 2; }
	CGO_ENABLED=1 CC="$(ZIG) cc -target arm-linux-musleabihf -mcpu=arm1176jzf_s" \
	CGO_CFLAGS="-I$(MUPDF)/include -O2" CGO_LDFLAGS="-L$(MUPDF)/build/release" \
	GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -tags mupdf,netgo,osusergo \
		-ldflags "$(LDFLAGS) -linkmode external -extldflags -static" -o dist/homectl-linux-armv6 ./cmd/homectl
arm64:  ## 64bit Raspberry Pi OS など
	GOOS=linux GOARCH=arm64 $(GOBUILD) -o dist/homectl-linux-arm64 ./cmd/homectl
local:
	$(GOBUILD) -o dist/homectl ./cmd/homectl
test:
	go vet ./... && go test ./...
clean:
	rm -rf dist
