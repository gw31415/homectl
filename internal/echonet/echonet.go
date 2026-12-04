// Package echonet は ECHONET Lite (UDP 3610) でエアコンを読み書きする。
package echonet

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gw31415/homectl/internal/config"
)

const (
	Port      = 3610
	Mcast     = "224.0.23.0"
	AirconEOJ = "013001"
)

var (
	Modes     = map[string]byte{"auto": 0x41, "cool": 0x42, "heat": 0x43, "dry": 0x44, "fan": 0x45, "other": 0x40}
	ModeNames = invert(Modes)
	Fan       = map[string]byte{"auto": 0x41, "1": 0x31, "2": 0x32, "3": 0x33, "4": 0x34, "5": 0x35, "6": 0x36, "7": 0x37, "8": 0x38}
	FanNames  = invert(Fan)
)

func invert(m map[string]byte) map[byte]string {
	r := map[byte]string{}
	for k, v := range m {
		r[v] = k
	}
	return r
}

// Frame は受け取った電文。
type Frame struct {
	TID   uint16
	SEOJ  string
	ESV   byte
	Props map[byte][]byte
}

type Prop struct {
	EPC byte
	EDT []byte
}

type EL struct {
	c   *net.UDPConn
	tid uint16
}

// Open は 3610 番で受ける (機器は 3610 番へ返すので)。SO_REUSEADDR で HomeKit ブリッジと CLI が同時に開ける。
func Open() (*EL, error) {
	lc := net.ListenConfig{Control: func(_, _ string, rc syscall.RawConn) error {
		var serr error
		err := rc.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1)
		})
		if err != nil {
			return err
		}
		return serr
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf(":%d", Port))
	if err != nil {
		return nil, fmt.Errorf("UDP %d を開けない (%v)", Port, err)
	}
	c := pc.(*net.UDPConn)
	rc, _ := c.SyscallConn()
	var serr error
	rc.Control(func(fd uintptr) {
		mreq := &unix.IPMreq{Multiaddr: [4]byte{224, 0, 23, 0}}
		if serr = unix.SetsockoptIPMreq(int(fd), unix.IPPROTO_IP, unix.IP_ADD_MEMBERSHIP, mreq); serr != nil {
			return
		}
		serr = unix.SetsockoptByte(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, 1)
	})
	if serr != nil {
		c.Close()
		return nil, fmt.Errorf("マルチキャストに入れない (%v)", serr)
	}
	return &EL{c: c, tid: uint16(time.Now().Unix())}, nil
}

func (el *EL) Close() error { return el.c.Close() }

// Send は電文を送って TID を返す。
func (el *EL) Send(ip, deoj string, esv byte, props []Prop) (uint16, error) {
	el.tid++
	d := []byte{0x10, 0x81, byte(el.tid >> 8), byte(el.tid), 0x05, 0xFF, 0x01}
	eoj, err := hex.DecodeString(deoj)
	if err != nil || len(eoj) != 3 {
		return 0, fmt.Errorf("EOJ %q が変", deoj)
	}
	d = append(d, eoj...)
	d = append(d, esv, byte(len(props)))
	for _, p := range props {
		d = append(d, p.EPC, byte(len(p.EDT)))
		d = append(d, p.EDT...)
	}
	_, err = el.c.WriteToUDP(d, &net.UDPAddr{IP: net.ParseIP(ip), Port: Port})
	return el.tid, err
}

// Recv は応答を 1 つ待つ。tid / src が空でなければ、それに合うものだけ。時間切れは ok=false。
func (el *EL) Recv(timeout time.Duration, tid *uint16, src string) (ip string, f *Frame, ok bool) {
	end := time.Now().Add(timeout)
	buf := make([]byte, 1500)
	for {
		if !time.Now().Before(end) {
			return "", nil, false
		}
		el.c.SetReadDeadline(end)
		n, addr, err := el.c.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return "", nil, false
			}
			continue
		}
		f := Parse(buf[:n])
		from := addr.IP.String()
		if f == nil || (src != "" && from != src) || (tid != nil && f.TID != *tid) {
			continue
		}
		return from, f, true
	}
}

// Request は 2 秒待ちを 3 回まで。
func (el *EL) Request(ip, deoj string, esv byte, props []Prop) (*Frame, error) {
	for i := 0; i < 3; i++ {
		tid, err := el.Send(ip, deoj, esv, props)
		if err != nil {
			return nil, err
		}
		if _, f, ok := el.Recv(2*time.Second, &tid, ip); ok {
			return f, nil
		}
	}
	return nil, fmt.Errorf("%s から応答がない", ip)
}

func Parse(d []byte) *Frame {
	if len(d) < 12 || d[0] != 0x10 || d[1] != 0x81 {
		return nil
	}
	f := &Frame{TID: binary.BigEndian.Uint16(d[2:4]), SEOJ: hex.EncodeToString(d[4:7]), ESV: d[10], Props: map[byte][]byte{}}
	i := 12
	for k := 0; k < int(d[11]); k++ {
		if i+2 > len(d) {
			return nil
		}
		epc, pdc := d[i], int(d[i+1])
		end := i + 2 + pdc
		if end > len(d) {
			end = len(d)
		}
		f.Props[epc] = d[i+2 : end]
		i += 2 + pdc
	}
	return f
}

