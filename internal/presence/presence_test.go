package presence

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseNeigh(t *testing.T) {
	ns, err := parseNeigh([]byte(`[{"dst":"192.168.0.5","dev":"wlan0","lladdr":"AA:BB:CC:DD:EE:FF","state":["STALE"]},{"dst":"192.168.0.9","dev":"wlan0","state":["FAILED"]}]`))
	if err != nil || len(ns) != 2 || ns[0].LLAddr != "aa:bb:cc:dd:ee:ff" || !ns[0].is("STALE") || !ns[1].is("FAILED") {
		t.Fatalf("%+v %v", ns, err)
	}
}

func TestHostsIn(t *testing.T) {
	_, n, _ := net.ParseCIDR("192.168.0.0/24")
	n.IP = net.IPv4(192, 168, 0, 10).To4()
	hs, err := hostsIn(n)
	if err != nil || len(hs) != 253 || hs[0].String() != "192.168.0.1" || hs[252].String() != "192.168.0.254" {
		t.Fatalf("%d %v", len(hs), err)
	}
	for _, h := range hs {
		if h.String() == "192.168.0.10" {
			t.Fatal("自分を含めた")
		}
	}
	_, wide, _ := net.ParseCIDR("10.0.0.0/16")
	if _, err := hostsIn(wide); err == nil {
		t.Fatal("広すぎるサブネットを通した")
	}
}

func TestDistance(t *testing.T) {
	// 東京駅 - 新宿駅 はおよそ 6.2 km
	d := Distance(35.6812, 139.7671, 35.6896, 139.7006)
	if d < 6000 || d > 6300 {
		t.Fatal(d)
	}
}

type fake struct {
	now     time.Time
	present bool
	err     error
	calls   int
}

func newTestServer(f *fake) *Server {
	c := &Config{MAC: "aa:bb:cc:dd:ee:ff", Users: map[string]string{"me": "pw"}}
	c.Home.Lat, c.Home.Lon, c.Home.RadiusM = 35.0, 139.0, 300
	c.Interval.Near, c.Interval.NearSlow, c.Interval.Home, c.AwayAfter = 60, 300, 300, 600
	s := NewServer(c)
	s.now = func() time.Time { return f.now }
	s.check = func(context.Context) (CheckResult, error) {
		f.calls++
		return CheckResult{Present: f.present, IP: "192.168.0.5"}, f.err
	}
	return s
}

func TestFlow(t *testing.T) {
	f := &fake{now: time.Unix(1_800_000_000, 0)}
	s := newTestServer(f)
	ctx := context.Background()

	// 遠くにいる: Pi に聞かない
	s.SetLocation(35.1, 139.0, 50, f.now)
	if st := s.Status(); st.State != Away {
		t.Fatal(st.State)
	}
	if d := s.Step(ctx, false); f.calls != 0 || d != time.Hour {
		t.Fatal(f.calls, d)
	}

	// 半径に入る: すぐ聞き、まだ Wi-Fi にいない
	f.now = f.now.Add(time.Minute)
	s.SetLocation(35.001, 139.0, 20, f.now) // 約 110 m
	if s.Status().State != Near {
		t.Fatal(s.Status().State)
	}
	if d := s.Step(ctx, false); f.calls != 1 || d != 60*time.Second || s.Status().State != Near {
		t.Fatal(f.calls, d, s.Status().State)
	}
	// 間隔が来るまで聞かない
	f.now = f.now.Add(30 * time.Second)
	if s.Step(ctx, false); f.calls != 1 {
		t.Fatal(f.calls)
	}

	// Wi-Fi に入る
	f.now = f.now.Add(30 * time.Second)
	f.present = true
	if d := s.Step(ctx, false); s.Status().State != Home || d != 300*time.Second {
		t.Fatal(s.Status().State, d)
	}

	// 一度答えなくても home のまま、10 分見えなければ near
	f.present = false
	f.now = f.now.Add(5 * time.Minute)
	s.Step(ctx, false)
	if s.Status().State != Home {
		t.Fatal("1 回で home をやめた")
	}
	f.now = f.now.Add(5 * time.Minute)
	s.Step(ctx, false)
	if s.Status().State != Near {
		t.Fatal(s.Status().State)
	}

	// Pi に届かないときは状態を変えない
	f.present, f.err = true, errors.New("ssh: timeout")
	f.now = f.now.Add(time.Minute)
	s.Step(ctx, false)
	if st := s.Status(); st.State != Near || st.Wifi.Error == "" {
		t.Fatal(st.State, st.Wifi.Error)
	}

	// 外に出たら Pi に聞かずに away。古い位置が後から届いても戻らない
	s.SetLocation(35.1, 139.0, 50, f.now)
	s.SetLocation(35.0, 139.0, 10, f.now.Add(-time.Hour))
	if st := s.Status(); st.State != Away || st.Previous != Near {
		t.Fatal(st.State, st.Previous)
	}
}

