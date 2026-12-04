package printer

// PWG ラスタ (PWG 5102.4) を書く。描いた絵を 1 行ずつ受け取り、
// 用紙 (A4 600dpi) の真ん中に置いて、行ごとのランレングスで詰めて流す。
// 1 行ずつ読むのでメモリは 1 行分 (A4 カラーで 15 KB) しか使わない。

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
)

// Media は用紙。いまは A4 だけ (プリンタの media-ready に合わせる)。
type Media struct {
	Name     string // PWG の名前
	WidthPt  int    // ポイント
	HeightPt int
	WidthPx  int // 600dpi
	HeightPx int
}

var A4 = Media{"iso_a4_210x297mm", 595, 842, 4960, 7016}

const dpi = 600

type pwgWriter struct {
	w      *bufio.Writer
	media  Media
	gray   bool
	duplex bool
	tumble bool
	total  int
}

func newPWG(w io.Writer, m Media, gray, duplex, tumble bool, total int) (*pwgWriter, error) {
	bw := bufio.NewWriterSize(w, 64<<10)
	if _, err := bw.WriteString("RaS2"); err != nil {
		return nil, err
	}
	return &pwgWriter{w: bw, media: m, gray: gray, duplex: duplex, tumble: tumble, total: total}, nil
}

func (p *pwgWriter) header() []byte {
	h := make([]byte, 1796)
	be := binary.BigEndian
	copy(h[0:], "PwgRaster")
	copy(h[192:], "") // PrintContentOptimize
	b := func(v bool) uint32 {
		if v {
			return 1
		}
		return 0
	}
	be.PutUint32(h[272:], b(p.duplex))
	be.PutUint32(h[276:], dpi)
	be.PutUint32(h[280:], dpi)
	be.PutUint32(h[340:], 1) // NumCopies (部数は IPP の copies で)
	be.PutUint32(h[352:], uint32(p.media.WidthPt))
	be.PutUint32(h[356:], uint32(p.media.HeightPt))
	be.PutUint32(h[368:], b(p.tumble))
	be.PutUint32(h[372:], uint32(p.media.WidthPx))
	be.PutUint32(h[376:], uint32(p.media.HeightPx))
	bpp := p.bpp()
	be.PutUint32(h[384:], 8)
	be.PutUint32(h[388:], uint32(8*bpp))
	be.PutUint32(h[392:], uint32(p.media.WidthPx*bpp))
	be.PutUint32(h[396:], 0) // chunky
	if p.gray {
		be.PutUint32(h[400:], 18) // sGray
	} else {
		be.PutUint32(h[400:], 19) // sRGB
	}
	be.PutUint32(h[420:], uint32(bpp))
	be.PutUint32(h[452:], uint32(p.total))
	be.PutUint32(h[456:], 1)
	be.PutUint32(h[460:], 1)
	be.PutUint32(h[472:], uint32(p.media.WidthPx))
	be.PutUint32(h[476:], uint32(p.media.HeightPx))
	copy(h[1732:], p.media.Name)
	return h
}

func (p *pwgWriter) bpp() int {
	if p.gray {
		return 1
	}
	return 3
}

// page は PNM を 1 枚読み、用紙の真ん中に置いて書く。PNM の色数 (P5/P6) は gray に合っていること。
func (p *pwgWriter) page(r *bufio.Reader) error {
	magic, w, h, err := readPNMHeader(r)
	if err != nil {
		return err
	}
	if (magic == "P5") != p.gray {
		return fmt.Errorf("PNM の色 (%s) が合わない", magic)
	}
	row, end, err := p.begin(w, h)
	if err != nil {
		return err
	}
	src := make([]byte, w*p.bpp())
	for y := 0; y < h; y++ {
		if _, err := io.ReadFull(r, src); err != nil {
			return fmt.Errorf("PNM が途中で切れた: %w", err)
		}
		if err := row(src); err != nil {
			return err
		}
	}
	return end()
}

