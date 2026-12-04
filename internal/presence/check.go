// Package presence は iPhone などが家の LAN にいるかを確かめる。見張りは watch.go。
//
// 確かめかた: ロック中の iPhone は Wi-Fi を眠らせていて ping に答えないことがある。
// そこで UDP 5353 (mDNS) に問い合わせを送って起こし、カーネルの ARP (近隣テーブル) で
// その MAC アドレスの機器が応答したかを見る。mDNS の返事が来ればその時点で「いる」。
// IP は DHCP で変わるので目印は MAC。テーブルに無ければサブネット全体に 1 つずつ送って探す。
package presence

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"
)

// CheckResult は 1 回確かめた結果。Pi の `homectl-presence check` が JSON で出す。
type CheckResult struct {
	MAC     string `json:"mac"`
	Present bool   `json:"present"`
	IP      string `json:"ip,omitempty"`
	Via     string `json:"via,omitempty"` // neigh | mdns | sweep
}

type neigh struct {
	Dst    string   `json:"dst"`
	Dev    string   `json:"dev"`
	LLAddr string   `json:"lladdr"`
	State  []string `json:"state"`
}

func (n neigh) is(states ...string) bool {
	for _, s := range n.State {
		for _, w := range states {
			if s == w {
				return true
			}
		}
	}
	return false
}

// 近隣テーブルは iproute2 の JSON で読む (netlink を直接使うより依存が少なく、Mac でもビルドできる)。
var listNeigh = func() ([]neigh, error) {
	out, err := exec.Command("ip", "-j", "-4", "neigh", "show").Output()
	if err != nil {
		return nil, fmt.Errorf("ip neigh: %w", err)
	}
	return parseNeigh(out)
}

func parseNeigh(b []byte) ([]neigh, error) {
	var ns []neigh
	if err := json.Unmarshal(b, &ns); err != nil {
		return nil, fmt.Errorf("ip neigh の出力を読めない: %w", err)
	}
	for i := range ns {
		ns[i].LLAddr = strings.ToLower(ns[i].LLAddr)
	}
	return ns, nil
}

// NormalizeMAC は aa:bb:cc:dd:ee:ff の形にそろえる。
func NormalizeMAC(s string) (string, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("MAC アドレスの形が違う: %q", s)
	}
	return hw.String(), nil
}

// Check は mac の機器が LAN で応答するかを timeout まで確かめる。
func Check(mac string, timeout time.Duration) (CheckResult, error) {
	mac, err := NormalizeMAC(mac)
	if err != nil {
		return CheckResult{}, err
	}
	res := CheckResult{MAC: mac}
	ns, err := listNeigh()
	if err != nil {
		return res, err
	}
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return res, err
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	var target net.IP
	for _, n := range ns {
		if n.LLAddr == mac && !n.is("FAILED", "INCOMPLETE") {
			if n.is("REACHABLE") { // ついさっき応答している
				res.Present, res.IP, res.Via = true, n.Dst, "neigh"
				return res, nil
			}
			target = net.ParseIP(n.Dst).To4()
		}
	}
	via := "neigh"
	if target != nil {
		poke(conn, target)
	} else {
		// テーブルに無い: サブネットの全員に送り、ARP の解決を起こして探す
		hosts, err := subnetHosts()
		if err != nil {
			return res, err
		}
		for _, h := range hosts {
			poke(conn, h)
		}
		via = "sweep"
	}

	buf := make([]byte, 1500)
	lastPoke := time.Now()
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		if _, from, err := conn.ReadFromUDP(buf); err == nil && target != nil && from.IP.Equal(target) {
			res.Present, res.IP, res.Via = true, target.String(), "mdns"
			return res, nil
		}
		ns, err := listNeigh()
		if err != nil {
			return res, err
		}
		for _, n := range ns {
			if n.LLAddr != mac {
				continue
			}
			// 送ったあとに REACHABLE になれば ARP に答えたということ
			if n.is("REACHABLE") {
				res.Present, res.IP, res.Via = true, n.Dst, via
				return res, nil
			}
			if target != nil && n.Dst == target.String() && n.is("FAILED") {
				return res, nil // ARP に答えなかった
			}
		}
		if target != nil && time.Since(lastPoke) >= 2*time.Second {
			poke(conn, target)
			lastPoke = time.Now()
		}
	}
	return res, nil
}

// mdnsQuery は _services._dns-sd._udp.local の PTR を、ユニキャストの返事を求めて聞く。
// 5353 以外のポートから送ると、応答側は送り元へユニキャストで返す (RFC 6762 6.7)。
var mdnsQuery = func() []byte {
	q := []byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range []string{"_services", "_dns-sd", "_udp", "local"} {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	return append(q, 0, 0, 12, 0x80, 1) // PTR, QU + IN
}()

func poke(conn *net.UDPConn, ip net.IP) {
	conn.WriteToUDP(mdnsQuery, &net.UDPAddr{IP: ip, Port: 5353})
}

// MACOf は ip の MAC を近隣テーブルで引く。無ければ 1 つ送って ARP の解決を起こし、2 秒まで待つ。分からなければ ""。
func MACOf(ip string) string {
	find := func() (string, bool) {
		ns, err := listNeigh()
		if err != nil {
			return "", true
		}
		for _, n := range ns {
			if n.Dst == ip && n.LLAddr != "" && !n.is("FAILED", "INCOMPLETE") {
				return n.LLAddr, true
			}
		}
		return "", false
	}
	if mac, done := find(); done {
		return mac
	}
	target := net.ParseIP(ip).To4()
	if target == nil {
		return ""
	}
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return ""
	}
	defer conn.Close()
	poke(conn, target)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		if mac, done := find(); done {
			return mac
		}
	}
	return ""
}

type route struct {
	Dev string `json:"dev"`
}

// defaultInterface は既定の経路のインターフェース (Pi なら wlan0)。
func defaultInterface() (*net.Interface, error) {
	out, err := exec.Command("ip", "-j", "-4", "route", "show", "default").Output()
	if err != nil {
		return nil, fmt.Errorf("ip route: %w", err)
	}
	var rs []route
	if err := json.Unmarshal(out, &rs); err != nil || len(rs) == 0 {
		return nil, errors.New("既定の経路が見つからない")
	}
	return net.InterfaceByName(rs[0].Dev)
}

// subnetHosts は既定の経路のインターフェースのサブネット (自分を除く) を返す。広すぎるとき (/22 より広い) は断る。
func subnetHosts() ([]net.IP, error) {
	ifi, err := defaultInterface()
	if err != nil {
		return nil, err
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return hostsIn(n)
		}
	}
	return nil, fmt.Errorf("%s に IPv4 アドレスがない", ifi.Name)
}

func hostsIn(n *net.IPNet) ([]net.IP, error) {
	ones, bits := n.Mask.Size()
	if bits != 32 || ones < 22 {
		return nil, fmt.Errorf("サブネット %s が広すぎる", n)
	}
	self := n.IP.To4()
	base := self.Mask(n.Mask)
	size := uint32(1) << (32 - ones)
	var hs []net.IP
	for i := uint32(1); i+1 < size; i++ {
		v := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3]) + i
		ip := net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).To4()
		if !ip.Equal(self) {
			hs = append(hs, ip)
		}
	}
	return hs, nil
}
