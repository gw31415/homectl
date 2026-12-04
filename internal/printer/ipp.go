package printer

// IPP (RFC 8010/8011) の最小限のクライアント。要求を組み立てて HTTP POST し、応答の属性を読む。
// コレクション (media-col など) は読み飛ばす。

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	opPrintJob       = 0x0002
	opCancelJob      = 0x0008
	opGetJobAttrs    = 0x0009
	opGetJobs        = 0x000A
	opGetPrinterAttr = 0x000B
)

// 区切りと値の型のタグ。
const (
	tagOperation = 0x01
	tagJob       = 0x02
	tagEnd       = 0x03
	tagPrinter   = 0x04

	tagInteger    = 0x21
	tagBoolean    = 0x22
	tagEnum       = 0x23
	tagOctets     = 0x30
	tagDateTime   = 0x31
	tagResolution = 0x32
	tagRange      = 0x33
	tagBegColl    = 0x34
	tagTextLang   = 0x35
	tagNameLang   = 0x36
	tagEndColl    = 0x37
	tagText       = 0x41
	tagName       = 0x42
	tagKeyword    = 0x44
	tagURI        = 0x45
	tagCharset    = 0x47
	tagLanguage   = 0x48
	tagMimeType   = 0x49
	tagMemberName = 0x4A
)

type attr struct {
	tag    byte
	name   string
	values []any // int, bool, string
}

type request struct {
	op   uint16
	id   uint32
	oper []attr
	job  []attr
}

func (r *request) add(group *[]attr, tag byte, name string, vals ...any) {
	*group = append(*group, attr{tag, name, vals})
}

func (r *request) encode() []byte {
	var b bytes.Buffer
	b.Write([]byte{2, 0}) // IPP/2.0
	binary.Write(&b, binary.BigEndian, r.op)
	binary.Write(&b, binary.BigEndian, r.id)
	for _, g := range []struct {
		tag   byte
		attrs []attr
	}{{tagOperation, r.oper}, {tagJob, r.job}} {
		if len(g.attrs) == 0 {
			continue
		}
		b.WriteByte(g.tag)
		for _, a := range g.attrs {
			for i, v := range a.values {
				b.WriteByte(a.tag)
				name := a.name
				if i > 0 {
					name = ""
				}
				binary.Write(&b, binary.BigEndian, uint16(len(name)))
				b.WriteString(name)
				switch v := v.(type) {
				case int:
					binary.Write(&b, binary.BigEndian, uint16(4))
					binary.Write(&b, binary.BigEndian, int32(v))
				case bool:
					binary.Write(&b, binary.BigEndian, uint16(1))
					if v {
						b.WriteByte(1)
					} else {
						b.WriteByte(0)
					}
				case string:
					binary.Write(&b, binary.BigEndian, uint16(len(v)))
					b.WriteString(v)
				}
			}
		}
	}
	b.WriteByte(tagEnd)
	return b.Bytes()
}

// response は応答。属性はグループごと (Get-Jobs ではジョブごとに 1 つ)。
type response struct {
	status uint16
	groups []group
}

type group struct {
	tag   byte
	attrs map[string][]any
}

func (g group) str(name string) string {
	if v := g.attrs[name]; len(v) > 0 {
		if s, ok := v[0].(string); ok {
			return s
		}
	}
	return ""
}

