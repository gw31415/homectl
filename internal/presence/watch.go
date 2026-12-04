package presence

// Watch は LAN に流れる DHCP の要求を待ち受け、mac の機器が Wi-Fi につないだ瞬間を知らせる (Pi 側)。
//
// iPhone は Wi-Fi につなぐたびに DHCP の DISCOVER / REQUEST をブロードキャストで送る。中に MAC (chaddr) がある。
// 待ち受けるだけなので Pi の負担はほとんどない。Wi-Fi から外れたときは何も流れないので、外出は位置 (VPS 側) で拾う。
// UDP 67 を開くので root か CAP_NET_BIND_SERVICE が要る。

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"time"
)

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

// Watch は mac の DHCP の要求を見るたびに CheckResult を 1 行の JSON で w に書く。同じ機器は 30 秒に 1 回まで。
// 何も来なくても heartbeat ごとに空行を書き、つないでいる側 (SSH) が切れたら書けなくなって終わる。
func Watch(mac string, w io.Writer, heartbeat time.Duration) error {
	mac, err := NormalizeMAC(mac)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: 67})
	if err != nil {
		return fmt.Errorf("UDP 67 を開けない (root か CAP_NET_BIND_SERVICE が要る): %w", err)
	}
	defer conn.Close()
	enc := json.NewEncoder(w)
	buf := make([]byte, 1500)
	var last time.Time
	lastWrite := time.Now()
	for {
		conn.SetReadDeadline(time.Now().Add(heartbeat))
		n, _, err := conn.ReadFromUDP(buf)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return nil
			}
			lastWrite = time.Now()
			continue
		}
		if err != nil {
			return err
		}
		m, ip, ok := parseDHCP(buf[:n])
		if !ok || m != mac || time.Since(last) < 30*time.Second {
			if time.Since(lastWrite) >= heartbeat {
				if _, err := io.WriteString(w, "\n"); err != nil {
					return nil
				}
				lastWrite = time.Now()
			}
			continue
		}
		last = time.Now()
		if err := enc.Encode(CheckResult{MAC: mac, Present: true, IP: ip, Via: "dhcp"}); err != nil {
			return nil
		}
		lastWrite = time.Now()
	}
}
