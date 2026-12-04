// Package printer は LAN のプリンタ (IPP Everywhere / AirPrint) を IPP で直接使う。CUPS は使わない。
//
// プリンタの場所は最初に mDNS (_ipp._tcp) で見つけて ~/.config/homectl/homectl.json の "printer" に覚え、
// 応答がなくなったら探し直す (UUID が同じものを選ぶ)。
// 印刷は PDF・画像・テキストなどを MuPDF (cgo、ビルドタグ mupdf) で A4 600dpi のラスタにして、PWG ラスタで送る。
package printer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/gw31415/homectl/internal/config"
	"github.com/miekg/dns"
	"golang.org/x/text/unicode/norm"
)

// Conf は設定の "printer"。
type Conf struct {
	URI  string `json:"uri"`
	UUID string `json:"uuid,omitempty"`
	Name string `json:"name,omitempty"`
}

// Found は mDNS で見つけたプリンタ。
type Found struct {
	Name    string `json:"name"`
	URI     string `json:"uri"`
	UUID    string `json:"uuid,omitempty"`
	Model   string `json:"model,omitempty"`
	Formats string `json:"formats,omitempty"`
}

// Discover は _ipp._tcp を mDNS で聞く。5353 以外のポートから聞くので、応答はユニキャストで返る (RFC 6762 6.7)。
func Discover(wait time.Duration) ([]Found, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	q := new(dns.Msg)
	q.SetQuestion("_ipp._tcp.local.", dns.TypePTR)
	q.Question[0].Qclass |= 1 << 15 // QU
	q.RecursionDesired = false
	pkt, err := q.Pack()
	if err != nil {
		return nil, err
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	deadline := time.Now().Add(wait)
	found := map[string]*Found{}
	buf := make([]byte, 9000)
	for sent := 0; time.Now().Before(deadline); {
		if sent < 3 {
			conn.WriteToUDP(pkt, group)
			sent++
		}
		rd := time.Now().Add(700 * time.Millisecond)
		if rd.After(deadline) {
			rd = deadline
		}
		conn.SetReadDeadline(rd)
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		m := new(dns.Msg)
		if m.Unpack(buf[:n]) != nil {
			continue
		}
		rrs := append(append(m.Answer, m.Extra...), m.Ns...)
		for _, rr := range rrs {
			ptr, ok := rr.(*dns.PTR)
			if !ok || !strings.EqualFold(ptr.Hdr.Name, "_ipp._tcp.local.") {
				continue
			}
			inst := ptr.Ptr
			f := &Found{Name: unescape(strings.TrimSuffix(inst, "._ipp._tcp.local."))}
			port, rp := 631, "ipp/print"
			ip := from.IP.String()
			for _, rr := range rrs {
				switch r := rr.(type) {
				case *dns.SRV:
					if strings.EqualFold(r.Hdr.Name, inst) {
						port = int(r.Port)
					}
				case *dns.TXT:
					if !strings.EqualFold(r.Hdr.Name, inst) {
						continue
					}
					for _, kv := range r.Txt {
						k, v, _ := strings.Cut(kv, "=")
						switch strings.ToLower(k) {
						case "rp":
							rp = v
						case "uuid":
							f.UUID = v
						case "ty":
							f.Model = v
						case "pdl":
							f.Formats = v
						}
					}
				}
			}
			f.URI = fmt.Sprintf("ipp://%s:%d/%s", ip, port, strings.TrimPrefix(rp, "/"))
			found[inst] = f
		}
	}
	out := make([]Found, 0, len(found))
	for _, f := range found {
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func unescape(s string) string {
	// miekg/dns は空白などを \032 のように書く
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
			var n int
			fmt.Sscanf(s[i+1:i+4], "%03d", &n)
			b.WriteByte(byte(n))
			i += 3
			continue
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

var statusAttrs = []any{
	"printer-name", "printer-make-and-model", "printer-state", "printer-state-reasons", "printer-state-message",
	"printer-alert-description", "marker-names", "marker-levels", "marker-low-levels", "marker-types",
	"media-ready", "queued-job-count", "printer-uuid",
}

// Printer は使うプリンタ。
type Printer struct {
	URI string
}

// Open は覚えたプリンタに問い合わせる。応答がなければ mDNS で探し直して覚え直す。
// 問い合わせの答え (状態) も返す。
func Open(ctx context.Context) (*Printer, group, error) {
	conf, err := config.Load()
	if err != nil {
		return nil, group{}, err
	}
	var c Conf
	conf.Get("printer", &c)
	if c.URI != "" {
		if g, err := getAttrs(ctx, c.URI); err == nil {
			return &Printer{c.URI}, g, nil
		} else if errors.As(err, new(ippError)) {
			return nil, group{}, err
		}
	}
	found, err := Discover(3 * time.Second)
	if err != nil {
		return nil, group{}, err
	}
	var pick *Found
	for i := range found {
		if c.UUID == "" || strings.EqualFold(found[i].UUID, c.UUID) {
			pick = &found[i]
			break
		}
	}
	if pick == nil {
		if c.URI != "" {
			return nil, group{}, fmt.Errorf("プリンタ %s (%s) が応答せず、LAN にも見つからない。電源と Wi-Fi を確かめる", c.Name, c.URI)
		}
		return nil, group{}, errors.New("LAN に IPP のプリンタが見つからない")
	}
	g, err := getAttrs(ctx, pick.URI)
	if err != nil {
		return nil, group{}, err
	}
	if pick.URI != c.URI {
		conf.Set("printer", Conf{URI: pick.URI, UUID: pick.UUID, Name: pick.Name})
		if err := conf.Save(); err != nil {
			return nil, group{}, err
		}
	}
	return &Printer{pick.URI}, g, nil
}

func getAttrs(ctx context.Context, uri string) (group, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req := newRequest(opGetPrinterAttr, uri)
	req.add(&req.oper, tagKeyword, "requested-attributes", statusAttrs...)
	r, err := do(ctx, uri, req, nil)
	if err != nil {
		return group{}, err
	}
	return r.first(tagPrinter), nil
}

// Status はプリンタの状態とトナーの残り。
type Status struct {
	Name       string         `json:"name"`
	URI        string         `json:"uri"`
	State      string         `json:"state"` // idle / processing / stopped
	Reasons    []string       `json:"reasons"`
	Message    string         `json:"message,omitempty"`
	Alerts     []string       `json:"alerts,omitempty"`
	Supplies   map[string]int `json:"supplies"` // % (-1 など負は不明)
	Low        []string       `json:"low,omitempty"`
	MediaReady []string       `json:"media_ready,omitempty"`
	Jobs       int            `json:"queued_jobs"`
}

var markerNames = map[string]string{"BK": "black", "K": "black", "C": "cyan", "M": "magenta", "Y": "yellow"}

var stateNames = map[int]string{3: "idle", 4: "processing", 5: "stopped"}

func nfkc(s string) string { return norm.NFKC.String(s) }

func statusOf(uri string, g group) Status {
	st := Status{URI: uri, Supplies: map[string]int{}}
	st.Name = g.str("printer-make-and-model")
	if st.Name == "" {
		st.Name = g.str("printer-name")
	}
	if s, ok := g.int("printer-state"); ok {
		st.State = stateNames[s]
	}
	st.Reasons = g.strs("printer-state-reasons")
	st.Message = nfkc(g.str("printer-state-message"))
	for _, a := range g.strs("printer-alert-description") {
		if a = nfkc(strings.TrimSpace(a)); a != "" {
			st.Alerts = append(st.Alerts, a)
		}
	}
	names, levels, lows := g.strs("marker-names"), g.ints("marker-levels"), g.ints("marker-low-levels")
	for i, n := range names {
		if i >= len(levels) {
			break
		}
		key := n
		if k, ok := markerNames[strings.ToUpper(n)]; ok {
			key = k
		}
		st.Supplies[key] = levels[i]
		if i < len(lows) && levels[i] >= 0 && levels[i] <= lows[i] {
			st.Low = append(st.Low, key)
		}
	}
	st.MediaReady = g.strs("media-ready")
	st.Jobs, _ = g.int("queued-job-count")
	return st
}

// GetStatus はプリンタの状態。
func GetStatus(ctx context.Context) (Status, error) {
	p, g, err := Open(ctx)
	if err != nil {
		return Status{}, err
	}
	return statusOf(p.URI, g), nil
}

// Job はジョブ 1 つ。
type Job struct {
	ID      int      `json:"id"`
	Name    string   `json:"name,omitempty"`
	State   string   `json:"state"`
	Reasons []string `json:"reasons,omitempty"`
	Pages   *int     `json:"pages_done,omitempty"`
	User    string   `json:"user,omitempty"`
}

var jobStates = map[int]string{3: "pending", 4: "held", 5: "processing", 6: "stopped", 7: "canceled", 8: "aborted", 9: "completed"}

var jobAttrs = []any{"job-id", "job-name", "job-state", "job-state-reasons", "job-impressions-completed", "job-originating-user-name"}

func jobOf(g group) Job {
	j := Job{Name: g.str("job-name"), Reasons: g.strs("job-state-reasons"), User: g.str("job-originating-user-name")}
	j.ID, _ = g.int("job-id")
	if s, ok := g.int("job-state"); ok {
		j.State = jobStates[s]
	}
	if n, ok := g.int("job-impressions-completed"); ok {
		j.Pages = &n
	}
	return j
}

// Jobs はジョブの一覧。all なら終わったものも (新しい順に最大 limit 件)。
func (p *Printer) Jobs(ctx context.Context, all bool, limit int) ([]Job, error) {
	req := newRequest(opGetJobs, p.URI)
	which := "not-completed"
	if all {
		which = "completed"
	}
	req.add(&req.oper, tagKeyword, "which-jobs", which)
	if limit > 0 {
		req.add(&req.oper, tagInteger, "limit", limit)
	}
	req.add(&req.oper, tagKeyword, "requested-attributes", jobAttrs...)
	r, err := do(ctx, p.URI, req, nil)
	if err != nil {
		return nil, err
	}
	jobs := []Job{}
	for _, g := range r.all(tagJob) {
		jobs = append(jobs, jobOf(g))
	}
	if all { // 終わっていないものも足す
		cur, err := p.Jobs(ctx, false, 0)
		if err == nil {
			jobs = append(cur, jobs...)
		}
	}
	return jobs, nil
}

// Job は 1 つのジョブの状態。
func (p *Printer) Job(ctx context.Context, id int) (Job, error) {
	req := newRequest(opGetJobAttrs, p.URI)
	req.add(&req.oper, tagInteger, "job-id", id)
	req.add(&req.oper, tagKeyword, "requested-attributes", jobAttrs...)
	r, err := do(ctx, p.URI, req, nil)
	if err != nil {
		return Job{}, err
	}
	return jobOf(r.first(tagJob)), nil
}

// Cancel はジョブを取り消す。
func (p *Printer) Cancel(ctx context.Context, id int) error {
	req := newRequest(opCancelJob, p.URI)
	req.add(&req.oper, tagInteger, "job-id", id)
	_, err := do(ctx, p.URI, req, nil)
	return err
}
