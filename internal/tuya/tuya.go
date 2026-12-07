// Package tuya は Smart Life (Tuya) の機器を LAN 内で操作する。プロトコル 3.3 / 3.4。
package tuya

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const Port = 6668

const (
	cmdSessStart  = 3
	cmdSessResp   = 4
	cmdSessFinish = 5
	cmdControl    = 7
	cmdDPQuery    = 10
	cmdControlNew = 13
	cmdDPQueryNew = 16
)

var udpKey = func() []byte { k := md5.Sum([]byte("yGAdlopoPVldABfn")); return k[:] }()

// ECB は AES-128 の ECB。
type ECB struct{ key []byte }

func (e ECB) Encrypt(data []byte, pad bool) []byte {
	if pad {
		n := 16 - len(data)%16
		data = append(append([]byte{}, data...), bytes.Repeat([]byte{byte(n)}, n)...)
	}
	b, _ := aes.NewCipher(e.key)
	out := make([]byte, len(data)-len(data)%16)
	for i := 0; i+16 <= len(data); i += 16 {
		b.Encrypt(out[i:i+16], data[i:i+16])
	}
	return out
}

func (e ECB) Decrypt(data []byte, unpad bool) []byte {
	b, _ := aes.NewCipher(e.key)
	out := make([]byte, len(data)-len(data)%16)
	for i := 0; i+16 <= len(data); i += 16 {
		b.Decrypt(out[i:i+16], data[i:i+16])
	}
	if unpad && len(out) > 0 {
		n := int(out[len(out)-1])
		if n >= 1 && n <= 16 && n <= len(out) && bytes.Equal(out[len(out)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
			out = out[:len(out)-n]
		}
	}
	return out
}

type Device struct {
	ip, id, version string
	realKey, key    []byte
	seq             uint32
	conn            net.Conn
}

func Dial(ip, id, key, version string, timeout time.Duration) (*Device, error) {
	if version == "" {
		version = "3.3"
	}
	if version != "3.3" && version != "3.4" {
		return nil, fmt.Errorf("Tuya プロトコル %s は未対応 (3.3 / 3.4 のみ)", version)
	}
	if len(key) != 16 {
		return nil, errors.New("local_key は 16 文字")
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, strconv.Itoa(Port)), timeout)
	if err != nil {
		return nil, err
	}
	d := &Device{ip: ip, id: id, version: version, realKey: []byte(key), key: []byte(key), seq: 1, conn: c}
	if version == "3.4" {
		if err := d.negotiate(); err != nil {
			c.Close()
			return nil, err
		}
	}
	return d, nil
}

func (d *Device) Close() error { return d.conn.Close() }

func (d *Device) pack(cmd uint32, payload []byte) []byte {
	tail := 8
	if d.version == "3.4" {
		tail = 36
	}
	buf := make([]byte, 16, 16+len(payload)+tail)
	binary.BigEndian.PutUint32(buf[0:], 0x55AA)
	binary.BigEndian.PutUint32(buf[4:], d.seq)
	binary.BigEndian.PutUint32(buf[8:], cmd)
	binary.BigEndian.PutUint32(buf[12:], uint32(len(payload)+tail))
	d.seq++
	buf = append(buf, payload...)
	if d.version == "3.4" {
		m := hmac.New(sha256.New, d.key)
		m.Write(buf)
		buf = m.Sum(buf)
	} else {
		buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	}
	return binary.BigEndian.AppendUint32(buf, 0xAA55)
}

func (d *Device) send(cmd uint32, payload []byte) error {
	d.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := d.conn.Write(d.pack(cmd, payload))
	return err
}