func TestHTTP(t *testing.T) {
	f := &fake{now: time.Unix(1_800_000_000, 0)}
	s := newTestServer(f)
	h := s.Handler(make(chan chan Status))

	req := httptest.NewRequest("POST", "/owntracks", strings.NewReader(`{"_type":"location","lat":35.1,"lon":139.0,"acc":30,"tst":1800000000}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}

	req = httptest.NewRequest("POST", "/owntracks", strings.NewReader(`{"_type":"location","lat":35.1,"lon":139.0,"acc":30,"tst":1800000000}`))
	req.SetBasicAuth("me", "pw")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" || s.Status().State != Away {
		t.Fatal(w.Code, w.Body.String(), s.Status().State)
	}

	req = httptest.NewRequest("GET", "/presence", nil)
	req.SetBasicAuth("me", "pw")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"away"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func dhcpPacket(mac string, msgType byte, reqIP net.IP) []byte {
	b := make([]byte, 240)
	b[0], b[1], b[2] = 1, 1, 6
	hw, _ := net.ParseMAC(mac)
	copy(b[28:], hw)
	copy(b[236:], []byte{0x63, 0x82, 0x53, 0x63})
	b = append(b, 53, 1, msgType)
	if reqIP != nil {
		b = append(b, 50, 4)
		b = append(b, reqIP.To4()...)
	}
	return append(b, 255)
}

func TestParseDHCP(t *testing.T) {
	mac, ip, ok := parseDHCP(dhcpPacket("AA:BB:CC:DD:EE:FF", 3, net.IPv4(192, 168, 0, 5)))
	if !ok || mac != "aa:bb:cc:dd:ee:ff" || ip != "192.168.0.5" {
		t.Fatal(mac, ip, ok)
	}
	if _, _, ok := parseDHCP(dhcpPacket("aa:bb:cc:dd:ee:ff", 5, nil)); ok { // ACK はサーバーから
		t.Fatal("ACK を通した")
	}
	if _, _, ok := parseDHCP([]byte{1, 2, 3}); ok {
		t.Fatal("短いものを通した")
	}
}

func TestEvents(t *testing.T) {
	f := &fake{now: time.Unix(1_800_000_000, 0)}
	s := newTestServer(f)
	ctx := context.Background()

	s.SetLocation(35.1, 139.0, 50, f.now)
	// 帰る途中に Wi-Fi で見えた: 位置に関係なくすぐ home
	f.now = f.now.Add(10 * time.Minute)
	s.MarkSeen(CheckResult{MAC: "aa:bb:cc:dd:ee:ff", Present: true, IP: "192.168.0.5", Via: "dhcp"})
	if st := s.Status(); st.State != Home || st.Previous != Away {
		t.Fatal(st.State, st.Previous)
	}
	// 帰る途中の位置が遅れて届いても home のまま
	s.SetLocation(35.05, 139.0, 50, f.now.Add(-time.Minute))
	if s.Status().State != Home {
		t.Fatal("遅れた位置で away にした")
	}
	// home のあいだは位置が外でも保険の確認をする (Region を出た通知を取り逃したとき)
	f.present = true
	f.now = f.now.Add(5 * time.Minute)
	s.Step(ctx, false)
	if f.calls != 1 {
		t.Fatal(f.calls)
	}
	// Region を出た通知ですぐ away
	f.now = f.now.Add(time.Minute)
	s.SetRegion(false, 35.0, 139.0, 10, f.now)
	if s.Status().State != Away {
		t.Fatal(s.Status().State)
	}
	// Region に入った通知で near (位置の数字が外でも)
	f.now = f.now.Add(time.Hour)
	s.SetRegion(true, 35.1, 139.0, 10, f.now)
	if s.Status().State != Near {
		t.Fatal(s.Status().State)
	}
}

func TestOwnTracksTransition(t *testing.T) {
	f := &fake{now: time.Unix(1_800_000_000, 0)}
	s := newTestServer(f)
	s.cfg.Region = "home"
	h := s.Handler(make(chan chan Status))
	post := func(body string) {
		req := httptest.NewRequest("POST", "/owntracks", strings.NewReader(body))
		req.SetBasicAuth("me", "pw")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	post(`{"_type":"transition","event":"leave","desc":"home","lat":35.0,"lon":139.0,"acc":10,"tst":1800000000}`)
	if s.Status().State != Away {
		t.Fatal(s.Status().State)
	}
	// 別の Region の通知は位置として扱う
	post(`{"_type":"transition","event":"leave","desc":"office","lat":35.0,"lon":139.0,"acc":10,"tst":1800000060}`)
	if s.Status().State != Near {
		t.Fatal(s.Status().State)
	}
}