func (g group) strs(name string) []string {
	var out []string
	for _, v := range g.attrs[name] {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (g group) int(name string) (int, bool) {
	if v := g.attrs[name]; len(v) > 0 {
		if n, ok := v[0].(int); ok {
			return n, true
		}
	}
	return 0, false
}

func (g group) ints(name string) []int {
	var out []int
	for _, v := range g.attrs[name] {
		if n, ok := v.(int); ok {
			out = append(out, n)
		}
	}
	return out
}

func (r *response) first(tag byte) group {
	for _, g := range r.groups {
		if g.tag == tag {
			return g
		}
	}
	return group{attrs: map[string][]any{}}
}

func (r *response) all(tag byte) []group {
	var out []group
	for _, g := range r.groups {
		if g.tag == tag {
			out = append(out, g)
		}
	}
	return out
}

func decode(b []byte) (*response, error) {
	if len(b) < 9 {
		return nil, errors.New("IPP の応答が短すぎる")
	}
	r := &response{status: binary.BigEndian.Uint16(b[2:4])}
	p := 8
	var cur *group
	last := ""
	depth := 0
	for p < len(b) {
		tag := b[p]
		p++
		if tag == tagEnd {
			break
		}
		if tag < 0x10 { // 区切り
			r.groups = append(r.groups, group{tag: tag, attrs: map[string][]any{}})
			cur = &r.groups[len(r.groups)-1]
			continue
		}
		if p+2 > len(b) {
			return nil, errors.New("IPP の応答が途中で切れている")
		}
		nl := int(binary.BigEndian.Uint16(b[p:]))
		p += 2
		if p+nl+2 > len(b) {
			return nil, errors.New("IPP の応答が途中で切れている")
		}
		name := string(b[p : p+nl])
		p += nl
		vl := int(binary.BigEndian.Uint16(b[p:]))
		p += 2
		if p+vl > len(b) {
			return nil, errors.New("IPP の応答が途中で切れている")
		}
		v := b[p : p+vl]
		p += vl
		switch tag {
		case tagBegColl:
			depth++
			if depth == 1 && name != "" {
				last = name
			}
			continue
		case tagEndColl:
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth > 0 || cur == nil {
			continue
		}
		if name != "" {
			last = name
		}
		var val any
		switch tag {
		case tagInteger, tagEnum:
			if len(v) == 4 {
				val = int(int32(binary.BigEndian.Uint32(v)))
			}
		case tagBoolean:
			val = len(v) == 1 && v[0] != 0
		case tagTextLang, tagNameLang:
			if len(v) >= 4 {
				ll := int(binary.BigEndian.Uint16(v))
				if 2+ll+2 <= len(v) {
					tl := int(binary.BigEndian.Uint16(v[2+ll:]))
					if 4+ll+tl <= len(v) {
						val = string(v[4+ll : 4+ll+tl])
					}
				}
			}
		case tagResolution, tagRange, tagDateTime:
			val = nil
		default:
			val = string(v)
		}
		if val != nil {
			cur.attrs[last] = append(cur.attrs[last], val)
		}
	}
	return r, nil
}

// ippError は IPP の状態コードが成功でないとき。
type ippError struct{ status uint16 }

func (e ippError) Error() string {
	names := map[uint16]string{
		0x0400: "client-error-bad-request",
		0x0401: "client-error-forbidden",
		0x0404: "client-error-not-possible",
		0x0406: "client-error-not-found",
		0x040A: "client-error-document-format-not-supported",
		0x040B: "client-error-attributes-or-values-not-supported",
		0x0500: "server-error-internal-error",
		0x0503: "server-error-service-unavailable",
		0x0507: "server-error-busy",
		0x0508: "server-error-job-canceled",
	}
	if n, ok := names[e.status]; ok {
		return fmt.Sprintf("プリンタが断った (%s, 0x%04x)", n, e.status)
	}
	return fmt.Sprintf("プリンタが断った (IPP 0x%04x)", e.status)
}

var httpClient = &http.Client{
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 10 * time.Minute, // 印刷は送り終えてから返事が来る
		DisableCompression:    true,
	},
}

// do は uri (ipp://host:port/path) へ要求を送る。body があれば IPP の頭のあとに続けて流す (チャンク転送)。
func do(ctx context.Context, uri string, req *request, body io.Reader) (*response, error) {
	url := "http" + strings.TrimPrefix(uri, "ipp")
	head := req.encode()
	var rd io.Reader = bytes.NewReader(head)
	length := int64(len(head))
	if body != nil {
		rd = io.MultiReader(rd, body)
		length = -1
	}
	hr, err := http.NewRequestWithContext(ctx, "POST", url, rd)
	if err != nil {
		return nil, err
	}
	hr.ContentLength = length
	hr.Header.Set("Content-Type", "application/ipp")
	res, err := httpClient.Do(hr)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("プリンタの HTTP %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	r, err := decode(b)
	if err != nil {
		return nil, err
	}
	if r.status >= 0x0100 {
		return r, ippError{r.status}
	}
	return r, nil
}

// newRequest は operation-attributes の決まりもの (charset, language, printer-uri, 要求者) を入れた要求。
func newRequest(op uint16, uri string) *request {
	r := &request{op: op, id: uint32(time.Now().UnixNano() & 0x7fffffff)}
	r.add(&r.oper, tagCharset, "attributes-charset", "utf-8")
	r.add(&r.oper, tagLanguage, "attributes-natural-language", "ja")
	r.add(&r.oper, tagURI, "printer-uri", uri)
	r.add(&r.oper, tagName, "requesting-user-name", "homectl")
	return r
}