func (d *Device) recv(deadline time.Time) (uint32, []byte, error) {
	d.conn.SetReadDeadline(deadline)
	head := make([]byte, 16)
	if _, err := io.ReadFull(d.conn, head); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
			return 0, nil, errors.New("照明が接続を切った (鍵かプロトコルの版が違うかも)")
		}
		return 0, nil, err
	}
	if binary.BigEndian.Uint32(head) != 0x55AA {
		return 0, nil, errors.New("照明から知らない形式の応答")
	}
	cmd := binary.BigEndian.Uint32(head[8:])
	n := binary.BigEndian.Uint32(head[12:])
	if n > 1<<16 {
		return 0, nil, errors.New("照明の応答が大きすぎる")
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(d.conn, body); err != nil {
		return 0, nil, errors.New("照明が接続を切った (鍵かプロトコルの版が違うかも)")
	}
	tail := 8
	if d.version == "3.4" {
		tail = 36
	}
	if len(body) < tail {
		return cmd, nil, nil
	}
	payload := body[:len(body)-tail]
	// 機器からの応答には先頭に 4 バイトの retcode が付く
	if len(payload)%16 == 4 || (d.version == "3.3" && len(payload) >= 4 && bytes.Equal(payload[:4], []byte{0, 0, 0, 0})) {
		payload = payload[4:]
	}
	return cmd, payload, nil
}

func hmacSum(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func (d *Device) negotiate() error {
	nonce := make([]byte, 16)
	rand.Read(nonce)
	rk := ECB{d.realKey}
	if err := d.send(cmdSessStart, rk.Encrypt(nonce, true)); err != nil {
		return err
	}
	cmd, payload, err := d.recv(time.Now().Add(5 * time.Second))
	if err != nil {
		return err
	}
	if cmd != cmdSessResp {
		return errors.New("照明との鍵交換に失敗 (応答の種類が違う)")
	}
	payload = rk.Decrypt(payload, true)
	if len(payload) < 48 {
		return errors.New("照明との鍵交換に失敗 (応答が短い)")
	}
	remote := payload[:16]
	if !hmac.Equal(hmacSum(d.realKey, nonce), payload[16:48]) {
		return errors.New("照明との鍵交換に失敗 (local_key が違う)")
	}
	if err := d.send(cmdSessFinish, rk.Encrypt(hmacSum(d.realKey, remote), true)); err != nil {
		return err
	}
	x := make([]byte, 16)
	for i := range x {
		x[i] = nonce[i] ^ remote[i]
	}
	d.key = rk.Encrypt(x, false)
	return nil
}

// Reply は機器の応答 ("dps" を含む)。
type Reply map[string]any

func (r Reply) DPS() map[string]any {
	if m, ok := r["dps"].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func (d *Device) decode(payload []byte) (Reply, error) {
	if len(payload) == 0 {
		return Reply{}, nil
	}
	c := ECB{d.key}
	if d.version == "3.4" {
		payload = c.Decrypt(payload, true)
		if bytes.HasPrefix(payload, []byte("3.4")) && len(payload) >= 15 {
			payload = payload[15:]
		}
	} else {
		if bytes.HasPrefix(payload, []byte("3.3")) && len(payload) >= 15 {
			payload = payload[15:]
		}
		payload = c.Decrypt(payload, true)
	}
	var obj Reply
	if err := json.Unmarshal(payload, &obj); err != nil {
		p := payload
		if len(p) > 40 {
			p = p[:40]
		}
		return nil, fmt.Errorf("照明の応答を読めない (%q)", p)
	}
	if _, ok := obj["dps"]; !ok {
		if data, ok := obj["data"].(map[string]any); ok {
			if dps, ok := data["dps"]; ok {
				obj["dps"] = dps
			} else {
				obj["dps"] = map[string]any{}
			}
		}
	}
	return obj, nil
}

func (d *Device) request(cmd uint32, body any, header bool) (Reply, error) {
	raw, _ := json.Marshal(body)
	c := ECB{d.key}
	hdr := append([]byte(d.version), make([]byte, 12)...)
	var payload []byte
	if d.version == "3.4" {
		if header {
			raw = append(hdr, raw...)
		}
		payload = c.Encrypt(raw, true)
	} else {
		payload = c.Encrypt(raw, true)
		if header {
			payload = append(hdr, payload...)
		}
	}
	if err := d.send(cmd, payload); err != nil {
		return nil, err
	}
	// 状態の自動通知 (cmd 8) などが混ざるので、送ったのと同じ種類の応答を待つ
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		rcmd, rp, err := d.recv(end)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break
			}
			return nil, err
		}
		if rcmd == cmd {
			return d.decode(rp)
		}
	}
	return Reply{}, nil
}

