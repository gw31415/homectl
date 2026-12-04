package presence

import (
	"net"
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

func TestWatcher(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	present, calls := false, 0
	var events []Event
	w := &watcher{
		opt: WatchOptions{MAC: "aa:bb:cc:dd:ee:ff", Interval: time.Minute, AwayAfter: 10 * time.Minute},
		now: func() time.Time { return now },
		check: func() (CheckResult, error) {
			calls++
			return CheckResult{Present: present, IP: "192.168.0.5", Via: "mdns"}, nil
		},
		emit: func(e Event) error { events = append(events, e); return nil },
	}
	last := func() string { return events[len(events)-1].State + "/" + events[len(events)-1].Via }

	// 始めたときの状態は必ず出す
	w.start()
	if len(events) != 1 || last() != "disconnected/start" {
		t.Fatal(events)
	}
	// 切れているあいだは確かめない
	now = now.Add(time.Minute)
	w.tick()
	if calls != 1 {
		t.Fatal(calls)
	}
	// DHCP ですぐつながる。同じ状態は出さない
	w.dhcp("192.168.0.7")
	w.dhcp("192.168.0.7")
	if len(events) != 2 || last() != "connected/dhcp" || events[1].IP != "192.168.0.7" {
		t.Fatal(events)
	}
	// DHCP で見たばかりなら確かめない
	now = now.Add(30 * time.Second)
	w.tick()
	if calls != 1 {
		t.Fatal(calls)
	}
	// 答えなくても AwayAfter までは切れたことにしない
	for i := 0; i < 9; i++ {
		now = now.Add(time.Minute)
		w.tick()
	}
	if len(events) != 2 {
		t.Fatal(events)
	}
	now = now.Add(time.Minute)
	w.tick()
	if len(events) != 3 || last() != "disconnected/check" {
		t.Fatal(events)
	}
}
