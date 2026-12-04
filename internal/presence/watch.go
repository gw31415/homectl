package presence

// Watch は mac の機器 (iPhone など) が LAN につながった / 切れたを見張り、変わるたびに Event を出す。
//
//   - つながった: iPhone は Wi-Fi につなぐたびに DHCP の DISCOVER / REQUEST をブロードキャストで送る (中に MAC がある)。
//     それを UDP 67 で待ち受けるので、つないだ瞬間に分かる。root か CAP_NET_BIND_SERVICE が要る。
//   - 切れた: Wi-Fi から外れたときは何も流れないので、つながっているあいだだけ Interval ごとに Check で確かめ、
//     AwayAfter のあいだ一度も見えなければ切れたとする (ロック中の iPhone はたまに答えないので余裕を持たせる)。
//     切れているあいだは何も送らない (待ち受けるだけ)。

import (
	"context"
	"encoding/binary"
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
	Via   string    `json:"via"` // dhcp | neigh | mdns | sweep (つながった) / check (切れた) / start
	At    time.Time `json:"at"`
}

type WatchOptions struct {
	MAC       string
	Interval  time.Duration // つながっているあいだに確かめる間隔
	AwayAfter time.Duration // これだけ見えなければ切れたとする
}

// DHCP の要求から MAC と (分かれば) IP を取り出す。BOOTREQUEST の DISCOVER / REQUEST / INFORM 以外は ok=false。
func parseDHCP(b []byte) (mac string, ip string, ok bool) {
	if len(b) < 240 || b[0] != 1 || b[1] != 1 || b[2] != 6 {
		return "", "", false
	}
	if binary.BigEndian.Uint32(b[236:240]) != 0x63825363 {
		return "", "", false
	}
	mac = net.HardwareAddr(b[28:34]).String()
	if ci := net.IP(b[12:16]); !ci.IsUnspecified() {
		ip = ci.String()
	}
	msgType := byte(0)
	for i := 240; i < len(b); {
		code := b[i]
		if code == 0 {
			i++
			continue
		}
		if code == 255 || i+1 >= len(b) {
			break
		}
		l := int(b[i+1])
		if i+2+l > len(b) {
			break
		}
		v := b[i+2 : i+2+l]
		switch {
		case code == 53 && l == 1:
			msgType = v[0]
		case code == 50 && l == 4 && ip == "":
			ip = net.IP(v).String()
		}
		i += 2 + l
	}
	switch msgType {
	case 1, 3, 8: // DISCOVER, REQUEST, INFORM
		return mac, ip, true
	}
	return "", "", false
}

// listenDHCP は mac の DHCP の要求を見るたびに IP を ch に送る。
func listenDHCP(ctx context.Context, mac string, ch chan<- string) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: 67})
	if err != nil {
		return fmt.Errorf("UDP 67 を開けない (root か CAP_NET_BIND_SERVICE が要る): %w", err)
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if m, ip, ok := parseDHCP(buf[:n]); ok && m == mac {
				select {
				case ch <- ip:
				default:
				}
			}
		}
	}()
	return nil
}

type watcher struct {
	opt   WatchOptions
	now   func() time.Time
	check func() (CheckResult, error)
	emit  func(Event) error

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

func (w *watcher) dhcp(ip string) error { return w.set(true, ip, "dhcp") }

// tick はつながっているあいだだけ確かめる。
func (w *watcher) tick() error {
	if !w.connected {
		return nil
	}
	if w.now().Sub(w.lastSeen) < w.opt.Interval {
		return nil // DHCP で見たばかり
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
	ch := make(chan string, 4)
	if err := listenDHCP(ctx, mac, ch); err != nil {
		return err
	}
	w := &watcher{opt: opt, now: time.Now, emit: emit, check: func() (CheckResult, error) { return Check(mac, 10*time.Second) }}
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
			err = w.dhcp(ip)
		case <-t.C:
			err = w.tick()
		}
		if err != nil {
			return err
		}
	}
}
