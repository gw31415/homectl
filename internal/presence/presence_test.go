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

func TestWatcher(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	present, calls, lookups := false, 0, 0
	var events []Event
	w := &watcher{
		opt: WatchOptions{MAC: "aa:bb:cc:dd:ee:ff", Interval: time.Minute, AwayAfter: 10 * time.Minute},
		now: func() time.Time { return now },
		check: func() (CheckResult, error) {
			calls++
			return CheckResult{Present: present, IP: "192.168.0.5", Via: "mdns"}, nil
		},
		macOf: func(ip string) string {
			lookups++
			return map[string]string{"192.168.0.7": "aa:bb:cc:dd:ee:ff", "192.168.0.9": "11:22:33:44:55:66"}[ip]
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
	// ほかの機器の告知では変わらず、同じ IP の MAC は何度も引かない
	w.announce("192.168.0.9")
	w.announce("192.168.0.9")
	if len(events) != 1 || lookups != 1 {
		t.Fatal(events, lookups)
	}
	// iPhone の告知ですぐつながる。同じ状態は出さない
	w.announce("192.168.0.7")
	w.announce("192.168.0.7")
	if len(events) != 2 || last() != "connected/announce" || events[1].IP != "192.168.0.7" {
		t.Fatal(events)
	}
	// 告知で見たばかりなら確かめない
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
