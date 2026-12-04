# 家電ごとの CLI (cmd/ の下) を 1 つずつビルドする。dist/<GOOS>-<GOARCH>/ に homectl-ac などが並ぶ。
# Raspberry Pi Zero (W) は ARMv6。GOARM=6 なら Pi 2 以降 (ARMv7) の 32bit OS でも動く。
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/gw31415/homectl/internal/cli.Version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"
CMDS := $(notdir $(wildcard cmd/*))

.PHONY: pi pi-mupdf arm64 local test clean
pi:     ## Raspberry Pi Zero / 32bit Raspberry Pi OS。homectl-printer は印刷 (print) なし
	@for c in $(CMDS); do echo "$$c"; GOOS=linux GOARCH=arm GOARM=6 $(GOBUILD) -o dist/linux-armv6/$$c ./cmd/$$c || exit 1; done
# 印刷込みの homectl-printer (Pi Zero 向け) だけを作り直す。MuPDF (AGPL) はこのリポジトリに含めないので、ビルドした
# MuPDF のソース (include/ と build/release/libmupdf.a・libmupdf-third.a) を MUPDF= で渡す。
# C のクロスコンパイラは zig (musl で静的リンクした 1 バイナリになる)。MuPDF を ARMv6 向けにビルドする手順は README の「プリンタ」。
# ほかの CLI は MuPDF を含まない (make pi のまま)。
ZIG ?= zig
pi-mupdf:
	@test -f "$(MUPDF)/build/release/libmupdf.a" || { echo "MUPDF=<ビルドした MuPDF のソース> を渡す" >&2; exit 2; }
	CGO_ENABLED=1 CC="$(ZIG) cc -target arm-linux-musleabihf -mcpu=arm1176jzf_s" \
	CGO_CFLAGS="-I$(MUPDF)/include -O2" CGO_LDFLAGS="-L$(MUPDF)/build/release" \
	GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -tags mupdf,netgo,osusergo \
		-ldflags "$(LDFLAGS) -linkmode external -extldflags -static" -o dist/linux-armv6/homectl-printer ./cmd/homectl-printer
arm64:  ## 64bit Raspberry Pi OS など
	@for c in $(CMDS); do echo "$$c"; GOOS=linux GOARCH=arm64 $(GOBUILD) -o dist/linux-arm64/$$c ./cmd/$$c || exit 1; done
local:
	@for c in $(CMDS); do echo "$$c"; $(GOBUILD) -o dist/local/$$c ./cmd/$$c || exit 1; done
test:
	go vet ./... && go test ./...
clean:
	rm -rf dist