// begin は w x h の絵を 1 ページ始める。row に上から 1 行ずつ渡し、最後に end を呼ぶ。
// 絵は用紙の真ん中に置く。用紙より大きければ真ん中を切り出す。
func (p *pwgWriter) begin(w, h int) (row func([]byte) error, end func() error, err error) {
	W, H, bpp := p.media.WidthPx, p.media.HeightPx, p.bpp()
	cw, ch := min(w, W), min(h, H)
	offX, offY := (W-cw)/2, (H-ch)/2
	srcX, srcY := (w-cw)/2, (h-ch)/2
	if _, err := p.w.Write(p.header()); err != nil {
		return nil, nil, err
	}
	line := bytes.Repeat([]byte{0xff}, W*bpp)
	white := bytes.Repeat([]byte{0xff}, W*bpp)
	prev := make([]byte, W*bpp)
	enc := make([]byte, 0, W*bpp*2)
	repeat := 0
	havePrev := false
	flush := func() error {
		if !havePrev {
			return nil
		}
		p.w.WriteByte(byte(repeat - 1))
		enc = encodeLine(enc[:0], prev, bpp)
		_, err := p.w.Write(enc)
		return err
	}
	push := func(l []byte) error {
		if havePrev && repeat < 256 && bytes.Equal(l, prev) {
			repeat++
			return nil
		}
		if err := flush(); err != nil {
			return err
		}
		copy(prev, l)
		repeat, havePrev = 1, true
		return nil
	}
	for y := 0; y < offY; y++ {
		if err := push(white); err != nil {
			return nil, nil, err
		}
	}
	y := 0
	row = func(src []byte) error {
		defer func() { y++ }()
		if y < srcY || y >= srcY+ch {
			return nil
		}
		copy(line[offX*bpp:], src[srcX*bpp:(srcX+cw)*bpp])
		return push(line)
	}
	end = func() error {
		for i := offY + min(ch, max(0, y-srcY)); i < H; i++ {
			if err := push(white); err != nil {
				return err
			}
		}
		return flush()
	}
	return row, end, nil
}

func (p *pwgWriter) Flush() error { return p.w.Flush() }

// encodeLine は PWG のランレングス: 0-127 は次の 1 画素を n+1 回、129-255 は 257-n 画素をそのまま。
func encodeLine(dst, line []byte, bpp int) []byte {
	n := len(line) / bpp
	eq := func(i, j int) bool {
		return bytes.Equal(line[i*bpp:(i+1)*bpp], line[j*bpp:(j+1)*bpp])
	}
	for i := 0; i < n; {
		j := i + 1
		for j < n && j-i < 128 && eq(i, j) {
			j++
		}
		if j-i > 1 {
			dst = append(dst, byte(j-i-1))
			dst = append(dst, line[i*bpp:(i+1)*bpp]...)
			i = j
			continue
		}
		j = i + 1
		for j < n && j-i < 128 && !(j+1 < n && eq(j, j+1)) {
			j++
		}
		if j-i == 1 {
			dst = append(dst, 0)
		} else {
			dst = append(dst, byte(257-(j-i)))
		}
		dst = append(dst, line[i*bpp:j*bpp]...)
		i = j
	}
	return dst
}

func readPNMHeader(r *bufio.Reader) (magic string, w, h int, err error) {
	tok := func() (string, error) {
		var b []byte
		for {
			c, err := r.ReadByte()
			if err != nil {
				return "", err
			}
			if c == '#' {
				if _, err := r.ReadString('\n'); err != nil {
					return "", err
				}
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				if len(b) > 0 {
					return string(b), nil
				}
				continue
			}
			b = append(b, c)
		}
	}
	if magic, err = tok(); err != nil {
		return
	}
	if magic != "P5" && magic != "P6" {
		return "", 0, 0, fmt.Errorf("PNM ではない (%q)", magic)
	}
	var vals [3]int
	for i := range vals {
		s, e := tok()
		if e != nil {
			return "", 0, 0, e
		}
		if vals[i], err = strconv.Atoi(s); err != nil {
			return
		}
	}
	if vals[2] != 255 {
		return "", 0, 0, fmt.Errorf("PNM の最大値が 255 でない (%d)", vals[2])
	}
	return magic, vals[0], vals[1], nil
}
