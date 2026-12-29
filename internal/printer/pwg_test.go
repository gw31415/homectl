package printer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"testing"
)

// decodePWG は PWG ラスタを読み、ページごとに (幅, 高さ, bpp, 画素) を返す。
func decodePWG(t *testing.T, b []byte) (pages [][]byte, ws, hs, bpps []int, headers [][]byte) {
	t.Helper()
	if string(b[:4]) != "RaS2" {
		t.Fatalf("sync %q", b[:4])
	}
	p := 4
	for p < len(b) {
		h := b[p : p+1796]
		p += 1796
		w := int(binary.BigEndian.Uint32(h[372:]))
		ht := int(binary.BigEndian.Uint32(h[376:]))
		bpp := int(binary.BigEndian.Uint32(h[388:])) / 8
		bpl := int(binary.BigEndian.Uint32(h[392:]))
		if bpl != w*bpp {
			t.Fatalf("BytesPerLine %d != %d", bpl, w*bpp)
		}
		img := make([]byte, 0, w*ht*bpp)
		for y := 0; y < ht; {
			rep := int(b[p]) + 1
			p++
			line := make([]byte, 0, bpl)
			for len(line) < bpl {
				c := int(b[p])
				p++
				switch {
				case c < 128:
					px := b[p : p+bpp]
					p += bpp
					for i := 0; i <= c; i++ {
						line = append(line, px...)
					}
				case c == 128:
					for len(line) < bpl {
						line = append(line, 0xff)
					}
				default:
					n := 257 - c
					line = append(line, b[p:p+n*bpp]...)
					p += n * bpp
				}
			}
			if len(line) != bpl {
				t.Fatalf("line overflow %d", len(line))
			}
			for i := 0; i < rep; i++ {
				img = append(img, line...)
			}
			y += rep
		}
		pages = append(pages, img)
		ws, hs, bpps, headers = append(ws, w), append(hs, ht), append(bpps, bpp), append(headers, h)
	}
	return
}

func pnm(magic string, w, h int, px []byte) []byte {
	return append([]byte(fmt.Sprintf("%s\n%d %d\n255\n", magic, w, h)), px...)
}

func TestPWGRoundTrip(t *testing.T) {
	m := Media{"test", 72, 72, 40, 30}
	for _, gray := range []bool{true, false} {
		bpp, magic := 3, "P6"
		if gray {
			bpp, magic = 1, "P5"
		}
		w, h := 33, 21
		px := make([]byte, w*h*bpp)
		r := rand.New(rand.NewSource(1))
		for i := range px {
			px[i] = byte(r.Intn(3) * 100) // 同じ値が続くところと続かないところが混ざる
		}
		copy(px[w*bpp*5:w*bpp*6], px[w*bpp*4:w*bpp*5]) // 同じ行
		var out bytes.Buffer
		pw, _ := newPWG(&out, m, gray, false, false, 2)
		for i := 0; i < 2; i++ {
			if err := pw.page(bufio.NewReader(bytes.NewReader(pnm(magic, w, h, px)))); err != nil {
				t.Fatal(err)
			}
		}
		pw.Flush()
		pages, ws, hs, _, _ := decodePWG(t, out.Bytes())
		if len(pages) != 2 || ws[0] != 40 || hs[0] != 30 {
			t.Fatalf("pages %d %v %v", len(pages), ws, hs)
		}
		offX, offY := (40-w)/2, (30-h)/2
		for y := 0; y < 30; y++ {
			for x := 0; x < 40; x++ {
				got := pages[1][(y*40+x)*bpp : (y*40+x+1)*bpp]
				want := bytes.Repeat([]byte{0xff}, bpp)
				if x >= offX && x < offX+w && y >= offY && y < offY+h {
					i := ((y-offY)*w + x - offX) * bpp
					want = px[i : i+bpp]
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("gray=%v (%d,%d) %v != %v", gray, x, y, got, want)
				}
			}
		}
	}
}

func TestPWGRunBoundaries(t *testing.T) {
	// 上下の余白に白い行が続き、どちらも 256 行の境目をまたぐ。
	const w, h = 259, 515
	for _, bpp := range []int{1, 3} {
		var out bytes.Buffer
		p, err := newPWG(&out, Media{"test", 72, 72, w, h}, bpp == 1, false, false, 1)
		if err != nil {
			t.Fatal(err)
		}
		// 左右を 1 画素ずつ切り落とす。入力側は同じバッファを使い回す。
		row, end, err := p.begin(w+2, 3)
		if err != nil {
			t.Fatal(err)
		}
		src := bytes.Repeat([]byte{255}, (w+2)*bpp)
		src[0], src[len(src)-1] = 1, 2
		if err := row(src); err != nil {
			t.Fatal(err)
		}
		want := bytes.Repeat([]byte{255}, w*h*bpp)
		for i, x := range []int{19, 20, 127, 128, 130, 254, 258} {
			c := i % bpp
			src[(x+1)*bpp+c] = byte(i)
			want[((h/2)*w+x)*bpp+c] = byte(i)
		}
		if err := row(src); err != nil {
			t.Fatal(err)
		}
		clear(src)
		// 途切れた 3 行目も end が白で埋める。
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if err := p.Flush(); err != nil {
			t.Fatal(err)
		}
		pages, _, _, _, _ := decodePWG(t, out.Bytes())
		if len(pages) != 1 || !bytes.Equal(pages[0], want) {
			t.Fatalf("bpp=%d: unexpected raster", bpp)
		}
	}
}

func BenchmarkEncodeLine(b *testing.B) {
	for _, bpp := range []int{1, 3} {
		for _, kind := range []string{"photo", "text"} {
			b.Run(fmt.Sprintf("%s/%d", kind, bpp), func(b *testing.B) {
				rng := rand.New(rand.NewSource(1))
				line := bytes.Repeat([]byte{255}, A4.WidthPx*bpp)
				if kind == "photo" {
					rng.Read(line)
				} else {
					for x := 256; x+16 < A4.WidthPx-256; x += 8 + rng.Intn(64) {
						clear(line[x*bpp : (x+3+rng.Intn(12))*bpp])
					}
				}
				dst := make([]byte, 0, A4.WidthPx*(bpp+1))
				b.ReportAllocs()
				b.SetBytes(int64(len(line)))
				for b.Loop() {
					dst = encodeLine(dst[:0], line, bpp)
				}
			})
		}
	}
}