func (d *Device) Status() (map[string]any, error) {
	t := strconv.FormatInt(time.Now().Unix(), 10)
	var r Reply
	var err error
	if d.version == "3.4" {
		r, err = d.request(cmdDPQueryNew, map[string]any{}, false)
	} else {
		r, err = d.request(cmdDPQuery, struct {
			GwID  string `json:"gwId"`
			DevID string `json:"devId"`
			UID   string `json:"uid"`
			T     string `json:"t"`
		}{d.id, d.id, d.id, t}, false)
	}
	if err != nil {
		return nil, err
	}
	return r.DPS(), nil
}

func (d *Device) Set(dps map[string]any) (Reply, error) {
	t := time.Now().Unix()
	if d.version == "3.4" {
		type data struct {
			DPS map[string]any `json:"dps"`
		}
		return d.request(cmdControlNew, struct {
			Protocol int   `json:"protocol"`
			T        int64 `json:"t"`
			Data     data  `json:"data"`
		}{5, t, data{dps}}, true)
	}
	return d.request(cmdControl, struct {
		DevID string         `json:"devId"`
		UID   string         `json:"uid"`
		T     string         `json:"t"`
		DPS   map[string]any `json:"dps"`
	}{d.id, d.id, strconv.FormatInt(t, 10), dps}, true)
}

// Discover は Tuya 機器が UDP 6666/6667 に出すブロードキャストを聞く。{ip: 情報}。
func Discover(timeout time.Duration) (map[string]map[string]any, error) {
	return discover(timeout, nil)
}

// discover は Discover の中身。stop が true を返したら timeout を待たずにそこで終える。
func discover(timeout time.Duration, stop func(ip string, info map[string]any) bool) (map[string]map[string]any, error) {
	type pkt struct {
		ip string
		d  []byte
	}
	ch := make(chan pkt, 16)
	var conns []*net.UDPConn
	for _, port := range []int{6666, 6667} {
		c, err := listenReuse(port)
		if err != nil {
			for _, c := range conns {
				c.Close()
			}
			return nil, fmt.Errorf("UDP %d を開けない (%v)", port, err)
		}
		conns = append(conns, c)
		go func(c *net.UDPConn) {
			buf := make([]byte, 4096)
			for {
				n, a, err := c.ReadFromUDP(buf)
				if err != nil {
					return
				}
				ch <- pkt{a.IP.String(), append([]byte{}, buf[:n]...)}
			}
		}(c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	seen := map[string]map[string]any{}
	timer := time.After(timeout)
	for {
		select {
		case <-timer:
			return seen, nil
		case p := <-ch:
			if _, ok := seen[p.ip]; ok || len(p.d) < 28 || !bytes.Equal(p.d[:4], []byte{0, 0, 0x55, 0xAA}) {
				continue
			}
			payload := p.d[20 : len(p.d)-8]
			if bytes.HasPrefix(payload, []byte{0, 0, 0, 0}) {
				payload = payload[4:]
			}
			text := payload
			if !bytes.HasPrefix(payload, []byte("{")) {
				text = ECB{udpKey}.Decrypt(payload, true)
			}
			var info map[string]any
			if json.Unmarshal(text, &info) != nil {
				seen[p.ip] = map[string]any{"raw": hex.EncodeToString(p.d)}
				continue
			}
			if _, ok := info["gwId"]; ok {
				seen[p.ip] = map[string]any{"gwId": info["gwId"], "version": info["version"], "productKey": info["productKey"]}
			} else {
				seen[p.ip] = info
			}
			if stop != nil && stop(p.ip, seen[p.ip]) {
				return seen, nil
			}
		}
	}
}

func listenReuse(port int) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, rc syscall.RawConn) error {
		var serr error
		rc.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1)
		})
		return serr
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}
