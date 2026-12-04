package presence

// Watch は mac の機器 (iPhone など) が LAN につながった / 切れたを見張り、変わるたびに Event を出す。
//
//   - つながった: iPhone は Wi-Fi につなぐと、すぐ mDNS (Bonjour) の告知を 224.0.0.251:5353 に何度も送る。
//     それを待ち受け、送り元の IP の MAC を近隣テーブルで引いて mac なら、つないだ瞬間に分かる。
//     (DHCP は前のアドレスを使い回すときに送らないことがあるので使わない。) 特別な権限は要らない。
//   - 切れた: Wi-Fi から外れたときは何も流れないので、つながっているあいだだけ Interval ごとに Check で確かめ、
//     AwayAfter のあいだ一度も見えなければ切れたとする (ロック中の iPhone はたまに答えないので余裕を持たせる)。
//     つながっているあいだに届く mDNS も「見えた」に数える。切れているあいだは何も送らない (待ち受けるだけ)。

import (
	"context"
	"fmt"
	"net"
	"os"
	"time"
)

const (
	Connected    = "connected"
	Disconnected = "disconnected"
)

// Event は状態が変わったとき (と始めたときの 1 回) に出す。
type Event struct {
	MAC   string    `json:"mac"`
	State string    `json:"state"`
	IP    string    `json:"ip,omitempty"`
	Via   string    `json:"via"` // announce (mDNS の告知) | neigh | mdns | sweep (確かめて見えた) / check (切れた) / start
	At    time.Time `json:"at"`
}

type WatchOptions struct {
	MAC       string
	Interval  time.Duration // つながっているあいだに確かめる間隔
	AwayAfter time.Duration // これだけ見えなければ切れたとする
}

// listenMDNS は mDNS のマルチキャストを待ち受け、送り元の IP を ch に送る。avahi などと同じポートを分け合う。
func listenMDNS(ctx context.Context, ch chan<- string) error {
	ifi, err := defaultInterface()
	if err != nil {
		return err
	}
	conn, err := net.ListenMulticastUDP("udp4", ifi, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353})
	if err != nil {
		return fmt.Errorf("mDNS を待ち受けられない: %w", err)
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	go func() {
		buf := make([]byte, 9000)
		for {
			_, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			select {
			case ch <- from.IP.String():
			default:
			}
		}
	}()
	return nil
}

type watcher struct {
	opt   WatchOptions
	now   func() time.Time
	check func() (CheckResult, error)
	macOf func(ip string) string // IP の MAC (分からなければ "")
	emit  func(Event) error
	cache map[string]cached

	connected bool
	ip        string
	lastSeen  time.Time
}

func (w *watcher) set(connected bool, ip, via string) error {
	if ip != "" {
		w.ip = ip
	}
	if connected {
		w.lastSeen = w.now()
	}
	if connected == w.connected && via != "start" {
		return nil
	}
	w.connected = connected
	st := Disconnected
	if connected {
		st = Connected
	}
	return w.emit(Event{MAC: w.opt.MAC, State: st, IP: w.ip, Via: via, At: w.now()})
}

func (w *watcher) start() error {
	r, err := w.check()
	if err != nil {
		return err
	}
	return w.set(r.Present, r.IP, "start")
}

type cached struct {
	mac string
	at  time.Time
}

// announce は mDNS を ip から受けたとき。mac のものなら「見えた」。
// LAN のほかの機器もしょっちゅう送ってくるので、IP と MAC の組は 5 分覚えて近隣テーブルを何度も引かない。
func (w *watcher) announce(ip string) error {
	if w.connected && ip == w.ip {
		w.lastSeen = w.now()
		return nil
	}
	c, ok := w.cache[ip]
	if !ok || w.now().Sub(c.at) >= 5*time.Minute {
		c = cached{mac: w.macOf(ip), at: w.now()}
		if w.cache == nil {
			w.cache = map[string]cached{}
		}
		w.cache[ip] = c
	}
	if c.mac != w.opt.MAC {
		return nil
	}
	return w.set(true, ip, "announce")
}

// tick はつながっているあいだだけ確かめる。
func (w *watcher) tick() error {
	if !w.connected {
		return nil
	}
	if w.now().Sub(w.lastSeen) < w.opt.Interval {
		return nil // mDNS で見たばかり
	}
	r, err := w.check()
	if err != nil {
		fmt.Fprintf(os.Stderr, "homectl: presence: %v\n", err) // 一度の失敗では止めない
		return nil
	}
	if r.Present {
		return w.set(true, r.IP, r.Via)
	}
	if w.now().Sub(w.lastSeen) >= w.opt.AwayAfter {
		return w.set(false, "", "check")
	}
	return nil
}

// Watch は ctx が終わるか emit が失敗するまで動く。始めたときの状態を 1 回、その後は変わったときだけ emit する。
func Watch(ctx context.Context, opt WatchOptions, emit func(Event) error) error {
	mac, err := NormalizeMAC(opt.MAC)
	if err != nil {
		return err
	}
	opt.MAC = mac
	ch := make(chan string, 64)
	if err := listenMDNS(ctx, ch); err != nil {
		return err
	}
	w := &watcher{opt: opt, now: time.Now, emit: emit, macOf: MACOf,
		check: func() (CheckResult, error) { return Check(mac, 10*time.Second) }}
	if err := w.start(); err != nil {
		return err
	}
	t := time.NewTicker(opt.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ip := <-ch:
			err = w.announce(ip)
		case <-t.C:
			err = w.tick()
		}
		if err != nil {
			return err
		}
	}
}