// Discover は {ip: [eoj, ...]}。
func (el *EL) Discover(timeout time.Duration) (map[string][]string, error) {
	if _, err := el.Send(Mcast, "0EF001", 0x62, []Prop{{0xD6, nil}}); err != nil {
		return nil, err
	}
	found := map[string][]string{}
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		ip, f, ok := el.Recv(time.Until(end), nil, "")
		if !ok {
			break
		}
		inst := f.Props[0xD6]
		if f.ESV == 0x72 && len(inst) > 0 {
			var eojs []string
			for k := 0; k < int(inst[0]) && 4+k*3 <= len(inst); k++ {
				eojs = append(eojs, hex.EncodeToString(inst[1+k*3:4+k*3]))
			}
			found[ip] = eojs
		}
	}
	return found, nil
}

// AirconIP は設定に覚えた IP を確かめ、だめならマルチキャストで探し直して覚える。
func (el *EL) AirconIP() (string, error) {
	conf, err := config.Load()
	if err != nil {
		return "", err
	}
	var ip string
	if conf.Get("aircon", &ip) && ip != "" {
		tid, err := el.Send(ip, AirconEOJ, 0x62, []Prop{{0x80, nil}})
		if err == nil {
			if _, _, ok := el.Recv(1500*time.Millisecond, &tid, ip); ok {
				return ip, nil
			}
		}
	}
	found, err := el.Discover(3 * time.Second)
	if err != nil {
		return "", err
	}
	for cand, eojs := range found {
		for _, e := range eojs {
			if e == AirconEOJ {
				conf.Set("aircon", cand)
				conf.Save() // 書けなくても続ける (次回また探す)
				return cand, nil
			}
		}
	}
	return "", errors.New("エアコンが見つからない")
}

// Status は homectl-ac status の JSON と同じ形。
type Status struct {
	IP          string `json:"ip"`
	Power       string `json:"power"`
	Mode        string `json:"mode"`
	TargetTemp  *int   `json:"target_temp"`
	Fan         string `json:"fan"`
	RoomTemp    *int   `json:"room_temp"`
	OutdoorTemp *int   `json:"outdoor_temp"`
}

func first(b []byte) byte {
	if len(b) == 0 {
		return 0
	}
	return b[0]
}

func name(m map[byte]string, b []byte) string {
	if s, ok := m[first(b)]; ok {
		return s
	}
	return "unknown"
}

func temp(b []byte) *int {
	if len(b) == 0 {
		return nil
	}
	switch b[0] {
	case 0x7E, 0x7F, 0x80, 0xFD:
		return nil
	}
	v := int(int8(b[0]))
	return &v
}

func (el *EL) AirconStatus(ip string) (*Status, error) {
	var props []Prop
	for _, e := range []byte{0x80, 0xB0, 0xB3, 0xA0, 0xBB, 0xBE} {
		props = append(props, Prop{e, nil})
	}
	f, err := el.Request(ip, AirconEOJ, 0x62, props)
	if err != nil {
		return nil, err
	}
	p := f.Props
	return &Status{
		IP:          ip,
		Power:       name(map[byte]string{0x30: "on", 0x31: "off"}, p[0x80]),
		Mode:        name(ModeNames, p[0xB0]),
		TargetTemp:  temp(p[0xB3]),
		Fan:         name(FanNames, p[0xA0]),
		RoomTemp:    temp(p[0xBB]),
		OutdoorTemp: temp(p[0xBE]),
	}, nil
}

// Settings の nil / 空文字は変えない。
type Settings struct {
	Power *bool
	Mode  string
	Temp  *int
	Fan   string
}

func (el *EL) AirconSet(ip string, s Settings) error {
	var props []Prop
	// 電源オンは先に送る。止まっている間に送ったモードと温度は、受け付けても無視される (エオリアで確認)
	turnOn := s.Power != nil && *s.Power
	if turnOn {
		props = append(props, Prop{0x80, []byte{0x30}})
	}
	if s.Mode != "" {
		props = append(props, Prop{0xB0, []byte{Modes[s.Mode]}})
	}
	if s.Temp != nil {
		props = append(props, Prop{0xB3, []byte{byte(*s.Temp)}})
	}
	if s.Fan != "" {
		props = append(props, Prop{0xA0, []byte{Fan[s.Fan]}})
	}
	if s.Power != nil && !*s.Power {
		props = append(props, Prop{0x80, []byte{0x31}})
	}
	// 1 プロパティずつ SetC (まとめると一部だけ拒否されたときに分かりにくい)
	for _, p := range props {
		f, err := el.Request(ip, AirconEOJ, 0x61, []Prop{p})
		if err != nil {
			return err
		}
		if f.ESV != 0x71 {
			return fmt.Errorf("設定を拒否された (EPC 0x%02X=%x)", p.EPC, p.EDT)
		}
		if turnOn && p.EPC == 0x80 && len(props) > 1 {
			time.Sleep(time.Second) // 立ち上がるのを待つ
		}
	}
	return nil
}

// WithAircon は 3610 番を開いてエアコンを探し、fn を呼んで閉じる (ポートを持ちっぱなしにしない)。
func WithAircon[T any](fn func(el *EL, ip string) (T, error)) (T, error) {
	var zero T
	el, err := Open()
	if err != nil {
		return zero, err
	}
	defer el.Close()
	ip, err := el.AirconIP()
	if err != nil {
		return zero, err
	}
	return fn(el, ip)
}
