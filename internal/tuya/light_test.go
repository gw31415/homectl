package tuya

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDiscover は discover の代わりに決まった機器を返す。
func fakeDiscover(t *testing.T, found map[string]map[string]any) {
	t.Helper()
	orig := discoverFn
	discoverFn = func(_ time.Duration, stop func(string, map[string]any) bool) (map[string]map[string]any, error) {
		return found, nil
	}
	t.Cleanup(func() { discoverFn = orig })
}

func writeConf(t *testing.T, light map[string]any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "homectl.json")
	b, _ := json.Marshal(map[string]any{"light": light, "aircon": "192.168.0.9"})
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMECTL_CONF", p)
	return p
}

func TestLocateRemembersNewIP(t *testing.T) {
	p := writeConf(t, map[string]any{"id": "dev1", "key": "0123456789abcdef", "ip": "192.168.68.72", "version": "3.3", "name": "ceiling"})
	fakeDiscover(t, map[string]map[string]any{
		"192.168.68.40": {"gwId": "other", "version": "3.4"},
		"192.168.68.51": {"gwId": "dev1", "version": "3.3"},
	})
	c := &LightConf{ID: "dev1", Key: "0123456789abcdef", IP: "192.168.68.72", Version: "3.3"}
	if err := c.locate(); err != nil {
		t.Fatal(err)
	}
	if c.IP != "192.168.68.51" {
		t.Fatalf("IP = %q", c.IP)
	}
	b, _ := os.ReadFile(p)
	var got struct {
		Light  map[string]any `json:"light"`
		Aircon string         `json:"aircon"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Light["ip"] != "192.168.68.51" || got.Light["key"] != "0123456789abcdef" || got.Light["name"] != "ceiling" || got.Aircon != "192.168.0.9" {
		t.Fatalf("設定が崩れた: %s", b)
	}
}

func TestLocateNotFound(t *testing.T) {
	writeConf(t, map[string]any{"id": "dev1", "key": "0123456789abcdef", "ip": "192.168.68.72"})
	fakeDiscover(t, map[string]map[string]any{"192.168.68.40": {"gwId": "other"}})
	c := &LightConf{ID: "dev1", Key: "0123456789abcdef", IP: "192.168.68.72"}
	if err := c.locate(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if c.IP != "192.168.68.72" {
		t.Fatalf("見つからないのに IP が変わった: %q", c.IP)
	}
}

func TestUnreachable(t *testing.T) {
	// 誰も待ち受けていないポートにつなぐ (接続拒否)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	_, err = net.DialTimeout("tcp", addr, time.Second)
	if err == nil || !unreachable(err) {
		t.Fatalf("接続拒否を探し直しの合図にしない: %v", err)
	}
	if unreachable(errors.New("local_key は 16 文字")) {
		t.Fatal("設定の誤りで探し直す")
	}
}
